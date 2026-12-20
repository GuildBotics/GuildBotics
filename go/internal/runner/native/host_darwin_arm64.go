package native

import (
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
)

// Host is the Tart of this Mac, with Homebrew's programs, under the runner's
// data directory root, for the user of home.
func Host(root, home, language string, log *slog.Logger) Executor {
	const bin = "/opt/homebrew/bin/"
	return New(Options{
		Home: filepath.Join(root, "native"), UserHome: home, Language: language, Log: log,
		Tart: bin + "tart", Softnet: bin + "softnet", Caffeinate: "/usr/bin/caffeinate",
		Privileged: func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && info.Mode()&os.ModeSetuid != 0 && info.Sys().(*syscall.Stat_t).Uid == 0
		},
	})
}
