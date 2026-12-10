//go:build unix

package hubcli

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/protocol"
)

// The server starts from the environment, says it listens once its owner
// token is kept, answers its owner, and stops on the signals a person and a
// service manager send. A second SIGINT needs work in flight to arrive
// before the server stops; no route starts work yet.
func TestServerStartServesUntilASignalStopsIt(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			serveUntil(t, signal)
		})
	}
}

func serveUntil(t *testing.T, signal syscall.Signal) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	env := basetest.NewEnv(t)
	root := filepath.Join(env.Home, "root")
	cmd := basetest.Command(t, "guildbotics", env.With("GUILDBOTICS_HOME", root, protocol.PortEnv, strconv.Itoa(port), "LANG", "en_US.UTF-8"), "server", "start")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	notices := make(chan string, 1)
	go func() {
		text, _ := io.ReadAll(bufio.NewReader(stdout))
		notices <- string(text)
	}()
	data := filepath.Join(root, "data")
	token, err := os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
	for deadline := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		token, err = os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
	}
	if err != nil {
		t.Fatal(err, stderr.String())
	}
	request, _ := http.NewRequestWithContext(t.Context(), "GET", "http://127.0.0.1:"+strconv.Itoa(port)+"/-/guildbotics/api/health", nil)
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	var response *http.Response
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		response, err = (&http.Client{Transport: &http.Transport{}}).Do(request)
		if err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatal(err, stderr.String())
	}
	_ = response.Body.Close()
	if err := cmd.Process.Signal(signal); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("%v: %v %s", signal, err, stderr.String())
	}
	if notice := <-notices; notice != "\n"+protocol.PortNoticePrefix+strconv.Itoa(port)+"\n" {
		t.Errorf("stdout %q", notice)
	}
	var said []string
	if signal == syscall.SIGINT {
		said = append(said, base.T("en", "runtime.service_lock.stopping_after_work"))
	}
	if signal == syscall.SIGTERM {
		said = append(said, base.T("en", "runtime.service_lock.cancelling"))
	}
	for _, sentence := range said {
		if !strings.Contains(stderr.String(), sentence) {
			t.Errorf("%v: stderr %q", signal, stderr.String())
		}
	}
	if running, err := protocol.Running(data, "en"); running != nil || err != nil {
		t.Errorf("the lock is held: %v %v", running, err)
	}
}
