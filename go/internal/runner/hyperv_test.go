package runner

import (
	"archive/tar"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/executor/executortest"
	"guildbotics/go/internal/runner/native"
	"guildbotics/go/internal/runner/workspace"
)

type winRuntime struct {
	spec                          native.ContainerSpec
	check, network                error
	exited                        int
	wait, closed                  bool
	cancel                        context.CancelFunc
	checkout, commands, selection string
	env                           map[string]string
}

func (r *winRuntime) CheckNetwork() error   { return r.network }
func (r *winRuntime) Check(string) error    { return r.check }
func (r *winRuntime) Sweep(context.Context) {}
func (r *winRuntime) Start(_ context.Context, s native.ContainerSpec) (native.Guest, error) {
	r.spec = s
	if s.Network && r.network != nil {
		return nil, r.network
	}
	return r, nil
}
func (r *winRuntime) Close() error { r.closed = true; return nil }

func (r *winRuntime) Exec(ctx context.Context, args []string, env map[string]string, in io.Reader, out, stderr io.Writer) (int, error) {
	if in == nil {
		return 0, nil
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return 0, err
	}
	switch args[1] {
	case "-xf":
		r.checkout = string(data)
	case "-cf":
		r.selection = string(data)
		tw := tar.NewWriter(out)
		if err := tw.WriteHeader(&tar.Header{Name: "./result.txt", Mode: 0600, Size: 2}); err != nil {
			return 0, err
		}
		if _, err := tw.Write([]byte("ok")); err != nil {
			return 0, err
		}
		return 0, tw.Close()
	default:
		r.commands = string(data)
		r.env = env
		if r.cancel != nil {
			r.cancel()
		}
		if r.wait {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		return r.exited, nil
	}
	return 0, nil
}

func TestRunnerReportsEachAvailableOS(t *testing.T) {
	dir := t.TempDir()
	digest := executortest.DigestOf("win")
	if err := os.WriteFile(filepath.Join(dir, "images.json"), []byte(`{"alpine":"`+digest+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	linux := executortest.NewFake()
	runtime := &winRuntime{}
	both := WithNative(linux, &native.HyperV{Runtime: runtime, Home: dir, Language: "en"})
	mux := http.NewServeMux()
	reports := make(chan ci.RunnerReport, 1)
	mux.HandleFunc("GET /api/v1/runner/health", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.MarshalWrite(w, ci.RunnerHealth{Version: base.BuildVersion(), MaxJobs: new(uint32(3)), CacheMaxMiB: new(uint64(128))})
	})
	mux.HandleFunc("POST /api/v1/runner/claim", func(w http.ResponseWriter, r *http.Request) {
		var report ci.RunnerReport
		if err := json.UnmarshalRead(r.Body, &report); err != nil {
			t.Error(err)
		}
		reports <- report
		w.WriteHeader(http.StatusNoContent)
	})
	api := NewAPI("http://hub.test", "fixture", basetest.ServeInMemory(t, mux).Transport)
	runner := NewRunner(api, dir, "")
	for _, tc := range []struct{ linux, win, network bool }{{true, true, false}, {false, true, false}, {false, true, true}, {true, false, false}, {false, false, false}} {
		linux.Ready.Store(tc.linux)
		runtime.network = nil
		if !tc.network {
			runtime.network = errors.New("test NAT unavailable")
		}
		runtime.check = nil
		if !tc.win {
			runtime.check = errors.New("HCS unavailable")
		}
		if ran, err := runner.Once(t.Context(), both); err != nil || ran {
			t.Fatal(ran, err)
		}
		report := <-reports
		have := map[string]bool{}
		for _, im := range report.Images {
			have[im.OS] = true
			if im.PublicNetwork != (im.OS == ci.Windows && tc.network) {
				t.Fatalf("network readiness: %+v: %+v", tc, im)
			}
		}
		if report.CanRun() != (tc.linux || tc.win) || report.MaxJobs != 3 || have[""] != tc.linux || have[ci.Windows] != tc.win {
			t.Fatalf("%+v: %+v", tc, report)
		}
		if tc.win && !tc.network && (report.ExecutorDetail == nil || !strings.Contains(*report.ExecutorDetail, "test NAT unavailable")) {
			t.Fatal(report)
		}
		if !tc.win && (report.ExecutorDetail == nil || !strings.Contains(*report.ExecutorDetail, "HCS unavailable")) {
			t.Fatal(report)
		}
	}
}

func TestWindowsJobLifetimes(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind executor.OutcomeKind
	}{
		{"success", executor.Exited}, {"failure", executor.Exited}, {"timeout", executor.TimedOut}, {"cancel", executor.Cancelled}, {"isolation", executor.StartupFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, executor.Checkout), []byte("checkout"), 0600); err != nil {
				t.Fatal(err)
			}
			runtime := &winRuntime{}
			win := &native.HyperV{Runtime: runtime, Home: dir, Language: "en"}
			linux := executortest.NewFake()
			both := WithNative(linux, win)
			job := &executor.JobRun{
				Job: &ci.JobDef{OS: ci.Windows, Image: "alpine", Commands: []string{"Write-Output $env:GB_CI_SHA"}, Artifacts: []ci.ArtifactDef{{Name: "report", Paths: []string{"result.txt"}}}},
				Env: map[string]string{"GB_CI_SHA": "fixture"}, Tree: &workspace.Tree{}, IO: dir, Work: filepath.Join(dir, "work"), TimeoutSecs: 30, Network: tc.name != "failure", CPUs: 3, MemoryMiB: 4096, WorkQuotaMiB: 1, ImageDigest: executortest.DigestOf("win"),
			}
			log := make(chan []byte, 30)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch tc.name {
				case "failure":
					runtime.exited = 7
				case "timeout":
					runtime.wait = true
				case "cancel":
					runtime.cancel = cancel
					runtime.wait = true
				case "isolation":
					runtime.network = errors.New("WFP rejected")
				}
				got := both.Run(ctx, job, log)
				if got.Kind != tc.kind || got.Code != runtime.exited {
					t.Fatalf("%+v", got)
				}
			})
			if runtime.spec != (native.ContainerSpec{Digest: job.ImageDigest, CPUs: 3, MemoryMiB: 4096, Network: job.Network}) {
				t.Fatal(runtime.spec)
			}
			if tc.name == "isolation" {
				if runtime.commands != "" || runtime.checkout != "" {
					t.Fatal("ran without isolation")
				}
				return
			}
			if !runtime.closed || runtime.checkout != "checkout" || !strings.Contains(runtime.commands, job.Job.Commands[0]) || len(runtime.env) != 1 || runtime.env["GB_CI_SHA"] != "fixture" {
				t.Fatalf("%+v", runtime)
			}
			if tc.kind == executor.Exited {
				b, err := os.ReadFile(filepath.Join(job.Work, "result.txt"))
				if err != nil || string(b) != "ok" || runtime.selection != "./result.txt\x00" {
					t.Fatalf("%q %v %q", b, err, runtime.selection)
				}
			}
		})
	}
}
