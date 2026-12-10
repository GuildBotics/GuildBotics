package environment

import (
	"testing"

	env "guildbotics/go/internal/environment"
)

func device(state string, due bool, setting, problem string) env.DeviceView {
	return env.DeviceView{Snapshot: env.SnapshotView{State: state, BuildDue: due}, ProblemSetting: setting, Problem: problem}
}

type decision struct {
	build  bool
	notice string
}

func decide(view env.DeviceView, last *string) decision {
	build, notice := upkeepDecision(view, last)
	return decision{build, notice}
}

func TestRetryingTheSameFailureOnlyNotifiesWhenTheReasonChanges(t *testing.T) {
	t.Parallel()
	var last string
	for i, c := range []struct {
		view env.DeviceView
		want decision
	}{
		{device("failed", false, "snapshot", "outage"), decision{false, "outage"}},
		{device("failed", true, "snapshot", "outage"), decision{true, ""}},
		{device("building", true, "snapshot", "outage"), decision{true, ""}},
		{device("failed", false, "snapshot", "outage"), decision{false, ""}},
		{device("failed", false, "snapshot", "different outage"), decision{false, "different outage"}},
	} {
		if got := decide(c.view, &last); got != c.want {
			t.Errorf("%d: %+v", i, got)
		}
	}
}

func TestUpkeepBuildsOnlyMissingOrStaleSnapshotsAndReportsABlockerOnce(t *testing.T) {
	t.Parallel()
	var last string
	for _, state := range []string{"missing", "stale"} {
		if got := decide(device(state, true, "snapshot", "build it"), &last); got != (decision{true, ""}) {
			t.Errorf("%s: %+v", state, got)
		}
	}
	for _, state := range []string{"ready", "building", "failed"} {
		if decide(device(state, false, "", ""), &last).build {
			t.Errorf("%s was built", state)
		}
	}
	for _, c := range [][2]string{{"runtime", "no hypervisor"}, {"image", "load custom image"}, {"declaration", "invalid DNS"}} {
		view := device("missing", false, c[0], c[1])
		if got := decide(view, &last); got != (decision{false, c[1]}) {
			t.Errorf("%s: %+v", c[0], got)
		}
		if got := decide(view, &last); got != (decision{}) {
			t.Errorf("%s again: %+v", c[0], got)
		}
	}
	if got := decide(device("ready", false, "", ""), &last); got != (decision{}) || last != "" {
		t.Errorf("%+v %q", got, last)
	}
	if !decide(device("missing", true, "snapshot", "build"), &last).build {
		t.Error("a missing snapshot was not built")
	}
}
