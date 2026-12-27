package cli

import (
	"context"
	"io"
	"runtime"

	"guildbotics/go/internal/client"
	"guildbotics/go/internal/licenses"
)

// Commands is the grammar shared by the Hub and client binaries.
type Commands struct {
	Diagnostics   DiagnosticsArguments `cmd:""`
	Member        struct{}             `cmd:""`
	GitCredential struct {
		Action string `arg:""`
	} `cmd:""`
	Install struct {
		SkipCleanup bool `hidden:""`
	} `cmd:""`
	Run struct {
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
	Doctor       *struct{} `cmd:""`
	WindowsImage *struct {
		Reference string `arg:""`
		Digest    string `arg:""`
		Source    string `arg:"" optional:""`
	} `cmd:"" hidden:""`
	WindowsSetup *struct {
		SHA256     string `arg:""`
		ReleaseKey string `arg:""`
		Subnet     string
		DNS        string `name:"dns"`
	} `cmd:"" hidden:""`
}

// RunClient runs the command line of the client build.
func RunClient(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var model struct {
		Commands    `embed:""`
		Environment struct {
			Login LoginArguments `cmd:""`
		} `cmd:""`
		Licenses struct{} `cmd:""`
	}
	command, code := Parse(&model, args, stdout, stderr, false)
	switch command {
	case "":
		return code
	case "environment login":
		ctx := context.Background()
		m := machine(entryEnvironment(), stdout, stderr)
		return LocalLogin(model.Environment.Login, func() (ClaudePlace, error) {
			return client.OpenClaudeHere(ctx, m)
		}, client.Language(ctx, m.Env.Lookup), stdin, stdout, stderr)
	case "licenses":
		return outcome(stderr, licenses.Write(stdout, licenses.Files(), licenses.System(runtime.GOOS)))
	}
	return RunShared(args, &model.Commands, command, stdin, stdout, stderr, true)
}

type DiagnosticsArguments struct {
	Workspace string
	File      *struct {
		ID     string `arg:""`
		Path   string `arg:""`
		Output string `required:""`
	} `cmd:""`
	Decisions *struct {
		Person, Route, Source, Since, Until string
		List                                *struct{} `cmd:"" default:"1" hidden:""`
		Export                              *struct {
			EvaluationID []string `required:"" sep:"none"`
			Output       string   `required:""`
		} `cmd:""`
	} `cmd:""`
	Format string `default:"json" enum:"markdown,json"`
	Traces *struct {
		Source, Person, Query, AttrKey, AttrValue *string
		IncludeAssistant, NoIncludeAssistant      bool
		Limit                                     uint32 `default:"50"`
	} `cmd:""`
	Trace *struct {
		TraceID string   `arg:"" name:"trace-id"`
		Kind    []string `enum:"event,log,io,memory" sep:"none"`
		Level   *string
		Limit   uint32 `default:"200"`
	} `cmd:""`
	System *struct {
		Limit uint32 `default:"50"`
	} `cmd:""`
}
