package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
)

func printDiagnostic(w io.Writer, v any) error {
	s, err := base.CompactJSON(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, s)
	return err
}

func PrintDiagnostics(out io.Writer, options DiagnosticsArguments, view any) error {
	if filter := options.Trace; filter != nil && filter.TraceID != "" {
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
	if options.Format == "json" {
		return printDiagnostic(out, view)
	}
	object, _ := view.(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if values, ok := object[key].([]any); ok {
			fmt.Fprintf(out, "## %s (%d)\n", key, len(values))
			for _, value := range values {
				if err := printDiagnostic(out, value); err != nil {
					return err
				}
			}
		} else {
			fmt.Fprintln(out, "## "+key)
			if err := printDiagnostic(out, object[key]); err != nil {
				return err
			}
		}
	}
	return nil
}

func diagnostics(ctx context.Context, m client.Machine, action string, o DiagnosticsArguments) error {
	q := url.Values{}
	var path, output string
	var ids []string
	switch action {
	case "traces":
		t := o.Traces
		path = "traces"
		for k, v := range map[string]*string{"source": t.Source, "person_id": t.Person, "q": t.Query, "attr_key": t.AttrKey, "attr_value": t.AttrValue} {
			if v != nil {
				q.Set(k, *v)
			}
		}
		q.Set("limit", strconv.Itoa(int(t.Limit)))
		q.Set("include_assistant", strconv.FormatBool(t.IncludeAssistant))
		q.Set("search_transcript", "true")
	case "trace":
		path = "traces/" + url.PathEscape(o.Trace.TraceID)
	case "system":
		path = "global"
		q.Set("limit", strconv.Itoa(int(o.System.Limit)))
	case "file":
		path = "traces/" + url.PathEscape(o.File.ID) + "/file"
		q.Set("path", o.File.Path)
		output = o.File.Output
		ids = []string{o.File.ID}
	default:
		d := o.Decisions
		path = "decisions"
		if e := d.Export; action == "decisions export" {
			path += "/export"
			ids = e.EvaluationID
			q["evaluation_id"] = ids
			output = e.Output
		} else {
			for k, v := range map[string]string{"person_id": d.Person, "source": d.Source, "route": d.Route, "since": d.Since, "until": d.Until} {
				if v != "" {
					q.Set(k, v)
				}
			}
		}
	}
	data, err := client.ReadDiagnostic(ctx, m, path+"?"+q.Encode(), o.Workspace)
	if err != nil {
		return err
	}
	if ids != nil {
		return SaveDiagnostic(m.Stdout, output, data, ids)
	}
	value, err := base.ParseJSON(data)
	if err != nil {
		return err
	}
	return PrintDiagnostics(m.Stdout, o, value)
}

func SaveDiagnostic(out io.Writer, output string, data []byte, ids []string) error {
	if err := base.AtomicWriteMode(output, data, 0600); err != nil {
		return err
	}
	return printDiagnostic(out, map[string]any{"count": len(ids), "ids": ids})
}
