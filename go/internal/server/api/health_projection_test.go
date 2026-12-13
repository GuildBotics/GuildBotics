package api

import (
	"testing"

	"guildbotics/go/internal/environment"
	env "guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/toollogin"
)

func TestEnvironmentAlertProjectionPreservesDeviceToolAndSlot(t *testing.T) {
	view := env.Status{
		DeviceView: environment.DeviceView{ProblemSetting: "runtime", Problem: "no hypervisor", Warning: "image differs"},
		Members: []env.Member{
			{PersonID: "alice", Slots: []env.Slot{{Slot: "default", Tool: "codex"}}},
			{PersonID: "bob", Slots: []env.Slot{{Slot: "review", Tool: "codex",
				Problems: []env.Problem{{Setting: "declaration", Reason: "invalid mapping"}}}}},
		},
	}
	tools := []environmentTool{
		{Status: toollogin.Status{Name: "codex"}, Problem: "login", Members: []environmentToolMember{{PersonID: "alice", Slot: "default"}, {PersonID: "bob", Slot: "review"}}},
		{Status: toollogin.Status{Name: "claude"}, Problem: "unused"},
		{Status: toollogin.Status{Name: "grok"}, Problem: "probe"},
	}
	projection := func(conditions []map[string]any) []any {
		out := []any{}
		for _, row := range conditions {
			out = append(out, []any{row["person_id"], row["command"], row["setting"], row["reason"]})
		}
		return out
	}
	sameGoldenRecord(t, projection(environmentAlertConditions(view, tools)), []any{
		[]any{"", "", "runtime", "no hypervisor"}, []any{"", "", "image_differs", "image differs"},
		[]any{"", "codex", "tool", "login"}, []any{"bob", "review", "declaration", "invalid mapping"},
	})
	view.ProblemSetting, view.Problem = "filesystem", "filesystem denied"
	if got := environmentAlertConditions(view, tools); len(got) != 4 || got[0]["reason"] != "filesystem denied" {
		t.Fatal(got)
	}
	if got := environmentAlertConditions(env.Status{}, nil); len(got) != 0 {
		t.Fatal(got)
	}
}
