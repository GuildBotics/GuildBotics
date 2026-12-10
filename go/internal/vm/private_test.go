package vm

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// typedInput records what is sent; the line "verification code\n" makes
// the process log in and exit, and the failAt-th send (the initial bytes
// are the 0th) fails.
type typedInput struct {
	sync.Mutex
	sent   [][]byte
	output entryEvents
	failAt int
}

func (in *typedInput) send(data []byte) bool {
	in.Lock()
	defer in.Unlock()
	count := len(in.sent)
	in.sent = append(in.sent, data)
	if bytes.Equal(data, []byte("verification code\n")) {
		in.output <- stdout("logged in\n")
		in.output <- exited(0)
	}
	return in.failAt != count
}

func (in *typedInput) Send(data []byte) bool { return in.send(bytes.Clone(data)) }
func (in *typedInput) End() bool             { return in.send(nil) }

// dialogue runs a dialogue whose line "code" is typed after typed (none
// when negative), whose process exits with 3 after exit (never when
// negative), and whose failAt-th send fails.
func dialogue(t *testing.T, failAt int, typed, exit time.Duration) (Ended, error) {
	t.Helper()
	events := make(entryEvents, 8)
	in := &typedInput{output: events, failAt: failAt}
	var line chan []byte
	if typed >= 0 {
		line = make(chan []byte, 1)
		go func() {
			time.Sleep(typed)
			line <- []byte("code")
			close(line)
		}()
	}
	if exit >= 0 {
		go func() {
			time.Sleep(exit)
			events <- exited(3)
		}()
	}
	return privateDialogue(t.Context(), events, in, nil, line, func([]byte) {})
}

func TestOnlyAnExitOutweighsInputThatCouldNotBeSent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const early = time.Millisecond
		for _, typed := range []time.Duration{0, stopTimeout * 3} {
			for _, failAt := range []int{0, 1, 2} {
				refused := typed
				if failAt == 0 {
					refused = 0
				}
				limit := refused + stopTimeout
				ended, err := dialogue(t, failAt, typed, limit-early)
				if err != nil || ended.Code != 3 {
					t.Errorf("typed=%v failAt=%d: %+v %v", typed, failAt, ended, err)
				}
				for _, exit := range []time.Duration{limit + early, -1} {
					started := time.Now()
					if _, err := dialogue(t, failAt, typed, exit); err == nil {
						t.Errorf("typed=%v failAt=%d exit=%v ended", typed, failAt, exit)
					}
					if time.Since(started) > limit+early {
						t.Errorf("typed=%v failAt=%d exit=%v took %v", typed, failAt, exit, time.Since(started))
					}
				}
			}
		}
		for _, failAt := range []int{0, 1} {
			if _, err := dialogue(t, failAt, -1, -1); err == nil {
				t.Errorf("failAt=%d ended", failAt)
			}
		}
	})
}

func TestADialogueWhoseInputIsSentWaitsForTheExit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, typed := range []time.Duration{-1, 0, stopTimeout * 3} {
			ended, err := dialogue(t, -1, typed, stopTimeout*6)
			if err != nil || ended.Code != 3 {
				t.Errorf("typed=%v: %+v %v", typed, ended, err)
			}
		}
	})
}

func TestAStreamThatEndsAfterARefusedSendIsAFailure(t *testing.T) {
	t.Parallel()
	events := make(entryEvents)
	close(events)
	_, err := privateDialogue(t.Context(), events, &typedInput{output: events, failAt: 0}, nil, nil, func([]byte) {})
	if err == nil {
		t.Error("the dialogue ended")
	}
}

func TestInteractiveDialogueRelaysInputAndBothOutputStreamsWithoutLoggingSecrets(t *testing.T) {
	t.Parallel()
	events := make(entryEvents, 4)
	events <- &msb.ExecEvent{Kind: msb.ExecEventStderr, Data: []byte("open browser\n")}
	in := &typedInput{output: events, failAt: -1}
	typed := make(chan []byte, 1)
	typed <- []byte("verification code\n")
	close(typed)
	var displayed []byte
	ended, err := privateDialogue(t.Context(), events, in, []byte("initial bytes"), typed,
		func(data []byte) { displayed = append(displayed, data...) })
	if err != nil || ended.Code != 0 || string(ended.Reply) != "logged in\n" {
		t.Fatalf("%+v %v", ended, err)
	}
	if string(displayed) != "open browser\nlogged in\n" {
		t.Errorf("%q", displayed)
	}
	if string(in.sent[0]) != "initial bytes" || string(in.sent[1]) != "verification code\n" {
		t.Errorf("%q", in.sent)
	}
}

func TestACancelledProviderStillCapturesItsNewLoginBeforeTheMicroVMStops(t *testing.T) {
	t.Parallel()
	for _, captureFails := range []bool{false, true} {
		var happened []string
		cancelled := errors.New("cancelled")
		session := privateTransaction(
			func() (Ended, error) {
				happened = append(happened, "provider killed")
				return Ended{}, cancelled
			},
			func() (map[string][]byte, error) {
				happened = append(happened, "capture")
				if captureFails {
					return nil, errors.New("capture failed")
				}
				return map[string][]byte{"auth.json": []byte("refreshed fixture")}, nil
			},
			func() { happened = append(happened, "close") })
		if session.EndedErr != cancelled {
			t.Errorf("%v", session.EndedErr)
		}
		if captureFails != (session.FilesErr != nil) ||
			!captureFails && string(session.Files["auth.json"]) != "refreshed fixture" {
			t.Errorf("%v %v", session.Files, session.FilesErr)
		}
		if !slices.Equal(happened, []string{"provider killed", "capture", "close"}) {
			t.Errorf("%v", happened)
		}
	}
}

// hostFiles are the host's own files, as the guest's agent would list them;
// swap, if set, runs between a file's lookup and its reading.
type hostFiles struct{ swap func(path string) }

func (h hostFiles) entry(_ context.Context, dir, name string) (guestEntry, int64, error) {
	info, err := os.Lstat(filepath.Join(dir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return guestMissing, 0, nil
	case err != nil:
		return 0, 0, err
	case info.Mode()&fs.ModeSymlink != 0:
		return guestLink, 0, nil
	case info.IsDir():
		return guestDirectory, 0, nil
	case info.Mode().IsRegular():
		return guestFile, info.Size(), nil
	}
	return guestOther, 0, nil
}

func (h hostFiles) read(_ context.Context, path string, size int64) ([]byte, error) {
	if h.swap != nil {
		h.swap(path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data := make([]byte, size+1)
	n, err := file.Read(data)
	if err != nil && n == 0 && size > 0 {
		return nil, err
	}
	if int64(n) > size {
		return nil, errors.New("the file grew while it was read")
	}
	return data[:n], nil
}

func TestCredentialsEnterOnStdinAndLeaveOnlyAsRegularUnlinkedFiles(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the guest's side runs on the host's Unix tools")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	// Both directions refuse any linked ancestor; macOS's temporary
	// directory has one.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put := func(path string) bool {
		request, _ := json.Marshal(map[string]string{path: "Zml4dHVyZQ=="})
		cmd := exec.Command(python, "-I", "-c", privateFiles)
		cmd.Stdin = bytes.NewReader(request)
		output, err := cmd.Output()
		if len(output) > 0 {
			t.Errorf("the script wrote %q", output)
		}
		return err == nil
	}
	capture := func(guest guestFiles, names ...string) (map[string][]byte, error) {
		return captureFiles(t.Context(), guest, names)
	}
	path := filepath.Join(root, "tool", "auth.json")
	if !put(path) {
		t.Fatal("the files were not written")
	}
	if data, _ := os.ReadFile(path); string(data) != "fixture" {
		t.Fatalf("%q", data)
	}
	missing := filepath.Join(root, "tool", "missing.json")
	files, err := capture(hostFiles{}, path, missing, filepath.Join(path, "under-a-file"))
	if err != nil || len(files) != 1 || string(files[path]) != "fixture" {
		t.Errorf("%q %v", files, err)
	}
	// Only a regular file at an absolute path without ".." is captured.
	for _, refused := range []string{"tool/auth.json", root + "/tool/../tool/auth.json", filepath.Join(root, "tool")} {
		if _, err := capture(hostFiles{}, refused); err == nil {
			t.Errorf("%s was captured", refused)
		}
	}
	// A capture larger than a reply refuses the whole capture.
	large := filepath.Join(root, "tool", "large")
	if err := os.WriteFile(large, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, replyLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(hostFiles{}, path, large); err == nil {
		t.Error("an oversized capture was taken")
	}
	os.Remove(large)
	// A file the guest swaps for a link once it is looked up is read no
	// further than its size.
	big := filepath.Join(root, "tool", "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	swapped := hostFiles{swap: func(string) {
		os.Remove(path)
		os.Symlink(big, path)
	}}
	if _, err := capture(swapped, path); err == nil {
		t.Error("a file swapped for a link to a larger one was read whole")
	}
	os.Remove(path)
	// A link at the file or at any ancestor refuses both directions.
	linked := filepath.Join(root, "linked")
	if err := os.Symlink(filepath.Join(root, "tool"), linked); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(hostFiles{}, filepath.Join(linked, "auth.json")); err == nil {
		t.Error("a file under a linked directory was captured")
	}
	if put(filepath.Join(linked, "other.json")) {
		t.Error("a file under a linked directory was written")
	}
	if err := os.Symlink(missing, path); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(hostFiles{}, path); err == nil {
		t.Error("a link was captured")
	}
	if put(path) {
		t.Error("a file was written through a link")
	}
}

func TestStartupRemovesOnlyTheExecLogsOfGuildBoticsMicroVMs(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	logs := func(vm string) string {
		dir := filepath.Join(home, "sandboxes", vm, "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"exec.log", "exec.log.1", "runtime.log"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("synthetic"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	ours := logs("guildbotics-0123456789ab")
	others := []string{logs("bv-job-att_01"), logs("guildbotics-shared-test-1"), logs("guildbotics-0123456789abcd")}
	removeExecLogs(home, discard())
	names := func(dir string) []string {
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	if got := names(ours); !slices.Equal(got, []string{"runtime.log"}) {
		t.Errorf("%v", got)
	}
	for _, dir := range others {
		if got := names(dir); !slices.Equal(got, []string{"exec.log", "exec.log.1", "runtime.log"}) {
			t.Errorf("%s: %v", dir, got)
		}
	}
	removeExecLogs(filepath.Join(home, "missing"), discard())
}
