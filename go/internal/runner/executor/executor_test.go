package executor

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

func TestAnExclusiveImageLockWaitsForSharedReaders(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	m := NewMicrosandbox(Options{Home: home, Runner: "test"})
	synctest.Test(t, func(t *testing.T) {
		read := func() *ImageLock {
			lock, err := m.LockImages(t.Context(), false, func() { t.Error("shared readers can coexist") })
			if err != nil {
				t.Fatal(err)
			}
			return lock
		}
		first, second := read(), read()
		waits := 0
		writer := make(chan *ImageLock)
		go func() {
			lock, err := m.LockImages(t.Context(), true, func() { waits++ })
			if err != nil {
				t.Error(err)
			}
			writer <- lock
		}()
		synctest.Wait()
		first.Release()
		if held, _ := base.TryLock(filepath.Join(home, vm.ImageLock)); held != nil {
			held.Release()
			t.Fatal("the second reader's lock is not held")
		}
		second.Release()
		(<-writer).Release()
		if waits != 1 {
			t.Errorf("waited %d times", waits)
		}
	})
}

func TestAWaitForTheImageLockEndsWithItsContext(t *testing.T) {
	t.Parallel()
	m := NewMicrosandbox(Options{Home: t.TempDir(), Runner: "test"})
	synctest.Test(t, func(t *testing.T) {
		held, err := m.LockImages(t.Context(), true, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		ctx, cancel := context.WithCancel(t.Context())
		waiting := make(chan error)
		go func() {
			_, err := m.LockImages(ctx, false, nil)
			waiting <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Errorf("%v", err)
		}
	})
}

func TestWindowsDirectoriesReachGitAsPlainDrivePaths(t *testing.T) {
	t.Parallel()
	// Windows' canonical form of a plain path: it drops a component's
	// trailing dots and spaces, which the verbatim form keeps.
	windows := func(p string) (string, error) {
		parts := strings.Split(p, `\`)
		for i, part := range parts {
			parts[i] = strings.TrimRight(part, ". ")
		}
		return `\\?\` + strings.Join(parts, `\`), nil
	}
	missing := func(string) (string, error) { return "", fs.ErrNotExist }
	unused := func(p string) (string, error) { panic(p + " has no verbatim prefix to resolve") }
	for _, c := range []struct {
		dir      string
		resolve  func(string) (string, error)
		expected string
	}{
		{`\\?\C:\Users\x\.guildbotics\runner`, windows, `C:\Users\x\.guildbotics\runner`},
		{`\\?\C:\Review\runner.`, windows, ""},
		{`\\?\C:\Review\runner `, windows, ""},
		{`\\?\C:\gone`, missing, ""},
		{`\\?\UNC\srv\share\runner`, windows, ""},
		{"/var/lib/runner", unused, "/var/lib/runner"},
	} {
		plain, err := PlainPath(c.dir, c.resolve)
		switch {
		case c.expected != "" && (err != nil || plain != c.expected):
			t.Errorf("%s: %q, %v", c.dir, plain, err)
		case c.expected == "" && (err == nil || !strings.Contains(err.Error(), "no drive path")):
			t.Errorf("%s: %q, %v", c.dir, plain, err)
		}
	}
	for dir, body := range map[string]string{
		`C:\runner\jobs\1\work`: `\runner\jobs\1\work`,
		`C:\a:b\work`:           `\a:b\work`,
		`\\?\C:\work`:           `\\?\C:\work`,
		"C:relative":            "C:relative",
		"/srv/C:/work":          "/srv/C:/work",
	} {
		if got := afterDrive(dir); got != body {
			t.Errorf("%s: %s", dir, got)
		}
	}
}

func TestMemoryLoggingRequiresAPositiveSample(t *testing.T) {
	t.Parallel()
	// The collected peak is given directly: no process sample decides which
	// branch runs.
	for peak, expected := range map[uint64]string{0: "", 1: "[guildbotics] peak memory: 1 MiB\n", 2: "[guildbotics] peak memory: 2 MiB\n"} {
		log := make(chan []byte, 2)
		logged := logPeakMemory(log, peak)
		close(log)
		var lines bytes.Buffer
		for line := range log {
			lines.Write(line)
		}
		if lines.String() != expected || (logged == nil) != (peak == 0) || logged != nil && *logged != peak {
			t.Errorf("peak %d MiB: %v, %q", peak, logged, lines.String())
		}
	}
}

func TestTheWorkDiskIsWholeExt4BlockGroups(t *testing.T) {
	t.Parallel()
	// The default quota with a checkout of a few bytes: msb refused 16642
	// MiB, whose last group is 2 MiB.
	for _, c := range [][4]uint64{{16384, 1, 0, 16768}, {2048, 0, 0, 2304}, {2048, 0, 128 << 20, 2432}} {
		// The cache entry's data counts once: it is not unpacked.
		if mib := workDiskMiB(c[0], c[1], c[2]); mib != c[3] {
			t.Errorf("%v: %d", c, mib)
		}
	}
	for _, quota := range []uint64{0, 1, 127, 128, 2048, 16384, 16385} {
		for _, archive := range []uint64{0, 1, 1 << 20, 1<<20 + 1, 21_343_338, 2_132_153_879} {
			for _, cached := range []uint64{0, 1, 5_740_625_920} {
				raw := quota + 2*divCeil(archive, 1<<20) + 256 + divCeil(cached, 1<<20)
				mib := workDiskMiB(quota, archive, cached)
				if mib%128 != 0 || mib < raw || mib >= raw+128 {
					t.Errorf("%d MiB, %d + %d bytes: %d", quota, archive, cached, mib)
				}
			}
		}
	}
}

func TestTheScriptQuotesEveryCommand(t *testing.T) {
	t.Parallel()
	s := jobScript([]string{"echo 'a b'", "exit 3"})
	if !strings.HasPrefix(s, "trap sync EXIT\n[ -w \"$HOME\" ] || { export HOME=/tmp/home; mkdir -p \"$HOME\"; }\n") {
		t.Errorf("%q", s)
	}
	for _, want := range []string{`/bin/sh -c 'echo '\''a b'\''' || exit $?`, "/bin/sh -c 'exit 3' || exit $?"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q lacks %q", s, want)
		}
	}
}
