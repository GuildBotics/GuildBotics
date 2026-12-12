package memberruns

import (
	"net/http"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/runner/ci"
)

// BranvilHost is Host as Branvil's host that places member runs with Hub,
// on the Hub's machine and on runners: CI and member runs share each
// machine's slots.
type BranvilHost struct {
	branvil.Host
	Hub     *Hub
	Machine Machine
}

func (b BranvilHost) MemberUsage(runner string) ci.Usage    { return b.Hub.Usage(runner) }
func (b BranvilHost) MemberWorkWaiting() bool               { return b.Hub.Waiting() }
func (b BranvilHost) MemberSubjects(runner string) []string { return b.Hub.Subjects(runner) }
func (b BranvilHost) MemberSubjectClosed(subject string)    { b.Hub.CloseSubject(subject) }
func (b BranvilHost) MemberRunnerDeleted(runner string, workspaces []string) {
	b.Hub.ForgetRunner(runner, workspaces)
}
func (b BranvilHost) PlaceHubMemberRun(capacity *branvil.MemberRunCapacity) bool {
	return b.Hub.FillLocalCapacity(capacity)
}
func (b BranvilHost) MemberRunsForRunner(runner string, report *ci.RunnerReport, capacity *branvil.MemberRunCapacity) *ci.ClaimedWork {
	return b.Hub.RemoteClaim(runner, report, capacity)
}
func (b BranvilHost) MemberRunnerRequest(w http.ResponseWriter, r *http.Request, runner string, route branvil.MemberRunnerRoute) {
	b.Hub.Request(w, r, b.Machine, runner, route)
}
