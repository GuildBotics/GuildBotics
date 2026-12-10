//go:build unix

package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/server/servertest"
)

// A read that never ends -- of a FIFO, inside the assets or reached by an
// absolute path -- is never started.
func TestNothingButAFileInsideIsOpened(t *testing.T) {
	t.Parallel()
	dir := built(t)
	fifos := []string{filepath.Join(t.TempDir(), "pipe"), filepath.Join(dir, "assets", "pipe")}
	for _, fifo := range fifos {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := servertest.New(t, servertest.Options{NoWorkspace: true, UI: dir})
	for _, path := range []string{"/assets/" + strings.ReplaceAll(fifos[0], "/", "%2F"), "/assets/pipe"} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		response, err := f.Client.Do(f.Request(t, "GET", path, nil).WithContext(ctx))
		cancel()
		if err != nil {
			// Ends the read that started, so the test fails rather than hangs.
			for _, fifo := range fifos {
				if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = w.Close()
				}
			}
			t.Fatalf("%s was opened: %v", path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, response.StatusCode)
		}
	}
}
