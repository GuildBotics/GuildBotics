// Package cli ports the commands both the Hub and client builds have.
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

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/runner"
)

// command is a command of the command line and its one-line description.
type command struct{ name, about, usage string }

// commands are the commands both builds have, in Rust's order.
var commands = []command{
	{"member", "Operate as a configured member through the running server", "member [ARGUMENTS]..."},
	{"git-credential", "Supply Git with this machine's credential; issuing a token requires the server", "git-credential <ACTION>"},
	{"install", "Install this executable and the GuildBotics skill for this user", "install"},
	{"version", "Print the binary's version", "version"},
	{"connect", "Connect this machine's CLI through the server's consent screen", "connect"},
	{"open", "Open the GuildBotics screens in the browser. The browser enters with a single-use link that expires after 60 seconds", "open [OPTIONS]"},
	{"runner", "Run the CI runner, a separate process that executes jobs in microVMs", "runner [OPTIONS] [COMMAND]"},
}

// Run runs the shared commands of the Hub build and returns the exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(args, stdin, stdout, stderr, false)
}

// RunClient runs the client build's command line and returns the exit
// code. Its install also offers to remove the Desktop's copies.
func RunClient(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(args, stdin, stdout, stderr, true)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, clientBuild bool) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, help())
		return 2
	}
	switch args[0] {
	case "-h", "--help":
		fmt.Fprint(stdout, help())
		return 0
	case "-V", "--version":
		fmt.Fprintln(stdout, "guildbotics "+base.BuildVersion())
		return 0
	case "help":
		if len(args) == 1 {
			fmt.Fprint(stdout, help())
			return 0
		}
		return commandHelp(args[1], stdout, stderr)
	}
	if _, known := find(args[0]); !known {
		return usageError(stderr, "unrecognized subcommand '"+args[0]+"'")
	}
	// The member command takes its own options, --help among them.
	if args[0] != "member" && len(args) > 1 && (args[1] == "-h" || args[1] == "--help") {
		return commandHelp(args[0], stdout, stderr)
	}
	ctx := context.Background()
	env := entryEnvironment()
	switch args[0] {
	case "member":
		if code, resumed := update(ctx, args, nil, env, stdout, stderr, nil); resumed {
			return code
		}
		return client.RunMember(ctx, args[1:], stdin, stdout, stderr, env)
	case "git-credential":
		if len(args) != 2 {
			return usageError(stderr, "git-credential takes one action")
		}
		// Read whole before anything else, as Git closes it.
		input, err := client.ReadGitCredential(stdin)
		if err != nil {
			return failed(stderr, err)
		}
		if input.NeedsHub(args[1]) {
			replay := input.Replay()
			if code, resumed := update(ctx, args, &replay, env, stdout, stderr, nil); resumed {
				return code
			}
		}
		return outcome(stderr, client.RunGitCredential(ctx, args[1], input, stdout, stderr, env))
	case "install":
		if len(args) != 1 {
			return usageError(stderr, "unexpected argument '"+args[1]+"' found")
		}
		return outcome(stderr, client.Install(ctx, machine(env, stdout, stderr), stdin, clientBuild))
	case "version":
		if len(args) != 1 {
			return usageError(stderr, "unexpected argument '"+args[1]+"' found")
		}
		fmt.Fprintln(stdout, base.BuildVersion())
		return 0
	case "connect":
		if len(args) != 1 {
			return usageError(stderr, "unexpected argument '"+args[1]+"' found")
		}
		return outcome(stderr, client.Connect(ctx, machine(env, stdout, stderr)))
	case "open":
		printOnly := len(args) == 2 && args[1] == "--print"
		if len(args) > 1 && !printOnly {
			return usageError(stderr, "unexpected argument '"+args[1]+"' found")
		}
		link, err := client.EntryLink(ctx, machine(env, stdout, stderr))
		if err != nil {
			return failed(stderr, err)
		}
		if printOnly || !browse(link) {
			fmt.Fprintln(stdout, link)
		}
		return 0
	}
	return runRunner(ctx, args, env, stdout, stderr)
}

// runRunner runs `guildbotics runner`: join enrolls this machine, the rest
// run against the forwarded Hub once this build is the Hub's.
func runRunner(ctx context.Context, args []string, env client.Environment, stdout, stderr io.Writer) int {
	options, err := client.ParseRunnerArgs(args[1:], env.Lookup)
	if err != nil {
		return usageError(stderr, err.Error())
	}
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
		if code := exit.ExitCode(); code >= 0 {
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

// usageError is a command line the commands do not take, as clap reports it.
func usageError(stderr io.Writer, message string) int {
	fmt.Fprintf(stderr, "error: %s\n\nUsage: guildbotics <COMMAND>\n\nFor more information, try '--help'.\n", message)
	return 2
}

func find(name string) (command, bool) {
	for _, c := range commands {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

// help is the command line's help, as clap writes it.
func help() string {
	var b strings.Builder
	b.WriteString("GuildBotics\n\nUsage: guildbotics <COMMAND>\n\nCommands:\n")
	width := len("help")
	for _, c := range commands {
		width = max(width, len(c.name))
	}
	for _, c := range append(commands, command{"help", "Print this message or the help of the given subcommand(s)", ""}) {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, c.name, c.about)
	}
	b.WriteString("\nOptions:\n  -h, --help     Print help\n  -V, --version  Print version\n")
	return b.String()
}

// commandHelp writes a command's help, refusing a command this build lacks.
func commandHelp(name string, stdout, stderr io.Writer) int {
	c, known := find(name)
	if !known {
		return usageError(stderr, "unrecognized subcommand '"+name+"'")
	}
	fmt.Fprintf(stdout, "%s\n\nUsage: guildbotics %s\n\nOptions:\n  -h, --help  Print help\n", c.about, c.usage)
	return 0
}
