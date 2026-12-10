package vm

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// removeExecLogs removes the runtime's exec logs from the directories of
// this GuildBotics' microVMs that a crash left behind: an earlier release
// read logins back through a command's output, which the runtime copies into
// them. A running microVM keeps writing to its unlinked log.
func removeExecLogs(home string, log *slog.Logger) {
	vms, err := os.ReadDir(filepath.Join(home, "sandboxes"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warn("the microVMs' directories could not be listed", "error", err)
		}
		return
	}
	for _, vm := range vms {
		if !ownName(vm.Name()) {
			continue
		}
		dir := filepath.Join(home, "sandboxes", vm.Name(), "logs")
		logs, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range logs {
			if name := entry.Name(); name == "exec.log" || strings.HasPrefix(name, "exec.log.") {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					log.Warn("an exec log could not be removed", "path", filepath.Join(dir, name), "error", err)
				}
			}
		}
	}
}
