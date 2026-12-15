package runner

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

func TestMachineWorkDirPrecedesTheClientsDefault(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "config.toml")
	if err := os.WriteFile(file, []byte("[ci.executor]\nwork_dir = 'local'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := ci.Load(file, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		flag       string
		configured *ci.ConfigFile
		expected   string
	}{
		{"flag", &config, "flag"},
		{"", &config, "local"},
		{"", nil, "default"},
	} {
		o := Options{WorkDir: c.flag, DefaultWorkDir: "default", RunnerHome: filepath.Join(root, "runner"), Dir: root}
		settings, err := NewSettings(o, "http://127.0.0.1:7878", c.configured)
		if err != nil {
			t.Fatal(err)
		}
		if settings.WorkDir != c.expected {
			t.Errorf("%+v: work directory %q", c, settings.WorkDir)
		}
	}
}

// A Hub of another build gets one report that accepts nothing, and the
// runner stops with ErrVersionChanged.
func TestMismatchStopsWithoutClaiming(t *testing.T) {
	reports := make(chan ci.RunnerReport, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runner/health", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.MarshalWrite(w, ci.RunnerHealth{Version: "different-build", MaxJobs: new(uint32(2))})
	})
	mux.HandleFunc("POST /api/v1/runner/claim", func(w http.ResponseWriter, r *http.Request) {
		var report ci.RunnerReport
		if err := json.UnmarshalRead(r.Body, &report); err != nil {
			t.Error(err)
		}
		reports <- report
		w.WriteHeader(http.StatusNoContent)
	})
	client := basetest.ServeInMemory(t, mux)
	temp := t.TempDir()
	runner := NewRunner(NewAPI("http://hub.test", "fixture", client.Transport), filepath.Join(temp, "work"), "")
	ms := executor.NewMicrosandbox(executor.Options{Home: filepath.Join(temp, "msb"), Runner: "fixture"})
	if err := runner.Serve(context.Background(), ms); !errors.Is(err, ErrVersionChanged) {
		t.Fatalf("serving ended with %v", err)
	}
	select {
	case report := <-reports:
		if report.Version != base.BuildVersion() || report.MaxJobs != 2 || report.Accept {
			t.Errorf("report %+v", report)
		}
	default:
		t.Fatal("the runner reported nothing")
	}
}

// A claimed attempt carries the Hub's limits at the top level of the body,
// beside the attempt (Rust's flattened execution); a body without them is
// refused rather than read as zero limits.
func TestAClaimCarriesTheHubsLimitsBesideTheAttempt(t *testing.T) {
	const attempt = `"attempt_id":"att_0123456789ABCDEFGHJKMNPQRS","lease":"l","lease_secs":30,` +
		`"reuse_only":false,"repo":"o/r","sha":"abc","attempt":1,` +
		`"job":{"verified_sha":false,"name":"test","image":"img:1","commands":["true"],"paths":[],` +
		`"timeout_secs":null,"tmpfs_mib":null,"ram_workspace":null,"artifacts":[],"cache":null},` +
		`"verified_sha":null,"cache_write":true,"network":false,"queued_secs":3,"reuse":null`
	const limits = `"limits":{"max_cpus":3,"max_memory_mib":4096,"work_quota_mib":2048,"max_timeout_secs":900,` +
		`"cache_max_mib":512,"max_jobs":2,"memory_reserve_percent":10,"cpu_multiplier_percent":100},` +
		`"artifacts_max_mib":64,`
	for _, c := range []struct {
		body   string
		limits bool
	}{{"{" + limits + attempt + "}", true}, {"{" + attempt + "}", false}} {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/v1/runner/claim", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(c.body))
		})
		api := NewAPI("http://hub.test", "fixture", basetest.ServeInMemory(t, mux).Transport)
		claimed, err := api.claim(context.Background(), &ci.RunnerReport{})
		if !c.limits {
			if err == nil {
				t.Errorf("a claim without limits was read: %+v", claimed.attempt.Execution)
			}
			continue
		}
		if err != nil || claimed == nil || claimed.attempt == nil {
			t.Fatalf("claim %+v, %v", claimed, err)
		}
		got := claimed.attempt.Execution
		if got.Limits.MaxCPUs != 3 || got.Limits.MaxMemoryMiB != 4096 || got.Limits.WorkQuotaMiB != 2048 ||
			got.Limits.MaxTimeoutSecs != 900 || got.Limits.CacheMaxMiB != 512 || got.Limits.MaxJobs != 2 ||
			got.ArtifactsMaxMiB != 64 || claimed.attempt.QueuedSecs != 3 {
			t.Errorf("execution %+v, attempt %+v", got, claimed.attempt)
		}
	}
}

func TestMalformedHealthResponseIdentifiesTheResponseAndMissingField(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runner/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{}"))
	})
	api := NewAPI("http://hub.test", "fixture", basetest.ServeInMemory(t, mux).Transport)
	_, err := api.Health(t.Context())
	if err == nil || !strings.Contains(err.Error(), "response") ||
		!strings.Contains(err.Error(), "/runner/health") || !strings.Contains(err.Error(), "missing field `version`") ||
		strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("health response failure: %v", err)
	}
}

// A serving runner stopped on request (systemd's stop, an interrupt) exits
// 0, so its service is not left failed; one the Hub refuses still fails.
func TestAServingRunnerStoppedOnRequestEndsCleanly(t *testing.T) {
	for _, stop := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, _ *http.Request) {
			if stop {
				cancel()
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		client := basetest.ServeInMemory(t, mux)
		temp := t.TempDir()
		o := Options{URL: "http://hub.test", Token: "fixture", RunnerHome: temp, Dir: temp, Transport: client.Transport}
		code, err := Run(ctx, o, "", temp)
		cancel()
		if stopped := code == 0 && err == nil; stopped != stop {
			t.Errorf("stop %v: code %d, %v", stop, code, err)
		}
	}
}
