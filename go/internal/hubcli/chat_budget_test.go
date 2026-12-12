package hubcli

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
)

// The chat attempt budget is what GUILDBOTICS_CHAT_MAX_ATTEMPTS says, and
// without it the queue keeps its own.
func TestTheChatAttemptBudgetComesFromTheProcessEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv(base.UserHomeEnv(), home)
	t.Setenv(base.HomeEnv, filepath.Join(home, "machine"))
	t.Setenv("GUILDBOTICS_CHAT_MAX_ATTEMPTS", "10")
	opts, err := ServerOptions("en")
	if err != nil || opts.ChatAttemptLimit != 10 {
		t.Fatalf("budget %d: %v", opts.ChatAttemptLimit, err)
	}
	if err := os.Unsetenv("GUILDBOTICS_CHAT_MAX_ATTEMPTS"); err != nil {
		t.Fatal(err)
	}
	if opts, err = ServerOptions("en"); err != nil || opts.ChatAttemptLimit != 0 {
		t.Fatalf("unset budget %d: %v", opts.ChatAttemptLimit, err)
	}
}
