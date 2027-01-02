package cli

import (
	"io"
	"testing"
)

func TestWindowsImageRegistration(t *testing.T) {
	var grammar Commands
	path, code := Parse(&grammar, []string{"runner", "windows-image", "ci/windows:dev", "sha256:abc"}, io.Discard, io.Discard, false)
	if code != 0 || path != "runner windows-image" {
		t.Fatal(path, code)
	}
}

func TestWindowsSetupKeepsNetworkPreparationExplicit(t *testing.T) {
	t.Parallel()
	for _, withNetwork := range []bool{false, true} {
		args := []string{"runner", "windows-setup", "fixture-digest", "fixture-key"}
		if withNetwork {
			args = append(args, "--subnet", "10.20.30.0/24", "--dns", "1.1.1.1")
		}
		var grammar Commands
		path, code := Parse(&grammar, args, io.Discard, io.Discard, false)
		opt := grammar.Runner.WindowsSetup
		if code != 0 || path != "runner windows-setup" || opt == nil || opt.SHA256 != "fixture-digest" || opt.ReleaseKey != "fixture-key" || (opt.Subnet != "") != withNetwork || (opt.DNS != "") != withNetwork {
			t.Fatal(path, code, opt)
		}
	}
}
