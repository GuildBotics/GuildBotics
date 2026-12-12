package hubcli

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

func (e cliEntry) diagnostics(_ context.Context, action string, options diagnosticsArguments) error {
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
		if err == nil {
			detail, _ := view.(map[string]any)
			records, _ := detail["records"].([]any)
			filtered := make([]any, 0)
			for _, record := range records {
				fields, _ := record.(map[string]any)
				kind, _ := fields["kind"].(string)
				level, found := fields["level"].(string)
				if (len(filter.Kind) == 0 || slices.Contains(filter.Kind, kind)) &&
					(filter.Level == nil || found && strings.EqualFold(*filter.Level, level)) {
					filtered = append(filtered, record)
				}
			}
			view = map[string]any{"trace_id": filter.TraceID, "summary": detail["summary"], "record_count": len(filtered),
				"records": filtered[max(0, len(filtered)-int(filter.Limit)):]}
		}
	default:
		view, err = reader.LatestSystemRecords(int(options.System.Limit))
	}
	if err != nil {
		return err
	}
	if options.Format == "json" {
		return printJSON(e.stdout, view, false)
	}
	object, _ := view.(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if values, ok := object[key].([]any); ok {
			fmt.Fprintf(e.stdout, "## %s (%d)\n", key, len(values))
			for _, value := range values {
				if err := printJSON(e.stdout, value, false); err != nil {
					return err
				}
			}
		} else {
			fmt.Fprintln(e.stdout, "## "+key)
			if err := printJSON(e.stdout, object[key], false); err != nil {
				return err
			}
		}
	}
	return nil
}
