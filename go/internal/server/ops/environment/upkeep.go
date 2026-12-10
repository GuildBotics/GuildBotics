package environment

import env "guildbotics/go/internal/environment"

// upkeepDecision is, from the device's view, whether to build the
// workspace's snapshot now and what to tell of what keeps it from being
// built, "" when that was told already: last is what was told last.
func upkeepDecision(view env.DeviceView, last *string) (build bool, notice string) {
	state, setting := view.Snapshot.State, view.ProblemSetting
	problem := view.Problem
	switch {
	case state == "building":
		problem = *last
	case (state == "missing" || state == "stale" || state == "ready") && (setting == "snapshot" || setting == ""):
		problem = ""
	}
	if problem != *last && problem != "" {
		notice = problem
	}
	*last = problem
	return view.Snapshot.BuildDue, notice
}
