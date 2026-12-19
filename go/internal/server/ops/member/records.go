package member

import (
	"errors"
	"maps"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
)

func targetPayload(target *branvil.WorkTarget) map[string]any {
	value := map[string]any{"kind": target.Kind, "url": target.URL, "title": target.Title, "label": target.Label}
	if target.Closed {
		value["closed"] = true
	}
	return value
}

func (s *session) record(payload answer) error {
	var result map[string]any
	if kind := evidenceKinds[s.command.Name]; kind != "" && s.invocation != nil {
		raw, err := base.EncodeJSON(payload.payload)
		if err != nil {
			return err
		}
		result = asObject(decodedPayload(raw))
		if result == nil {
			result = map[string]any{}
		}
		if payload.target != nil {
			result["target"] = targetPayload(payload.target)
		}
		if s.mentionAt != "" {
			result["answered_mention_at"] = s.mentionAt
			result["answered_mention_url"] = s.command.Text("url")
		}
		if err := s.appendEvidence(kind, result); err != nil {
			return err
		}
	}
	if pushed, ok := payload.payload.(map[string]any); ok && (s.command.Name == "git push" || s.command.Name == "git publish") {
		if err := s.recordPush(pushed); err != nil {
			return err
		}
	}
	if payload.target == nil {
		return nil
	}
	target := payload.target
	entry := map[string]any{"label": target.Label, "title": strings.TrimSpace(target.Title), "url": target.URL}
	attributes := map[string]string{"target.provider": "branvil", "target.kind": target.Kind, "target.label": target.Label, "target.title": strings.TrimSpace(target.Title), "target.url": target.URL}
	if s.command.ReadOnly {
		attributes["target.action"] = "inspected"
	}
	event := map[string]any{target.Kind: entry}
	records := []targetEvent{{kind: "target.recorded", payload: event}}
	switch s.command.Name {
	case "ticket create":
		records = append(records, targetEvent{"ticket.item", "opened", map[string]any{"action": "opened", "ticket": entry}})
	case "ticket update":
		if target.Closed {
			records = append(records, targetEvent{"ticket.item", "closed", map[string]any{"action": "closed", "ticket": entry}})
		}
	case "ticket comment":
		if result == nil {
			raw, err := base.EncodeJSON(payload.payload)
			if err != nil {
				return err
			}
			result = asObject(decodedPayload(raw))
		}
		records = append(records, targetEvent{"ticket.comment", "commented", map[string]any{
			"action": "commented", "ticket": entry, "comment": map[string]any{"id": result["id"], "url": textAt(result, "url")},
		}})
	case "pr create":
		if result == nil {
			raw, err := base.EncodeJSON(payload.payload)
			if err != nil {
				return err
			}
			result = asObject(decodedPayload(raw))
		}
		if result["created"] == true {
			details := maps.Clone(entry)
			details["merged"] = false
			records = append(records, targetEvent{"pull_request.item", "opened", map[string]any{"action": "opened", "pull_request": details}})
		}
	}
	s.attributes = attributes
	return s.writes.Transaction(func(w *base.Writer) error {
		for _, record := range records {
			attrs := maps.Clone(attributes)
			if record.action != "" {
				attrs["target.action"] = record.action
			}
			if err := s.recordEvent(w, record.kind, record.payload, attrs); err != nil {
				return err
			}
		}
		return nil
	})
}

type targetEvent struct {
	kind, action string
	payload      map[string]any
}

func (s *session) recordEvent(w *base.Writer, kind string, payload map[string]any, attributes map[string]string) error {
	attrs := map[string]any{}
	for key, value := range attributes {
		if value != "" {
			attrs[key] = value
		}
	}
	event := map[string]any{"kind": "event", "type": kind, "timestamp": base.FormatRFC3339(s.service.Now()),
		"person_id": s.person.PersonID, "source": "member", "payload": payload, "attributes": attrs}
	if s.invocation != nil {
		event["trace_id"], event["run_id"] = s.invocation.TraceID, s.invocation.RunID
	} else if s.interactive.TraceID != "" {
		event["trace_id"], event["source"] = s.interactive.TraceID, "interactive"
	}
	if observability.IsDomainActivityEvent(kind) {
		if _, err := observability.OpenActivityEvents(s.service.Workspace).Record(w, event, s.mask); err != nil {
			return err
		}
	}
	if recorder := s.service.Recorder; recorder != nil {
		recorder.Diagnostics(s.service.Workspace).Record(s.mask.Local(event).(map[string]any))
	}
	return nil
}

func (s *session) startInteractive(request protocol.MemberRequest) {
	sessions := observability.OpenInteractiveSessions(s.service.Workspace)
	_ = s.writes.Transaction(func(w *base.Writer) error {
		var err error
		s.interactive, err = sessions.StartOrTouch(w, s.person.PersonID, request.InteractiveHost, request.InteractiveThreadKey,
			s.service.Now(), observability.IdleLimit(request.InteractiveThreadKey))
		return err
	})
	s.interactiveStatus("running")
}

func (s *session) interactiveStatus(status string) {
	if s.interactive.TraceID == "" {
		return
	}
	command := "member " + s.command.Name
	event := "member.command.failed"
	switch status {
	case "running":
		event = "member.command.started"
	case "succeeded":
		event = "member.command.finished"
	}
	_ = s.writes.Transaction(func(w *base.Writer) error {
		if err := s.recordEvent(w, event, map[string]any{"command": command}, s.attributes); err != nil {
			return err
		}
		_, err := observability.OpenInteractiveSessions(s.service.Workspace).Record(w, s.interactive, observability.SessionCommand{
			Command: command, Status: status, Attributes: s.attributes, Now: base.FormatRFC3339(s.service.Now()),
		}, s.mask)
		return err
	})
}

func (s *session) recordImageFailure(err error) {
	if failure, ok := errors.AsType[*base.ServiceError](err); ok && failure.Args()["operation"] != "" {
		s.attributes = map[string]string{"error.message": s.mask.Text(strings.TrimSpace(renderError(err, s.language, s.mask, false).Stderr))}
		if s.invocation != nil {
			_ = s.writes.Transaction(func(w *base.Writer) error {
				return s.recordEvent(w, "member.command.failed", map[string]any{"command": "member " + s.command.Name}, s.attributes)
			})
		}
	}
}
