//go:build unix

package environment

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A writable command's microVM runs diskSetup before the member's entry. The
// microVM cannot boot here, so the host's shell runs the same command on the
// cache's guest path, which is the host's own, with stand-ins for the
// guest's df, reporting the disk's capacity and free space, and fstrim,
// recording how many entries the disk held when it gave back its blocks.
func TestAWritableCommandStartsWithAnEmptyBuildCacheOnlyWhenLittleOfItIsFree(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		available int
		kept      bool
	}{
		{"less than a quarter free", 2*1024*1024 - 1, false},
		{"a quarter free", 2 * 1024 * 1024, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := newShapeMachine(t)
			request := m.command(t, m.packaged("get_os_ui_language.py"))
			request.Access.ReadOnly = false
			if err := os.MkdirAll(request.Cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			setup := diskSetup(mustShape(t, m.host, request).Mounts)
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
			cmd := exec.Command(setup[0], setup[1:]...)
			cmd.Env = []string{"PATH=" + tools + ":/usr/bin:/bin", "AVAILABLE=" + strconv.Itoa(c.available), "TRIMMED=" + trimmed}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			entries, err := os.ReadDir(cache)
			if err != nil {
				t.Fatal(err)
			}
			held := 0
			if c.kept {
				held = 4
			}
			if len(entries) != held {
				t.Errorf("the cache holds %d entries", len(entries))
			}
			want := cache + " " + strconv.Itoa(held) + "\n"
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
