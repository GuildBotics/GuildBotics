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
