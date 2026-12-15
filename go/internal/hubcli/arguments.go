package hubcli

import (
	"fmt"
	"os"
	"strings"

	"github.com/alecthomas/kong"

	"guildbotics/go/internal/cli"
)

type hubArguments struct {
	Machine      machineArguments `cmd:""`
	cli.Commands `embed:""`
	Environment  environmentArguments `cmd:""`
	Server       serverArguments      `cmd:""`
	Workspace    workspaceArguments   `cmd:""`
	Diagnostics  diagnosticsArguments `cmd:""`
	Secrets      secretsArguments     `cmd:""`
	Service      serviceArguments     `cmd:""`
}

type OutputFormat struct {
	Format string `default:"markdown" enum:"markdown,json"`
}

type workspaceArguments struct {
	Use *struct {
		WorkspaceDir string `arg:""`
		OutputFormat `embed:""`
	} `cmd:""`
	Current *OutputFormat `cmd:""`
	Status  *OutputFormat `cmd:""`
}

type serviceArguments struct {
	Status *struct{}             `cmd:"" hidden:""`
	Start  *struct{}             `cmd:""`
	Stop   *struct{ Force bool } `cmd:""`
}

type serverArguments struct {
	HubBuildInfo *struct {
		Checkout string `required:""`
		To       string `required:""`
	} `cmd:"" hidden:""`
	HubPhase *struct {
		Clear                  bool
		Phase, Commit, Subject *string
	} `cmd:"" hidden:""`
	HubClients *struct {
		Checkout string `required:""`
		SHA      string `name:"sha" required:""`
	} `cmd:"" hidden:""`
	HubData *hubDataArguments `cmd:""`
	GitHook *struct {
		Name string `arg:""`
	} `cmd:"" hidden:""`
	HubReleases *struct {
		Repo, Checkout string
		Since          string `required:""`
	} `cmd:"" hidden:""`
	HubNotify     *struct{} `cmd:"" hidden:""`
	HubMigration  *struct{} `cmd:"" hidden:""`
	HubAutoUpdate *struct {
		Checkout string `required:""`
		Once     bool
	} `cmd:"" hidden:""`
	HubPrune *struct {
		Keep   []string `sep:"none"`
		Builds string   `arg:""`
	} `cmd:"" hidden:""`
	Start          *struct{ Services bool }                   `cmd:""`
	Stop           *struct{ Force, Interrupt bool }           `cmd:""`
	HubCredentials *struct{}                                  `cmd:"" hidden:""`
	HubProbe       *struct{ Ready, ExitTimeout, Source bool } `cmd:"" hidden:""`
}

type dataDirectory struct {
	DataDir string
}

type relocation struct {
	FromHome     string   `required:""`
	FromCodeHost string   `required:""`
	Workspace    []string `sep:"none"`
}

// restoration fills DataDir when given, else the Hub's own locations.
type restoration struct {
	From         string `required:""`
	DataDir      *string
	FromCodeHost string
	Workspace    []string `sep:"none"`
}

type hubDataArguments struct {
	TransferKey *struct{} `cmd:""`
	Export      *struct {
		To   string `required:""`
		Peer string `required:""`
	} `cmd:""`
	Import *struct {
		From string `required:""`
		Peer string `required:""`
	} `cmd:""`
	Relocate *relocation `cmd:""`
	Backup   *struct {
		To             string `required:""`
		WithoutCIFiles bool   `name:"without-ci-files"`
	} `cmd:""`
	Restore *restoration   `cmd:""`
	Check   *dataDirectory `cmd:""`
	Upgrade *dataDirectory `cmd:""`
	Reindex *dataDirectory `cmd:""`
}

type diagnosticsArguments struct {
	Workspace string
	Format    string `default:"json" enum:"markdown,json"`
	Traces    *struct {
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

type secretsArguments struct {
	Workspace  string
	Identities bool
	Status     *struct{} `cmd:""`
	List       *struct{} `cmd:""`
	Set        *struct {
		Key      string  `arg:""`
		Value    *string `arg:"" optional:""`
		FromFile string
	} `cmd:""`
	Delete *struct {
		Key string `arg:""`
	} `cmd:""`
	Export *struct{ File string } `cmd:""`
	Import *struct {
		File string `arg:""`
	} `cmd:""`
}

type environmentArguments struct {
	Workspace string
	Status    *OutputFormat              `cmd:""`
	Build     *struct{ Force bool }      `cmd:""`
	Prune     *struct{}                  `cmd:""`
	Remove    *struct{}                  `cmd:""`
	Login     *environmentTool           `cmd:""`
	Usage     *environmentTool           `cmd:""`
	Image     *environmentImageArguments `cmd:""`
}

type environmentTool struct {
	Tool string `arg:""`
}

type environmentImageArguments struct {
	Load *struct {
		Archive archivePath `arg:""`
		Tag     string
		CI      bool `name:"ci"`
	} `cmd:""`
	List    *OutputFormat `cmd:""`
	Declare *struct {
		Reference *string `arg:"" optional:""`
		Default   bool
		Digest    []imageDigest `sep:"none"`
	} `cmd:""`
}

type archivePath string

func (p *archivePath) Decode(ctx *kong.DecodeContext) error {
	var name string
	if err := ctx.Scan.PopValueInto("archive", &name); err != nil {
		return err
	}
	if info, err := os.Stat(name); err != nil || !info.Mode().IsRegular() {
		return &cli.InvalidValue{Value: name, Reason: fmt.Sprintf("The archive %s is not a regular file", name), Label: "<ARCHIVE>"}
	}
	*p = archivePath(name)
	return nil
}

type imageDigest string

func (d *imageDigest) Decode(ctx *kong.DecodeContext) error {
	var value string
	if err := ctx.Scan.PopValueInto("digest", &value); err != nil {
		return err
	}
	if !strings.Contains(value, "=") {
		return &cli.InvalidValue{Value: value, Reason: "Expected ARCH=DIGEST", Label: "--digest <ARCH=DIGEST>"}
	}
	*d = imageDigest(value)
	return nil
}
