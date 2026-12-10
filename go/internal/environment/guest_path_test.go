package environment

import (
	"errors"
	"strings"
	"testing"

	"guildbotics/go/internal/vm"
)

// refused says whether err is a refusal a person reads in both languages.
func refused(err error) bool {
	failure, ok := errors.AsType[*vm.Failure](err)
	return ok && !strings.Contains(failure.Text("en"), failure.Key) && !strings.Contains(failure.Text("ja"), failure.Key)
}

func TestGuestPathsKeepPosixSpellingAndMapWindowsDrives(t *testing.T) {
	t.Parallel()
	for host, guest := range map[string]string{
		"/Users/x/repo":   "/Users/x/repo",
		"/Users/x/./repo": "/Users/x/./repo",
		`C:\tmp\gb\repo`:  "/c/tmp/gb/repo",
		`d:\`:             "/d",
		"C:/work":         "/c/work",
		`D:\Work Area\資料`: "/d/Work Area/資料",
	} {
		if got, err := GuestPath(host); err != nil || got != guest {
			t.Errorf("%s: %q %v", host, got, err)
		}
	}
}

func TestHostPathsNeverReachWhatTheMicroVMKeepsForItself(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/", "/opt", "/opt/guildbotics", "/opt/guildbotics/home", "/opt/guildbotics/home/work",
		"/opt/guildbotics/venv/", "/opt//guildbotics/home", "/opt/./guildbotics", "/run",
		"/run/guildbotics/resolved",
	} {
		if got, err := GuestPath(path); !refused(err) {
			t.Errorf("%s reaches the guest as %s: %v", path, got, err)
		}
	}
	for _, path := range []string{"/opt/homebrew", "/opt/guildbotics-other", "/runner"} {
		if got, err := GuestPath(path); err != nil || got != path {
			t.Errorf("%s: %q %v", path, got, err)
		}
	}
}

func TestRelativeAndNetworkPathsHaveNoGuestPath(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"relative", "", "C:relative", `\work`, `\\srv\share\x`, "//srv/share/x", `\\?\C:\work`, `\\.\device`, "/x\xff",
	} {
		if got, err := GuestPath(path); !refused(err) {
			t.Errorf("%q has the guest path %s: %v", path, got, err)
		}
	}
}
