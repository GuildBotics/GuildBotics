package server

import (
	"os"
	"strconv"

	"guildbotics/go/internal/protocol"
)

// AnnounceOnStdout tells the launcher, as the only line stdout ever
// carries, that this process holds and listens on port; afterwards stdout
// is stderr, so nothing, not even a child process inheriting it, can write
// a second one.
func AnnounceOnStdout(port int) error {
	// Starting on a line of its own, whatever was written before it.
	if _, err := os.Stdout.WriteString("\n" + protocol.PortNoticePrefix + strconv.Itoa(port) + "\n"); err != nil {
		return err
	}
	return stdoutToStderr()
}
