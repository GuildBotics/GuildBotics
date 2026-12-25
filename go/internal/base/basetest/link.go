package basetest

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

// Link makes link lead to target: on Windows a directory's is a junction,
// which takes no privilege.
func Link(t testing.TB, target, link string, directory bool) {
	t.Helper()
	var err error
	if directory && runtime.GOOS == "windows" {
		err = exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", link, target).Run()
	} else {
		err = os.Symlink(target, link)
	}
	if err != nil {
		t.Fatal(err)
	}
}
