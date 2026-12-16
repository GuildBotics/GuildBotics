// Package runhistory projects the durable run store into patrol decisions.
package runhistory

import (
	"encoding/json/jsontext"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
)

func object(value any) map[string]any { result, _ := value.(map[string]any); return result }
func text(value any) string           { result, _ := value.(string); return result }

func Read(person string, records []observability.RunRecord) branvil.RunHistory {
	var runs []branvil.RecordedRun
	for _, record := range records {
		if record.MemberID != person {
			continue
		}
		run := branvil.RecordedRun{RunID: record.RunID, URL: record.WorkIdentity["ticket_url"], Completed: record.Result != nil}
		if record.Result != nil {
			run.Kind, run.Subject = record.WorkKind, record.Result.SubjectID
			run.Pending = record.Result.Status == observability.Blocked || record.Result.Status == observability.Asking || record.Result.Status == observability.AwaitingChecks
		}
		if started, ok := base.ParseTimestamp(record.StartedAt); ok {
			run.StartedAt = &started
		}
		for _, item := range record.ProviderEvidence {
			evidence := object(item)
			payload := object(evidence["payload"])
			var status any
			var url string
			switch evidence["type"] {
			case "ticket_work":
				status = payload["status"]
				url = text(object(status)["work_identity"])
			case "checks_awaited":
				status = payload["meta"]
				url = text(object(payload["target"])["url"])
			case "work_held":
				status = payload["status"]
				url = text(object(payload["target"])["url"])
			}
			if url == "" || status == nil {
				continue
			}
			raw, err := base.EncodeJSON(status)
			if err == nil {
				if status, ok := base.WorkflowStatusFromPayload(jsontext.Value(raw)); ok {
					run.States = append(run.States, branvil.RecordedState{URL: url, Status: status})
				}
			}
		}
		runs = append(runs, run)
	}
	return branvil.NewRunHistory(runs)
}

// MentionCompletions records the latest completed mention per ticket.
type MentionCompletions map[string]time.Time

func Mentions(person string, records []observability.RunRecord) MentionCompletions {
	latest := MentionCompletions{}
	for _, record := range records {
		if record.MemberID != person {
			continue
		}
		for _, v := range record.ProviderEvidence {
			payload := object(object(v)["payload"])
			url := text(payload["answered_mention_url"])
			if url == "" {
				continue
			}
			if at, ok := base.ParseTimestamp(text(payload["answered_mention_at"])); ok && at.After(latest[url]) {
				latest[url] = at
			}
		}
		if record.WorkKind != "ticket_mention" || record.Result == nil {
			continue
		}
		if url := record.WorkIdentity["ticket_url"]; url != "" {
			if at, ok := base.ParseTimestamp(record.StartedAt); ok && at.After(latest[url]) {
				latest[url] = at
			}
		}
	}
	return latest
}

func (m MentionCompletions) Processed(task *branvil.Task) bool {
	if task == nil || task.MentionAt == nil {
		return false
	}
	at, ok := m[task.URL]
	return ok && !at.Before(*task.MentionAt)
}
