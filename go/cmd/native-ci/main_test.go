package main

import (
	"os"
	"os/exec"
	"slices"
	"testing"
)

// Exercise both build selections on Branvil without running foreign binaries.
func TestNativePlans(t *testing.T) {
	for _, c := range []struct{ target, arch, hostOnly, shared string }{
		{"windows", "amd64", "client.TestWindowsReplacesARunningImage", "environment.TestColonNamesFollowTheHostPlatform"},
		{"darwin", "arm64", "config/keychain.TestMacOSLockedStatusIsLockedAndOthersUnavailable", "base.TestTheOSLinksAtTheTopAreSpelledAsWhatTheyName"},
	} {
		cmd := exec.Command("go", listArgs(c.target)...)
		cmd.Dir = "../../.."
		cmd.Stderr = os.Stderr
		cmd.Env = append(os.Environ(), "GOOS="+c.target, "GOARCH="+c.arch, "CGO_ENABLED=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", c.target, err)
		}
		p := selectTests(c.target, out)
		t.Logf("%s: %d static packages, %d test packages, %d tests", c.target, len(p.checks), len(p.packages), len(p.names))
		const prefix = "guildbotics/go/internal/"
		if !p.pending[prefix+c.hostOnly] || !p.pending[prefix+c.shared] || slices.Contains(p.packages, prefix+"wire") || slices.Contains(p.names, "TestRealDeviceOwnerExitStopsTheVM") {
			t.Errorf("%s: %v", c.target, p.pending)
		}
		if slices.Contains(p.checks, prefix+"config/keychain") != (c.target == "darwin") || slices.Contains(p.checks, prefix+"wire") {
			t.Errorf("%s: %v", c.target, p.checks)
		}
	}
}
