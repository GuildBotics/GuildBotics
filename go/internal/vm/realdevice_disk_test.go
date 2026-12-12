//go:build unix

package vm

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"

	"golang.org/x/sys/unix"
)

// The synthetic login a real-device probe holds, and the positive control
// it writes to the microVM's disk.
const (
	syntheticLogin = "synthetic-owner-login"
	diskCanary     = "synthetic-owner-disk-positive-control"
)

// outputMarker finds marker in a process's output, across the chunks it
// arrives in, once.
type outputMarker struct {
	marker []byte
	mu     sync.Mutex
	// pending is what may start the marker.
	pending []byte
	found   bool
}

// observed is whether chunk completes the marker, the first time only.
func (o *outputMarker) observed(chunk []byte) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.found {
		return false
	}
	o.pending = append(o.pending, chunk...)
	if bytes.Contains(o.pending, o.marker) {
		o.found, o.pending = true, nil
		return true
	}
	o.pending = o.pending[max(len(o.pending)-(len(o.marker)-1), 0):]
	return false
}

// sandboxes are the directories of this GuildBotics' microVMs in the
// runtime home.
func sandboxes(home string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(home, "sandboxes"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var dirs []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "guildbotics-") {
			dirs = append(dirs, filepath.Join(home, "sandboxes", entry.Name()))
		}
	}
	return dirs, err
}

// scanBlock is how much of a file the disk scan reads at a time.
const scanBlock = 64 << 20

// diskMatches lists the regular files under root that hold any of marks,
// links not followed. The runtime's disks are large sparse files: their
// holes read as zeros, so only their data is read, in blocks overlapping by
// the longest mark's length.
func diskMatches(root string, marks ...string) ([]string, error) {
	keep := 0
	for _, mark := range marks {
		if mark == "" {
			panic("an empty mark")
		}
		keep = max(keep, len(mark)-1)
	}
	buffer := make([]byte, keep+scanBlock)
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		held, err := holds(path, marks, keep, buffer)
		if held {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("disk scan failed under %s: %w", root, err)
	}
	return found, nil
}

// holds is whether the data of the file at path holds any of marks.
func holds(path string, marks []string, keep int, buffer []byte) (bool, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	fd := int(file.Fd())
	for pos := int64(0); pos < info.Size(); {
		start, err := unix.Seek(fd, pos, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if pos, err = unix.Seek(fd, start, unix.SEEK_HOLE); err != nil {
			return false, err
		}
		// What ends the last block may start a mark the next one ends.
		tail := 0
		for start < pos {
			n, err := file.ReadAt(buffer[tail:tail+int(min(scanBlock, pos-start))], start)
			if err != nil && !errors.Is(err, io.EOF) {
				return false, err
			}
			if n == 0 {
				break
			}
			block := buffer[:tail+n]
			for _, mark := range marks {
				if bytes.Contains(block, []byte(mark)) {
					return true, nil
				}
			}
			start += int64(n)
			tail = copy(buffer, block[max(len(block)-keep, 0):])
		}
	}
	return false, nil
}

// holdExecLog waits for the one live microVM's exec log and hard-links it
// into into: the link keeps what the runtime writes to it, before and
// after, once the microVM's directory is removed. "" when the run ended
// before a microVM wrote one.
func holdExecLog(home, into string, ended *atomic.Bool) (string, error) {
	held := filepath.Join(into, "exec.log")
	for {
		finished := ended.Load()
		live, err := sandboxes(home)
		if err != nil {
			return "", err
		}
		if len(live) > 1 {
			return "", fmt.Errorf("expected one VM while holding its log: %v", live)
		}
		if len(live) == 1 && os.Link(filepath.Join(live[0], "logs", "exec.log"), held) == nil {
			return held, nil
		}
		if finished {
			return "", nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// logText is a held exec log's chunks of stream, or of all lines when
// stream is "", joined so that a value split across chunks is found whole.
func logText(path, stream string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for line := range strings.Lines(base.UTF8Lossy(data)) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		var entry any
		if json.Unmarshal([]byte(line), &entry) != nil {
			if stream == "" {
				text.WriteString(line + "\n")
			}
			continue
		}
		fields, _ := entry.(map[string]any)
		if s, _ := fields["s"].(string); stream != "" && s != stream {
			continue
		}
		if d, ok := fields["d"].(string); ok {
			text.WriteString(d)
		}
	}
	return text.String(), nil
}

// privateDisk checks, while one microVM is live under home, that the
// positive control is on its writable disk alone, its clone of the
// snapshot's disk in clones, and that no form of a login is anywhere in
// the runtime's storage: home and the clones.
func privateDisk(home, clones, canary string, logins []string) error {
	live, err := sandboxes(home)
	if err != nil {
		return err
	}
	if len(live) != 1 {
		return fmt.Errorf("expected one VM while scanning: %v", live)
	}
	scan := func(roots []string, marks ...string) ([]string, error) {
		var found []string
		for _, root := range roots {
			matches, err := diskMatches(root, marks...)
			if err != nil {
				return nil, err
			}
			found = append(found, matches...)
		}
		return found, nil
	}
	found, err := scan([]string{live[0], clones}, canary)
	if err != nil {
		return err
	}
	if disk := filepath.Join(clones, filepath.Base(live[0])+cloneSuffix); !slices.Equal(found, []string{disk}) {
		return fmt.Errorf("the disk canary is not on the VM's writable disk alone: %v", found)
	}
	leaked, err := scan([]string{home, clones}, logins...)
	if err != nil {
		return err
	}
	if len(leaked) > 0 {
		return fmt.Errorf("a login reached the runtime disk: %v", leaked)
	}
	return nil
}

func TestTheDiskScanDetectsAPlantedLogin(t *testing.T) {
	t.Parallel()
	home, clones := t.TempDir(), t.TempDir()
	sandbox := filepath.Join(home, "sandboxes", "guildbotics-probe")
	if err := os.MkdirAll(sandbox, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clones, "guildbotics-probe"+cloneSuffix), []byte(diskCanary), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := privateDisk(home, clones, diskCanary, []string{syntheticLogin}); err != nil {
		t.Fatalf("a clean disk: %v", err)
	}
	log := filepath.Join(sandbox, "probe.log")
	if err := os.WriteFile(log, []byte(syntheticLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := diskMatches(home, syntheticLogin); err != nil || !slices.Equal(found, []string{log}) {
		t.Fatalf("found %v: %v", found, err)
	}
	if privateDisk(home, clones, diskCanary, []string{syntheticLogin}) == nil {
		t.Error("the planted login was not found")
	}
}

func TestTheDiskScanReadsSparseDataAndMarksAcrossItsBlocks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := func(name string) string { return filepath.Join(root, name) }
	// A large sparse disk with the mark in its data.
	sparse, err := os.Create(path("sparse.raw"))
	if err != nil {
		t.Fatal(err)
	}
	if err := sparse.Truncate(4 << 30); err != nil {
		t.Fatal(err)
	}
	if _, err := sparse.WriteAt([]byte(syntheticLogin), 3<<30); err != nil {
		t.Fatal(err)
	}
	if err := sparse.Close(); err != nil {
		t.Fatal(err)
	}
	// A mark split across the scan's 64 MiB blocks.
	dense := bytes.Repeat([]byte("x"), 65<<20)
	split := 64<<20 - len(syntheticLogin)/2
	copy(dense[split:], syntheticLogin)
	for name, data := range map[string][]byte{"dense.raw": dense, "clean.raw": []byte("nothing")} {
		if err := os.WriteFile(path(name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(path("sparse.raw"), path("link.raw")); err != nil {
		t.Fatal(err)
	}
	found, err := diskMatches(root, syntheticLogin)
	slices.Sort(found)
	if want := []string{path("dense.raw"), path("sparse.raw")}; err != nil || !slices.Equal(found, want) {
		t.Errorf("found %v, want %v: %v", found, want, err)
	}
	// Any of several marks, of any length.
	found, err = diskMatches(root, "absent-mark", "nothing")
	if want := []string{path("clean.raw")}; err != nil || !slices.Equal(found, want) {
		t.Errorf("found %v, want %v: %v", found, want, err)
	}
}

func TestAHeldExecLogKeepsWhatIsAppendedUntilTheVMIsRemoved(t *testing.T) {
	t.Parallel()
	home, held := t.TempDir(), t.TempDir()
	logs := filepath.Join(home, "sandboxes", "guildbotics-probe", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	line := func(s, d string) string {
		data, err := json.Marshal(map[string]string{"t": "0", "s": s, "d": d})
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	if err := os.WriteFile(filepath.Join(logs, "exec.log"), []byte(line("stdout", "ready\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	var ended atomic.Bool
	ended.Store(true)
	log, err := holdExecLog(home, held, &ended)
	if err != nil || log == "" {
		t.Fatalf("not held: %q %v", log, err)
	}
	// The runtime appends a value in output chunks, then the VM is removed.
	first, second := syntheticLogin[:len(syntheticLogin)/2], syntheticLogin[len(syntheticLogin)/2:]
	file, err := os.OpenFile(filepath.Join(logs, "exec.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line("stderr", first) + line("stderr", second)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, "sandboxes")); err != nil {
		t.Fatal(err)
	}
	if again, err := holdExecLog(home, held, &ended); again != "" || err != nil {
		t.Errorf("held a log with no VM: %q %v", again, err)
	}
	for stream, want := range map[string]string{"": "ready\n" + syntheticLogin, "stderr": syntheticLogin, "stdout": "ready\n"} {
		if text, err := logText(log, stream); err != nil || text != want {
			t.Errorf("stream %q: %q, want %q: %v", stream, text, want, err)
		}
	}
}

func TestAReadinessMarkerCanCrossOutputFrames(t *testing.T) {
	t.Parallel()
	ready := outputMarker{marker: []byte("ready\n")}
	if ready.observed([]byte("rea")) {
		t.Error("observed before the marker was whole")
	}
	if !ready.observed([]byte("dy\n")) {
		t.Error("the marker across frames was not observed")
	}
	if ready.observed([]byte("ready\n")) {
		t.Error("observed a second time")
	}
}
