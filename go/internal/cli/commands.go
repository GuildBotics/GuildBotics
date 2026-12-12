package cli

import (
	"io"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner"
)

// Commands is the grammar shared by the Hub and client binaries.
type Commands struct {
	Member        struct{} `cmd:""`
	GitCredential struct {
		Action string `arg:""`
	} `cmd:""`
	Install struct{} `cmd:""`
	Run     struct {
		Person  string
		Cwd     string
		Resume  *string
		Cancel  *string
		Command string   `arg:"" optional:""`
		Args    []string `arg:"" optional:"" sep:"none"`
	} `cmd:""`
	Version struct{} `cmd:""`
	Connect struct{} `cmd:""`
	Open    struct {
		Print bool
	} `cmd:""`
	Runner RunnerArgs `cmd:""`
}

// RunnerArgs describes both direct runner options and its subcommands.
type RunnerArgs struct {
	WorkDir  string
	URL      string `name:"url"`
	Token    string
	Config   string
	DataDir  string
	Serve    *struct{} `cmd:"" default:"1" hidden:""`
	Join     *struct{} `cmd:""`
	Register *struct {
		Name string `arg:""`
	} `cmd:""`
	Pull *struct {
		Image string `arg:""`
	} `cmd:""`
	Doctor *struct{} `cmd:""`
}

// Options are the parsed runner options with the environment defaults.
func (a RunnerArgs) Options(path string, env base.LookupEnv) runner.Options {
	options := runner.Options{WorkDir: a.WorkDir, URL: a.URL, Token: a.Token, Config: a.Config, DataDir: a.DataDir}
	switch path {
	case "runner join":
		options.Command.Kind = runner.Join
	case "runner register":
		options.Command = runner.Command{Kind: runner.Register, Name: a.Register.Name}
	case "runner pull":
		options.Command = runner.Command{Kind: runner.Pull, Image: a.Pull.Image}
	case "runner doctor":
		options.Command.Kind = runner.Doctor
	}
	for _, entry := range []struct {
		Name string
		Flag *string
	}{
		{"GUILDBOTICS_RUNNER_URL", &options.URL},
		{"GUILDBOTICS_RUNNER_TOKEN", &options.Token},
		{"GUILDBOTICS_CODE_HOST_DATA_DIR", &options.DataDir},
	} {
		if *entry.Flag == "" {
			*entry.Flag, _ = env(entry.Name)
		}
	}
	return options
}

// RunClient runs the command line of the client build.
func RunClient(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var shared Commands
	command, code := Parse(&shared, args, stdout, stderr, false)
	if command == "" {
		return code
	}
	return RunShared(args, &shared, command, stdin, stdout, stderr, true)
}
