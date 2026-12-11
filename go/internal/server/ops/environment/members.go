package environment

import (
	"encoding/json/v2"
	"maps"
	"slices"

	"guildbotics/go/internal/base"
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
}

// members are the workspace's active AI members, each slot with what keeps
// it from running here: its declaration, and the device's own grants whose
// paths are missing, missingLocal. No team reads as no member.
func members(roots config.CommandRoots, workspace, identityRoot string, missingLocal []string, language string) []Member {
	list := []Member{}
	team, err := config.LoadTeam(roots.Config, identityRoot)
	if err != nil {
		return list
	}
	for _, m := range team.Members {
		if !m.IsActive || m.PersonType == "human" {
			continue
		}
		member := Member{PersonID: m.PersonID, Name: m.Name}
		if resolved, err := config.ResolveGuest(roots, workspace, identityRoot, m.PersonID); err == nil {
			member.Slots = memberSlots(resolved, missingLocal, language)
		} else {
			member.Slots = []Slot{{Slot: "default", Problems: []Problem{{Setting: "declaration", Reason: err.Error()}}}}
		}
		list = append(list, member)
	}
	return list
}

// memberSlots are resolved's brain slots with what keeps each from running
// here. Only the device's own grants are repeated: the shared documents are
// the team's, whose absence the device's own view shows.
func memberSlots(resolved wire.ResolvedGuestJson, missingLocal []string, language string) []Slot {
	slots := []Slot{}
	for _, name := range slices.Sorted(maps.Keys(resolved.Brains)) {
		definition := resolved.Brains[name].Definition
		slot := Slot{Slot: name, Tool: text(definition["adapter"]), Problems: []Problem{}}
		if reason, ok := definition["error"]; ok {
			slot.Problems = append(slot.Problems, Problem{Setting: "declaration", Reason: text(reason)})
		}
		for _, path := range missingLocal {
			slot.Problems = append(slot.Problems, Problem{Setting: "grants",
				Reason: base.T(language, "intelligences.agent_environment.grants.local_path_missing", "path", path)})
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
