package memberruns

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/membergit"
	"guildbotics/go/internal/workspace"
)

// HubRunner is the Hub's own machine as a place for member runs.
const HubRunner = commands.HubRunner

// PlacementsFile is where, under the machine's data, the Hub keeps which
// machine holds each work item's checkout.
const PlacementsFile = "member-run-placements.json"

// relocateAfter is how long a checkout's work waits for its machine before
// it may move to another: long enough for a runner the Hub's update
// restarts to come back.
const relocateAfter = 600 * time.Second

// relocateFromBusyAfter is how long the work waits instead when its machine
// is ready for it and only full: about what a move costs to restore a
// clone, the dependencies and the build cache elsewhere.
const relocateFromBusyAfter = 120 * time.Second

// Work is a member run waiting for a machine: Hub-only work, or work with a
// checkout that any machine holding its snapshot may run.
type Work struct {
	workspace, declaration string
	size                   bootSize
	commitBudget           uint64
	logical                uint32
	reportWait             func(string)
	id                     string
	checkout               *Checkout
	allocation             ci.Usage
	// claude is set for a run of Claude Code.
	claude *claudeWork
}

// Checkout is the checkout a run works in: Key names the work item's
// checkout, Repository the clones a closed checkout of the same runner can
// give to the next run, Subject the work item whose closing lets it go.
type Checkout struct {
	Key, Repository, Subject string
	Snapshot                 Snapshot
}

// WithCheckout is run id, working in checkout, sized at placement.
func WithCheckout(id string, checkout Checkout) *Work {
	return &Work{id: id, checkout: &checkout}
}

// HubOnly is work only the Hub's machine runs. A helper can share its
// parent's run ID, but needs its own reservation.
func HubOnly() *Work {
	return &Work{id: "hub-" + hex.EncodeToString(randomBytes(16))}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// Snapshot is the microVM snapshot a run with a checkout boots: the
// runner's own, or the one built on a declared image.
type Snapshot struct {
	image *config.BaseImage
	names func(runner, held string) []string
}

// NewSnapshot is the snapshot that goes on a runner, built on the image
// digest held there ("" for the default one), by one of names' answer as
// asked, the first the runner holds: none on one that cannot take the run.
func NewSnapshot(image *config.BaseImage, names func(runner, held string) []string) Snapshot {
	return Snapshot{image, names}
}

// digest is the declared image's for architecture, "" for the default one;
// false when it is not declared for it.
func (s Snapshot) digest(architecture string) (string, bool) {
	if s.image == nil {
		return "", true
	}
	digest, declared := s.image.Digests[architecture]
	return digest, declared
}

// on is the snapshot's name on the runner that reported report, if it
// holds it: a custom one also needs the declared image for its CPU.
func (s Snapshot) on(runner string, report *ci.RunnerReport) (string, bool) {
	inventory := report.MemberRuns
	if inventory == nil {
		return "", false
	}
	digest, declared := s.digest(report.Architecture)
	if !declared || s.image != nil && !slices.ContainsFunc(report.Images, func(held ci.Image) bool {
		return held.Architecture == report.Architecture && held.Digest == digest && held.Supports(s.image.Reference)
	}) {
		return "", false
	}
	for _, name := range s.names(runner, digest) {
		if slices.Contains(inventory.Snapshots, name) {
			return name, true
		}
	}
	return "", false
}

// Placement is where a run was placed: the Hub's machine (no lease), with
// the slot of a checkout it took over from a runner if any, or a runner's
// lease.
type Placement struct {
	lease    *Lease
	checkout string
}

// Runner is the machine the run is placed on.
func (p Placement) Runner() string {
	if p.lease != nil {
		return p.lease.Runner()
	}
	return HubRunner
}

// Lease is the runner's lease; nil on the Hub.
func (p Placement) Lease() *Lease { return p.lease }

// Checkout is, on the Hub, the slot of a checkout it took over from a
// runner; "" for none.
func (p Placement) Checkout() string { return p.checkout }

// Admission is a waiting run's answer: its placement, or why no machine
// takes it.
type Admission struct {
	Placement Placement
	Err       error
}

// ErrRunnersDisabled is work no machine takes member runs for.
var ErrRunnersDisabled = errors.New("member runs are disabled on every eligible machine")

// ErrToolsNotChosen is work whose AI CLI tools the person chose for no machine
// that takes member runs.
var ErrToolsNotChosen = errors.New("no machine that takes member runs has the AI CLI tools chosen for it")

// MachineLimit is what an eligible machine offers.
type MachineLimit struct {
	Name     string
	Total    ci.Usage
	Required ci.Usage
}

// CapacityRefusal is work larger than every eligible machine.
type CapacityRefusal struct {
	Limits []MachineLimit
}

func (c *CapacityRefusal) Error() string { return c.Render("en") }

// Render says the refusal in language.
func (c *CapacityRefusal) Render(language string) string {
	limits := make([]string, len(c.Limits))
	for i, limit := range c.Limits {
		limits[i] = base.T(language, "cli.server.member_runner_capacity_limit",
			"required", itoa(limit.Required.MemoryMiB), "memory", itoa(limit.Total.MemoryMiB), "name", limit.Name)
	}
	return base.T(language, "cli.server.member_runner_capacity",
		"limits", strings.Join(limits, "\n"))
}

// Hub is the Hub's queue of member runs and where each work item's
// checkout is.
type Hub struct {
	// Clock is the time of the queue and its leases; the system's when nil.
	// Set it before the queue is used.
	Clock Clock

	file string
	log  *slog.Logger

	mu         sync.Mutex
	waiting    []*waiter
	active     map[string]activeRun
	locations  map[string]*location
	runnerSeen map[string]time.Time
	// claude is what each runner last told of Claude Code's login there, and
	// claudeRefused the logins that work could not use since.
	claude        map[string]runnerClaude
	claudeRefused map[string]string
	usageRequests map[string]time.Time
	dirty         bool
	changed       chan struct{}
}

type waiter struct {
	work  *Work
	reply chan Admission
}

type activeRun struct {
	work  *Work
	place Placement
}

// location is where a work item's checkout is; only the first five
// fields are kept.
type location struct {
	Runner       string  `json:"runner"`
	Slot         string  `json:"slot"`
	Repository   string  `json:"repository"`
	Subject      *string `json:"subject"`
	Closed       bool    `json:"closed"`
	waitingSince time.Time
	running      bool
	lostCheckout bool
}

// Open is the Hub's queue with the checkouts' places kept in file.
func Open(file string, log *slog.Logger) (*Hub, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	locations := map[string]*location{}
	data, found, err := base.ReadIfPresent(file)
	if err != nil {
		return nil, err
	}
	if found {
		var saved map[string]location
		if err := base.DecodeJSON(data, &saved); err != nil {
			return nil, base.RecordDecodeError("", file, err)
		}
		for key, place := range saved {
			locations[key] = &place
		}
	}
	h := &Hub{file: file, log: log, active: map[string]activeRun{}, locations: locations,
		runnerSeen: map[string]time.Time{}, changed: make(chan struct{}),
		claude: map[string]runnerClaude{}, claudeRefused: map[string]string{}, usageRequests: map[string]time.Time{}}
	h.mu.Lock()
	defer h.mu.Unlock()
	if compact(h.locations, func(runner string) bool { return runner == HubRunner }) {
		h.save()
	}
	return h, nil
}

func (h *Hub) clock() Clock {
	if h.Clock == nil {
		return systemClock{}
	}
	return h.Clock
}

// notify wakes whoever waits for a change; h.mu is held.
func (h *Hub) notify() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// Changed is closed at the next change of the queue.
func (h *Hub) Changed() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changed
}

// Wait is enqueued work: its placement, once a machine takes it, and its
// registration, which holds its place until released.
type Wait struct {
	Placement    <-chan Admission
	Registration *Registration
}

// Registration holds a run's place in the queue or on its machine.
type Registration struct {
	hub  *Hub
	id   string
	once sync.Once
}

// LostCheckout is whether the run's checkout was on a runner that went
// quiet, so the run did not resume it.
func (r *Registration) LostCheckout() bool {
	h := r.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	run, ok := h.active[r.id]
	if !ok || run.work.checkout == nil {
		return false
	}
	place := h.locations[run.work.checkout.Key]
	return place != nil && place.lostCheckout
}

// Release gives the run's place back: a runner's lease is revoked and its
// checkout is free for the next run.
func (r *Registration) Release() {
	r.once.Do(func() {
		h := r.hub
		h.mu.Lock()
		defer h.mu.Unlock()
		h.waiting = slices.DeleteFunc(h.waiting, func(w *waiter) bool { return w.work.id == r.id })
		if run, ok := h.active[r.id]; ok {
			delete(h.active, r.id)
			if run.place.lease != nil {
				run.place.lease.Revoke()
			}
			if run.work.checkout != nil {
				if place := h.locations[run.work.checkout.Key]; place != nil {
					place.running = false
				}
			}
		}
		h.notify()
	})
}

// Enqueue puts work in the queue.
func (h *Hub) Enqueue(work *Work) *Wait {
	reply := make(chan Admission, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if work.checkout != nil {
		if place := h.locations[work.checkout.Key]; place != nil {
			place.waitingSince = h.clock().Now()
		}
	}
	h.waiting = append(h.waiting, &waiter{work: work, reply: reply})
	h.notify()
	return &Wait{Placement: reply, Registration: &Registration{hub: h, id: work.id}}
}

// CapacitySource reads what the machines offer for member runs, holding
// the machine admission until release.
type CapacitySource interface {
	MemberRunCapacity() (capacity *branvil.MemberRunCapacity, release func(), err error)
}

// ErrCancelled is a reservation its run cancelled.
var ErrCancelled = errors.New("cancelled")

// Reserve enqueues work and waits for its placement, placing it on the
// Hub's machine itself when the Hub has room, every two seconds and
// whenever the queue changes. Cancelled with ctx, it leaves the queue.
func (h *Hub) Reserve(ctx context.Context, source CapacitySource, work *Work, waiting func(bool)) (Placement, *Registration, error) {
	wait := h.Enqueue(work)
	check := time.NewTimer(0)
	defer check.Stop()
	for {
		changed := h.Changed()
		var admission *Admission
		select {
		case <-ctx.Done():
		case answer := <-wait.Placement:
			admission = &answer
		case <-check.C:
			check.Reset(2 * time.Second)
		case <-changed:
		}
		if admission == nil {
			select {
			case answer := <-wait.Placement:
				admission = &answer
			default:
			}
		}
		// Cancellation comes first, then the placement.
		switch {
		case ctx.Err() != nil:
			wait.Registration.Release()
			return Placement{}, nil, ErrCancelled
		case admission != nil && admission.Err != nil:
			wait.Registration.Release()
			return Placement{}, nil, admission.Err
		case admission != nil:
			return admission.Placement, wait.Registration, nil
		}
		capacity, release, err := source.MemberRunCapacity()
		if err != nil {
			wait.Registration.Release()
			return Placement{}, nil, err
		}
		h.FillLocalCapacity(capacity)
		release()
		// Report only if the first placement attempt left this work queued.
		// The callback may write to a client, so hold neither lock here.
		if waiting != nil && len(wait.Placement) == 0 {
			waiting(true)
			defer waiting(false)
			waiting = nil
		}
	}
}

// FillLocalCapacity refuses the waiting work no machine can take, and
// places the next run the Hub's machine takes: true when it placed one.
func (h *Hub) FillLocalCapacity(capacity *branvil.MemberRunCapacity) bool {
	var places []placeTotal
	if capacity.HubEnabled {
		var disk *ci.Disk
		var total *ci.Usage
		if machine := capacity.HubMachine; machine != nil {
			disk = machine.Disk
			usage := ci.Capacity(machine, capacity.Limits)
			total = &usage
		}
		places = append(places, placeTotal{true, HubRunner, total, capacity.Limits.MemberAllocation(), capacity.HubDiskPaused, disk, false})
	}
	for _, runner := range capacity.Remote {
		places = append(places, placeTotal{runner.Online, runner.Name, runner.Total, runner.Allocation, runner.DiskPaused, runner.Disk, runner.Unavailable})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rejectUnplaceable(places)
	_, placed := h.assign(HubRunner, capacity.HubMachine, capacity)
	return placed
}

// Subjects are the work items whose idle checkouts runner, or the Hub,
// keeps; every runner's for "".
func (h *Hub) Subjects(runner string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	subjects := map[string]bool{}
	for _, place := range h.locations {
		if (runner == "" || place.Runner == runner || place.Runner == HubRunner) && !place.running && !place.Closed && place.Subject != nil {
			subjects[*place.Subject] = true
		}
	}
	return slices.Sorted(maps.Keys(subjects))
}

// CloseSubject lets the idle checkouts of subject go: each runner keeps
// one closed checkout per repository for the next run.
func (h *Hub) CloseSubject(subject string) {
	h.closeSubjects(func(candidate string) bool { return candidate == subject })
}

func (h *Hub) closeSubjects(closed func(string) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := false
	for _, place := range h.locations {
		if !place.running && !place.Closed && place.Subject != nil && closed(*place.Subject) {
			place.Closed, changed = true, true
		}
	}
	if changed {
		compact(h.locations, func(runner string) bool {
			_, seen := h.runnerSeen[runner]
			return runner == HubRunner || seen
		})
		h.save()
	}
}

// UpkeepSource is the code host as the upkeep reads it.
type UpkeepSource interface {
	MemberSubjectClosed(ctx context.Context, url string) bool
	ExecutionRoots() ([]string, error)
	MemberRunnerRegistry() (registered map[string]bool, release func(), err error)
}

// Upkeep, from now and every minute until ctx ends, lets go of the
// checkouts of closed work items and of runners the code host no longer
// has, then removes what the Hub no longer keeps from the workspaces (the
// execution roots and the selected one). Volumes are the microVM runtime's
// clone and build-cache disks.
func (h *Hub) Upkeep(ctx context.Context, source UpkeepSource, selected func() string, volumes func(context.Context) (membergit.Volumes, error), identityRoot string) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		h.upkeep(ctx, source, selected, volumes, identityRoot)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (h *Hub) upkeep(ctx context.Context, source UpkeepSource, selected func() string, volumes func(context.Context) (membergit.Volumes, error), identityRoot string) {
	closed := map[string]bool{}
	for _, subject := range h.Subjects("") {
		if source.MemberSubjectClosed(ctx, subject) {
			closed[subject] = true
		}
	}
	if len(closed) > 0 {
		h.closeSubjects(func(subject string) bool { return closed[subject] })
	}
	roots, err := source.ExecutionRoots()
	if err != nil {
		h.log.Warn("cannot read workspaces for member runner upkeep", "error", err)
		return
	}
	workspaces := map[string]bool{}
	for _, root := range roots {
		workspaces[root] = true
	}
	if selected != nil && selected() != "" {
		workspaces[selected()] = true
	}
	registered, release, err := source.MemberRunnerRegistry()
	if err != nil {
		h.log.Warn("cannot read runner registry for member runner upkeep", "error", err)
		return
	}
	sorted := slices.Sorted(maps.Keys(workspaces))
	h.collect(func(name string) bool { return registered[name] }, sorted)
	release()
	if volumes == nil {
		return
	}
	runtime, err := volumes(ctx)
	if err != nil {
		h.log.Warn("cannot list member clones for retired runner checkouts", "error", err)
		return
	}
	for _, workspace := range sorted {
		membergit.RemoveRetiredRunnerCheckouts(ctx, h.log, workspace, HubRunner, runtime)
	}
	if identityRoot != "" {
		h.collectMemberFolders(ctx, runtime, sorted, identityRoot)
	}
}

// collectMemberFolders retires obsolete disks and unused cache folders.
func (h *Hub) collectMemberFolders(ctx context.Context, runtime membergit.Volumes, workspaces []string, identityRoot string) {
	keys, err := environment.MemberFolderKeys(runtime, environment.CacheFolderPrefix)
	if err != nil {
		h.log.Warn("cannot list member build caches", "error", err)
		return
	}
	keep := map[string]bool{}
	for _, workspace := range workspaces {
		people, err := cacheMembers(workspace, identityRoot)
		if err != nil {
			h.log.Warn("cannot read member build cache owners", "error", err)
			return
		}
		for _, person := range people {
			keep[BuildCacheKey(workspace, person)] = true
		}
	}
	for _, key := range keys {
		if !keep[key] {
			if err := environment.RemoveMemberFolder(ctx, runtime, environment.CacheFolder(key)); err != nil {
				h.log.Warn("cannot remove unused member build cache", "error", err)
			}
		}
	}
	if err := environment.RetireMemberDisks(ctx, runtime); err != nil {
		h.log.Warn("cannot retire member disks", "error", err)
	}
}

// save marks the places changed and writes them; h.mu is held.
func (h *Hub) save() {
	h.dirty = true
	h.flush()
}

// flush writes the places if they changed; h.mu is held. A failed write
// stays marked for the next.
func (h *Hub) flush() {
	if h.dirty {
		data, err := json.Marshal(h.locations, json.Deterministic(true))
		if err == nil {
			err = base.AtomicWrite(h.file, data)
		}
		if err != nil {
			h.log.Warn("cannot save member runner placement", "error", err)
			return
		}
	}
	h.dirty = false
}

// ForgetRunner forgets a deleted runner's checkouts, whose records are
// under workspaces.
func (h *Hub) ForgetRunner(runner string, workspaces []string) {
	h.collect(func(name string) bool { return !strings.EqualFold(name, runner) }, workspaces)
}

// collect forgets the places on runners not registered, then retires, in
// workspaces, the records of the checkouts no place or run keeps.
func (h *Hub) collect(registered func(string) bool, workspaces []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := len(h.locations)
	maps.DeleteFunc(h.locations, func(_ string, place *location) bool {
		return place.Runner != HubRunner && !place.running && !registered(place.Runner)
	})
	maps.DeleteFunc(h.runnerSeen, func(runner string, _ time.Time) bool { return !registered(runner) })
	if len(h.locations) != count {
		h.dirty = true
	}
	h.flush()
	if h.dirty {
		return
	}
	keep := map[string]bool{}
	for _, place := range h.locations {
		keep[membergit.RunnerCheckoutKey(place.Runner, place.Slot)] = true
	}
	for _, run := range h.active {
		switch {
		case run.place.lease != nil:
			keep[membergit.RunnerCheckoutKey(run.place.lease.Runner(), run.place.lease.Slot())] = true
		case run.place.checkout != "":
			keep[membergit.RunnerCheckoutKey(HubRunner, run.place.checkout)] = true
		}
	}
	for _, workspace := range workspaces {
		membergit.StageRunnerCheckoutCollection(h.log, workspace, keep)
	}
}

// RemoteClaim is runner's member work as it claims with report: nil when
// it reports no member runs. With capacity, the next run it can take is
// placed on it; it is always told the checkouts it keeps.
func (h *Hub) RemoteClaim(name string, report *ci.RunnerReport, capacity *branvil.MemberRunCapacity) *ci.ClaimedWork {
	inventory := report.MemberRuns
	h.mu.Lock()
	defer h.mu.Unlock()
	if inventory == nil {
		delete(h.claude, name)
		return nil
	}
	h.observe(name, report)
	var claim *ci.MemberClaim
	if capacity != nil {
		if place, ok := h.assign(name, capacity.HubMachine, capacity); ok && place.lease != nil {
			c := place.lease.Claim()
			claim = &c
		}
	}
	keep := h.keep(name)
	if claim != nil {
		return &ci.ClaimedWork{Work: ci.WorkMember, Claim: claim, Keep: keep}
	}
	return &ci.ClaimedWork{Work: ci.WorkIdle, Keep: keep}
}

// observe takes runner name's inventory: its closed checkouts it no longer
// holds go. h.mu is held.
func (h *Hub) observe(name string, report *ci.RunnerReport) {
	inventory := report.MemberRuns
	count := len(h.locations)
	maps.DeleteFunc(h.locations, func(_ string, place *location) bool {
		return place.Runner == name && place.Closed && !place.running && !slices.Contains(inventory.Checkouts, place.Slot)
	})
	compact(h.locations, func(runner string) bool { return runner == name })
	if len(h.locations) != count {
		h.save()
	}
	h.runnerSeen[name] = h.clock().Now()
	delete(h.claude, name)
	if told := inventory.Claude; told != nil {
		h.claude[name] = runnerClaude{
			environment.ClaudeLogin{Contract: told.Contract, State: environment.ClaudeState(told.State), ID: told.ID, Disk: told.Disk},
			*report,
			inventory.Preparation == nil || inventory.Preparation.State != ci.PreparationFailed,
		}
	}
	h.notify()
}

// Lease is run id's lease on a runner; nil when it is not placed on one.
func (h *Hub) Lease(id string) *Lease {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.active[id].place.lease
}

// Waiting is whether a run waits for a machine.
func (h *Hub) Waiting() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.waiting) > 0
}

// Usage is what the runs placed on runner hold.
func (h *Hub) Usage(runner string, machine *ci.Machine) branvil.MemberUsage {
	h.mu.Lock()
	defer h.mu.Unlock()
	var commit *ci.CommitMemory
	if machine != nil {
		commit = machine.Commit
	}
	return h.usage(runner, commit)
}

// Runners is the machine each placed run is on, by run ID.
func (h *Hub) Runners() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	runners := make(map[string]string, len(h.active))
	for id, run := range h.active {
		runners[id] = run.place.Runner()
	}
	return runners
}

func (h *Hub) usage(runner string, commit *ci.CommitMemory) branvil.MemberUsage {
	var usage branvil.MemberUsage
	// A shared boot reserves all slots even if only one run has joined.
	pending := map[string]uint64{}
	for id, run := range h.active {
		if run.place.Runner() != runner {
			continue
		}
		w := run.work
		usage.Usage = usage.Usage.Plus(w.allocation)
		if commit == nil {
			continue
		}
		group := w.group()
		started := slices.Contains(commit.StartedMemberRuns, id)
		if group == "" {
			if !started {
				usage.PendingCommitMiB = addSaturating(usage.PendingCommitMiB, ci.PendingCommitMiB(w.allocation.MemoryMiB))
			}
		} else if started {
			pending[group] = 0
		} else if _, seen := pending[group]; !seen {
			pending[group] = w.size.charge()
		}
	}
	for _, memory := range pending {
		usage.PendingCommitMiB = addSaturating(usage.PendingCommitMiB, ci.PendingCommitMiB(memory))
	}
	return usage
}

// keep is the slots of the checkouts runner name holds; h.mu is held.
func (h *Hub) keep(name string) []string {
	keep := []string{}
	for _, key := range slices.Sorted(maps.Keys(h.locations)) {
		if place := h.locations[key]; place.Runner == name {
			keep = append(keep, place.Slot)
		}
	}
	for _, run := range h.active {
		if lease := run.place.lease; lease != nil && lease.Runner() == name && run.work.checkout.Subject == "" {
			keep = append(keep, lease.Slot())
		}
	}
	return keep
}

// assign places the next run runner takes, if any; h.mu is held.
func (h *Hub) assign(runner string, hub *ci.Machine, capacity *branvil.MemberRunCapacity) (Placement, bool) {
	index, snapshot, ok := h.nextAssignment(runner, hub, capacity)
	if !ok {
		return Placement{}, false
	}
	w := h.waiting[index]
	h.waiting = slices.Delete(h.waiting, index, index+1)
	var place Placement
	if checkout := w.work.checkout; checkout != nil {
		var next *location
		var reused string
		place, next, reused = h.placeCheckout(w.work.id, *checkout, runner, snapshot)
		if reused != "" {
			delete(h.locations, reused)
		}
		if checkout.Subject != "" {
			h.locations[checkout.Key] = next
			h.save()
		}
	}
	w.reply <- Admission{Placement: place}
	h.active[w.work.id] = activeRun{w.work, place}
	h.notify()
	return place, true
}

// placeCheckout is where run id's checkout goes on runner: the slot it
// has there, another closed checkout of its repository there, a slot of
// its own when it moves, or its key. h.mu is held.
func (h *Hub) placeCheckout(id string, checkout Checkout, runner, snapshot string) (Placement, *location, string) {
	previous := h.locations[checkout.Key]
	lost := false
	if previous != nil && previous.Runner != HubRunner && previous.Runner != runner {
		seen, ok := h.runnerSeen[previous.Runner]
		lost = !ok || h.clock().Now().Sub(seen) >= ci.MemberLeaseSecs*time.Second
	}
	reusedKey, reusedSlot := "", ""
	for _, key := range slices.Sorted(maps.Keys(h.locations)) {
		place := h.locations[key]
		if checkout.Subject != "" && place.Closed && !place.running && place.Runner == runner && place.Repository == checkout.Repository {
			reusedKey, reusedSlot = key, place.Slot
			break
		}
	}
	var slot, reused string
	switch {
	case previous != nil && previous.Runner == runner:
		slot = previous.Slot
	case reusedKey != "":
		slot, reused = reusedSlot, reusedKey
	case previous != nil:
		sum := sha256.Sum256([]byte(id))
		slot = hex.EncodeToString(sum[:])
	default:
		slot = checkout.Key
	}
	var place Placement
	if runner == HubRunner {
		place.checkout = slot
	} else {
		place.lease = newLease(h.clock(), id, runner, slot, snapshot)
	}
	subject := checkout.Subject
	return place, &location{Runner: runner, Slot: slot, Repository: checkout.Repository, Subject: &subject,
		running: true, lostCheckout: lost}, reused
}

type rank int

const (
	rankExisting rank = iota
	rankIdle
	rankRunner
	rankHub
)

// candidate is a machine that may take a run in this pass, with what the
// earlier runs of the pass would hold of it.
type candidate struct {
	name    string
	report  *ci.RunnerReport
	machine *ci.Machine
	limits  ci.JobLimits
	usage   ci.Usage

	plannedMemoryMiB               uint64
	commitBudget, reserved, shared uint64
	boots                          map[string]*bootPlan
	idleRepositories               map[string]bool
}

func (c *candidate) snapshot(w *Work) (string, bool) {
	if w.checkout == nil || c.report == nil {
		return "", false
	}
	return w.checkout.Snapshot.on(c.name, c.report)
}

// runs is whether the machine can run w at all.
func (c *candidate) runs(w *Work, h *Hub) bool {
	if c.report != nil {
		if _, ok := c.snapshot(w); !ok {
			return false
		}
	}
	if w.claude != nil && (!w.claude.allowed(c.name) || h.claudeStands(w, c.name) != environment.ClaudeReady) {
		return false
	}
	return c.limits.MemberAllocation().Fits(c.machine, c.limits)
}

// rank is how well the machine suits w, if it can run it at all; others
// are the machines of the pass.
func (c *candidate) rank(w *Work, h *Hub, now time.Time, others []*candidate) (rank, bool) {
	if b := c.boots[w.group()]; !c.runs(w, h) || b != nil && (!b.eligible[w] || b.running >= b.size.slots) {
		return 0, false
	}
	checkout := w.checkout
	if checkout == nil {
		return rankHub, c.name == HubRunner
	}
	if place := h.locations[checkout.Key]; place != nil {
		if place.running {
			return 0, false
		}
		if place.Runner == c.name {
			return rankExisting, true
		}
		wait := relocateAfter
		if slices.ContainsFunc(others, func(o *candidate) bool { return o.name == place.Runner && o.runs(w, h) }) {
			wait = relocateFromBusyAfter
		}
		if !place.waitingSince.IsZero() && now.Sub(place.waitingSince) < wait {
			return 0, false
		}
	}
	switch {
	case c.idleRepositories[checkout.Repository]:
		return rankIdle, true
	case c.name == HubRunner:
		return rankHub, true
	}
	return rankRunner, true
}

// fits is whether the machine has room for allocation now.
func (c *candidate) fits(w *Work) bool {
	allocation := c.limits.MemberAllocation()
	if !c.usage.Plus(allocation).Fits(c.machine, c.limits) {
		return false
	}
	darwin := runtime.GOOS == "darwin"
	if c.report != nil {
		darwin = c.report.MemberRuns != nil && c.report.MemberRuns.Darwin
	}
	// A Windows boot already paid its entire commit charge. macOS keeps
	// resident pages until shutdown, including those an idle slot can reuse.
	if b := c.boots[w.group()]; b != nil && b.running > 0 && b.running < b.size.slots && (c.machine.Commit != nil || darwin) {
		return true
	}
	reserve := c.limits.MemoryReserveMiB(c.machine.TotalMemoryMiB)
	if addSaturating(c.plannedMemoryMiB, allocation.MemoryMiB) > subSaturating(c.machine.AvailableMemoryMiB, reserve) {
		return false
	}
	if c.machine.Commit == nil {
		return true
	}
	return allocation.MemoryMiB <= c.freeCommit()
}

func (c *candidate) remaining() uint64 {
	return subSaturating(uint64(c.limits.MaxMemberRuns), c.usage.Slots)
}

// idleRepositories are the repositories of runner's closed checkouts it
// still holds (all its closed ones without an inventory); h.mu is held.
func (h *Hub) idleRepositories(runner string, inventory *ci.MemberInventory) map[string]bool {
	idle := map[string]bool{}
	for _, place := range h.locations {
		if place.Runner == runner && place.Closed && !place.running && (inventory == nil || slices.Contains(inventory.Checkouts, place.Slot)) {
			idle[place.Repository] = true
		}
	}
	return idle
}

// nextAssignment is the index of the waiting run requesting takes now and
// the snapshot it boots there. Earlier runs are accounted for on the
// machines they would go to, without granting a remote lease before its
// runner polls; the Hub can take overflow in the same pass. h.mu is held.
func (h *Hub) nextAssignment(requesting string, hub *ci.Machine, capacity *branvil.MemberRunCapacity) (int, string, bool) {
	var candidates []*candidate
	if hub != nil && !capacity.HubDiskPaused {
		members := h.usage(HubRunner, nil).Usage
		candidates = append(candidates, &candidate{name: HubRunner, machine: hub, limits: capacity.Limits,
			usage:            members.Plus(ci.Usage{MemoryMiB: capacity.CI.MemoryMiB}),
			idleRepositories: h.idleRepositories(HubRunner, nil)})
	}
	for _, runner := range capacity.Remote {
		ready := runner.Ready
		if ready == nil || ready.Report.Machine == nil {
			continue
		}
		members := h.usage(runner.Name, nil).Usage
		usage := members.Plus(ci.Usage{MemoryMiB: ready.CI.MemoryMiB})
		candidates = append(candidates, &candidate{name: runner.Name, report: &ready.Report, machine: ready.Report.Machine,
			usage: usage, limits: ready.Limits,
			idleRepositories: h.idleRepositories(runner.Name, ready.Report.MemberRuns)})
	}
	if !slices.ContainsFunc(candidates, func(c *candidate) bool { return c.name == requesting }) {
		return 0, "", false
	}
	for _, c := range candidates {
		h.planBoots(c)
	}
	now := h.clock().Now()
	type ranked struct {
		rank  rank
		index int
	}
	var order []ranked
	for index, w := range h.waiting {
		best, found := rank(0), false
		for _, c := range candidates {
			r, ok := c.rank(w.work, h, now, candidates)
			if ok && (c.name == HubRunner || c.fits(w.work)) && (!found || r < best) {
				best, found = r, true
			}
		}
		if found {
			order = append(order, ranked{best, index})
		}
	}
	slices.SortFunc(order, func(a, b ranked) int { return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.index, b.index)) })
	hubBlocked := false
	for _, next := range order {
		w := h.waiting[next.index]
		hubEligible := false
		var selected *candidate
		var selectedRank rank
		var bestScore [4]uint64
		for _, c := range candidates {
			r, ok := c.rank(w.work, h, now, candidates)
			if !ok {
				continue
			}
			isHub := c.name == HubRunner
			hubEligible = hubEligible || isHub
			if isHub && hubBlocked || !c.fits(w.work) {
				continue
			}
			score := [4]uint64{uint64(r), boolInt(isHub), math.MaxUint64 - c.remaining(), boolInt(c.name != requesting)}
			if selected == nil || slices.Compare(score[:], bestScore[:]) < 0 {
				selected, selectedRank, bestScore = c, r, score
			}
		}
		if selected == nil {
			// Preserve the Hub's head-of-queue resource reservation.
			hubBlocked = hubBlocked || hubEligible
			continue
		}
		boot := selected.prepareBoot(w.work)
		if selected.name == requesting {
			snapshot, _ := selected.snapshot(w.work)
			w.work.allocation = selected.limits.MemberAllocation()
			if b := boot; b != nil {
				w.work.size, w.work.logical = b.size, selected.machine.LogicalCPUs
				w.work.commitBudget = b.commitBudget
				if cli := w.work.claude; cli != nil && cli.target != nil {
					cli.target.Slots, cli.target.LogicalCPUs = b.size.slots, w.work.logical
				}
			}
			return next.index, snapshot, true
		}
		allocation := selected.limits.MemberAllocation()
		selected.usage = selected.usage.Plus(allocation)
		if b := boot; b != nil {
			if selected.machine.Commit != nil {
				if b.running == 0 {
					selected.reserved += b.size.charge()
				}
				selected.shared += allocation.MemoryMiB
			}
			b.running++
		}
		selected.plannedMemoryMiB += allocation.MemoryMiB
		if checkout := w.work.checkout; checkout != nil &&
			(selectedRank == rankIdle || selectedRank == rankExisting && h.locations[checkout.Key].Closed) {
			delete(selected.idleRepositories, checkout.Repository)
		}
	}
	return 0, "", false
}

type diskRefusal []placeTotal

func (d diskRefusal) Error() string { return d.Render("en") }
func (d diskRefusal) Render(lang string) string {
	var lines []string
	for _, p := range d {
		free := base.T(lang, "cli.server.disk_unknown")
		if p.disk != nil {
			free = strconv.FormatFloat(float64(p.disk.Available)/(1<<30), 'f', 2, 64) + " GiB"
		}
		lines = append(lines, base.T(lang, "cli.server.disk_paused", "name", p.name, "free", free))
	}
	return strings.Join(lines, "\n")
}

type placeTotal struct {
	online     bool
	name       string
	total      *ci.Usage
	allocation ci.Usage
	paused     bool
	disk       *ci.Disk
	// unavailable is a runner that can start no microVM for now.
	unavailable bool
}

// rejectUnplaceable refuses the waiting work that fits no eligible
// machine of a known size. With no eligible machine, clients polling
// a receipt can wait for a settings change.
// Hub-only work counts only the Hub. h.mu is held.
func (h *Hub) rejectUnplaceable(places []placeTotal) {
	h.waiting = slices.DeleteFunc(h.waiting, func(w *waiter) bool {
		var paused diskRefusal
		var limits []MachineLimit
		checkout := w.work.checkout
		remote := checkout != nil
		report := w.work.reportWait
		unchosen := false
		// awaited is why the machines that may take the work later cannot yet.
		awaited := ""
		var unready environment.ClaudeUnready
		for _, place := range places {
			if place.name != HubRunner {
				if !remote {
					continue
				}
				if len(checkout.Snapshot.names(place.name, "")) == 0 {
					unchosen = true
					continue
				}
			}
			if claude := w.work.claude; claude != nil {
				if !claude.allowed(place.name) {
					unchosen = true
					continue
				}
				state := h.claudeStands(w.work, place.name)
				// What a machine told before it went away may have changed there, and
				// a runner that prepares its environment takes the work after that.
				underway := state == environment.ClaudePreparing && h.claude[place.name].underway
				if place.online && !place.unavailable && !underway && state != environment.ClaudeReady && state != "" {
					unready = append(unready, environment.ClaudeMachine{Machine: place.name, State: state})
					continue
				}
			}
			if place.total != nil && !place.allocation.Within(*place.total) {
				limits = append(limits, MachineLimit{place.name, *place.total, place.allocation})
				continue
			}
			if place.paused {
				paused = append(paused, place)
				continue
			}
			switch {
			case !place.online:
				awaited = cmp.Or(awaited, "runner_offline")
			case place.unavailable:
				awaited = "runner_unavailable"
			default:
				if report != nil {
					report("")
				}
				return false
			}
		}
		if len(paused) > 0 {
			w.reply <- Admission{Err: paused}
			return true
		}
		if len(unready) > 0 && awaited == "" {
			w.reply <- Admission{Err: unready}
			return true
		}
		if awaited != "" {
			if report != nil {
				report(awaited)
			}
			return false
		}
		reason, failure := "no_runner", ErrRunnersDisabled
		if unchosen {
			reason, failure = "no_tool", ErrToolsNotChosen
		}
		if len(limits) == 0 && report != nil {
			report(reason)
			return false
		}
		if len(limits) > 0 {
			failure = &CapacityRefusal{Limits: limits}
		}
		w.reply <- Admission{Err: failure}
		return true
	})
}

// compact keeps, of the closed idle checkouts of the runners collect
// names, the first of each runner's repository.
func compact(locations map[string]*location, collect func(string) bool) bool {
	count := len(locations)
	repositories := map[[2]string]bool{}
	for _, key := range slices.Sorted(maps.Keys(locations)) {
		place := locations[key]
		if !collect(place.Runner) || !place.Closed || place.running {
			continue
		}
		repository := [2]string{place.Runner, place.Repository}
		if repositories[repository] {
			delete(locations, key)
		}
		repositories[repository] = true
	}
	return len(locations) != count
}

// PreparationImages are the images the runners hold for member runs: the
// registered workspaces' declared images under data, and those of the runs
// waiting or running, which may come from outside the registry or from a
// declaration since edited.
func (h *Hub) preparationImages(data, templates string) []ci.Image {
	images := map[ci.Image]bool{}
	add := func(image *config.BaseImage) {
		for architecture, digest := range image.Digests {
			images[ci.Image{Reference: image.Reference, Architecture: architecture, Digest: digest}] = true
		}
	}
	if workspaces, err := registeredWorkspaces(data); err != nil {
		h.log.Warn("cannot read member workspaces", "error", err)
	} else {
		for _, workspace := range workspaces {
			image, err := config.ReadBaseImage(filepath.Join(workspace, ".guildbotics", "config"), templates)
			if err != nil {
				h.log.Warn("cannot read member image", "error", err)
			} else if image != nil {
				add(image)
			}
		}
	}
	h.mu.Lock()
	for _, w := range h.waiting {
		if w.work.checkout != nil && w.work.checkout.Snapshot.image != nil {
			add(w.work.checkout.Snapshot.image)
		}
	}
	for _, run := range h.active {
		if run.work.checkout != nil && run.work.checkout.Snapshot.image != nil {
			add(run.work.checkout.Snapshot.image)
		}
	}
	h.mu.Unlock()
	out := slices.Collect(maps.Keys(images))
	slices.SortFunc(out, func(a, b ci.Image) int {
		return cmp.Or(cmp.Compare(a.Reference, b.Reference), cmp.Compare(a.Architecture, b.Architecture), cmp.Compare(a.Digest, b.Digest))
	})
	return out
}

// buildCaches are the build caches the runners keep: one per registered
// workspace's member. A workspace without a team has none; any other
// failure to read one is an error.
func buildCaches(data, identityRoot string) ([]string, error) {
	workspaces, err := registeredWorkspaces(data)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, workspace := range workspaces {
		people, err := cacheMembers(workspace, identityRoot)
		if err != nil {
			return nil, err
		}
		for _, person := range people {
			keep[BuildCacheKey(workspace, person)] = true
		}
	}
	return slices.Sorted(maps.Keys(keep)), nil
}

func cacheMembers(workspace, identityRoot string) ([]string, error) {
	configDir := filepath.Join(workspace, ".guildbotics", "config")
	var people []string
	team, err := config.LoadTeam(configDir, identityRoot)
	if errors.Is(err, os.ErrNotExist) && errorPath(err) == filepath.Join(configDir, "team", "project.yml") {
		return people, nil
	}
	if err != nil {
		return nil, err
	}
	for _, member := range team.Members {
		people = append(people, member.PersonID)
	}
	return people, nil
}

// errorPath is the configuration file err is about, if any.
func errorPath(err error) string {
	if file, ok := errors.AsType[*config.FileError](err); ok {
		return file.Path
	}
	if path, ok := errors.AsType[*os.PathError](err); ok {
		return path.Path
	}
	return ""
}

// BuildCacheKey names the build cache of person's runs from workspace on
// a runner.
func BuildCacheKey(workspace, person string) string {
	return environment.VolumeKey(environment.BuildCacheDir(workspace, person))
}

func registeredWorkspaces(data string) ([]string, error) { return workspace.Registered(data) }

func addSaturating(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

func subSaturating(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func boolInt(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }
