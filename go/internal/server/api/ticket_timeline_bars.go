package api

import (
	"maps"
	"slices"
	"time"

	"guildbotics/go/internal/branvil"
)

func (t *timeline) conversationPart(session map[string]any, urls map[string]bool) map[string]any {
	targets := t.targets[jsonTextField(session, "trace_id")]
	var first, last time.Time
	for _, raw := range targets {
		row := jsonObject(raw)
		if urls[jsonTextField(row, "target.url")] {
			if at := recordTime(row, "first_at"); !at.IsZero() && (first.IsZero() || at.Before(first)) {
				first = at
			}
			if at := recordTime(row, "last_at"); at.After(last) {
				last = at
			}
		}
	}
	if first.IsZero() || last.IsZero() {
		return session
	}
	part := maps.Clone(session)
	var before time.Time
	for _, raw := range targets {
		row := jsonObject(raw)
		at := recordTime(row, "last_at")
		if !urls[jsonTextField(row, "target.url")] && !at.After(first) && at.After(before) {
			before = at
		}
	}
	if !before.IsZero() {
		part["started_at"] = timelineTime(before)
	}
	part["ended_at"] = timelineTime(last)
	return part
}

func timelineTime(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.999999999-07:00") }

func (t *timeline) bars(session map[string]any, start time.Time) ([]any, bool) {
	segments := diagnosticArray(session["segments"])
	if segments == nil {
		segments = []any{session}
	}
	bars := []any{}
	overlaps := false
	for i, raw := range segments {
		part := jsonObject(raw)
		last := i == len(segments)-1
		running := last && session["mode"] == "workflow" && t.running[jsonTextField(session, "trace_id")]
		begin, finish := part["started_at"], part["ended_at"]
		ended := recordTime(part, "ended_at")
		if running && t.now.After(ended) {
			ended, finish = t.now, timelineTime(t.now)
		}
		if ended.IsZero() || ended.Before(start) {
			continue
		}
		at := recordTime(part, "started_at")
		if !at.IsZero() && at.Before(start) {
			at = start
			begin = timelineTime(start)
		}
		if !at.After(t.end) && !ended.Before(t.start) {
			overlaps = true
		}
		outcome := part["status"]
		if last {
			outcome = session["outcome"]
		}
		bar := map[string]any{"trace_id": session["trace_id"], "person_id": session["person_id"], "mode": session["mode"], "title": session["title"],
			"started_at": begin, "ended_at": finish, "outcome": outcome}
		if running {
			bar["running"] = true
		}
		bars = append(bars, bar)
	}
	return bars, overlaps
}

func (t *timeline) jobs(pull *branvil.TimelinePull, since time.Time) ([]any, error) {
	all, err := t.pullAttempts(pull)
	if err != nil {
		return nil, err
	}
	groups := map[string][]branvil.AttemptSummary{}
	for _, job := range all {
		created := recordStamp(job.CreatedAt)
		end := t.ended(job.FinishedAt)
		if created.IsZero() || created.After(t.end) || end.Before(since) || end.Before(t.start) {
			continue
		}
		if at := optionalTime(job.StartedAt); !at.IsZero() && at.Before(since) {
			job.StartedAt = new(timelineTime(since))
		}
		groups[job.Job] = append(groups[job.Job], job)
	}
	rows := []any{}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		rows = append(rows, map[string]any{"name": name, "attempts": groups[name]})
	}
	return rows, nil
}

func (t *timeline) upstreamChecks(view *branvil.PublishedView, since time.Time) []any {
	checks := []any{}
	for _, check := range view.Checks {
		started, end := optionalTime(check.StartedAt), optionalTime(check.CompletedAt)
		if end.IsZero() && check.CompletedAt == nil && view.State == "open" && check.Status == "in_progress" {
			end = t.now
		}
		if started.IsZero() || end.IsZero() || end.Before(started) || started.After(t.end) ||
			end.Before(t.start) || end.Before(since) {
			continue
		}
		if started.Before(since) {
			started = since
		}
		checks = append(checks, map[string]any{"id": check.ID, "name": check.Name, "status": check.Status,
			"conclusion": check.Conclusion, "started_at": started.UTC(), "completed_at": check.CompletedAt})
	}
	return checks
}

func mergeWait(view *branvil.PublishedView) (start, end time.Time, ok bool) {
	start, published := optionalTime(view.ChecksPassedAt), recordStamp(view.PublishedAt)
	if start.IsZero() || published.IsZero() {
		return start, end, false
	}
	if published.After(start) {
		start = published
	}
	switch view.State {
	case "open":
		ok = true
	case "merged":
		end = optionalTime(view.MergedAt)
		ok = end.After(start)
	}
	return
}

func (t *timeline) upstream(view *branvil.PublishedView, since time.Time) any {
	if view == nil {
		return nil
	}
	var wait any
	if start, end, ok := mergeWait(view); ok {
		var ended any
		if !end.IsZero() {
			ended = timelineTime(end)
		}
		wait = map[string]any{"started_at": timelineTime(start), "ended_at": ended}
	}
	return map[string]any{"host": view.Host, "checks": t.upstreamChecks(view, since), "merge_wait": wait}
}

func (t *timeline) upstreamActive(view *branvil.PublishedView) bool {
	if view == nil {
		return false
	}
	if len(t.upstreamChecks(view, t.start)) > 0 {
		return true
	}
	start, end, ok := mergeWait(view)
	if end.IsZero() {
		end = t.now
	}
	return ok && !start.After(t.end) && !end.Before(t.start)
}
