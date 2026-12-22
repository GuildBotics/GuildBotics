package clientrelease

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/protocol"
)

func TestEachClientIsPublishedAndWithdrawnOnItsOwn(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	commit := strings.Repeat("a", 40)
	version, err := Version(commit)
	if err != nil || version != "0.1.0+"+commit {
		t.Fatalf("version %q %v", version, err)
	}
	if _, err := Version("not-a-commit"); err == nil {
		t.Error("a version of no commit")
	}
	windows, linux := protocol.ClientTargets[0], protocol.ClientTargets[1]
	for _, target := range []protocol.ClientTarget{windows, linux} {
		if err := Publish(data, version, target, []byte(target.System)); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range protocol.ClientTargets {
		binary, err := Load(data, version, target)
		published := target != protocol.ClientTargets[2]
		if Published(data, version, target) != published || (err == nil) != published || published && string(binary) != target.System {
			t.Errorf("%s: %q %v", target.System, binary, err)
		}
	}
	if err := os.WriteFile(filepath.Join(directory(data, version), linux.Triple, linux.Binary), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(data, version, linux); err == nil {
		t.Error("a binary of another checksum is served")
	}
	if err := Withdraw(data, version, linux); err != nil || Published(data, version, linux) || !Published(data, version, windows) {
		t.Errorf("withdrawing one client: %v", err)
	}
}
