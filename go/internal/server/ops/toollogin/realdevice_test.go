//go:build unix

package toollogin

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/vm"
)

// deviceLogin opens only a disposable, owner-attended runtime. It boots
// from the Go-built snapshot named by the verification workspace.
func deviceLogin(t *testing.T) (*Service, vm.Boot, *vm.Runtime) {
	t.Helper()
	if os.Getenv("GUILDBOTICS_REAL_DEVICE") != "1" {
		t.Skip("real_device: owner attendance and a disposable Go snapshot are required")
	}
	if _, ci := os.LookupEnv("CI"); ci {
		t.Fatal("real_device requires an attending owner")
	}
	workspace, home := os.Getenv("GUILDBOTICS_REAL_DEVICE_ROOT"), os.Getenv("GUILDBOTICS_REAL_DEVICE_RUNTIME")
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(home) {
		t.Fatal("real_device requires absolute verification and runtime roots")
	}
	dirs, err := os.ReadDir(environment.SnapshotsDir(filepath.Join(workspace, "workspace")))
	if err != nil {
		t.Fatal(err)
	}
	snapshotName := regexp.MustCompile(`^guildbotics-[0-9a-f]{16}$`)
	var snapshots []string
	for _, entry := range dirs {
		if entry.IsDir() && snapshotName.MatchString(entry.Name()) {
			snapshots = append(snapshots, entry.Name())
		}
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected one ready verification snapshot, found %v", snapshots)
	}
	snapshot, err := environment.ReadySnapshot(filepath.Join(workspace, "workspace"), snapshots[0])
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := filepath.Abs("../../../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := vm.Open(t.Context(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	service := syntheticService(t, t.TempDir())
	service.Package = pkg
	boot := vm.Boot{Snapshot: snapshot, CPUs: 2, MemoryMiB: 4096, Log: service.Log}
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) { return boot, runtime.Private, nil }
	return service, boot, runtime
}

func TestRealDevicePrivateLoginKeepsCredentialsInTheVault(t *testing.T) {
	service, _, _ := deviceLogin(t)
	tool, _ := Find("codex")
	files := syntheticFiles(tool, time.Now())
	auth := string(files[tool.Provision.Auth])
	// Use a private interactive program and no provider network or account.
	tool.Provision.Login = []string{"sh", "-ec",
		`printf 'synthetic device prompt\n'; read -r confirm; [ "$confirm" = "confirm" ]; printf '%s' "$1" > "$CODEX_HOME/auth.json"`, "sh", auth}
	in := make(chan []byte, 1)
	in <- []byte("confirm\n")
	close(in)
	var received strings.Builder
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if err := service.Login(ctx, "workspace", tool, "en", vm.Dialogue{
		Input: in, Output: func(chunk []byte) { received.Write(chunk) },
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(received.String(), "synthetic device prompt") || strings.Contains(received.String(), "synthetic-device-login") {
		t.Fatal("unexpected private login output")
	}
	vault, _ := service.vault(tool)
	sealed, err := os.ReadFile(vault)
	if err != nil || strings.Contains(string(sealed), "synthetic-device-login") || !service.Status(tool).Saved {
		t.Fatalf("private login was not sealed: %v", err)
	}
}

func TestRealDeviceProviderTurnsKeepTheLoginOnTheHost(t *testing.T) {
	service, boot, runtime := deviceLogin(t)
	tools, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		t.Run(tool.Name, func(t *testing.T) {
			realFiles := syntheticFiles(tool, time.Now())
			token, _, err := tool.access(realFiles)
			if err != nil {
				t.Fatal(err)
			}
			if err := service.seal(tool, realFiles, nil); err != nil {
				t.Fatal(err)
			}
			var observed []string
			var mu sync.Mutex
			answer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("upstream got a stand-in instead of its credential")
				}
				mu.Lock()
				observed = append(observed, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.Header().Set("X-Echo", token)
				fmt.Fprint(w, token)
			}))
			defer answer.Close()
			b := &tool.Provision.Broker
			b.Upstream = answer.URL
			loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer loan.Close()
			mounts, err := loan.Mounts(false)
			if err != nil {
				t.Fatal(err)
			}
			root := tool.guestRoot(environment.GuestHome)
			var logs basetest.Logs
			observedBoot := boot
			observedBoot.Log = logs.Logger()
			observedBoot.Mounts = append([]vm.Mount{{Guest: environment.GuestHome}}, mounts...)
			observedBoot.Network.HostPorts = []uint16{loan.Port()}
			probe, err := json.Marshal(map[string]any{
				"root": root, "auth": tool.Provision.Auth, "access": b.Access,
				"command": b.StandInCommand, "url": loan.gateway.URL(), "routes": b.Routes,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			machine, err := runtime.Start(ctx, observedBoot)
			if err != nil {
				t.Fatal(err)
			}
			defer machine.Close()
			for turnIndex := range 2 {
				turn, files, err := loan.Begin(ctx, "workspace", "en", false)
				if err != nil {
					t.Fatal(err)
				}
				turn["GUILDBOTICS_FIXTURE_TURN"] = fmt.Sprint(turnIndex)
				process := vm.Process{Argv: []string{"/opt/guildbotics/venv/bin/python", "-B", "-c", turnProbe, string(probe), files[turn["NODE_EXTRA_CA_CERTS"]]},
					Cwd: environment.GuestHome, Env: turn}
				actual, err := machine.Exec(ctx, process, vm.Stop{})
				if err != nil || actual.Code != 0 || strings.TrimSpace(string(actual.Reply)) != "gateway-probe-ok" {
					t.Fatalf("isolated provider turn failed: %v (exit %d)", err, actual.Code)
				}
				loan.End()
			}
			mu.Lock()
			count := len(observed)
			mu.Unlock()
			if count != 2*len(b.Routes) {
				t.Fatalf("observed %d routes, expected %d", count, 2*len(b.Routes))
			}
			for _, message := range logs.Messages() {
				if strings.Contains(message, "synthetic-device-login") || strings.Contains(message, "synthetic-refresh-token") {
					t.Fatal("a real login reached a host log")
				}
			}
		})
	}
}

const turnProbe = `
import json, os, pathlib, ssl, subprocess, sys, urllib.error, urllib.request
p = json.loads(sys.argv[1])
if sys.argv[2]:
    pathlib.Path(os.environ["NODE_EXTRA_CA_CERTS"]).write_text(sys.argv[2])
root = pathlib.Path(p["root"])
marker = pathlib.Path("/tmp/turn-fixture")
if os.environ["GUILDBOTICS_FIXTURE_TURN"] == "0":
    assert not marker.exists()
    marker.write_text("same microVM")
else:
    assert marker.read_text() == "same microVM"
if p["command"]:
    value = json.loads(subprocess.check_output(os.environ[p["command"]], shell=True))
    token = value["access_token"]
else:
    value = json.loads((root / p["auth"]).read_bytes())
    token = value
    for key in p["access"]:
        token = next(iter(token.values())) if key == "*" else token[key]
assert "synthetic-device-" + "login" not in json.dumps(value)
assert "synthetic-refresh-" + "token" not in json.dumps(value)
ctx = ssl.create_default_context(cafile=os.environ.get("SSL_CERT_FILE"))
header = {"Authorization": "Bearer " + token}
for route in p["routes"]:
    method, location = route.split(" ", 1)
    request = urllib.request.Request(p["url"] + location.replace("*", "probe"), headers=header, method=method)
    with urllib.request.urlopen(request, context=ctx, timeout=10) as response:
        assert response.status == 200
        assert "synthetic-device-" + "login" not in response.headers["X-Echo"]
        assert b"synthetic-device-" + b"login" not in response.read()
try:
    urllib.request.urlopen(urllib.request.Request(p["url"] + "/unlisted", headers=header), context=ctx, timeout=10)
except urllib.error.HTTPError as error:
    assert error.code == 403
else:
    raise AssertionError("relayed an unlisted route")
print("gateway-probe-ok")
`

func TestRealDeviceCancelledLoginDoesNotReplaceTheSavedAccount(t *testing.T) {
	service, _, _ := deviceLogin(t)
	tool, _ := Find("codex")
	if err := service.seal(tool, syntheticFiles(tool, time.Now()), nil); err != nil {
		t.Fatal(err)
	}
	vault, _ := service.vault(tool)
	before, err := os.ReadFile(vault)
	if err != nil {
		t.Fatal(err)
	}
	tool.Provision.Login = []string{"sh", "-ec", `printf 'waiting\n'; exec sleep 600`}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if err := service.Login(ctx, "workspace", tool, "en", vm.Dialogue{Input: make(chan []byte), Output: func(chunk []byte) {
		if strings.Contains(string(chunk), "waiting") {
			cancel()
		}
	}}); err == nil {
		t.Fatal("a cancelled login succeeded")
	}
	after, err := os.ReadFile(vault)
	if err != nil || string(after) != string(before) {
		t.Fatalf("cancelled login replaced the vault: %v", err)
	}
}

func TestRealDeviceExpiredLoginIsRefreshedBeforeItIsLent(t *testing.T) {
	service, _, _ := deviceLogin(t)
	tool, _ := Find("codex")
	old := accountFiles(tool, "expired-synthetic", time.Now().Add(-time.Hour))
	fresh := accountFiles(tool, "refreshed-synthetic", time.Now().Add(time.Hour))
	if err := service.seal(tool, old, nil); err != nil {
		t.Fatal(err)
	}
	tool.Provision.Broker.Refresh = []string{"sh", "-ec", `printf '%s' "$1" > "$CODEX_HOME/auth.json"`, "sh", string(fresh[tool.Provision.Auth])}
	loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loan.Close()
	if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil {
		t.Fatal(err)
	}
	stored, err := service.open(tool)
	if err != nil || string(stored[tool.Provision.Auth]) != string(fresh[tool.Provision.Auth]) {
		t.Fatalf("rotation was not sealed: %v", err)
	}
}

func TestRealDeviceSnapshotHasNoSavedLogin(t *testing.T) {
	_, boot, runtime := deviceLogin(t)
	tools, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(tools))
	for _, tool := range tools {
		paths = append(paths, tool.guestRoot(environment.GuestHome)+"/"+tool.Provision.Auth)
	}
	input, _ := json.Marshal(paths)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	result, err := runtime.Private(ctx, boot, vm.Process{
		Argv: []string{"/opt/guildbotics/venv/bin/python", "-I", "-c",
			"import json, pathlib, sys; assert not any(pathlib.Path(p).exists() for p in json.load(sys.stdin)); print('no login')"},
		Cwd: "/", Stdin: input,
	}, nil, nil, vm.Dialogue{Output: func([]byte) {}})
	if err != nil || result.EndedErr != nil || result.Ended.Code != 0 || string(result.Ended.Reply) != "no login\n" {
		t.Fatalf("snapshot did not return an empty login state: %v %v", err, result.EndedErr)
	}
}

func TestRealDeviceCheckoutAndCodeMountAreDistinct(t *testing.T) {
	service, boot, runtime := deviceLogin(t)
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "same-machine"), []byte("workspace fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	boot.Mounts = []vm.Mount{{Guest: "/fixture-checkout", Host: work},
		{Guest: environment.CodeRoot, Host: service.Package, Readonly: true}}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	machine, err := runtime.Start(ctx, boot)
	if err != nil {
		t.Fatal(err)
	}
	defer machine.Close()
	reply, err := machine.Exec(ctx, vm.Process{
		Argv: []string{"sh", "-ec", `test "$(cat same-machine)" = "workspace fixture"; test -r "$1/guest/host_client.py"; test ! -e "$1/same-machine"; printf "separate mounts\n"`, "sh", environment.CodeRoot},
		Cwd:  "/fixture-checkout",
	}, vm.Stop{})
	if err != nil || reply.Code != 0 || string(reply.Reply) != "separate mounts\n" {
		t.Fatalf("checkout and package boundary: %v (exit %d)", err, reply.Code)
	}
}
