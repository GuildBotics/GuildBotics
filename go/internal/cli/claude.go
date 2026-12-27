package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/runner/ci"
)

// LoginArguments are those of signing in to an AI CLI tool. Only Claude Code
// signs in by itself on the machine that runs it (Local).
type LoginArguments struct {
	Tool   string `arg:""`
	Local  bool
	Action string `default:"login" enum:"login,status,logout,delete"`
	// Offer asks whether to sign in now, as a machine joins.
	Offer bool `hidden:""`
}

// ClaudePlace is where this machine keeps Claude Code's own login.
type ClaudePlace interface {
	// Choice is what the person chose for Claude Code, as this machine knows.
	Choice() (ci.ClaudeChoice, error)
	// Ready is whether the machine has what the environment is made of.
	Ready() bool
	// Local opens the login of contract. drain waits for a microVM still
	// booting once the login was given up.
	Local(ctx context.Context, contract string, output func(string)) (login environment.LocalClaude, drain func(), err error)
}

const (
	// claudeWait is how long a login waits for the Hub to have told the
	// machine of the choice, and to have given it the package.
	claudeWait      = 15 * time.Minute
	claudeWaitEvery = 2 * time.Second
)

type localLogin struct {
	place          ClaudePlace
	language       string
	terminal       *console
	stdout, stderr io.Writer
}

// LocalLogin signs Claude Code in on this machine, or tells, ends or deletes
// the login it has there, and returns the exit code: 0 for a check that finds
// a login of the chosen contract, and always for an offer, which must not
// fail the join it ends.
func LocalLogin(args LoginArguments, open func() (ClaudePlace, error), language string, stdin io.Reader, stdout, stderr io.Writer) int {
	l := localLogin{language: language, terminal: openConsole(stdin, stdout), stdout: stdout, stderr: stderr}
	if !args.Local || args.Tool != "claude" {
		return failed(stderr, errors.New(l.text("local_only")))
	}
	if args.Offer && l.terminal == nil {
		return 0
	}
	var err error
	if l.place, err = open(); err != nil {
		if args.Offer {
			// A machine that runs nothing has no place for the login.
			slog.Debug("no login is offered: " + err.Error())
			return 0
		}
		return failed(stderr, err)
	}
	if args.Offer {
		l.offer()
		return 0
	}
	ctx, stop := interruptible()
	defer stop()
	ready, err := l.run(ctx, args.Action)
	if err != nil {
		return failed(stderr, errors.New(environment.Spoken(err, language)))
	}
	if !ready {
		return 1
	}
	return 0
}

// interruptible ends with whatever ends the command, a closed terminal and
// Ctrl+\ too: nothing of it may stay running or locked.
func interruptible() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
}

func (l localLogin) text(key string, params ...string) string {
	return base.T(l.language, "intelligences.agent_environment.claude."+key, params...)
}

func (l localLogin) say(key string) { fmt.Fprintln(l.stdout, l.text(key)) }

// offer asks the person who chose Claude Code whether to sign in now. To skip
// is the default, and what a failure leaves is the same.
func (l localLogin) offer() {
	choice, err := l.place.Choice()
	if err != nil || !choice.Chosen {
		return
	}
	// Giving up on the question skips it too.
	ctx, stop := interruptible()
	defer stop()
	fmt.Fprint(l.stdout, l.text("offer")+" [y/N] ")
	typed, answer := make(chan string, 1), ""
	go func() { typed <- strings.ToLower(l.terminal.line()) }()
	select {
	case answer = <-typed:
	case <-ctx.Done():
		fmt.Fprintln(l.stdout)
	}
	if answer == "y" || answer == "yes" {
		if !choice.Here {
			l.say("choose_here")
			err = l.wait(ctx, func() (bool, error) {
				choice, err := l.place.Choice()
				return choice.Here, err
			})
		}
		ready := false
		if err == nil {
			ready, err = l.run(ctx, "login")
		}
		if err != nil {
			fmt.Fprintln(l.stderr, "Error: "+environment.Spoken(err, l.language))
		} else if ready {
			return
		}
	}
	l.say("later")
}

// run does action, and answers whether it left things as it was asked to.
func (l localLogin) run(ctx context.Context, action string) (bool, error) {
	choice, err := l.place.Choice()
	if err != nil {
		return false, err
	}
	if choice.Contract == "" {
		return false, errors.New(l.text("not_told"))
	}
	attended := action == "login" || action == "logout"
	if attended && l.terminal == nil {
		return false, errors.New(l.text("terminal_required"))
	}
	if action == "login" && !choice.Here {
		return false, errors.New(l.text("not_chosen"))
	}
	if attended && !l.place.Ready() {
		l.say("waiting")
		if err := l.wait(ctx, func() (bool, error) { return l.place.Ready(), nil }); err != nil {
			return false, err
		}
	}
	login, drain, err := l.place.Local(ctx, choice.Contract, func(line string) { fmt.Fprintln(l.stdout, line) })
	if err != nil {
		return false, err
	}
	defer drain()
	var state environment.ClaudeState
	want := environment.ClaudeReady
	switch action {
	case "login":
		l.say("opening")
		state, err = login.Login(ctx, l.terminal)
	case "status":
		state, err = login.Status(ctx)
	case "logout":
		want = environment.ClaudeSignedOut
		state, err = login.Logout(ctx, l.terminal)
	case "delete":
		if err := login.Delete(ctx); err != nil {
			return false, err
		}
		l.say("deleted")
		return true, nil
	}
	if err != nil {
		return false, err
	}
	fmt.Fprintln(l.stdout, state.Text(l.language))
	return state == want || action == "logout" && state == environment.ClaudeNotSetUp, nil
}

// wait waits for met, which the runner of this machine brings about.
func (l localLogin) wait(ctx context.Context, met func() (bool, error)) error {
	timeout := time.After(claudeWait)
	again := time.NewTicker(claudeWaitEvery)
	defer again.Stop()
	for {
		if done, err := met(); done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.New(l.text("stopped"))
		case <-timeout:
			return errors.New(l.text("not_told"))
		case <-again.C:
		}
	}
}

// console is the terminal of this command.
type console struct{ in, out *os.File }

// openConsole is nil unless a person sees what is printed and can answer.
func openConsole(stdin io.Reader, stdout io.Writer) *console {
	in, reads := stdin.(*os.File)
	out, writes := stdout.(*os.File)
	if !reads || !writes || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return nil
	}
	return &console{in, out}
}

func (c *console) Read(data []byte) (int, error)  { return c.in.Read(data) }
func (c *console) Write(data []byte) (int, error) { return c.out.Write(data) }

func (c *console) Size() (columns, rows int) {
	columns, rows, err := term.GetSize(int(c.out.Fd()))
	if err != nil || columns <= 0 || rows <= 0 {
		return 80, 24
	}
	return columns, rows
}

func (c *console) Raw() (func(), error) {
	in := int(c.in.Fd())
	before, err := term.MakeRaw(in)
	if err != nil {
		return nil, err
	}
	plain, err := interpretEscapes(c.out)
	if err != nil {
		_ = term.Restore(in, before)
		return nil, err
	}
	return func() {
		plain()
		_ = term.Restore(in, before)
	}, nil
}

// line is the line the person types, without reading past it.
func (c *console) line() string {
	var line []byte
	for one := make([]byte, 1); ; {
		n, err := c.in.Read(one)
		if n == 0 || err != nil || one[0] == '\n' {
			return strings.TrimSpace(string(line))
		}
		line = append(line, one[0])
	}
}
