package hubcli

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
	"guildbotics/go/internal/workspace"
)

type relocationKeys struct{ key string }

func (k *relocationKeys) Read() (string, bool, error) { return k.key, k.key != "", nil }
func (k *relocationKeys) Create(value string) error   { k.key = value; return nil }

func TestRelocateCopiedHub(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	machine, host, identity, next := realTempDir(t), realTempDir(t), realTempDir(t), realTempDir(t)
	data := filepath.Join(machine, "data")
	old := filepath.Join(machine, "gone")
	before := filepath.Join(old, "workspace")
	t.Setenv(base.HomeEnv, machine)
	t.Setenv(base.IdentityRootEnv, identity)
	t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", host)
	t.Setenv("LANGUAGE", "en")
	must(workspace.WriteActive(data, before))
	second, secondNext := filepath.Join(old, "second"), realTempDir(t)
	// Earlier versions could register one directory in two cases on Windows.
	registry, err := base.CompactJSON([]any{before, respelled(before), respelled(next), second})
	must(err)
	writeFixture(t, filepath.Join(data, "workspaces.json"), registry, 0600)
	keys := &relocationKeys{}
	invoke := func(out *bytes.Buffer, args []string) int {
		return runCLI(args, out, out, func(string, string) config.Keychain { return keys })
	}
	if runtime.GOOS == "linux" {
		// Exercise the production entry with a synthetic systemd credential.
		dir := t.TempDir()
		keys.key = base64.StdEncoding.EncodeToString(make([]byte, 32))
		writeFixture(t, filepath.Join(dir, keychain.Device), keys.key, 0400)
		t.Setenv("CREDENTIALS_DIRECTORY", dir)
		invoke = func(out *bytes.Buffer, args []string) int { return Run(args, out, out) }
	}
	vault := branvilvault.New(identity, machine, keys)
	oldHost := filepath.Join(old, "code")
	source, dest := branvil.NewSecrets(vault, oldHost), branvil.NewSecrets(vault, host)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer hook.Close()
	const value = "fixture-only-upstream"
	account := func(s branvil.Secrets) string { return s.Account("owner", "github") }
	must(vault.Set(account(source), value))
	must(vault.Set(source.Webhook(), hook.URL))
	index := filepath.Join(identity, ".guildbotics", "config", "secrets.yml")
	previous, err := os.ReadFile(index)
	must(err)
	git, err := exec.LookPath("git")
	must(err)
	must(os.MkdirAll(oldHost, 0700))
	cfg, err := branvil.LoadConfig("", oldHost)
	must(err)
	svc, err := branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
	must(err)
	must(svc.Close())
	must(os.Remove(host))
	must(os.Rename(oldHost, host))
	must(os.Remove(old))
	// A start at the new place before the move keeps the old one recorded.
	cfg, err = branvil.LoadConfig("", host)
	must(err)
	svc, err = branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
	must(err)
	must(svc.RegisterExecutionRoot(before, "Original"))
	must(svc.Store.Write(func(w *store.Writer) error {
		key := store.Key{}.S("owner")
		var m branvil.Member
		if _, err := w.Get(store.Members, key, &m); err != nil {
			return err
		}
		m.Accounts = []branvil.Account{{Provider: "github", Kind: "token", Login: "fixture"}}
		return w.Put(store.Members, key, &m)
	}))
	must(svc.Close())
	args := []string{"server", "hub-data", "relocate", "--from-home", old, "--from-code-host", oldHost, "--workspace", before + "=" + next, "--workspace", second + "=" + secondNext}
	run := func(want int) string {
		t.Helper()
		var out bytes.Buffer
		code := invoke(&out, args)
		if strings.Contains(out.String(), value) || strings.Contains(out.String(), hook.URL) {
			t.Fatal("secret in output")
		}
		if code != want {
			t.Fatalf("exit %d: %s", code, out.String())
		}
		return out.String()
	}
	lock, err := base.TryLock(filepath.Join(data, protocol.LockFile))
	must(err)
	run(1)
	lock.Release()
	activePath := filepath.Join(data, workspace.ActiveFile)
	original, err := os.ReadFile(activePath)
	must(err)
	must(os.WriteFile(activePath, []byte(`{"workspace":`), 0600))
	if out := run(1); !strings.Contains(out, activePath) || !strings.Contains(out, base.T("en", "runtime.decode.unexpected_end")) {
		t.Fatalf("missing selection diagnostic: %s", out)
	}
	must(os.WriteFile(activePath, original, 0600))
	args[6] = filepath.Join(old, "wrong")
	if out := run(1); !strings.Contains(out, base.T("en", "runtime.service_lock.relocation_code_host", "path", oldHost)) {
		t.Fatalf("missing recorded place: %s", out)
	}
	args[6] = oldHost
	must(vault.Set(account(dest), "different"))
	run(1)
	if roots, err := workspace.Registered(data); err != nil || !slices.Contains(roots, before) {
		t.Fatal(roots, err)
	}
	if _, found, err := vault.Get(source.Webhook()); !found || err != nil {
		t.Fatal("changed webhook", err)
	}
	must(vault.Delete(account(dest)))
	// Two workspaces of Branvil would run in one directory.
	assign := func(change func(*branvil.Service) error) {
		t.Helper()
		svc, err := branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
		must(err)
		defer svc.Close()
		must(change(svc))
	}
	assign(func(svc *branvil.Service) error { return svc.RegisterExecutionRoot(respelled(next), "Other") })
	run(1)
	if kept, err := os.ReadFile(activePath); err != nil || !bytes.Equal(kept, original) {
		t.Fatalf("changed selection: %s %v", kept, err)
	}
	assign(func(svc *branvil.Service) error { return svc.ForgetExecutionRoot(respelled(next)) })
	moved := func() {
		t.Helper()
		run(0)
		if active, err := workspace.ReadActive(data); err != nil || active != next {
			t.Fatal(active, err)
		}
		svc, err := branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
		must(err)
		defer svc.Close()
		if name, err := svc.AgentWorkspace(next); err != nil || name != "Original" {
			t.Fatal(name, err)
		}
	}
	moved()
	// Simulate a stop between the registry and the selection, resumed in the
	// other case.
	must(os.WriteFile(activePath, original, 0600))
	args[8] = respelled(before) + "=" + next
	moved()
	// Simulate a stop after sealing the renamed values but before indexing them.
	must(os.WriteFile(index, previous, 0600))
	run(0)
	run(0)
	for _, name := range []string{account(source), source.Webhook()} {
		if _, found, err := vault.Get(name); err != nil || found {
			t.Fatal("old name remains", err)
		}
	}
	if got, ok, err := vault.Get(account(dest)); err != nil || !ok || got != value {
		t.Fatal("missing credential", err)
	}
	want := []string{identity, next, secondNext}
	slices.Sort(want[1:])
	if roots, err := liveRoots(data); err != nil || !slices.Equal(roots.Files, want) {
		t.Fatal(roots, err)
	}
	svc, err = branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
	must(err)
	defer svc.Close()
	if sent, err := svc.SendWebhook(t.Context(), "fixture"); !sent || err != nil {
		t.Fatal("webhook", err)
	}
}

// Another code host keeps its webhook in the same identity. The copied
// data tells a wrong old path, with or without a webhook to move.
func TestRelocateChecksTheOldCodeHost(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range []bool{true, false} {
		t.Run(map[bool]string{true: "webhook", false: "no webhook"}[set], func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			machine, identity, next := realTempDir(t), realTempDir(t), realTempDir(t)
			data, old := filepath.Join(machine, "data"), filepath.Join(machine, "gone")
			before := filepath.Join(old, "workspace")
			at, other := filepath.Join(old, "code"), filepath.Join(machine, "other")
			must(os.MkdirAll(at, 0700))
			must(os.MkdirAll(other, 0700))
			t.Setenv(base.HomeEnv, machine)
			t.Setenv(base.IdentityRootEnv, identity)
			t.Setenv("LANGUAGE", "en")
			must(workspace.WriteActive(data, before))
			keys := &relocationKeys{}
			vault := branvilvault.New(identity, machine, keys)
			hook := func(host string) string { return branvil.NewSecrets(vault, host).Webhook() }
			hooks := map[string]string{hook(other): "http://127.0.0.1/other"}
			if set {
				hooks[hook(at)] = "http://127.0.0.1/moved"
			}
			for name, value := range hooks {
				must(vault.Set(name, value))
			}
			cfg, err := branvil.LoadConfig("", at)
			must(err)
			svc, err := branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
			must(err)
			must(svc.RegisterExecutionRoot(before, "Original"))
			must(svc.Close())

			check := func(host, root string) {
				t.Helper()
				for name, value := range hooks {
					if got, found, err := vault.Get(name); err != nil || !found || got != value {
						t.Fatal("webhook", found, err)
					}
				}
				if roots, err := workspace.Registered(data); err != nil || !slices.Equal(roots, []string{root}) {
					t.Fatal(roots, err)
				}
				if roots, err := executionRoots(host); err != nil || !slices.Equal(roots, []string{root}) {
					t.Fatal(roots, err)
				}
			}
			relocate := func(from string) (int, string) {
				var out bytes.Buffer
				code := runCLI([]string{"server", "hub-data", "relocate", "--from-home", old, "--from-code-host", from, "--workspace", before + "=" + next},
					&out, &out, func(string, string) config.Keychain { return keys })
				return code, out.String()
			}
			root := before
			refuse := func(host, places string, more ...string) {
				t.Helper()
				for _, wrong := range append(more, filepath.Join(old, "wrong"), other) {
					if code, out := relocate(wrong); code != 1 || !strings.Contains(out, base.T("en", "runtime.service_lock.relocation_code_host", "path", places)) {
						t.Fatalf("exit %d: %s", code, out)
					}
					check(host, root)
				}
			}
			// The first move leaves the code host in its place. The last
			// follows without a start in between.
			first := filepath.Join(machine, "first")
			for _, host := range []string{at, first, filepath.Join(machine, "second")} {
				t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", host)
				places := at
				if host == at {
					refuse(host, at)
				} else {
					must(os.Rename(at, host))
					if host == first {
						// A start does not move the secrets.
						cfg, err := branvil.LoadConfig("", host)
						must(err)
						svc, err := branvil.Open(t.Context(), cfg, vault, "http://localhost", git)
						must(err)
						must(svc.Close())
					}
					refuse(host, at, host)
					places = at + ", " + host
					if set {
						hooks[hook(host)] = hooks[hook(at)]
						delete(hooks, hook(at))
					}
				}
				root = next
				// The second run is a retry of a finished one.
				for range 2 {
					if code, out := relocate(at); code != 0 {
						t.Fatalf("exit %d: %s", code, out)
					}
					check(host, root)
					refuse(host, places)
				}
				at = host
			}
			// Data of an earlier release has no record. A wrong path passes,
			// and the right one still repairs it.
			host := filepath.Join(machine, "third")
			must(os.Rename(at, host))
			must(os.Remove(filepath.Join(host, "place.json")))
			t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", host)
			for _, from := range []string{filepath.Join(old, "wrong"), at} {
				if code, out := relocate(from); code != 0 {
					t.Fatalf("exit %d: %s", code, out)
				}
			}
			if set {
				hooks[hook(host)] = hooks[hook(at)]
				delete(hooks, hook(at))
			}
			check(host, root)
		})
	}
}

func relocationRuntime(ctx context.Context, c *vmtest.Checks, home, root string) {
	r, err := vm.Open(ctx, home, vmtest.Bundle)
	if err != nil {
		c.Expect(false, "%v", err)
		return
	}
	dir := environment.SnapshotsDir(root)
	if len(os.Args) > 2 {
		rows, err := vmtest.Rows(ctx)
		// Windows indexes the long spelling of the name on disk.
		c.Expect(err == nil && len(rows) == 1 && strings.TrimPrefix(rows[0], `\\?\`) == filepath.Join(dir, "sample"), "index %v %v", rows, err)
		_, err = vmtest.Manifest(ctx, vmtest.SweepTag)
		c.Expect(err == nil, "manifest %v", err)
		return
	}
	archive := filepath.Join(root, "image.tar")
	_, err = vmtest.ImageArchive(archive, vmtest.SweepTag, "fixture")
	c.Expect(err == nil, "archive %v", err)
	_, err = r.LoadImage(ctx, archive, nil)
	c.Expect(err == nil, "load %v", err)
	digest, err := vmtest.Manifest(ctx, vmtest.SweepTag)
	c.Expect(err == nil, "manifest %v", err)
	c.Expect(vmtest.Snapshot(filepath.Join(dir, "sample"), digest) == nil && vmtest.Reindex(ctx, dir) == nil, "index")
}

func runRuntimeCLI(t *testing.T, role string, env basetest.Env, args ...string) {
	t.Helper()
	if out, err := basetest.Command(t, role, env, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// respelled is path with its drive in the other case than the runtime indexed
// on Windows, which is the same path.
func respelled(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path[:1]) + path[1:]
	}
	return path
}

func TestRelocateRuntime(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	old := filepath.Join(env.Home, "before")
	next := filepath.Join(env.Home, "after")
	host := t.TempDir()
	worker := filepath.Join(realTempDir(t), "msb-home")
	writeFixture(t, filepath.Join(host, "config.toml"), "[runner]\ndata_dir = '"+filepath.Dir(worker)+"'\n", 0600)
	home := func(root string) string { return filepath.Join(root, "data", "msb") }

	runRuntimeCLI(t, "relocation-runtime", env.With("MSB_HOME", home(old)), old)
	if err := os.Rename(old, next); err != nil {
		t.Fatal(err)
	}
	env = env.With(base.HomeEnv, next, base.IdentityRootEnv, t.TempDir(), "GUILDBOTICS_CODE_HOST_DATA_DIR", host)
	disk := filepath.Join(worker, "cache", "vmdk", "ci.vmdk")
	writeFixture(t, disk, "RW 16 FLAT \""+filepath.Join(old, "cache", "fsmeta", "a.erofs")+"\" 0\n", 0600)
	writeFixture(t, filepath.Join(worker, "cache", "fsmeta", "a.erofs"), "fixture", 0600)
	args := []string{"server", "hub-data", "relocate", "--from-home", respelled(old), "--from-code-host", host, "--workspace", respelled(old) + "=" + respelled(next)}
	broken := filepath.Join(worker, "db", "msb.db")
	writeFixture(t, broken, "invalid sqlite database", 0600)
	out, err := basetest.Command(t, "guildbotics", env, args...).CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte(broken)) {
		t.Fatalf("missing database path: %v %s", err, out)
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	relocate := func() { runRuntimeCLI(t, "guildbotics", env, args...) }
	relocate()
	files, err := filepath.Glob(filepath.Join(home(next), "cache", "vmdk", "*.vmdk"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, path := range append(files, disk) {
		raw, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(raw, []byte(filepath.Dir(filepath.Dir(path)))) || bytes.Contains(raw, []byte(old)) {
			t.Fatal(path, err)
		}
	}
	before, err := os.Stat(disk)
	if err != nil {
		t.Fatal(err)
	}
	relocate()
	after, err := os.Stat(disk)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("rewrote current descriptor", err)
	}
	runRuntimeCLI(t, "relocation-runtime", env.With("MSB_HOME", home(next)), next, "check")
}

// A runner indexes member snapshots under its own home. The default path
// also matches the suffix rule, so exercise the old-home rule independently
// in the Hub runtime where that fallback does not apply.
func TestRelocateRuntimeHomeIndex(t *testing.T) {
	for _, tc := range []struct{ name, source, target string }{
		{"default runner", "runner/msb-home", "runner/msb-home"},
		{"configured runner", "old-ci/msb-home", "new-ci/msb-home"},
		{"hub", "data/msb", "data/msb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := cliTestEnv(t)
			old, next := filepath.Join(env.Home, "before"), filepath.Join(env.Home, "after")
			src, dst := filepath.Join(old, tc.source), filepath.Join(next, tc.target)
			host := t.TempDir()
			if tc.source != tc.target {
				writeFixture(t, filepath.Join(host, "config.toml"), "[runner]\ndata_dir = '"+filepath.Dir(dst)+"'\n", 0600)
			}

			runRuntimeCLI(t, "relocation-runtime", env.With("MSB_HOME", src), src)
			if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(src, dst); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(old); err != nil {
				t.Fatal(err)
			}
			env = env.With(base.HomeEnv, respelled(next), base.IdentityRootEnv, t.TempDir(), "GUILDBOTICS_CODE_HOST_DATA_DIR", host)
			for range 2 {
				runRuntimeCLI(t, "guildbotics", env, "server", "hub-data", "relocate", "--from-home", respelled(old), "--from-code-host", host)
				runRuntimeCLI(t, "relocation-runtime", env.With("MSB_HOME", dst), dst, "check")
			}
		})
	}
}
