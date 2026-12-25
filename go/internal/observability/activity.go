package observability

// Provider-neutral facts in `state/events/<year>/<month>/<id>.json`.

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// DomainEventTypes are the events shared as activity.
var DomainEventTypes = []string{
	"repository.push",
	"pull_request.item",
	"ticket.item",
	"ticket.comment",
	"workflow.completed",
	"workflow.completion_missing",
	"workflow.rate_limited",
	"pull_request.review_limit",
	"chat_dispatch.retry_scheduled",
	"chat_dispatch.abandoned",
}

// IsDomainActivityEvent tells an event shared as activity.
func IsDomainActivityEvent(kind string) bool {
	return slices.Contains(DomainEventTypes, kind)
}

// firstText is the first of v's keys holding a nonempty string.
func firstText(v any, names ...string) string {
	for _, name := range names {
		if s := asText(get(v, name)); s != "" {
			return s
		}
	}
	return ""
}

// ActivityEvents is a workspace's shared activity facts.
type ActivityEvents struct {
	workspace string
	root      string
}

// latestByTrace is each trace's latest fact. Recovery includes lifecycle
// facts that the display reader omits, and fails where a directory of them
// cannot be listed.
func (a ActivityEvents) latestByTrace() (map[string]time.Time, error) {
	latest := map[string]time.Time{}
	years, err := recoverable(a.area(), a.root)
	if err != nil {
		return nil, err
	}
	for _, year := range years {
		if !isDir(a.area(), year) {
			continue
		}
		months, err := recoverable(a.area(), year)
		if err != nil {
			return nil, err
		}
		for _, month := range months {
			if !isDir(a.area(), month) {
				continue
			}
			paths, err := recoverable(a.area(), month)
			if err != nil {
				return nil, err
			}
			for _, path := range paths {
				if !hasExtension(path, "json") {
					continue
				}
				data, ok := readable(a.area(), path)
				if !ok {
					continue
				}
				event, err := base.ParseJSON(data)
				if err != nil {
					continue
				}
				trace := firstText(event, "local_trace_id")
				if stamp, ok := timestamp(event, "occurred_at"); trace != "" && ok {
					if t, seen := latest[trace]; !seen || stamp.After(t) {
						latest[trace] = stamp
					}
				}
			}
		}
	}
	return latest, nil
}

func (a ActivityEvents) area() base.Area { return base.WorkspaceArea(a.workspace) }

// OpenActivityEvents is the workspace's activity facts.
func OpenActivityEvents(workspace string) ActivityEvents {
	return ActivityEvents{workspace: workspace, root: filepath.Join(workspace, ".guildbotics/state/events")}
}

// RecordOnce reconciles a domain event independently of its local
// diagnostics record. The caller holds the shared write transaction across
// the check and append.
func (a ActivityEvents) RecordOnce(writer *base.Writer, record any, redactor Redactor) (bool, error) {
	path, event, err := a.onceRecord(record, redactor)
	if err != nil {
		return false, err
	}
	if existing, err := a.readEvent(path, event); err != nil || existing != nil {
		return false, err
	}
	return true, writer.WriteJSON(path, event)
}

// ExistingOnce reads only this event's durable location, independent of
// other activity history; nil when it is not there.
func (a ActivityEvents) ExistingOnce(record any, redactor Redactor) (any, error) {
	path, event, err := a.onceRecord(record, redactor)
	if err != nil {
		return nil, err
	}
	return a.readEvent(path, event)
}

func (a ActivityEvents) onceRecord(record any, redactor Redactor) (string, map[string]any, error) {
	trace := firstText(record, "trace_id", "local_trace_id")
	if trace == "" {
		return "", nil, errors.New("domain event requires a trace identity")
	}
	// The terminal journal supplies a stable date, including after month boundaries.
	date, ok := timestamp(record, "timestamp")
	if !ok {
		return "", nil, errors.New("domain event requires a timestamp")
	}
	copied, _ := clone(record).(map[string]any)
	if copied == nil {
		copied = map[string]any{}
	}
	identity := compact([]any{trace, firstText(copied, "type", "kind")})
	copied["event_id"] = sha256Hex([]byte(identity))
	_, event, err := a.render(copied, redactor)
	if err != nil {
		return "", nil, err
	}
	path, err := a.path(event, date)
	return path, event, err
}

// Record writes the fact record describes, and answers where.
func (a ActivityEvents) Record(writer *base.Writer, record any, redactor Redactor) (string, error) {
	path, event, err := a.render(record, redactor)
	if err != nil {
		return "", err
	}
	return path, writer.WriteJSON(path, event)
}

func (a ActivityEvents) render(record any, redactor Redactor) (string, map[string]any, error) {
	generated := newID()
	now := base.FormatRFC3339(time.Now().UTC())
	eventID := firstNonEmpty(firstText(record, "event_id"), generated)
	if err := checkedID(eventID); err != nil {
		return "", nil, err
	}
	kind := firstText(record, "type", "kind")
	if kind == "" {
		kind = "event"
	}
	objectOr := func(key string, empty any, check func(any) bool) any {
		if v, ok := lookup(record, key); ok && check(v) {
			return clone(v)
		}
		return empty
	}
	event := map[string]any{
		"schema_version": base.SharedRecordSchemaVersion,
		"event_id":       eventID,
		"occurred_at":    firstNonEmpty(firstText(record, "timestamp", "occurred_at"), now),
		"member_id":      firstText(record, "person_id", "member_id"),
		"kind":           kind,
		"local_trace_id": firstText(record, "trace_id", "local_trace_id"),
		"safe_summary":   takeChars(firstText(record, "safe_summary", "type"), MaxSharedTextChars),
		"links":          objectOr("links", []any{}, isArray),
		"payload":        objectOr("payload", map[string]any{}, isObject),
		"attributes":     objectOr("attributes", map[string]any{}, isObject),
	}
	for _, key := range []string{"workspace_id", "device_id", "subject", "run_id", "source", "command", "workflow"} {
		event[key] = firstText(record, key)
	}
	event = redactor.Redact(event).(map[string]any)
	date, ok := timestamp(event, "occurred_at")
	if !ok {
		date = time.Now().UTC()
	}
	path, err := a.path(event, date)
	return path, event, err
}

func (a ActivityEvents) path(event map[string]any, date time.Time) (string, error) {
	// The bounded/masked identifier must name the file as well as the record.
	id := asText(event["event_id"])
	if err := checkedID(id); err != nil {
		return "", err
	}
	return filepath.Join(a.root, fmt.Sprintf("%04d/%02d/%s.json", date.Year(), int(date.Month()), id)), nil
}

var commandLifecycle = []string{
	"command.started", "command.finished", "command.failed", "command.deferred",
	"member.command.started", "member.command.finished", "member.command.failed",
}

// ListBetween is the facts that occurred between start and end, oldest
// first, without the command lifecycle.
func (a ActivityEvents) ListBetween(start, end time.Time) ([]any, error) {
	var events []any
	first, last := start.AddDate(0, 0, -1), end.AddDate(0, 0, 1)
	before := func(y, m, y2, m2 int) bool { return y < y2 || y == y2 && m < m2 }
	// Scan existing directories, never enumerate calendar months. Offset
	// timestamps are compared as instants, including neighbouring months.
	for _, year := range readableChildren(a.area(), a.root) {
		yearNumber, err := strconv.ParseInt(filepath.Base(year), 10, 32)
		if err != nil || !isDir(a.area(), year) {
			continue
		}
		for _, month := range readableChildren(a.area(), year) {
			// Rust's unsigned parse takes one leading plus sign.
			monthNumber, err := strconv.ParseUint(strings.TrimPrefix(filepath.Base(month), "+"), 10, 32)
			if err != nil || !isDir(a.area(), month) {
				continue
			}
			y, m := int(yearNumber), int(monthNumber)
			if before(y, m, first.Year(), int(first.Month())) || before(last.Year(), int(last.Month()), y, m) {
				continue
			}
			for _, path := range readableChildren(a.area(), month) {
				if !hasExtension(path, "json") {
					continue
				}
				data, ok := readable(a.area(), path)
				if !ok {
					continue
				}
				v, err := base.ParseJSON(data)
				if err != nil || slices.Contains(commandLifecycle, firstText(v, "kind")) {
					continue
				}
				if t, ok := timestamp(v, "occurred_at"); ok && !t.Before(start) && !t.After(end) {
					events = append(events, v)
				}
			}
		}
	}
	sort.SliceStable(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if x, y := firstText(a, "occurred_at"), firstText(b, "occurred_at"); x != y {
			return x < y
		}
		return firstText(a, "event_id") < firstText(b, "event_id")
	})
	return events, nil
}

func (a ActivityEvents) readEvent(path string, expected map[string]any) (any, error) {
	data, present, err := a.area().ReadIfPresent(path)
	if err != nil || !present {
		return nil, err
	}
	event, err := base.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"event_id", "kind", "local_trace_id", "occurred_at"} {
		if !equal(get(event, key), expected[key]) {
			return nil, fmt.Errorf("conflicting activity identity at %s", path)
		}
	}
	if !isObject(get(event, "payload")) || !isObject(get(event, "attributes")) {
		return nil, fmt.Errorf("invalid activity event at %s", path)
	}
	return event, nil
}
