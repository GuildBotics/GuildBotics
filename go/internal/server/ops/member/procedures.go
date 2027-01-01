package member

import (
	"slices"
	"strings"

	"guildbotics"
	"guildbotics/go/internal/base"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
)

const (
	creating   = "Creating a ticket"
	collecting = "Preparing a collecting draft PR"
	reviewing  = "Reviewing a pull request"
	handling   = "Handling review feedback"
	fixing     = "Fixing the cause of a finding"
	repairing  = "Repair tickets"
)

var procedureNames = []string{creating, collecting, reviewing, handling, fixing, repairing}
var reference = splitReference()

// Keep every unclassified heading in the common text. The empty key is
// the common part, including the index and CI diagnosis.
func splitReference() map[string]string {
	data, err := guildbotics.Assets.ReadFile("guildbotics/templates/member/reference.md")
	if err != nil {
		panic(err)
	}
	parts := map[string]string{}
	var name string
	var body strings.Builder
	for line := range strings.Lines(string(data)) {
		if strings.HasPrefix(line, "### ") || strings.HasPrefix(line, "#### ") {
			parts[name] += body.String()
			body.Reset()
			name = strings.TrimSpace(strings.TrimLeft(line, "#"))
			if !slices.Contains(procedureNames, name) {
				name = ""
			}
		}
		body.WriteString(line)
	}
	parts[name] += body.String()
	for _, key := range procedureNames {
		if parts[key] == "" {
			panic("missing member procedure: " + key)
		}
	}
	return parts
}

func procedures(names []string) string {
	var body strings.Builder
	for _, name := range names {
		body.WriteString(reference[name])
	}
	return body.String()
}

func (s *session) capabilities() (string, error) {
	var names []string
	if inv := s.invocation; inv != nil {
		if inv.WorkKind == "pull_request_review" {
			names = append(names, reviewing)
		}
		if inv.Repair {
			names = append(names, repairing)
		}
		// Author work may use a linked ticket's identity or resume a chat.
		if inv.RunID != "" && !inv.Access.ReadOnly {
			record, err := s.snapshot()
			if err != nil {
				return "", err
			}
			if record.WorkIdentity["trigger_reason"] == "pull_request_feedback" {
				names = append(names, handling, fixing)
			}
		}
	}
	_, err := s.deliver(names...)
	return reference[""] + procedures(names), err
}

// deliver records only section names, never their text. A refusal is also
// a delivery, so a retry sees precisely the same state as an explicit read.
func (s *session) deliver(names ...string) ([]string, error) {
	// A script cannot read steps on behalf of a later AI turn.
	if len(names) == 0 || s.invocation != nil && (s.invocation.Access.ReadOnly || s.invocation.Script) {
		return nil, nil
	}
	var missing []string
	err := s.writes.Transaction(func(w *base.Writer) error {
		if s.invocation == nil {
			thread := s.interactive.ThreadKey
			prior, err := observability.OpenInteractiveSessions(s.service.Workspace).StartOrTouch(w, s.person.PersonID, s.interactive.Host, thread, s.service.Now(), observability.IdleLimit(thread), names...)
			for _, name := range names {
				if !slices.Contains(prior.Delivered, name) {
					missing = append(missing, name)
				}
			}
			return err
		}
		record, err := s.snapshot()
		if err != nil {
			return err
		}
		for _, name := range names {
			if !slices.ContainsFunc(record.ProviderEvidence, func(item any) bool {
				kind, payload := evidence(item)
				return kind == "member_procedures" && payload[name] == true
			}) {
				missing = append(missing, name)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		delivered := map[string]any{}
		for _, name := range missing {
			delivered[name] = true
		}
		return s.appendWith(w, record, "member_procedures", delivered)
	})
	return missing, err
}

func (s *session) requireProcedures(names ...string) error {
	missing, err := s.deliver(names...)
	if err != nil || len(missing) == 0 {
		return err
	}
	return capability.Refusal("cli.member.procedure_required", "steps", procedures(missing))
}
