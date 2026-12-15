//go:build unix

package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Under Ubuntu's umask 0002 the managed directories still keep other
// accounts out, as the runner's runtime refuses storage they could replace.
func TestClientCreatesDirectoriesOnlyItsAccountCanWriteWhateverTheUmask(t *testing.T) {
	temp := t.TempDir()
	home := filepath.Join(temp, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := built(t, temp)
	cmd := exec.Command("/bin/sh", "-c", `umask 0002 && exec "$0" install`, exe)
	cmd.Dir = temp
	cmd.Env = environment([]string{"XDG_CONFIG_HOME", "GUILDBOTICS_HOME", "CLAUDE_CONFIG_DIR", "GROK_HOME", "GUILDBOTICS_IDENTITY_ROOT"},
		"HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"), "LANGUAGE=en")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	created := 0
	err := filepath.WalkDir(filepath.Join(home, ".guildbotics"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		created++
		info, err := entry.Info()
		if err == nil && info.Mode().Perm()&0o022 != 0 {
			t.Errorf("%s: %v", path, info.Mode())
		}
		return err
	})
	if err != nil || created < 2 {
		t.Fatal(created, err)
	}
}
