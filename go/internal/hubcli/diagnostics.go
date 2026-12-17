package hubcli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/environment"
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
	case "file":
		f := options.File
		content, err := environment.ReadRunFile(data, f.ID, f.Path)
		if err != nil {
			return errors.New(base.T(e.language, "app_api.errors.command_run_file_missing"))
		}
		return cli.SaveDiagnostic(e.stdout, f.Output, content, []string{f.ID})
	case "decisions export":
		export := options.Decisions.Export
		cases, err := reader.DecisionCases(export.EvaluationID)
		if err != nil {
			return e.decisionError(err, "app_api.errors.validation_error")
		}
		content, err := base.EncodeJSON(cases)
		if err != nil {
			return err
		}
		return cli.SaveDiagnostic(e.stdout, export.Output, content, export.EvaluationID)
	case "system":
		view, err = reader.LatestSystemRecords(int(options.System.Limit))
	default:
		d := options.Decisions
		filter := observability.DecisionFilter{Person: d.Person, Route: d.Route, Source: d.Source}
		for target, value := range map[*time.Time]string{&filter.Since: d.Since, &filter.Until: d.Until} {
			if value != "" {
				*target, err = time.Parse(time.RFC3339, value)
				if err != nil {
					return errors.New(base.T(e.language, "app_api.errors.validation_error"))
				}
			}
		}
		view, err = reader.Decisions(filter)
		if err != nil {
			return e.decisionError(err, "app_api.errors.internal_error")
		}
	}
	if err != nil {
		return err
	}
	return cli.PrintDiagnostics(e.stdout, options, view)
}

func (e cliEntry) decisionError(err error, fallback string) error {
	if record, ok := errors.AsType[*observability.DecisionReadError](err); ok {
		return errors.New(base.T(e.language, "cli.server.decision_unreadable", "id", record.ID))
	}
	return errors.New(base.T(e.language, fallback))
}
