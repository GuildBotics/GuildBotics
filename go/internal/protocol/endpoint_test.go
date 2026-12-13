package protocol

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPortSettingsAllowOnlyDecimalTCPPorts(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int{"": DefaultPort, "  ": DefaultPort, " 008765 ": 8765, "65535": 65535} {
		if port, err := ParsePort(raw, "en"); err != nil || port != want {
			t.Errorf("%q: %d, %v", raw, port, err)
		}
	}
	for _, raw := range []string{"0", "-1", "+42", "65536", "localhost", "42.5", "１２"} {
		if _, err := ParsePort(raw, "en"); err == nil || !strings.Contains(err.Error(), PortEnv) {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

// read is the lock file's record after its first byte.
func read(t *testing.T, data string) string {
	t.Helper()
	file, err := os.Open(filepath.Join(data, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestTheLockNamesItsHolderAndRefusesASecondOne(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	if running, err := Running(data, "en"); running != nil || err != nil {
		t.Fatalf("before any lock: %v, %v", running, err)
	}
	held, err := HoldLock(data, 8765, "en")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if held != nil {
			held.Release()
		}
	}()
	pid := strconv.Itoa(os.Getpid())
	if got := read(t, data); got != `{"pid":`+pid+`,"port":8765}`+"\n" {
		t.Errorf("record %q", got)
	}
	if running, err := Running(data, "en"); err != nil || running == nil || *running != (RunningServer{os.Getpid(), 8765}) {
		t.Errorf("running %v, %v", running, err)
	}
	if _, err := HoldLock(data, 8766, "en"); err == nil || err.Error() != "Another GuildBotics server is already running." {
		t.Errorf("a second holder: %v", err)
	}
	held.Release()
	held = nil
	// A record on an unlocked file names no running server.
	if running, err := Running(data, "en"); running != nil || err != nil {
		t.Errorf("after release: %v, %v", running, err)
	}
	held, err = HoldLock(data, 8766, "en")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, data); got != `{"pid":`+pid+`,"port":8766}`+"\n" {
		t.Errorf("record %q", got)
	}
}

func TestAHeldLockWithAnInvalidRecordIsAnError(t *testing.T) {
	t.Parallel()
	for _, record := range []string{` {"pid":0,"port":8765}`, ` {"pid":1,"port":0}`, ` {"pid":1,"port":65536}`} {
		data := t.TempDir()
		held, err := HoldLock(data, 8765, "en")
		if err != nil {
			t.Fatal(err)
		}
		if err := writeRecord(held.File(), []byte(record)); err != nil {
			t.Fatal(err)
		}
		for language, want := range map[string]string{
			"en": "The server lock is held, but its record is invalid.",
			"ja": "サーバーのロックは保持されていますが、その記録が不正です。",
		} {
			if running, err := Running(data, language); running != nil || err == nil || err.Error() != want {
				t.Errorf("%q in %s: %v, %v", record, language, running, err)
			}
		}
		held.Release()
	}
}

func TestAHeldLockWithMissingMetadataNamesTheFileAndField(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	held, err := HoldLock(data, 8765, "en")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if err := writeRecord(held.File(), []byte(` {"pid":1}`)); err != nil {
		t.Fatal(err)
	}
	running, err := Running(data, "en")
	if running != nil || err == nil || !strings.Contains(err.Error(), filepath.Join(data, LockFile)) ||
		!strings.Contains(err.Error(), "missing field `port`") {
		t.Fatalf("running: %v, %v", running, err)
	}
}
