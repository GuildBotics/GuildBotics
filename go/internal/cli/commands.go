package cli

import "io"

// Commands is the grammar shared by the Hub and client binaries.
type Commands struct {
	Member        struct{} `cmd:""`
	GitCredential struct {
		Action string `arg:""`
	} `cmd:""`
	Install struct{} `cmd:""`
	Run     struct {
		Person  string
		Resume  *string
		Cancel  *string
		Command string   `arg:"" optional:""`
		Args    []string `arg:"" optional:"" sep:"none"`
	} `cmd:""`
	Version     struct{} `cmd:""`
	BackupServe struct{} `cmd:"" hidden:""`
	Enroll      struct{} `cmd:"" hidden:""`
	Leave       struct{} `cmd:"" hidden:""`
	Open        struct {
		Print bool
	} `cmd:""`
	Runner RunnerArgs `cmd:""`
}

// RunnerArgs describes both direct runner options and its subcommands.
type RunnerArgs struct {
	WorkDir string
	URL     string `name:"url"`
	Token   string
	Config  string
	DataDir string
	Serve   *struct{} `cmd:"" default:"1" hidden:""`

	Pull *struct {
		Image string `arg:""`
	} `cmd:""`
	Doctor *struct{} `cmd:""`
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
