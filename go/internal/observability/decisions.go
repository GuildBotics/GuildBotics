package observability

import (
	"cmp"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// DecisionReadError identifies a record by its validated filename, never by payload fields.
type DecisionReadError struct {
	ID    string
	cause error
}

func (e *DecisionReadError) Error() string { return "cannot read decision " + e.ID }
func (e *DecisionReadError) Unwrap() error { return e.cause }

type DecisionFilter struct {
	Person, Source, Route string
	Since, Until          time.Time
}

// DecisionCases reads only the requested final records, in request order.
func (d Diagnostics) DecisionCases(ids []string) (any, error) {
	cases := []any{}
	for _, id := range ids {
		if !validEvaluation(id) {
			return nil, fs.ErrInvalid
		}
		record, err := d.decision(id)
		if err != nil {
			return nil, &DecisionReadError{id, err}
		}
		payload := get(record, "payload")
		state := get(payload, "input", "state")
		if str(payload, "evaluation_id") != id || state == nil || get(payload, "selection") == nil {
			return nil, &DecisionReadError{id, fs.ErrInvalid}
		}
		cases = append(cases, map[string]any{"id": id, "question_version": get(payload, "question_version"), "state": state, "original_selection": get(payload, "selection")})
	}
	return map[string]any{"state": map[string]any{}, "cases": cases}, nil
}

func validEvaluation(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

func (d Diagnostics) decision(id string) (any, error) {
	data, err := d.area().Read(filepath.Join(filepath.Dir(d.index), "required-io", id+".json"))
	if err != nil {
		return nil, err
	}
	return base.ParseJSON(data)
}

// Decisions projects metadata only. The input and resolved configuration
// snapshots have an extra suffix on the evaluation ID.
func (d Diagnostics) Decisions(f DecisionFilter) (any, error) {
	entries, err := d.area().ReadDir(filepath.Join(filepath.Dir(d.index), "required-io"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	rows := []any{}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validEvaluation(id) || !entry.Type().IsRegular() {
			continue
		}
		record, err := d.decision(id)
		if err != nil {
			return nil, &DecisionReadError{id, err}
		}
		p := get(record, "payload")
		if str(p, "evaluation_id") != id || get(p, "selection") == nil {
			continue
		}
		person, route := str(record, "person_id"), str(get(p, "selection"), "route")
		stamp := str(record, "timestamp")
		when, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			return nil, &DecisionReadError{id, err}
		}
		if f.Person != "" && person != f.Person || f.Route != "" && route != f.Route || when.Before(f.Since) || !f.Until.IsZero() && !when.Before(f.Until) {
			continue
		}
		source, service := str(record, "source"), ""
		run, err := d.runStore().Read(str(record, "trace_id"))
		if err != nil && source == "" {
			return nil, &DecisionReadError{id, err}
		}
		if run != nil {
			source, service = cmp.Or(source, run.Source), run.WorkIdentity["service"]
		}
		if f.Source != "" && source != f.Source {
			continue
		}
		rows = append(rows, map[string]any{
			"evaluation_id": id, "person_id": person, "route": route, "reason": str(get(p, "selection"), "reason"),
			"question_version": str(p, "question_version"), "service": service,
			"source": source, "timestamp": stamp,
		})
	}
	sortByStamp(rows)
	slices.Reverse(rows)
	return map[string]any{"decisions": rows}, nil
}
