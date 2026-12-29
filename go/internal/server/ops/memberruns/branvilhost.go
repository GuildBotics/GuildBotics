package memberruns

import (
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/runner/ci"
)

// BranvilHost is Host as Branvil's host that places member runs with Hub,
// on the Hub's machine and on runners: CI and member runs share each
// machine's memory.
type BranvilHost struct {
	branvil.Host
	Hub     *Hub
	Machine Machine
}

func (b BranvilHost) MemberUsage(runner string, machine *ci.Machine) branvil.MemberUsage {
	return b.Hub.Usage(runner, machine)
}

func (b BranvilHost) MemberWorkWaiting() bool               { return b.Hub.Waiting() }
func (b BranvilHost) MemberSubjects(runner string) []string { return b.Hub.Subjects(runner) }
func (b BranvilHost) MemberSubjectClosed(subject string)    { b.Hub.CloseSubject(subject) }
func (b BranvilHost) MemberRunnerDeleted(runner string, workspaces []string) {
	b.Hub.ForgetRunner(runner, workspaces)
	if err := environment.ForgetMachine(b.Machine.Data, b.Machine.Package, runner); err != nil {
		b.Hub.log.Warn("cannot forget the AI CLI tools chosen for a deleted runner", "runner", runner, "error", err)
	}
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

func (b BranvilHost) MemberSamples(runner string, cpus uint8, memory uint32) ([]branvil.RunSample, error) {
	roots, err := registeredWorkspaces(b.Machine.Data)
	if err != nil {
		return nil, err
	}
	var samples []branvil.RunSample
	for _, root := range roots {
		records, err := observability.OpenRunStore(root).Records()
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			raw := record.Attributes["resources"]
			if record.Status != observability.Succeeded || record.FinishedAt == nil || raw == "" {
				continue
			}
			var res sampling.Resources
			if err := base.DecodeJSON([]byte(raw), &res); err != nil {
				return nil, err
			}
			if res.Runner != runner || res.CPUs != cpus || res.MemoryMiB != memory {
				continue
			}
			end, err := base.ParseRFC3339(*record.FinishedAt)
			if err != nil {
				return nil, err
			}
			samples = append(samples, branvil.RunSample{Finished: end, Usage: res.Usage})
		}
	}
	return samples, nil
}
