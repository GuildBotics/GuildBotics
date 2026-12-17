package hubcli

import (
	"context"
	"log/slog"
	"os"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/observability"
)

func (e cliEntry) diagnostics(_ context.Context, action string, options cli.DiagnosticsArguments) error {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	root, err := e.workspaceFor(data, options.Workspace, "cli.member.client.workspace_required", false)
	if err != nil {
		return err
	}
	reader := observability.NewRecorder(slog.Default()).Diagnostics(root)
	var view any
	switch action {
	case "traces":
		filter := options.Traces
		view, err = reader.SearchTraces(observability.TraceSearch{
			Source: filter.Source, Person: filter.Person, Query: filter.Query, AttrKey: filter.AttrKey,
			AttrValue: filter.AttrValue, IncludeAssistant: filter.IncludeAssistant, IncludeSystem: true,
			SearchTranscript: true, Limit: int(filter.Limit),
		}, nil)
	case "trace":
		filter := options.Trace
		view, err = reader.TraceDetail(filter.TraceID, nil)
	default:
		view, err = reader.LatestSystemRecords(int(options.System.Limit))
	}
	if err != nil {
		return err
	}
	return cli.PrintDiagnostics(e.stdout, options, view)
}
