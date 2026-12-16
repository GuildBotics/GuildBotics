package branvil

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
	runnerhost "guildbotics/go/internal/runner/host"
)

// MemberRunCapacity is what the machines that take member runs offer now:
// the Hub's own machine and the enrolled runners on other machines.
type MemberRunCapacity struct {
	HubEnabled bool
	// HubMachine is the Hub's machine, nil when it takes no member runs or
	// its capacity is unknown.
	HubMachine *ci.Machine
	Remote     []RemoteMemberCapacity
	// Limits are the Hub runner's job resources.
	Limits ci.JobLimits
	// CI is the Hub runner's running CI and the next job it can claim.
	CI CIAdmission
}

// RemoteMemberCapacity is a runner on another machine that takes member
// runs.
type RemoteMemberCapacity struct {
	Online bool
	Name   string
	// Total is nil for an enabled runner with no machine report yet: its
	// capacity is unknown.
	Total *ci.Usage
	// Ready is set when the runner can take a member run now.
	Ready *RemoteMemberReady
}

// RemoteMemberReady is a runner ready for member runs: its last report,
// its job resources and its CI.
type RemoteMemberReady struct {
	Report ci.RunnerReport
	Limits ci.JobLimits
	CI     CIAdmission
}

// CIAdmission is a machine's running CI allocations and when the next job
// it can actually claim was queued (nil for none).
type CIAdmission struct {
	Usage    ci.Usage
	QueuedAt *time.Time
}

// AllowsMember is whether a member run waiting since waitingSince may take
// a slot before the waiting CI job: with more than one slot, CI and member
// runs each keep one slot when the other holds none, and otherwise the
// one that waited longer goes first.
func (c CIAdmission) AllowsMember(maxJobs uint32, memberSlots uint64, waitingSince time.Time) bool {
	if c.QueuedAt == nil {
		return true
	}
	if maxJobs <= 1 {
		return false
	}
	switch ciIdle, membersIdle := c.Usage.Slots == 0, memberSlots == 0; {
	case !ciIdle && membersIdle:
		return true
	case ciIdle && !membersIdle:
		return false
	}
	return waitingSince.Before(*c.QueuedAt)
}

// MemberRunnerRouteKind is a runner's member-run request the host answers.
type MemberRunnerRouteKind int

const (
	// MemberRunnerPreparation asks what to prepare for member runs.
	MemberRunnerPreparation MemberRunnerRouteKind = iota
	// MemberRunnerPackage downloads the Python package member runs boot.
	MemberRunnerPackage
	// MemberRunnerStream opens a claimed run's relay (a WebSocket).
	MemberRunnerStream
	// MemberRunnerHeartbeat renews a claimed run's lease.
	MemberRunnerHeartbeat
)

// MemberRunnerRoute is a runner's request under `/runner/member-runs/`:
// Enabled is whether member runs are on for the runner (Preparation), ID
// the claimed run (Stream, Heartbeat).
type MemberRunnerRoute struct {
	Kind    MemberRunnerRouteKind
	Enabled bool
	ID      string
}

// MemberRunHost is a host that places member runs on the Hub's machine and
// on runners: CI and member runs share each machine's slots. A host that is
// not one places none.
type MemberRunHost interface {
	// MemberUsage is what the member runs placed on runner hold.
	MemberUsage(runner string) ci.Usage
	// MemberWorkWaiting is whether a member run waits for a machine.
	MemberWorkWaiting() bool
	// MemberSubjects are the work items (ticket and pull request URLs)
	// whose checkouts runner, or the Hub, keeps for later runs.
	MemberSubjects(runner string) []string
	// MemberSubjectClosed lets the checkouts of a closed subject go.
	MemberSubjectClosed(subject string)
	// MemberRunnerDeleted forgets runner's checkouts, whose records are
	// under workspaces.
	MemberRunnerDeleted(runner string, workspaces []string)
	// PlaceHubMemberRun places a waiting run on the Hub's machine, as its
	// own runner polls: true when one was placed.
	PlaceHubMemberRun(capacity *MemberRunCapacity) bool
	// MemberRunsForRunner is a runner's member work (nil when it reports no
	// member runs): a claimed run, or the checkouts it keeps. capacity is
	// nil when the runner may take no run now.
	MemberRunsForRunner(runner string, report *ci.RunnerReport, capacity *MemberRunCapacity) *ci.ClaimedWork
	// MemberRunnerRequest answers runner's route.
	MemberRunnerRequest(w http.ResponseWriter, r *http.Request, runner string, route MemberRunnerRoute)
}

// memberRuns is the host's member-run placement, nil when it places none.
func (a *App) memberRuns() MemberRunHost {
	runs, _ := a.host.(MemberRunHost)
	return runs
}

// MemberRunsEnabled is whether the Hub's runner or a runner on another
// machine takes member runs.
func (a *App) MemberRunsEnabled() bool {
	return a.ci == nil || a.ci.settings.MemberRunsEnabled(cifile.AutoRunner) || a.ci.settings.RemoteMemberRunsEnabled()
}

// MemberRunCapacity is what the machines offer member runs now, as the Hub
// places a waiting run itself, with the machine admission held: release
// lets it go.
func (a *App) MemberRunCapacity() (*MemberRunCapacity, func(), error) {
	a.ci.admission.Lock()
	var capacity *MemberRunCapacity
	err := a.Store.Read(func(r *store.Reader) (err error) {
		capacity, err = a.memberRunCapacity(r, false)
		return err
	})
	if err != nil {
		a.ci.admission.Unlock()
		return nil, nil, err
	}
	return capacity, sync.OnceFunc(a.ci.admission.Unlock), nil
}

// MemberRunnerRegistry is the names of the runner members, with the
// machine admission held: release lets it go.
func (a *App) MemberRunnerRegistry() (map[string]bool, func(), error) {
	a.ci.admission.Lock()
	registered := map[string]bool{}
	err := a.Store.Read(func(r *store.Reader) error {
		members, err := store.PrefixAll[Member](r, store.Members, nil)
		for _, m := range members {
			if m.Kind == MemberRunner {
				registered[m.Name] = true
			}
		}
		return err
	})
	if err != nil {
		a.ci.admission.Unlock()
		return nil, nil, err
	}
	return registered, sync.OnceFunc(a.ci.admission.Unlock), nil
}

// ItemOf is the repository path and the item of one of this service's kind
// URLs (tickets or pulls); false for any other URL.
func (a *App) ItemOf(url, kind string) (repo, item string, ok bool) {
	return parseItemURL(a.BaseURL, url, kind)
}

// MemberSubjectClosed is whether the ticket or pull request at url is
// closed (a pull request also when merged); false for any other URL and
// when it cannot be read.
func (a *App) MemberSubjectClosed(ctx context.Context, url string) bool {
	owner, err := a.readOwner()
	if err != nil {
		return false
	}
	c := &caller{member: owner}
	if repo, key, ok := a.ItemOf(url, "tickets"); ok {
		ticket, err := a.getTicket(c, repo, key)
		return err == nil && ticket.State == "closed"
	}
	if repo, item, ok := a.ItemOf(url, "pulls"); ok {
		number, err := strconv.ParseUint(item, 10, 64)
		if err != nil {
			return false
		}
		pull, err := a.getPull(ctx, c, repo, number)
		return err == nil && (pull.State == "closed" || pull.Merged)
	}
	return false
}

// memberRunCapacity is what the machines offer member runs; pollingHub is
// whether the Hub's own runner asks, with its fresh report. The machine
// admission is held.
func (a *App) memberRunCapacity(r *store.Reader, pollingHub bool) (*MemberRunCapacity, error) {
	settings := a.ci.settings
	reports := a.ci.reports()
	absent, lease := a.ci.absent(), ci.MemberLeaseSecs*time.Second
	queue, err := ReadClaimQueue(r)
	if err != nil {
		return nil, err
	}
	at := now()
	host := a.memberRuns()
	admission := func(name string, limits ci.JobLimits, seen *runnerSeen, report *ci.RunnerReport) (CIAdmission, error) {
		out := CIAdmission{Usage: queue.UsageByRunner(name)}
		var memberUsage ci.Usage
		if host != nil {
			memberUsage = host.MemberUsage(name)
		}
		if seen == nil || a.Stopping() || !settings.CIEnabled(name) || !acceptsWork(report, limits, memberUsage) {
			return out, nil
		}
		runner, err := a.claimRunner(name, report, limits, seen.seen, memberUsage)
		if err != nil {
			return out, err
		}
		next, err := queue.NextJob(r, runner, at, func() ([]ClaimRunner, error) { return a.onlineAlternatives(r, name) })
		if err != nil || next == nil {
			return out, err
		}
		queued, err := base.ParseRFC3339(next.CreatedAt)
		if err != nil {
			return out, errInternal(err)
		}
		out.QueuedAt = &queued
		return out, nil
	}
	capacity := &MemberRunCapacity{Remote: []RemoteMemberCapacity{}}
	for _, runner := range settings.RemoteMemberRunLimits() {
		var member Member
		found, err := r.Get(store.Members, memberKey(runner.Runner), &member)
		if err != nil {
			return nil, err
		}
		if !found || member.Kind != MemberRunner {
			continue
		}
		remote := RemoteMemberCapacity{Name: member.Name}
		if seen, ok := reports[fold(runner.Runner)]; ok && seen.online(absent) {
			remote.Online = seen.online(lease)
			if machine := seen.report.Machine; machine != nil {
				total := ci.Capacity(machine, runner.Limits)
				remote.Total = &total
			}
			report := &seen.report
			if remote.Online && report.Accept && report.CanRun() && report.Machine != nil &&
				report.MemberRuns != nil && len(report.MemberRuns.Snapshots) > 0 {
				admitted, err := admission(member.Name, runner.Limits, &seen, report)
				if err != nil {
					return nil, err
				}
				remote.Ready = &RemoteMemberReady{Report: *report, Limits: runner.Limits, CI: admitted}
			}
		}
		capacity.Remote = append(capacity.Remote, remote)
	}
	capacity.Limits, _ = settings.RunnerLimits(HubRunnerName)
	var hubSeen *runnerSeen
	if seen, ok := reports[HubRunnerName]; ok && seen.online(absent) {
		var member Member
		found, err := r.Get(store.Members, memberKey(HubRunnerName), &member)
		if err != nil {
			return nil, err
		}
		if found && member.Kind == MemberRunner {
			hubSeen = &seen
		}
	}
	capacity.HubEnabled = settings.MemberRunsEnabled(HubRunnerName)
	if capacity.HubEnabled {
		if !pollingHub {
			capacity.HubMachine = runnerhost.SampleMachine(nil)
		} else if hubSeen != nil {
			capacity.HubMachine = hubSeen.report.Machine
		}
	}
	var hubReport *ci.RunnerReport
	if hubSeen != nil {
		report := hubSeen.report
		if !pollingHub {
			// Placement on the Hub has a fresh sample and knows the active
			// leases. The last poll's slot count may be stale.
			report.RunningJobs = 0
			report.Machine = capacity.HubMachine
		}
		hubReport = &report
	}
	if !capacity.HubEnabled {
		hubSeen = nil
	}
	capacity.CI, err = admission(HubRunnerName, capacity.Limits, hubSeen, hubReport)
	return capacity, err
}

// memberRunWork is the member-run part of runner's claim, given whether it
// accepts work: hubPlaced when a waiting run went to the Hub's machine as
// its own runner polls (answered 204); else a Member work answers the
// claim, and an Idle one gives the checkouts to keep (nil when the runner
// reports no member runs).
func (a *App) memberRunWork(ctx context.Context, runner string, report *ci.RunnerReport, accept bool) (work *ci.ClaimedWork, hubPlaced bool, err error) {
	host := a.memberRuns()
	if host == nil {
		return nil, false, nil
	}
	if report.MemberRuns != nil {
		for _, subject := range host.MemberSubjects(runner) {
			if a.MemberSubjectClosed(ctx, subject) {
				host.MemberSubjectClosed(subject)
			}
		}
	}
	hub := fold(runner) == HubRunnerName
	var capacity *MemberRunCapacity
	if accept && a.ci.settings.MemberRunsEnabled(runner) && !a.Stopping() && (hub || report.MemberRuns != nil) && host.MemberWorkWaiting() {
		if err := a.Store.Read(func(r *store.Reader) (err error) {
			capacity, err = a.memberRunCapacity(r, hub)
			return err
		}); err != nil {
			return nil, false, err
		}
	}
	if hub && capacity != nil && host.PlaceHubMemberRun(capacity) {
		return nil, true, nil
	}
	if report.MemberRuns == nil {
		return nil, false, nil
	}
	if hub {
		capacity = nil
	}
	return host.MemberRunsForRunner(runner, report, capacity), false, nil
}

// deleteRunnerAndMemberRuns deletes the runner member name in the machine
// admission, so no claim places a run on it meanwhile, and has the host
// forget the member runs' records of it under the execution roots.
func (a *App) deleteRunnerAndMemberRuns(name string) error {
	a.ci.admission.Lock()
	defer a.ci.admission.Unlock()
	if err := a.DeleteRunner(name); err != nil {
		return err
	}
	if host := a.memberRuns(); host != nil {
		workspaces, err := a.ExecutionRoots()
		if err != nil {
			a.ci.log.Warn("cannot read workspaces for runner deletion", "error", err)
			workspaces = nil
		}
		host.MemberRunnerDeleted(name, workspaces)
	}
	return nil
}

// memberRunnerRoutes are a runner's member-run requests, which the host
// answers: only with a runner's Bearer token.
func (a *App) memberRunnerRoutes() []Route {
	route := func(kind MemberRunnerRouteKind) func(*request, http.ResponseWriter) {
		return func(r *request, w http.ResponseWriter) {
			c, err := a.memberRunnerCaller(r)
			if err != nil {
				writeError(w, err)
				return
			}
			enabled := a.ci.settings.MemberRunsEnabled(c.name())
			if kind == MemberRunnerPackage && !enabled {
				writeError(w, errForbidden("Member runs are disabled on this runner."))
				return
			}
			host := a.memberRuns()
			if host == nil {
				// A host that places no member runs has none for a runner.
				writeError(w, errNotFound("No such endpoint."))
				return
			}
			host.MemberRunnerRequest(w, r.Request, c.name(), MemberRunnerRoute{Kind: kind, Enabled: enabled, ID: r.path("id")})
		}
	}
	bearer := loopbackauth.RunnerBearer
	return []Route{
		{"GET", "/runner/member-runs/preparation", bearer, route(MemberRunnerPreparation)},
		{"GET", "/runner/member-runs/package", bearer, route(MemberRunnerPackage)},
		{"GET", "/runner/member-runs/{id}/stream", bearer, route(MemberRunnerStream)},
		{"POST", "/runner/member-runs/{id}/heartbeat", bearer, route(MemberRunnerHeartbeat)},
	}
}
