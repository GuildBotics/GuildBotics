package client

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/vm"
)

func macFixture() (runnerTarget, [2]string) {
	target := targetFor("darwin/arm64")
	data := [2]string{"#!/bin/sh\necho msb " + vm.Version() + "\n", "fixture firmware"}
	for i, body := range data {
		target.files[i].hash = protocol.ClientDigest([]byte(body))
	}
	return target, data
}

type macRelease [2]string

func (data macRelease) RoundTrip(r *http.Request) (*http.Response, error) {
	for i, file := range macRuntime {
		if r.URL.String() == runtimeReleases+"/v"+vm.Version()+"/"+file.asset {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data[i]))}, nil
		}
	}
	return nil, fmt.Errorf("unexpected runtime asset %s", r.URL.Path)
}

func TestMacRunnerEnrollmentAndRemoval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix service fixture")
	}
	for _, leave := range []bool{false, true} {
		t.Run(fmt.Sprintf("leave=%t", leave), func(t *testing.T) {
			responses := make(chan string, 2)
			responses <- `{"token":"gbt_0123456789abcdef_fixture","roles":["runner"],"runner":"bvt_fixture"}`
			responses <- `{"token":"gbt_0123456789abcdef_fixture","roles":["member"]}`
			close(responses)
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, <-responses) }))
			defer hub.Close()
			_, port, _ := strings.Cut(hub.URL, "127.0.0.1:")
			m, items := enrollmentMachine(t, port)
			home := m.Env.Cwd
			tool := filepath.Join(home, "launchctl")
			if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"$@\" >> calls\n"), 0700); err != nil {
				t.Fatal(err)
			}
			lookup := m.LookPath
			m.LookPath = func(name string) (string, error) {
				if name == "launchctl" {
					return tool, nil
				}
				return lookup(name)
			}
			target, data := macFixture()
			m.runnerTarget = &target
			m.Transport = macRelease(data)
			enroll := func() error { return Enroll(t.Context(), m, strings.NewReader(strings.Repeat("x", 43))) }
			if err := enroll(); err != nil {
				t.Fatal(err)
			}
			name := "guildbotics-runner-" + port
			path := filepath.Join(home, "Library", "LaunchAgents", name+".plist")
			plist, err := os.ReadFile(path)
			if err != nil ||
				!strings.Contains(string(plist), "<string>runner</string>") ||
				!strings.Contains(string(plist), "<key>KeepAlive</key><true/>") ||
				!strings.Contains(string(plist), base.ManagedCLI(filepath.Join(home, ".guildbotics"))) ||
				strings.Contains(string(plist), "bvt_") || items[runnerService] == nil || *items[runnerService] != "bvt_fixture" {
				t.Fatal("runner service or credential missing or unsafe", err)
			}
			if leave {
				err = Leave(t.Context(), m)
			} else {
				err = enroll()
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(path); !os.IsNotExist(err) || *items[runnerService] != "" {
				t.Fatal("service or credential retained")
			}
			calls, err := os.ReadFile(filepath.Join(home, "calls"))
			domain := fmt.Sprintf("gui/%d", os.Getuid())
			if err != nil || !strings.Contains(string(calls), "bootstrap "+domain+" "+path+"\nprint "+domain+"/"+name+"\nbootout "+domain+"/"+name) {
				t.Fatalf("launchctl %s %v", calls, err)
			}
		})
	}
}

func TestMacRunnerAcceptsMemberRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix runtime fixture")
	}
	env := basetest.NewEnv(t)
	target, data := macFixture()
	for i, file := range target.files {
		path := filepath.Join(env.Home, "runner", "runtime", file.path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data[i]), 0700); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/me", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"kind":"runner"}`) })
	mux.HandleFunc("/api/v1/runner/health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"max_jobs":1}`, base.BuildVersion())
	})
	var claimed atomic.Bool
	mux.HandleFunc("/api/v1/runner/claim", func(w http.ResponseWriter, r *http.Request) {
		var report ci.RunnerReport
		if json.UnmarshalRead(r.Body, &report) == nil && report.MemberRuns != nil && report.Accept && report.RunningJobs == 0 {
			if claimed.CompareAndSwap(false, true) {
				io.WriteString(w, `{"work":"member","claim":{"id":"run-1","lease":"fixture","lease_secs":60},"keep":[]}`)
				return
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	stream := make(chan bool, 1)
	mux.HandleFunc("/api/v1/runner/member-runs/run-1/stream", func(w http.ResponseWriter, r *http.Request) {
		stream <- r.Header.Get(ci.LeaseHeader) == "fixture" && r.Header.Get("Authorization") == "Bearer bvt_fixture"
		w.WriteHeader(http.StatusUnauthorized)
	})
	hub := httptest.NewServer(mux)
	defer hub.Close()
	cmd := basetest.Command(t, "mac-claims", env.With(base.HomeEnv, env.Home), hub.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	select {
	case ok := <-stream:
		if !ok {
			t.Fatal("missing member lease or credential")
		}
	default:
		t.Fatal("member assignment was not received")
	}
}

func macClaims() int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target, _ := macFixture()
	value := "bvt_fixture"
	m := Machine{
		runnerTarget: &target, Env: Environment{Lookup: os.LookupEnv, Cwd: os.Getenv("HOME")},
		Stdout: io.Discard, Stderr: os.Stderr,
		Keychain: func(service, account string) keychain.Item { return memoryItem{&value} },
	}
	code, err := ServeRunner(ctx, runner.Options{URL: os.Args[1]}, m)
	if code != 77 {
		fmt.Fprintln(os.Stderr, code, err)
		return 1
	}
	return 0
}
