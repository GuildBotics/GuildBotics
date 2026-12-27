package environment

import (
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/wire"
)

// Problem is a setting keeping a member's slot from running here, and why.
type Problem struct {
	Setting string `json:"setting"`
	Reason  string `json:"reason"`
}

// Slot is a brain slot of a member: the AI CLI tool it runs and what keeps
// it from running here.
type Slot struct {
	Slot     string    `json:"slot"`
	Tool     string    `json:"tool"`
	Problems []Problem `json:"problems"`
}

// Member is an active AI member with its slots.
type Member struct {
	PersonID string `json:"person_id"`
	Name     string `json:"name"`
	Slots    []Slot `json:"slots"`
	// Scheduled is whether a schedule or a patrol of the member needs an AI CLI
	// tool.
	Scheduled bool `json:"-"`
}

// members lists active AI members and their slot declaration problems.
func members(roots config.CommandRoots, workspace, identityRoot string, language string) []Member {
	list := []Member{}
	team, err := config.LoadTeam(roots.Config, identityRoot)
	if err != nil {
		return list
	}
	for _, m := range team.Members {
		if !m.IsActive || m.PersonType == "human" {
			continue
		}
		member := Member{PersonID: m.PersonID, Name: m.Name, Scheduled: scheduled(roots, team, identityRoot, m.PersonID)}
		if resolved, err := config.ResolveGuest(roots, workspace, identityRoot, m.PersonID); err == nil {
			member.Slots = memberSlots(resolved)
		} else {
			member.Slots = []Slot{{Slot: "default", Problems: []Problem{{Setting: "declaration", Reason: err.Error()}}}}
		}
		list = append(list, member)
	}
	return list
}

func scheduled(roots config.CommandRoots, team config.Team, identityRoot, person string) bool {
	settings, err := team.MemberSettings(roots.Config, identityRoot, person)
	if err != nil {
		return false
	}
	lines, _ := settings["routine_commands"].([]any)
	lines = slices.Clone(lines)
	schedules, _ := settings["task_schedules"].([]any)
	for _, schedule := range schedules {
		if fields, ok := schedule.(map[string]any); ok {
			lines = append(lines, fields["command"])
		}
	}
	for _, line := range lines {
		words, _ := line.(string)
		name, _, _ := strings.Cut(strings.TrimSpace(words), " ")
		path, err := roots.Resolve(name, team.Language, person)
		if err == nil && slices.ContainsFunc(roots.Needs(path, team.Language, person), func(need config.Need) bool { return need.Kind == "cli_agent" }) {
			return true
		}
	}
	return false
}

// memberSlots lists the resolved slots and any declaration errors.
func memberSlots(resolved wire.ResolvedGuestJson) []Slot {
	slots := []Slot{}
	for _, name := range slices.Sorted(maps.Keys(resolved.Brains)) {
		definition := resolved.Brains[name].Definition
		slot := Slot{Slot: name, Tool: text(definition["adapter"]), Problems: []Problem{}}
		if reason, ok := definition["error"]; ok {
			slot.Problems = append(slot.Problems, Problem{Setting: "declaration", Reason: text(reason)})
		}
		slots = append(slots, slot)
	}
	return slots
}

func text(raw []byte) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}
