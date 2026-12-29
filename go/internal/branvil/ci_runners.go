package branvil

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The CI service's runners: their presence (on the monotonic clock), their
// settings, the periodic sweep, the stop, and the runner diagnostics.

func (s *ciService) absent() time.Duration {
	return time.Duration(s.config.RunnerAbsentSecs) * time.Second
}

// reports is a copy of what the runners last reported.
func (s *ciService) reports() map[string]runnerSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]runnerSeen, len(s.runners))
	for k, v := range s.runners {
		copy := *v
		if m := copy.report.Machine; m != nil && m.Disk != nil && (time.Since(v.seen) > ramReportMaxAge || !validDisk(m.Disk)) {
			machine := *m
			machine.Disk = nil
			copy.report.Machine = &machine
		}
		out[k] = copy
	}
	return out
}

func (s *ciService) hasDisabledReport() bool {
	for _, seen := range s.reports() {
		if seen.report.CanRun() && !s.settings.CIEnabled(seen.name) {
			return true
		}
	}
	return false
}

// awaitingRunnerReports are the runner members with CI on that have not
// reported this build yet: the supervised runner is registered by its first
// start, which can follow the first sweep on a fresh Hub.
func (a *App) awaitingRunnerReports(r *store.Reader, reports map[string]runnerSeen) ([]string, error) {
	members, err := store.PrefixAll[Member](r, store.Members, nil)
	if err != nil {
		return nil, err
	}
	settings := a.ci.settings
	var pending []string
	for _, m := range members {
		seen, ok := reports[fold(m.Name)]
		if m.Kind == MemberRunner && settings.CIEnabled(m.Name) && (!ok || !seen.report.MatchesHubVersion()) {
			pending = append(pending, m.Name)
		}
	}
	hub := HubRunnerName
	if settings.CIEnabled(hub) && !slices.ContainsFunc(members, func(m Member) bool { return fold(m.Name) == hub }) {
		pending = append(pending, hub)
	}
	return pending, nil
}

func (a *App) failDisabledAttempts(startupGrace bool) error {
	if !a.ci.hasDisabledReport() || a.Stopping() {
		return nil
	}
	a.ci.runnerSettings.Lock()
	defer a.ci.runnerSettings.Unlock()
	settings := a.ci.settings
	changed, err := write(a.Store, func(w *store.Writer) ([][2]string, error) {
		if a.Stopping() {
			return nil, nil
		}
		reports := a.ci.reports()
		var pending []string
		if startupGrace {
			var err error
			if pending, err = a.awaitingRunnerReports(&w.Reader, reports); err != nil {
				return nil, err
			}
		}
		type candidate struct {
			seen    runnerSeen
			limits  ci.JobLimits
			enabled bool
		}
		capable, err := a.capableReports(&w.Reader, sortedReports(reports))
		if err != nil {
			return nil, err
		}
		var runners []candidate
		allEnabled := true
		for _, seen := range capable {
			limits, _ := settings.RunnerLimits(seen.name)
			enabled := settings.CIEnabled(seen.name)
			allEnabled = allEnabled && enabled
			runners = append(runners, candidate{seen, limits, enabled})
		}
		if allEnabled {
			return nil, nil
		}
		return FailUnavailableAttempts(w, now(), func(at *Attempt) (*Unavailable, error) {
			if slices.ContainsFunc(pending, at.AllowsRunner) || len(a.awaitedRunners(at, reports)) > 0 {
				return nil, nil
			}
			var disabled []string
			for _, c := range runners {
				fits, err := FitsRunner(&w.Reader, at, c.seen.name, c.seen.report.Images, c.limits, c.seen.report.Machine)
				if err != nil {
					return nil, err
				}
				if fits {
					if c.enabled {
						// A known but disconnected enabled runner gets the
						// normal absence timeout.
						return nil, nil
					}
					disabled = append(disabled, c.seen.name)
				}
			}
			if len(disabled) == 0 {
				return nil, nil
			}
			return &Unavailable{Disabled: true, Runners: disabled,
				Details: strings.ReplaceAll(ciMessage("runners_disabled"), "{{names}}", strings.Join(disabled, ", "))}, nil
		})
	})
	if err != nil {
		return err
	}
	a.publishChecks(changed)
	return nil
}

// sortedReports are reports in the order of their keys.
func sortedReports(reports map[string]runnerSeen) []runnerSeen {
	var out []runnerSeen
	for _, k := range slices.Sorted(maps.Keys(reports)) {
		out = append(out, reports[k])
	}
	return out
}

// SweepCI is one pass of the periodic work: expired leases and runner
// reports, queued work nobody takes, and waiting runs.
func (a *App) SweepCI(ctx context.Context) error {
	absentSecs := a.ci.config.RunnerAbsentSecs
	absent := a.ci.absent()
	// The disabled and absence paths must agree when a sweep straddles
	// startup expiry.
	startupGrace := time.Since(a.ci.started) < absent
	at := now()
	changed, err := write(a.Store, func(w *store.Writer) ([][2]string, error) { return Expire(w, at) })
	if err != nil {
		return err
	}
	a.publishChecks(changed)
	if err := a.loadNativeImages(); err != nil {
		return err
	}
	if err := a.failDisabledAttempts(startupGrace); err != nil {
		return err
	}
	a.ci.mu.Lock()
	for _, seen := range a.ci.runners {
		seen.markAbsent(a.ci.log, absent)
	}
	a.ci.mu.Unlock()
	// One view of the reports for everything below: a runner that comes back
	// meanwhile must not count as back for one decision and gone for another.
	reports := a.ci.reports()
	lastContact, lastText := a.ci.started, ""
	for _, seen := range reports {
		if seen.seen.After(lastContact) {
			lastContact = seen.seen
		}
		lastText = max(lastText, seen.lastSeenAt)
	}
	if !startupGrace && time.Since(lastContact) >= absent {
		if lastText == "" {
			lastText = "none since GuildBotics started"
		}
		details := fmt.Sprintf("No CI runner has contacted the server for %d s (last contact: %s). Start `guildbotics runner`", absentSecs, lastText)
		at := now()
		before := Earlier(at, absentSecs)
		changed, err := write(a.Store, func(w *store.Writer) ([][2]string, error) {
			return FailUnavailable(w, before, at, func(x *Attempt) *string {
				if len(a.awaitedRunners(x, reports)) > 0 {
					return nil
				}
				return ptr(fmt.Sprintf("%s; missing %s", details, imageText(&x.Job)))
			})
		})
		if err != nil {
			return err
		}
		a.publishChecks(changed)
	}
	if !startupGrace {
		var live []runnerSeen
		var available []ci.Image
		for _, seen := range sortedReports(reports) {
			if seen.online(absent) {
				live = append(live, seen)
				if seen.report.CanRun() && a.ci.settings.CIEnabled(seen.name) {
					available = append(available, seen.report.Images...)
				}
			}
		}
		available, err := cifile.CurrentImages(string(a.Layout), available)
		if err != nil {
			return errInternal(err)
		}
		at := now()
		before := Earlier(at, absentSecs)
		changed, err := write(a.Store, func(w *store.Writer) ([][2]string, error) {
			return FailUnavailable(w, before, at, func(x *Attempt) *string {
				if slices.ContainsFunc(available, x.matchesImage) ||
					len(a.awaitedRunners(x, reports)) > 0 {
					return nil
				}
				var reasons []string
				for _, r := range live {
					detail := "runner version or executor unavailable"
					missingIsolation := x.Job.OS == ci.Windows && x.Network && slices.ContainsFunc(r.report.Images, func(i ci.Image) bool { return i.Runs(&x.Job) && !i.PublicNetwork })
					if r.report.CanRun() && !missingIsolation {
						detail = "image not cached"
						if r.report.ExecutorDetail != nil {
							detail += " (" + *r.report.ExecutorDetail + ")"
						}
					} else if r.report.ExecutorDetail != nil {
						detail = *r.report.ExecutorDetail
					}
					reasons = append(reasons, fmt.Sprintf("runner %s (CPU %s): %s", r.name, r.report.Architecture, detail))
				}
				details := fmt.Sprintf("No ready CI runner can execute %s: %s. Check runner diagnostics for executor/synchronization failures",
					imageText(&x.Job), strings.Join(reasons, "; "))
				if x.Job.OS != "" {
					return &details
				}
				return ptr(fmt.Sprintf("%s. Register this CPU's archive under Settings → Agent execution environment or `guildbotics environment image load --ci`, or for registry images run `guildbotics runner pull %s` on that runner",
					details, x.Job.Image))
			})
		})
		if err != nil {
			return err
		}
		a.publishChecks(changed)
	}
	a.admitWaiting(ctx)
	return nil
}

// Stopping is whether the service is stopping (StopCI): it gives out no
// job.
func (a *App) Stopping() bool { return a.ci.stopping.Load() != nil }

// StopCI is the first part of a stop (SIGTERM, an update): it gives out no
// more jobs and waits for running checks, at most `ci.stop_wait_secs`. The
// checks still running then are interrupted and queued again in their
// place, ahead of the jobs queued meanwhile (which run after the next
// start); it returns how many. A ctx that ends (SIGINT) ends the wait at
// once.
func (a *App) StopCI(ctx context.Context) (int, error) {
	wait := a.ci.config.StopWaitSecs
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	until := Later(now(), wait)
	a.ci.stopping.CompareAndSwap(nil, &until)
	// The first count is a write, so it comes after every claim that did
	// not see the service stopping; no claim succeeds after it.
	ended := a.ci.endedSignal()
	running, err := write(a.Store, func(w *store.Writer) (int, error) {
		_, running, _, err := Counts(&w.Reader)
		return running, err
	})
	if err != nil {
		return 0, err
	}
	told := 0
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for running > 0 {
		if !time.Now().Before(deadline) {
			why := fmt.Sprintf("GuildBotics stopped (an update or a restart) before it finished, %d s after it stopped giving out jobs", wait)
			at := now()
			changed, err := write(a.Store, func(w *store.Writer) ([][2]string, error) { return InterruptRunning(w, nil, why, at) })
			if err != nil {
				return 0, err
			}
			a.publishChecks(changed)
			return len(changed), nil
		}
		if running != told {
			a.ci.log.Info(fmt.Sprintf("stopping: waiting for %d running CI job(s) to finish, at most %d s after the stop began; new jobs wait for the next start", running, wait))
			told = running
		}
		select {
		case <-ended:
		case <-timer.C:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		ended = a.ci.endedSignal()
		running, err = read(a.Store, func(r *store.Reader) (int, error) {
			_, running, _, err := Counts(r)
			return running, err
		})
		if err != nil {
			return 0, err
		}
	}
	return 0, nil
}

// runnerStopped keeps the last report after the supervisor stops the local
// runner.
func (a *App) runnerStopped(name string) {
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	if seen := a.ci.runners[fold(name)]; seen != nil {
		seen.markAbsent(a.ci.log, a.ci.absent())
		seen.disconnected = true
	}
}

// runnerMember is the runner member name.
func runnerMember(r *store.Reader, name string) (*Member, error) {
	var m Member
	found, err := r.Get(store.Members, memberKey(name), &m)
	if err != nil {
		return nil, err
	}
	if !found || m.Kind != MemberRunner {
		return nil, errNotFound("Runner member not found.")
	}
	return &m, nil
}

// settingsError is a settings failure as the API's error.
func settingsError(err error) error {
	e, ok := err.(*cifile.Error)
	if !ok {
		return err
	}
	switch e.Kind {
	case cifile.Invalid:
		return errInvalid("%s", e.Message)
	case cifile.Conflict:
		return errConflict("%s", e.Message)
	}
	return errInternal(e.Message)
}

// SetRunnerLimits saves the job resources of the runner member name. A
// caller runs it to its end (Finish), as DeleteRunner.
func (a *App) SetRunnerLimits(name string, limits ci.JobLimits) error {
	a.ci.runnerSettings.Lock()
	defer a.ci.runnerSettings.Unlock()
	member, err := read(a.Store, func(r *store.Reader) (*Member, error) { return runnerMember(r, name) })
	if err != nil {
		return err
	}
	if err := a.ci.settings.SetLimits(member.Name, limits); err != nil {
		return settingsError(err)
	}
	a.ci.notifySweep()
	return nil
}

// SetRunnerCI turns CI on or off for the runner member name.
func (a *App) SetRunnerCI(name string, enabled bool) error {
	a.ci.runnerSettings.Lock()
	defer a.ci.runnerSettings.Unlock()
	member, err := read(a.Store, func(r *store.Reader) (*Member, error) { return runnerMember(r, name) })
	if err != nil {
		return err
	}
	if err := a.ci.settings.SetCIEnabled(member.Name, enabled); err != nil {
		return settingsError(err)
	}
	if !enabled {
		// Let claims that passed the gate before the switch committed finish
		// their transactions before reporting how many attempts are draining.
		if err := a.Store.Write(func(*store.Writer) error { return nil }); err != nil {
			return err
		}
	}
	a.ci.notifySweep()
	return nil
}

// SetRunnerMemberRuns turns member runs on or off for the runner name.
func (a *App) SetRunnerMemberRuns(name string, enabled bool) error {
	a.ci.runnerSettings.Lock()
	defer a.ci.runnerSettings.Unlock()
	if fold(name) != HubRunnerName {
		if _, err := read(a.Store, func(r *store.Reader) (*Member, error) { return runnerMember(r, name) }); err != nil {
			return err
		}
	}
	if err := a.ci.settings.SetMemberRunsEnabled(name, enabled); err != nil {
		return settingsError(err)
	}
	a.ci.notifySweep()
	return nil
}

// DeleteRunner deletes the runner member name that has stopped: its tokens,
// its record (and so its row in the runner list), and its own job resources
// in `config.toml`. Attempts and checks keep the name they recorded. A
// runner that reported within `runner_absent_secs` or holds an attempt is
// refused, so no running attempt loses its runner; a claim checks the
// member in its write, so none is given out after the deletion either. A
// caller runs it to its end (Finish): stopped between the file and the
// record, it would leave the runner without its resources.
func (a *App) DeleteRunner(name string) error {
	a.ci.runnerSettings.Lock()
	defer a.ci.runnerSettings.Unlock()
	if err := a.Store.Read(func(r *store.Reader) error { return a.deletableRunner(r, name) }); err != nil {
		return err
	}
	err := a.ci.settings.RemoveLimits(name, func() error {
		return a.Store.Write(func(w *store.Writer) error {
			if err := a.deletableRunner(&w.Reader, name); err != nil {
				return err
			}
			if err := revokeAll(w, name, nil); err != nil {
				return err
			}
			if _, err := w.Del(store.Members, memberKey(name)); err != nil {
				return err
			}
			_, err := w.Del(store.Avatars, memberKey(name))
			return err
		})
	})
	if err != nil {
		return settingsError(err)
	}
	a.ci.mu.Lock()
	delete(a.ci.runners, fold(name))
	delete(a.ci.native, fold(name))
	a.ci.mu.Unlock()
	a.ci.notifySweep()
	return nil
}

func (a *App) deletableRunner(r *store.Reader, name string) error {
	if _, err := runnerMember(r, name); err != nil {
		return err
	}
	if fold(name) == HubRunnerName {
		return errConflictCode("runner_builtin", "%s", ciMessage("runner_builtin"))
	}
	key := fold(name)
	if seen, ok := a.ci.reports()[key]; ok && seen.online(a.ci.absent()) {
		return errConflictCode("runner_online", "%s reported in the last %d s; stop it on its machine first.",
			name, a.ci.config.RunnerAbsentSecs)
	}
	running, err := RunningByRunner(r)
	if err != nil {
		return err
	}
	if _, ok := running[key]; ok {
		return errConflictCode("runner_holds_attempts",
			"%s holds attempts; stop it and let them finish or be queued again first.", name)
	}
	return nil
}

// capableReports are the reports of runner members that can run this
// build's jobs, with only the images the Hub's catalog still has.
func (a *App) capableReports(r *store.Reader, reports []runnerSeen) ([]runnerSeen, error) {
	var out []runnerSeen
	for _, seen := range reports {
		if !seen.report.CanRun() {
			continue
		}
		var m Member
		found, err := r.Get(store.Members, memberKey(seen.name), &m)
		if err != nil {
			return nil, err
		}
		if !found || m.Kind != MemberRunner {
			continue
		}
		if seen.report.Images, err = cifile.CurrentImages(string(a.Layout), seen.report.Images); err != nil {
			return nil, errInternal(err)
		}
		out = append(out, seen)
	}
	return out, nil
}

func (a *App) reportedRunners(r *store.Reader) ([]runnerSeen, error) {
	return a.capableReports(r, sortedReports(a.ci.reports()))
}

// claimRunner is runner name asking for work with report.
func (a *App) claimRunner(name string, report *ci.RunnerReport, limits ci.JobLimits, seen time.Time, memberUsage MemberUsage) (*ClaimRunner, error) {
	images, err := cifile.CurrentImages(string(a.Layout), report.Images)
	if err != nil {
		return nil, errInternal(err)
	}
	return &ClaimRunner{Name: name, Images: images, Limits: limits, Machine: report.Machine, HasFreeSlot: true,
		RAMFresh: time.Since(seen) <= ramReportMaxAge, CacheGroups: report.CacheGroups,
		RAMUnsupportedImages: report.RAMUnsupportedImages, MemberUsage: memberUsage}, nil
}

// onlineAlternatives are the other runners that take CI now.
func (a *App) onlineAlternatives(r *store.Reader, runner string) ([]ClaimRunner, error) {
	reported, err := a.reportedRunners(r)
	if err != nil {
		return nil, err
	}
	own := fold(runner)
	var out []ClaimRunner
	for _, seen := range reported {
		limits, _ := a.ci.settings.RunnerLimits(seen.name)
		if seen.diskPaused || fold(seen.name) == own || !seen.online(a.ci.absent()) || !seen.report.Accept || !a.ci.settings.CIEnabled(seen.name) {
			continue
		}
		out = append(out, ClaimRunner{Name: seen.name, Images: seen.report.Images, Limits: limits,
			Machine: seen.report.Machine, HasFreeSlot: seen.report.RunningJobs < uint64(limits.MaxJobs),
			RAMFresh: time.Since(seen.seen) <= ramReportMaxAge, CacheGroups: seen.report.CacheGroups,
			RAMUnsupportedImages: seen.report.RAMUnsupportedImages})
	}
	return out, nil
}

// imageText names job's image, and its OS unless that is Linux.
func imageText(job *ci.JobDef) string {
	return strings.TrimSpace(job.OS + " image " + job.Image)
}

// matchingRunners are the enabled runners that can run this attempt.
func (a *App) matchingRunners(r *store.Reader, at *Attempt) ([]string, error) {
	reported, err := a.reportedRunners(r)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, seen := range reported {
		if a.ci.settings.CIEnabled(seen.name) && slices.ContainsFunc(seen.report.Images, at.matchesImage) {
			out = append(out, seen.name)
		}
	}
	return out, nil
}

// registeredRunner tells of a runner member whether its machine still has
// the runner role; only machines that joined the host have one to lose.
func (a *App) registeredRunner() func(name string) bool {
	var approved map[string]string
	if a.host != nil {
		approved = a.host.MachineRunners()
	}
	return func(name string) bool {
		if approved == nil || !strings.HasPrefix(name, "runner-") || len(name) != len("runner-")+32 {
			return true
		}
		_, ok := approved[name]
		return ok
	}
}

// nativeRunner is a runner and its member's NativeImages.
type nativeRunner struct {
	name   string
	images []ci.Image
}

// loadNativeImages reads once what the runners had before the service
// started.
func (a *App) loadNativeImages() error {
	a.ci.mu.Lock()
	loaded := a.ci.nativeLoaded
	a.ci.mu.Unlock()
	if loaded {
		return nil
	}
	members, err := read(a.Store, func(r *store.Reader) ([]Member, error) {
		return store.PrefixAll[Member](r, store.Members, nil)
	})
	if err != nil {
		return err
	}
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	for _, m := range members {
		// A report that came meanwhile knows better.
		if _, reported := a.ci.native[fold(m.Name)]; !reported && len(m.NativeImages) > 0 {
			a.ci.native[fold(m.Name)] = nativeRunner{m.Name, m.NativeImages}
		}
	}
	a.ci.nativeLoaded = true
	return nil
}

// keepNativeImages records the images of its machine's own OS that runner
// name reports, when they changed. Only a ready executor can tell that the
// runner lacks one.
func (a *App) keepNativeImages(name string, report *ci.RunnerReport) error {
	if !report.CanRun() {
		return nil
	}
	images := slices.DeleteFunc(slices.Clone(report.Images), func(i ci.Image) bool { return i.OS == "" })
	a.ci.mu.Lock()
	known, ok := a.ci.native[fold(name)]
	a.ci.mu.Unlock()
	if ok && slices.Equal(known.images, images) {
		return nil
	}
	found := false
	if err := a.Store.Write(func(w *store.Writer) (err error) {
		var m Member
		found, err = w.Get(store.Members, memberKey(name), &m)
		if err != nil || !found || slices.Equal(m.NativeImages, images) {
			return err
		}
		m.NativeImages = images
		return w.Put(store.Members, memberKey(name), m)
	}); err != nil || !found {
		return err
	}
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	a.ci.native[fold(name)] = nativeRunner{name, images}
	return nil
}

// awaitedRunners are the runners a queued attempt waits for, however long it
// takes, as reports tell: a job that is not for Linux runs only on the
// machines that have its image, so while they are disconnected, or are
// updating to this build, it waits instead of failing. One that is back has
// as long as a silent runner to become ready. None while a ready one has the
// image. A runner whose CI is off or that is no longer registered is not
// waited for.
func (a *App) awaitedRunners(at *Attempt, reports map[string]runnerSeen) []string {
	if at.Status != "queued" || at.Job.OS == "" || !canFailWithoutRunner(at) {
		return nil
	}
	if reports == nil {
		reports = a.ci.reports()
	}
	a.ci.mu.Lock()
	known := maps.Clone(a.ci.native)
	a.ci.mu.Unlock()
	registered, absent := a.registeredRunner(), a.ci.absent()
	var awaited []string
	for _, key := range slices.Sorted(maps.Keys(known)) {
		name := known[key].name
		if !slices.ContainsFunc(known[key].images, at.matchesImage) || !registered(name) ||
			!a.ci.settings.CIEnabled(name) || !at.AllowsRunner(name) {
			continue
		}
		if seen, ok := reports[key]; ok && seen.online(absent) && seen.report.MatchesHubVersion() {
			if seen.report.CanRun() {
				return nil
			}
			if time.Since(seen.connected) > absent {
				continue
			}
		}
		awaited = append(awaited, name)
	}
	return awaited
}

// retryWait is why a queued retry waits for a runner.
func (a *App) retryWait(at *Attempt) *RetryWait {
	if at.Status != "queued" || at.RetryDecision == nil {
		return nil
	}
	retry := at.RetryDecision
	if name := retry.Selection.Runner; name != nil {
		seen, ok := a.ci.reports()[fold(*name)]
		switch {
		case !ok || !seen.online(a.ci.absent()):
			return &RetryWait{Reason: RetryWaitOffline}
		case !seen.report.CanRun():
			return &RetryWait{Reason: RetryWaitUnavailable}
		case seen.resourceWait != nil && seen.resourceWait.AttemptID == at.ID:
			return &RetryWait{Reason: RetryWaitResources, Resources: *seen.resourceWait}
		}
		limits, _ := a.ci.settings.RunnerLimits(*name)
		if seen.report.RunningJobs >= uint64(limits.MaxJobs) {
			return &RetryWait{Reason: RetryWaitBusy}
		}
		return &RetryWait{Reason: RetryWaitWaiting}
	}
	if until := retry.PreferOtherUntil; until != nil && now() < *until {
		return &RetryWait{Reason: RetryWaitPreferOther, Until: *until}
	}
	return nil
}

// Freshness depends on Hub receipt time in reports, not the runner clock.
func validDisk(d *ci.Disk) bool {
	return d != nil && d.Total > 0 && d.Used <= d.Total && d.Available <= d.Total-d.Used
}

// The Hub runs member VMs and CI in separate homes. Keep the more
// constrained sample together with its own size and timestamp.
func (h HubRunner) disk(reported *ci.Disk) *ci.Disk {
	if h.MemberDisk != nil {
		if d := h.MemberDisk(); validDisk(d) && (!validDisk(reported) || d.Available < reported.Available) {
			return d
		}
	}
	return reported
}

// A missing sample neither starts a pause nor proves recovery.
func diskPaused(previous bool, m *ci.Machine) bool {
	if m == nil || !validDisk(m.Disk) {
		return previous
	}
	return m.Disk.Available < 64<<30 || previous && m.Disk.Available < 80<<30
}

// ReportRunner records report of runner name (shown as displayName) and
// returns when it was seen and whether disk space blocks new work.
func (a *App) ReportRunner(name, displayName string, report ci.RunnerReport) (time.Time, bool) {
	if strings.TrimSpace(displayName) == "" {
		displayName = name
	}
	s := a.ci
	s.mu.Lock()
	seen, lastSeenAt, key := time.Now(), now(), fold(name)
	previous := s.runners[key]
	if key == HubRunnerName && report.Machine != nil {
		m := *report.Machine
		m.Disk = s.hub.disk(m.Disk)
		report.Machine = &m
	}
	log := s.log
	// Account for a timeout that happened between sweeps before replacing
	// the report.
	if previous != nil {
		previous.markAbsent(log, s.absent())
	}
	if previous == nil || previous.disconnected {
		log.Info("CI: runner connected", "runner", displayName, "runner_id", name, "version", report.Version,
			"version_matches", report.MatchesHubVersion())
	}
	if previous != nil && previous.report.Version != report.Version {
		log.Info("CI: runner version changed", "runner", displayName, "runner_id", name,
			"previous_version", previous.report.Version, "version", report.Version, "version_matches", report.MatchesHubVersion())
	}
	capabilityChanged := previous == nil || capabilityOf(&previous.report) != capabilityOf(&report) ||
		!slices.Equal(previous.report.Images, report.Images)
	connected := seen
	if previous != nil && !previous.disconnected && previous.report.Version == report.Version {
		connected = previous.connected
	}
	paused := previous != nil && previous.diskPaused
	if key == HubRunnerName {
		paused = s.hubPaused
	}
	paused = diskPaused(paused, report.Machine)
	if key == HubRunnerName {
		s.hubPaused = paused
	}
	s.runners[key] = &runnerSeen{diskPaused: paused, name: name, displayName: displayName, lastSeenAt: lastSeenAt, report: report, seen: seen, connected: connected}
	s.mu.Unlock()
	if capabilityChanged && s.hasDisabledReport() {
		s.notifySweep()
	}
	return seen, paused
}

type capability struct {
	canRun, matches bool
	cpus            uint32
	memory          uint64
	machine         bool
}

func capabilityOf(r *ci.RunnerReport) capability {
	c := capability{canRun: r.CanRun(), matches: r.MatchesHubVersion()}
	if r.Machine != nil {
		c.machine, c.cpus, c.memory = true, r.Machine.LogicalCPUs, r.Machine.TotalMemoryMiB
	}
	return c
}

// reportResourceWait keeps what the runner seen at seen waits for.
func (a *App) reportResourceWait(name string, seen time.Time, wait *ResourceWait) {
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	if report := a.ci.runners[fold(name)]; report != nil && report.seen.Equal(seen) {
		report.resourceWait = wait
	}
}

// RunnerDiagnostics is the runner section of the diagnostics and of the CI
// settings.
type RunnerDiagnostics struct {
	State           string             `json:"state"`
	Detail          string             `json:"detail"`
	AbsentSecs      uint64             `json:"absent_secs"`
	StoppingUntil   *string            `json:"stopping_until"`
	VersionMismatch *VersionMismatch   `json:"version_mismatch"`
	Runners         []RunnerRow        `json:"runners"`
	Queue           RunnerQueueSummary `json:"queue"`
}

// VersionMismatch is a runner whose version differs from the Hub's.
type VersionMismatch struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// RunnerQueueSummary counts the queue.
type RunnerQueueSummary struct {
	Queued      int    `json:"queued"`
	InProgress  int    `json:"in_progress"`
	WaitingRuns int    `json:"waiting_runs"`
	Limit       uint64 `json:"limit"`
}

// RunnerRow is one runner member as the diagnostics show it.
type RunnerRow struct {
	DiskPaused           bool                 `json:"disk_paused,omitzero"`
	DiskWait             []string             `json:"disk_wait,omitempty"`
	Name                 string               `json:"name"`
	CIState              string               `json:"ci_state"`
	MemberRunsEnabled    bool                 `json:"member_runs_enabled"`
	MemberRunPreparation *ci.PreparationState `json:"member_run_preparation"`
	Connection           string               `json:"connection"`
	LastSeenAt           *string              `json:"last_seen_at"`
	Running              []RunningJob         `json:"running"`
	Version              *string              `json:"version"`
	VersionMatches       *bool                `json:"version_matches"`
	MaxJobs              *uint32              `json:"max_jobs"`
	Executor             *string              `json:"executor"`
	ExecutorState        *ci.ExecutorState    `json:"executor_state"`
	ExecutorDetail       *string              `json:"executor_detail"`
	Architecture         *string              `json:"architecture"`
	Machine              *ci.Machine          `json:"machine"`
	ResourceWait         *ResourceWait        `json:"resource_wait"`
	MissingImages        *[]string            `json:"missing_images"`
	Limits               ci.JobLimits         `json:"limits"`
	LimitsSource         cifile.LimitsSource  `json:"limits_source"`
}

// CIDiagnostics is the runner section of `GET /admin/diagnostics`.
func (a *App) CIDiagnostics() any {
	view, err := a.RunnerDiagnostics(nil)
	if err != nil {
		return map[string]string{"error": appError(err).Message}
	}
	return view
}

// diskWaits attributes a queued job to disk only when every otherwise
// eligible online runner for its image and allocation is paused.
func (a *App) diskWaits(r *store.Reader, reports map[string]runnerSeen) (map[string][]string, error) {
	runners, err := a.capableReports(r, sortedReports(reports))
	if err != nil {
		return nil, err
	}
	jobs, err := ScheduledJobs(r, false)
	if err != nil {
		return nil, err
	}
	waits := map[string][]string{}
jobsLoop:
	for _, job := range jobs {
		at := &job.Attempt
		var paused []string
		for _, v := range runners {
			if !v.report.Accept || !v.online(a.ci.absent()) || !a.ci.settings.CIEnabled(v.name) {
				continue
			}
			limits, _ := a.ci.settings.RunnerLimits(v.name)
			fits, err := FitsRunner(r, at, v.name, v.report.Images, limits, v.report.Machine)
			if err != nil {
				return nil, err
			}
			if !fits {
				continue
			}
			if !v.diskPaused {
				continue jobsLoop
			}
			paused = append(paused, fold(v.name))
		}
		for _, name := range paused {
			if !slices.Contains(waits[name], at.RepoPath) {
				waits[name] = append(waits[name], at.RepoPath)
			}
		}
	}
	return waits, nil
}

// RunnerDiagnostics are the runners and the queue; with requiredImages, each
// runner says which of them it lacks.
func (a *App) RunnerDiagnostics(requiredImages []string) (*RunnerDiagnostics, error) {
	reports := a.ci.reports()
	type state struct {
		diskWait                    map[string][]string
		members                     []Member
		running                     map[string][]RunningJob
		queued, inProgress, waiting int
		waits                       map[string]ResourceWait
	}
	s, err := read(a.Store, func(r *store.Reader) (*state, error) {
		s := &state{waits: map[string]ResourceWait{}}
		var err error
		if s.members, err = store.PrefixAll[Member](r, store.Members, nil); err != nil {
			return nil, err
		}
		for name, seen := range reports {
			if seen.resourceWait == nil {
				continue
			}
			x, err := GetAttempt(r, seen.resourceWait.AttemptID)
			if err != nil {
				return nil, err
			}
			if x != nil && x.Status == "queued" {
				s.waits[name] = *seen.resourceWait
			}
		}
		if s.running, err = RunningByRunner(r); err != nil {
			return nil, err
		}
		s.queued, s.inProgress, s.waiting, err = Counts(r)
		if err == nil && s.queued > 0 {
			for _, v := range reports {
				if v.diskPaused {
					s.diskWait, err = a.diskWaits(r, reports)
					break
				}
			}
		}
		return s, err
	})
	if err != nil {
		return nil, err
	}
	absent := a.ci.absent()
	settings := a.ci.settings
	var members []Member
	registered := a.registeredRunner()
	var live, enabled []runnerSeen
	for _, m := range s.members {
		if m.Kind != MemberRunner || !registered(m.Name) {
			continue
		}
		members = append(members, m)
		if seen, ok := reports[fold(m.Name)]; ok && seen.online(absent) {
			live = append(live, seen)
			if settings.CIEnabled(seen.name) {
				enabled = append(enabled, seen)
			}
		}
	}
	view := &RunnerDiagnostics{AbsentSecs: a.ci.config.RunnerAbsentSecs, StoppingUntil: a.ci.stopping.Load(),
		Runners: []RunnerRow{}, Queue: RunnerQueueSummary{s.queued, s.inProgress, s.waiting, a.ci.config.QueueMax}}
	switch {
	case view.StoppingUntil != nil:
		view.State, view.Detail = "stopping", fmt.Sprintf("GuildBotics is stopping (an update or a restart): it gives out no job and waits until the running ones finish, at most until %s; queued jobs run after it starts again.", *view.StoppingUntil)
	case len(live) == 0:
		view.State, view.Detail = "no_runner", fmt.Sprintf("No runner has contacted the server in the last %d s; queued jobs conclude startup_failure, except macOS jobs, which wait for a disconnected Mac.", a.ci.config.RunnerAbsentSecs)
	case len(enabled) == 0:
		view.State, view.Detail = "disabled", ciMessage("connected_runners_disabled")
	case slices.ContainsFunc(enabled, func(r runnerSeen) bool { return r.report.CanRun() }):
		view.State, view.Detail = "ready", fmt.Sprintf("%d runner(s) connected.", len(live))
	default:
		view.State, view.Detail = "executor_unavailable", "The runner's executor is not usable."
		if i := slices.IndexFunc(enabled, func(r runnerSeen) bool { return !r.report.MatchesHubVersion() }); i >= 0 {
			r := enabled[i]
			view.Detail = fmt.Sprintf("%s reported version %s, which differs from the Hub.", r.name, r.report.Version)
			view.VersionMismatch = &VersionMismatch{r.name, r.report.Version}
		} else if i := slices.IndexFunc(enabled, func(r runnerSeen) bool { return r.report.ExecutorDetail != nil }); i >= 0 {
			view.Detail = *enabled[i].report.ExecutorDetail
		}
	}
	for _, m := range members {
		key := fold(m.Name)
		seen, ok := reports[key]
		row := RunnerRow{Name: m.Name, Connection: "never_seen", Running: append([]RunningJob{}, s.running[key]...),
			MemberRunsEnabled: settings.MemberRunsEnabled(m.Name)}
		row.Limits, row.LimitsSource = settings.RunnerLimits(m.Name)
		ciEnabled := settings.CIEnabled(m.Name)
		switch {
		case ciEnabled:
			row.CIState = "enabled"
		case len(row.Running) == 0:
			row.CIState = "disabled"
		default:
			row.CIState = "draining"
		}
		if ok {
			row.DiskPaused = seen.diskPaused
			row.DiskWait = s.diskWait[key]
			row.Connection = "offline"
			if seen.online(absent) {
				row.Connection = "online"
			}
			report := seen.report
			row.LastSeenAt, row.Version, row.VersionMatches = ptr(seen.lastSeenAt), ptr(report.Version), ptr(report.MatchesHubVersion())
			row.MaxJobs, row.Executor, row.ExecutorState = ptr(report.MaxJobs), ptr(report.Executor), ptr(report.ExecutorState)
			row.ExecutorDetail, row.Architecture, row.Machine = report.ExecutorDetail, ptr(report.Architecture), report.Machine
			if row.MemberRunsEnabled && row.Connection == "online" && report.MatchesHubVersion() && report.MemberRuns != nil {
				row.MemberRunPreparation = report.MemberRuns.Preparation
			}
			if requiredImages != nil {
				held, err := cifile.CurrentImages(string(a.Layout), report.Images)
				if err != nil {
					return nil, errInternal(err)
				}
				missing := []string{}
				for _, reference := range requiredImages {
					if !slices.ContainsFunc(held, func(i ci.Image) bool {
						return i.Architecture == report.Architecture && i.Supports(reference)
					}) {
						missing = append(missing, reference)
					}
				}
				row.MissingImages = &missing
			}
		}
		if wait, ok := s.waits[key]; ok && row.Connection == "online" && ciEnabled {
			row.ResourceWait = &wait
		}
		view.Runners = append(view.Runners, row)
	}
	return view, nil
}

// waitForSweep waits until the next sweep is due: regular, the end of the
// startup grace, a stored deadline (1 ms after it: stored times have
// millisecond precision and expire after the deadline), or a change that
// matters while a runner's CI is off.
func (a *App) waitForSweep(ctx context.Context, observed time.Time, sweptAt string, regular time.Time) {
	absentSecs := a.ci.config.RunnerAbsentSecs
	for {
		deadline := regular
		if startup := a.ci.started.Add(a.ci.absent()); startup.After(observed) && startup.Before(deadline) {
			deadline = startup
		}
		next, err := read(a.Store, func(r *store.Reader) (*string, error) { return NextSweepAt(r, sweptAt, absentSecs) })
		if err != nil {
			a.ci.log.Warn(fmt.Sprintf("CI: reading deadlines failed: %s", appError(err).Message))
		} else if next != nil {
			if at, err := base.ParseRFC3339(*next); err == nil {
				if due := time.Now().Add(max(time.Until(at.Add(time.Millisecond)), 0)); due.Before(deadline) {
					deadline = due
				}
			}
		}
		timer := time.NewTimer(time.Until(deadline))
		// The deadline goes first when both are ready.
		select {
		case <-timer.C:
			return
		default:
		}
		select {
		case <-timer.C:
			return
		case <-ctx.Done():
			timer.Stop()
			return
		case <-a.ci.sweepChanged:
			timer.Stop()
			if a.ci.hasDisabledReport() {
				return
			}
		}
	}
}

// runCI is the sweep, the minute's reconciliation, the hourly retention and
// the orphan collection at startup, until ctx ends.
func (a *App) runCI(ctx context.Context) {
	switch n, err := a.CollectOrphans(); {
	case err != nil:
		a.ci.log.Warn(fmt.Sprintf("CI: orphan collection failed: %s", appError(err).Message))
	case n > 0:
		a.ci.log.Info(fmt.Sprintf("CI: removed %d orphaned log/artifact file(s)", n))
	}
	reconcileAt := time.Now()
	retainAt := reconcileAt
	for ctx.Err() == nil {
		start := time.Now()
		if !start.Before(reconcileAt) {
			reconcileAt = start.Add(time.Minute)
			if _, err := a.ReconcileCI(ctx); err != nil && ctx.Err() == nil {
				a.ci.log.Warn(fmt.Sprintf("CI: reconcile failed: %s", appError(err).Message))
			}
		}
		observed, sweptAt := time.Now(), now()
		err := a.SweepCI(ctx)
		if !start.Before(retainAt) {
			retainAt = start.Add(time.Hour)
			if _, err := a.ApplyRetention(); err != nil {
				a.ci.log.Warn(fmt.Sprintf("CI: retention failed: %s", appError(err).Message))
			}
		}
		regular := earliest(time.Now().Add(5*time.Second), reconcileAt, retainAt)
		if err == nil {
			a.waitForSweep(ctx, observed, sweptAt, regular)
			continue
		}
		a.ci.log.Warn(fmt.Sprintf("CI: sweep failed: %s", appError(err).Message))
		select {
		case <-time.After(time.Until(regular)):
		case <-ctx.Done():
		}
	}
}

// earliest is the earliest of times.
func earliest(first time.Time, others ...time.Time) time.Time {
	for _, t := range others {
		if t.Before(first) {
			first = t
		}
	}
	return first
}
