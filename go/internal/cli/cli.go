// Package cli implements the commands both the Hub and client builds have.
package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/term"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/runner"
)

// RunShared executes a command parsed by the Hub or client CLI.
func RunShared(args []string, model *Commands, command string, stdin io.Reader, stdout, stderr io.Writer, clientBuild bool) int {
	ctx := context.Background()
	env := entryEnvironment()
	switch command {
	case "member":
		if code, resumed := update(ctx, args, nil, env, stdout, stderr, nil); resumed {
			return code
		}
		return client.RunMember(ctx, args[1:], stdin, stdout, stderr, env)
	case "git-credential":
		action := model.GitCredential.Action
		// Read whole before anything else, as Git closes it.
		input, err := client.ReadGitCredential(stdin)
		if err != nil {
			return failed(stderr, err)
		}
		// A Linux Hub can use its cached Git credential while the server is stopped.
		var hubLookPath func(string) (string, error)
		if runtime.GOOS == "linux" && !clientBuild {
			hubLookPath = exec.LookPath
		}
		if input.NeedsHub(action) && hubLookPath == nil {
			replay := input.Replay()
			if code, resumed := update(ctx, args, &replay, env, stdout, stderr, nil); resumed {
				return code
			}
		}
		return outcome(stderr, client.RunGitCredential(ctx, action, input, stdout, stderr, env, hubLookPath))
	case "install":
		return outcome(stderr, client.Install(ctx, machine(env, stdout, stderr), stdin, clientBuild))
	case "run":
		if code, resumed := update(ctx, args, nil, env, stdout, stderr, nil); resumed {
			return code
		}
		options := model.Run
		output, err := client.RunCommand(ctx, client.RunOptions{
			Spec: options.Command, Person: options.Person,
			Resume: options.Resume, Cancel: options.Cancel, Args: options.Args,
			Message: func() (string, error) {
				if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
					return "", nil
				}
				bytes, err := io.ReadAll(stdin)
				return string(bytes), err
			},
		}, env, stderr)
		if err == nil && output != "" {
			fmt.Fprintln(stdout, output)
		}
		return outcome(stderr, err)
	case "version":
		fmt.Fprintln(stdout, base.BuildVersion())
		return 0
	case "connect":
		return outcome(stderr, client.Connect(ctx, machine(env, stdout, stderr)))
	case "open":
		link, err := client.EntryLink(ctx, machine(env, stdout, stderr))
		if err != nil {
			return failed(stderr, err)
		}
		if model.Open.Print || !browse(link) {
			fmt.Fprintln(stdout, link)
		}
		return 0
	}
	return runRunner(ctx, args, model.Runner.Options(command, env.Lookup), env, stdout, stderr)
}

// runRunner runs `guildbotics runner`: join enrolls this machine, the rest
// run against the forwarded Hub once this build is the Hub's.
func runRunner(ctx context.Context, args []string, options runner.Options, env client.Environment, stdout, stderr io.Writer) int {
	m := machine(env, stdout, stderr)
	if options.Command.Kind == runner.Join {
		return outcome(stderr, client.JoinRunner(ctx, m))
	}
	var prepare func(executable string) (string, error)
	if options.Command.Kind == runner.Serve {
		prepare = func(executable string) (string, error) {
			server, token, err := client.RunnerUpdateServer(ctx, options, m)
			if err != nil {
				return "", err
			}
			return client.PrepareRunnerUpdate(ctx, env, executable, server, token, stderr)
		}
	}
	if code, resumed := update(ctx, args, nil, env, stdout, stderr, prepare); resumed {
		return code
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := client.ServeRunner(ctx, options, m)
	if err != nil {
		fmt.Fprintln(stderr, "Error: "+err.Error())
		return max(code, 1)
	}
	return code
}

// update replaces this executable when the Hub runs another version, then
// installs the new build's skills and runs it with the same arguments (and
// input, which the caller consumed): resumed with its exit code. prepare,
// when set, checks for the update instead of the CLI's consent credential.
func update(ctx context.Context, args []string, input *string, env client.Environment, stdout, stderr io.Writer,
	prepare func(executable string) (string, error)) (int, bool) {
	executable, err := os.Executable()
	if err != nil {
		return failed(stderr, err), true
	}
	if prepare == nil {
		prepare = func(executable string) (string, error) {
			return client.PrepareUpdate(ctx, env, executable, stderr)
		}
	}
	updated, err := prepare(executable)
	if err != nil {
		return failed(stderr, err), true
	}
	if updated == "" {
		return 0, false
	}
	var output bytes.Buffer
	install := exec.CommandContext(ctx, updated, "install")
	install.Stdout, install.Stderr = &output, &output
	installed := install.Run()
	stderr.Write(output.Bytes())
	if installed != nil {
		return failed(stderr, errors.New(base.T(client.Language(ctx, env.Lookup), "cli.server.update_skills_failed"))), true
	}
	resume := exec.CommandContext(ctx, updated, args...)
	resume.Stdin, resume.Stdout, resume.Stderr = os.Stdin, stdout, stderr
	if input != nil {
		resume.Stdin = strings.NewReader(*input)
	}
	err = resume.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if code := exit.ExitCode(); code >= 0 && code <= 255 {
			return code, true
		}
		return 1, true
	}
	if err != nil {
		return failed(stderr, err), true
	}
	return 0, true
}

// entryEnvironment is the process's environment as the client takes it.
func entryEnvironment() client.Environment {
	cwd, _ := os.Getwd()
	git, _ := exec.LookPath("git")
	return client.Environment{Lookup: os.LookupEnv, Entries: os.Environ(), Cwd: cwd, Git: git}
}

// machine is what the connect, open, install and runner commands take from
// the process.
func machine(env client.Environment, stdout, stderr io.Writer) client.Machine {
	executable, _ := os.Executable()
	return client.Machine{
		Env: env, Executable: executable, Keychain: keychain.OS, LookPath: exec.LookPath,
		Open: func(url string) { browse(url) }, Stdout: stdout, Stderr: stderr,
	}
}

// browse is whether the system's browser took url, which is one argument
// of its handler: no shell is involved.
func browse(url string) bool {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Run() == nil
}

func outcome(stderr io.Writer, err error) int {
	if err != nil {
		return failed(stderr, err)
	}
	return 0
}

func failed(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "Error: "+err.Error())
	return 1
}
