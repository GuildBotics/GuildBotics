package hubcli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment/choicetest"
)

// pseudoTerminal is a terminal: what a person sees and types, and the
// command's end of it.
func pseudoTerminal(t *testing.T) (person, command *os.File) {
	t.Helper()
	person, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { person.Close() })
	if err := unix.IoctlSetPointerInt(int(person.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(person.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	command, err = os.OpenFile("/dev/pts/"+strconv.Itoa(number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return person, command
}

// The offer at the end of a join asks only the person who chose Claude Code,
// skips unless they say so, and never fails the join, whatever happens.
func TestAJoinOffersTheClaudeLoginAndSkipsItByDefault(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		chosen         bool
		typed, said    string
		without, fails string
		interrupted    bool
	}{
		"nobody chose": {},
		"skipped":      {chosen: true, typed: "\n", said: "Sign in now? [y/N]", without: "Error"},
		"interrupted":  {chosen: true, said: "Sign in now? [y/N]", without: "Error", interrupted: true},
		// This machine has no microVM runtime.
		"failed": {chosen: true, typed: "y\n", said: "Sign in now? [y/N]", fails: "Error: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := cliTestEnv(t).With("LANGUAGE", "en")
			machine := filepath.Join(env.Home, "machine")
			if c.chosen {
				choicetest.Download(t, filepath.Join(machine, "data"), "", "claude")
			}
			cmd, person := inTerminal(t, "guildbotics", env.With("GUILDBOTICS_HOME", machine), "environment", "login", "claude", "--local", "--offer")
			if _, err := person.WriteString(c.typed); err != nil {
				t.Fatal(err)
			}
			shown := readTerminal(person, "[y/N]", func() {
				if c.interrupted {
					_ = cmd.Process.Signal(os.Interrupt)
				}
			})
			if err := cmd.Wait(); err != nil {
				t.Errorf("the join fails: %v\n%s", err, shown)
			}
			if c.said == "" {
				if len(shown) != 0 {
					t.Errorf("said %q", shown)
				}
				return
			}
			for _, text := range []string{c.said, c.fails, "You can sign in to Claude Code later"} {
				if !strings.Contains(string(shown), text) {
					t.Errorf("no %q in %q", text, shown)
				}
			}
			if c.without != "" && strings.Contains(string(shown), c.without) {
				t.Errorf("%q", shown)
			}
		})
	}
}

// A join without a terminal, and an update, neither ask nor wait.
func TestAJoinWithoutATerminalOffersNothing(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	machine := filepath.Join(env.Home, "machine")
	choicetest.Download(t, filepath.Join(machine, "data"), "", "claude")
	said, err := basetest.Command(t, "guildbotics", env.With("GUILDBOTICS_HOME", machine), "environment", "login", "claude", "--local", "--offer").CombinedOutput()
	if err != nil || len(said) != 0 {
		t.Errorf("%v: %q", err, said)
	}
}

// inTerminal starts a program of this package in a terminal, which it returns.
func inTerminal(t *testing.T, program string, env basetest.Env, args ...string) (*exec.Cmd, *os.File) {
	t.Helper()
	person, command := pseudoTerminal(t)
	cmd := basetest.Command(t, program, env, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = command, command, command
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	command.Close()
	waited := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() { waited.Stop() })
	return cmd, person
}

// readTerminal is all that person is shown until the command closed its end,
// which a read tells with an error. seen is called once text was shown.
func readTerminal(person io.Reader, text string, seen func()) []byte {
	var shown []byte
	for part := make([]byte, 1024); ; {
		n, err := person.Read(part)
		shown = append(shown, part[:n]...)
		if err != nil {
			return shown
		}
		if seen != nil && strings.Contains(string(shown), text) {
			seen()
			seen = nil
		}
	}
}

// A login on a runner machine tells why it cannot start, and one that waits
// ends in order with whatever ends it: a key, or a terminal that closes.
func TestALoginOnARunnerMachineSaysWhyItEnds(t *testing.T) {
	t.Parallel()
	here := `{"contract":"claude-ai","chosen":true,"here":true}`
	for name, c := range map[string]struct {
		choice string
		signal os.Signal
		said   string
	}{
		"told nothing": {"", nil, "has not yet received the choice"},
		"not chosen":   {`{"contract":"claude-ai","chosen":true,"here":false}`, nil, "is not one you chose"},
		"interrupted":  {here, os.Interrupt, "did not finish"},
		"quit":         {here, unix.SIGQUIT, "did not finish"},
		"closed":       {here, unix.SIGHUP, "did not finish"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := cliTestEnv(t).With("LANGUAGE", "en")
			machine := filepath.Join(env.Home, "machine")
			runs := filepath.Join(machine, "runner", "member-runs")
			if err := os.MkdirAll(runs, 0o700); err != nil {
				t.Fatal(err)
			}
			if c.choice != "" {
				if err := os.WriteFile(filepath.Join(runs, "claude-choice.json"), []byte(c.choice), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd, person := inTerminal(t, "client", env.With("GUILDBOTICS_HOME", machine), "environment", "login", "claude", "--local")
			shown := readTerminal(person, "Receiving the files", func() {
				if c.signal != nil {
					_ = cmd.Process.Signal(c.signal)
				}
			})
			if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 1 {
				t.Errorf("%v", err)
			}
			if !strings.Contains(string(shown), c.said) {
				t.Errorf("no %q in %q", c.said, shown)
			}
		})
	}
}
