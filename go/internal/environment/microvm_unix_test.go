//go:build unix

package environment

import (
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// microVMOnHost stands in for a booted microVM at ran's boundary: the
// guest's kernel takes the IPv6 setting, the host's shell runs the other
// setup commands on the guest paths, which are the host's own, with env, and
// the entry replies with how many entries cache held when it started.
type microVMOnHost struct {
	t     *testing.T
	env   []string
	cache string
}

func (m microVMOnHost) Capture(_ context.Context, argv []string, _ []byte, _ map[string]string, _ int) ([]byte, error) {
	if strings.Contains(argv[len(argv)-1], "disable_ipv6") {
		return nil, nil
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = m.env
	output, err := cmd.CombinedOutput()
	if err != nil {
		m.t.Errorf("%v: %s", err, output)
	}
	return output, err
}

func (m microVMOnHost) Exec(context.Context, vm.Process, vm.Stop) (vm.Ended, error) {
	entries, err := os.ReadDir(m.cache)
	if err != nil {
		return vm.Ended{}, err
	}
	reply, err := json.Marshal(wire.CommandReplyJson{TextOutput: strconv.Itoa(len(entries))})
	return vm.Ended{Reply: append(reply, '\n')}, err
}

// A writable command's microVM readies its disks before the member's entry
// starts. The microVM cannot boot here, so ran runs on microVMOnHost, with
// stand-ins for the guest's df, reporting the disk's capacity and free
// space, and fstrim, recording how many entries the disk held when it gave
// back its blocks.
func TestAWritableCommandStartsWithAnEmptyBuildCacheOnlyWhenLittleOfItIsFree(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		available int
		held      int
	}{
		{"less than a quarter free", 2*1024*1024 - 1, 0},
		{"a quarter free", 2 * 1024 * 1024, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := newShapeMachine(t)
			request := m.command(t, m.packaged("get_os_ui_language.py"))
			request.Access.ReadOnly = false
			if err := os.MkdirAll(request.Cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			made := mustShape(t, m.host, request)
			cache := spelled(t, hostNamed(t, BuildCacheDir(m.workspace, "mirabel")))
			for _, file := range []string{"README", "trim.txt", "0a/0a1b-d", "ff/ff2c-a"} {
				path := filepath.Join(cache, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("compiled"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tools, trimmed := t.TempDir(), filepath.Join(t.TempDir(), "trimmed")
			writeTool(t, filepath.Join(tools, "df"), `printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vdc 8388608 1 %s 99%% %s\n' "$AVAILABLE" "$2"`)
			writeTool(t, filepath.Join(tools, "fstrim"), `echo "$1 $(ls -A "$1" | wc -l | tr -d ' ')" >>"$TRIMMED"`)
			machine := microVMOnHost{t: t, cache: cache, env: []string{
				"PATH=" + tools + ":/usr/bin:/bin", "AVAILABLE=" + strconv.Itoa(c.available), "TRIMMED=" + trimmed,
			}}
			reply, err := MicroVM{}.ran(t.Context(), machine, Entry{
				Boot:    vm.Boot{Mounts: made.Mounts},
				Process: vm.Process{Argv: EntryArgv, Cwd: made.Cwd, Env: made.Env},
			})
			if err != nil || reply.TextOutput != strconv.Itoa(c.held) {
				t.Errorf("the entry started with %q entries in the cache (%v)", reply.TextOutput, err)
			}
			want := cache + " " + strconv.Itoa(c.held) + "\n"
			if log, err := os.ReadFile(trimmed); err != nil || string(log) != want {
				t.Errorf("trimmed %q %v", log, err)
			}
		})
	}
}

func writeTool(t *testing.T, path, body string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", `cat > "$0" && chmod 755 "$0"`, path)
	cmd.Stdin = strings.NewReader("#!/bin/sh\n" + body + "\n")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}

// Run the guest script against a private tree. No mounts or real devices
// are needed to check its exit status and the "busy" reply on stdout.
func TestClaudeAreaWithoutDiscard(t *testing.T) {
	t.Parallel()
	tools := t.TempDir()
	for name, body := range map[string]string{
		"df":         "printf 'header\\ndisk 100 90 10\\n'",
		"nproc":      "echo 2",
		"chown":      ":",
		"unshare":    "touch started",
		"mountpoint": "exit 1",
		"nsenter":    ":",
		"flock":      ":",
		"rmdir":      `test "$(cat "$1/cgroup.kill")" = 1 && /bin/rm -rf "$1"`,
		"fstrim":     `echo "$1" >> attempts; echo diagnostic; echo unsupported >&2; exit 1`,
	} {
		writeTool(t, filepath.Join(tools, name), body)
	}
	script := strings.NewReplacer("/proc/self/oom_score_adj", "./score", "/works", "./works", "/caches", "./caches", "/exchange", "./exchange", "/run/areas", "./areas", "/sys/fs/cgroup", "./groups").Replace(areaScript)
	run := func(root, action string) ([]byte, error) {
		cmd := exec.Command("/bin/sh", "-ec", script, "sh", action, "job", "512", "1", "0", "/home", "/login", "user")
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + tools + ":/usr/bin:/bin"}
		return cmd.Output()
	}
	for _, tc := range []struct{ action, removed, attempts string }{
		{"make", "caches/idle", "./caches\n"},
		{"stop", "works/runs/job", "./works\n"},
		{"remove", "works/kept/job", "./caches\n./works\n"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{"groups", "areas", "works/runs", tc.removed} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if out, err := run(root, tc.action); err != nil || len(out) != 0 {
				t.Errorf("reply %q, error %v", out, err)
			}
			if got, err := os.ReadFile(filepath.Join(root, "attempts")); err != nil || string(got) != tc.attempts {
				t.Errorf("trim attempts %q, %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(root, tc.removed)); !os.IsNotExist(err) {
				t.Error("obsolete directory survived")
			}
			if tc.action == "make" {
				if _, err := run(root, "probe"); err != nil {
					t.Fatal(err)
				}
				probe := filepath.Join(root, "groups", "probe-job")
				for _, file := range []string{"memory.max", "cgroup.procs"} {
					if data, err := os.ReadFile(filepath.Join(probe, file)); err != nil || len(data) == 0 {
						t.Fatalf("%s: %v", file, err)
					}
				}
				if _, err := os.Stat(filepath.Join(root, "groups", "work-job", "cgroup.procs")); !os.IsNotExist(err) {
					t.Fatal("probe charged to work")
				}
				for _, group := range []string{probe, filepath.Join(root, "groups", "work-job")} {
					if err := os.WriteFile(filepath.Join(group, "cgroup.events"), []byte("populated 0\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := run(root, "stop"); err != nil {
					t.Fatal(err)
				}
				if groups, err := os.ReadDir(filepath.Join(root, "groups")); err != nil || len(groups) != 0 {
					t.Fatal(groups, err)
				}
				if _, err := os.Stat(filepath.Join(root, "started")); err != nil {
					t.Error("work did not start")
				}
			}
		})
	}

	for _, broken := range []string{"probe-job", "work-job"} {
		root := t.TempDir()
		for _, name := range []string{"probe-job", "work-job"} {
			if err := os.MkdirAll(filepath.Join(root, "groups", name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(root, "groups", broken, "cgroup.kill"), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := run(root, "stop"); err == nil {
			t.Fatal("ignored a failed kill")
		}
		other := "probe-job"
		if broken == other {
			other = "work-job"
		}
		if got, err := os.ReadFile(filepath.Join(root, "groups", other, "cgroup.kill")); err != nil || string(got) != "1\n" {
			t.Fatal("the other group survived", err)
		}
	}

	root := t.TempDir()
	marker := filepath.Join(root, "works", "runs", "other", "using-job")
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	writeTool(t, filepath.Join(tools, "rm"), "exit 1")
	if out, err := run(root, "remove"); err != nil || string(out) != "busy\n" {
		t.Fatalf("busy reply %q, error %v", out, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if _, err := run(root, "remove"); err == nil {
		t.Fatal("ignored a failed deletion")
	}
}
