package member

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"golang.org/x/text/cases"

	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/server/ops/chat"
)

func (s *session) context() (answer, error) {
	memory, err := s.memoryStore()
	if err != nil {
		return answer{}, err
	}
	context, err := memory.Context()
	if err != nil {
		return answer{}, err
	}
	var member map[string]any
	roster := []map[string]any{}
	for _, person := range s.people {
		id := textAt(person, "person_id")
		if id == s.person.PersonID {
			member = person
		}
		services := map[string]any{}
		for _, kind := range []string{"code_hosting_service", "ticket_service", "chat_service"} {
			provider := textAt(s.serviceConfig(kind), "name")
			account := s.serviceAccount(person, provider)
			if account != "" {
				mention := "@" + account
				if provider == "slack" {
					mention = "<" + mention + ">"
				}
				services[provider] = map[string]any{"names": []any{account}, "mention": mention}
			}
		}
		roster = append(roster, map[string]any{"person_id": id, "name": textAt(person, "name"), "person_type": textAt(person, "person_type"), "services": services})
	}
	output := map[string]any{
		"person_id": s.person.PersonID, "name": s.person.Name, "person_type": s.person.PersonType,
		"is_active": s.person.IsActive, "roles": member["roles"], "profile": member["profile"], "speaking_style": textAt(member, "speaking_style"),
		"communication_style": communicationStyle(member), "roster": roster, "memory": context, "capabilities": reference(),
	}
	if s.command.Flag("check-credentials") {
		if chat, service, err := s.chatService(); err == nil {
			if checks, err := chat.CheckCredentials(s.ctx); err == nil {
				output["chat_credentials"] = credentials(service, checks)
			}
		}
	}
	return answer{payload: output}, nil
}

func credentials(service string, checks []integrations.CredentialCheck) map[string]any {
	status := "ok"
	if len(checks) > 0 {
		status = "unconfigured"
	}
	results := []map[string]any{}
	for _, check := range checks {
		switch check.Status {
		case integrations.CredentialOK:
			if status != "failed" {
				status = "ok"
			}
		case integrations.CredentialFailed:
			status = "failed"
		}
		row := map[string]any{"name": check.Name, "status": check.Status}
		if check.Error != "" {
			row["error"] = check.Error
		}
		if len(check.ErrorArgs) > 0 {
			row["error_args"] = check.ErrorArgs
		}
		results = append(results, row)
	}
	return map[string]any{"service": service, "status": status, "credentials": results}
}

func communicationStyle(person map[string]any) map[string]any {
	name, id := textAt(person, "name"), textAt(person, "person_id")
	character := objectAt(objectAt(person, "profile"), "character")
	voice := []string{}
	add := func(label, text string) {
		if text = strings.TrimSpace(text); text != "" {
			voice = append(voice, "- "+label+": "+text)
		}
	}
	add("Explicit speaking style", textAt(person, "speaking_style"))
	add("Character archetype", textAt(character, "archetype"))
	add("Traits to reflect lightly", joinedText(character["traits"]))
	add("Interests that can shape perspective", joinedText(character["interests"]))
	add("Conversation contribution style", joinedText(objectAt(character, "conversation_preferences")["contribution_style"]))
	roles := objectAt(person, "roles")
	var summaries []string
	for _, key := range slices.Sorted(maps.Keys(roles)) {
		summaries = append(summaries, textAt(objectAt(roles, key), "summary"))
	}
	add("Role perspective", strings.Join(clean(summaries), ", "))
	basis := strings.Join(voice, "\n")
	if basis == "" {
		basis = "Use the member's configured profile and roles as the source of truth."
	}
	return map[string]any{
		"voice_basis":               basis,
		"active_member_instruction": fmt.Sprintf("Treat %s (person_id: %s) as the active GuildBotics member for this session until the user explicitly switches or clears the member. Do not ask the user to repeat the person id while this active member is established.", name, id),
		"interactive_replies":       fmt.Sprintf("Write interactive replies to the user as %s. Use the user's language, reflect the voice_basis lightly, and keep technical details accurate and actionable. Do not turn this into exaggerated roleplay.", name),
		"comments":                  fmt.Sprintf("Write issue comments, PR conversation comments, inline review comments, and review thread replies in %s's natural conversational voice, while staying clear about technical facts and next actions.", name),
		"neutral_documents":         "Use the project's neutral document style for issue titles/bodies, PR titles/bodies, commit messages, and durable task summaries. The member's judgment may shape the content, but the prose should remain document-like.",
		"machine_outputs":           "Do not apply the member voice to command output, command arguments, IDs, paths, logs, machine-readable JSON, workflow AgentResponse.message, or other control data. Keep those values factual and valid.",
	}
}

func joinedText(raw any) string {
	items, _ := raw.([]any)
	var stringsOnly []string
	for _, item := range items {
		if text, ok := item.(string); ok {
			stringsOnly = append(stringsOnly, text)
		}
	}
	return strings.Join(clean(stringsOnly), ", ")
}

func (s *session) serviceAccount(person map[string]any, provider string) string {
	id := textAt(person, "person_id")
	var account string
	switch provider {
	case "local", "slack":
		return s.chatFactory(provider).ChatAccount(s.ctx, person, chat.HasSubscriptions(person))
	case "branvil":
		if textAt(person, "person_type") == "agent" {
			account = cases.Fold().String(strings.TrimSpace(id))
		} else if s.service.Branvil != nil && textAt(person, "person_type") == "human" {
			account, _ = s.service.Branvil.OwnerName()
		}
	}
	return account
}
