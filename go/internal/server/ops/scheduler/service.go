// Package scheduler selects work for each active member.
package scheduler

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
)

type Service struct {
	mu       sync.Mutex
	state    Status
	current  *running
	boundary *execution.Boundary
	now      func() time.Time
	Tick     func(time.Duration) <-chan time.Time
}

func New(boundary *execution.Boundary, now func() time.Time) *Service {
	return &Service{state: Status{State: "stopped"}, boundary: boundary, now: now, Tick: time.Tick}
}

type Status struct {
	State           string  `json:"state"`
	Running         bool    `json:"running"`
	Started         *string `json:"started_at"`
	Stopped         *string `json:"stopped_at"`
	Workers         *int    `json:"worker_count"`
	Members         *int    `json:"active_member_count"`
	Cycles          *int    `json:"cycle_count"`
	Failures        *int    `json:"cycle_failure_count"`
	ErrorLimit      *uint8  `json:"max_consecutive_errors"`
	RoutineInterval *uint16 `json:"routine_interval_minutes"`
	Scheduled       *bool   `json:"scheduled_source_enabled"`
	Routine         *bool   `json:"routine_source_enabled"`
	EventQueue      *bool   `json:"event_queue_source_enabled"`
	Error           *string `json:"error"`
}

type Options struct {
	Setting      commands.Setting
	Runner       *commands.Runner
	Host         *branvil.App
	AttemptLimit int
	Chat         ChatReceiver
	CheckSecrets func() error
	// Stopping reports the server's shutdown after any earlier drain.
	Stopping func() bool
}

type ChatReceiver interface {
	Next(context.Context, string) (*ChatWork, error)
	Receive(context.Context, string) error
	Status(map[string]any)
}

// ChatWork is a receiving provider's next workflow, admitted by this scheduler.
type ChatWork struct {
	Request  protocol.RunRequest
	Work     commands.Work
	EventIDs []string
	Settle   func(context.Context, *commands.Refusal) error
}

type running struct {
	id                string
	settings          Settings
	opts              Options
	stop              context.CancelFunc
	cancel            context.CancelCauseFunc
	interrupt         context.CancelFunc
	interrupted       <-chan struct{}
	done              chan struct{}
	lock              *base.FileLock
	members           []*member
	events            execution.EventBus
	ownSession        bool
	receptionFailedAt string
	// place is the manual slot a manual ticket run holds.
	place *commands.Place
	// starting makes counting and moving a ticket one step for all members.
	starting sync.Mutex
}

var ErrServerStopping = errors.New("server is stopping")

type AlreadyRunning struct{ Owner map[string]any }

func (e *AlreadyRunning) Error() string { return "service_already_running" }

type StartError struct {
	Code string
	Err  error
}

func (e *StartError) Error() string { return e.Err.Error() }
func (e *StartError) Unwrap() error { return e.Err }

func (s *Service) Start(ctx context.Context, opts Options) error {
	for {
		s.mu.Lock()
		drained := s.boundary.Drained()
		if drained == nil {
			break
		}
		done := drained
		if s.current != nil {
			done = s.current.done
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-drained:
		}
		s.boundary.Reopen(drained)
	}
	defer s.mu.Unlock()
	if opts.Stopping != nil && opts.Stopping() {
		return ErrServerStopping
	}
	if s.current != nil {
		return nil
	}
	ws := opts.Setting.Workspace
	if ws == "" {
		stamp := base.FormatRFC3339(s.now().UTC())
		message := base.T("en", "app_api.errors.service_start_failed")
		s.state = Status{State: "failed", Started: &stamp, Stopped: &stamp, Error: &message}
		return &StartError{Code: "config_not_found", Err: errors.New("no workspace selected")}
	}
	settings, err := ReadSettings(ws)
	if err != nil {
		return &StartError{Code: "service_settings_invalid", Err: err}
	}
	if opts.CheckSecrets != nil {
		if err := opts.CheckSecrets(); err != nil {
			return err
		}
	}
	path := filepath.Join(opts.Setting.Data, "run", "service.lock")
	lock, err := execution.TakeLock(ctx, path)
	if err != nil {
		return err
	}
	if lock == nil {
		var owner map[string]any
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &owner)
		}
		return &AlreadyRunning{Owner: owner}
	}
	keepLock := false
	defer func() {
		if !keepLock {
			lock.Release()
		}
	}()
	id := strings.ReplaceAll(uuid.NewString(), "-", "")
	started := base.FormatRFC3339(s.now().UTC())
	canonical, err := filepath.EvalSymlinks(ws)
	if err != nil {
		return err
	}
	if err := execution.WriteOwner(lock, map[string]any{
		"pid": os.Getpid(), "service_instance_id": id, "workspace": canonical, "started_at": started,
	}); err != nil {
		return err
	}
	diagnostics := opts.Setting.Recorder.Diagnostics(ws)
	_, serverSession := diagnostics.SystemTraceID()
	if !serverSession {
		if err := diagnostics.StartSystemSession(id); err != nil {
			opts.Setting.Log.Warn("cannot start system transcript", "error", err)
		}
	}
	run := &running{id: id, settings: settings, opts: opts, lock: lock, done: make(chan struct{}),
		events: execution.EventBus{Diagnostics: diagnostics, Now: s.now}, ownSession: !serverSession}
	s.state = Status{State: "starting", Running: true, Started: &started}
	run.announce(s.state)
	now := wallTime(s.now().Local())
	members, err := makeMembers(opts, now, "")
	if err == nil && settings.Scheduled {
		for _, member := range members {
			if err = member.restoreSchedules(ws, now); err != nil {
				break
			}
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		s.state.State, s.state.Running = "failed", false
		message := base.T("en", "app_api.errors.service_start_failed")
		s.state.Error = &message
		run.announce(s.state)
		if run.ownSession {
			_ = diagnostics.FinishSystemSession()
		}
		return err
	}
	workerCtx, cancel := context.WithCancelCause(context.Background())
	stopCtx, stop := context.WithCancel(workerCtx)
	patrolCtx, interrupt := context.WithCancel(context.Background())
	run.interrupted = patrolCtx.Done()
	run.members, run.stop, run.cancel, run.interrupt = members, stop, cancel, interrupt
	run.opts.Setting.LastParticipation = run.lastParticipation
	people := make([]string, 0, len(members))
	for _, worker := range members {
		people = append(people, worker.person)
	}
	s.boundary.Members(people)
	zero, count := 0, len(members)
	s.state = Status{State: "running", Running: true, Started: &started, Workers: &count, Members: &count,
		Cycles: &zero, Failures: &zero, ErrorLimit: &settings.ErrorLimit, RoutineInterval: &settings.RoutineInterval,
		Scheduled: &settings.Scheduled, Routine: &settings.Routine, EventQueue: &settings.EventQueue}
	s.current, keepLock = run, true
	run.announce(s.state)
	if settings.EventQueue {
		run.announceEvents("starting", s.state)
		run.announceEvents("running", s.state)
	}
	var subscription *branvil.Subscription
	if opts.Host != nil {
		subscription = opts.Host.Events.Subscribe()
	}
	go s.serve(run, stopCtx, workerCtx, subscription)
	return nil
}

func (s *Service) serve(run *running, stop, ctx context.Context, subscription *branvil.Subscription) {
	var workers, reception sync.WaitGroup
	var panicked atomic.Bool
	if subscription != nil {
		reception.Go(func() {
			defer subscription.Cancel()
			for {
				notice, ok := subscription.Next(stop)
				if !ok {
					return
				}
				if wakesPatrol(notice) {
					s.boundary.Wake("")
				}
			}
		})
	}
	reception.Go(func() {
		followAwake(stop, run.opts.Setting.Workspace, run.settings.KeepAwake, run.opts.Runner.KeepAwake)
	})
	for _, member := range run.members {
		if run.settings.EventQueue && run.opts.Chat != nil {
			reception.Go(func() {
				var err error
				defer func() {
					panicked := recover() != nil
					s.mu.Lock()
					defer s.mu.Unlock()
					if stop.Err() != nil {
						return
					}
					run.opts.Setting.Log.Error("chat receiver stopped unexpectedly", "person", member.person, "panic", panicked, "error", err)
					if run.receptionFailedAt == "" {
						run.receptionFailedAt = base.FormatRFC3339(s.now().UTC())
						run.announceEvents("failed", s.state)
					}
				}()
				err = run.opts.Chat.Receive(stop, member.person)
			})
		}
		workers.Go(func() {
			defer func() {
				if recover() != nil {
					panicked.Store(true)
				}
				s.mu.Lock()
				count := *s.state.Workers - 1
				s.state.Workers = &count
				s.mu.Unlock()
			}()
			type completion struct {
				source string
				result outcome
				finish func(outcome)
			}
			completed := make(chan completion)
			var placing <-chan struct{}
			inFlight := 0
			member.dispatch = func(source string, runWork func(context.Context) outcome, finish func(outcome)) outcome {
				placed := make(chan struct{})
				placing = placed
				inFlight++
				go func() {
					ready := sync.OnceFunc(func() { close(placed) })
					result := failed
					defer func() {
						if recover() != nil {
							panicked.Store(true)
						}
						completed <- completion{source, result, finish}
						ready()
					}()
					result = runWork(execution.OnPlaced(ctx, ready))
				}()
				return launched
			}
			consecutive := uint8(0)
			record := func(source string, result outcome) {
				s.mu.Lock()
				if result == failed {
					failures := *s.state.Failures + 1
					s.state.Failures = &failures
				}
				s.mu.Unlock()
				if source == "scheduled" {
					return
				}
				switch result {
				case failed:
					if consecutive < run.settings.ErrorLimit {
						consecutive++
						if consecutive == run.settings.ErrorLimit {
							run.events.Publish("scheduler.worker.failed", map[string]any{
								"source": source, "consecutive_errors": consecutive, "consecutive_error_limit": run.settings.ErrorLimit,
							}, execution.Origin{Source: "scheduler", Person: member.person, Attributes: map[string]any{"service_run_id": run.id}})
							member.notifyWorkerStop(ctx, run)
						}
					}
				case succeeded:
					if consecutive < run.settings.ErrorLimit {
						consecutive = 0
					}
				}
			}
			finish := func(done completion) {
				inFlight--
				record(done.source, done.result)
				if done.finish != nil {
					done.finish(done.result)
				}
			}
			tick := s.Tick(5 * time.Second)
			stopSignal := stop.Done()
			selectWork := true
			for {
				for inFlight > 0 {
					select {
					case done := <-completed:
						finish(done)
						continue
					default:
					}
					break
				}
				if stop.Err() != nil || consecutive >= run.settings.ErrorLimit {
					for inFlight > 0 {
						finish(<-completed)
					}
					return
				}
				if selectWork && placing == nil && !s.boundary.Waiting(member.person) {
					result := member.cycle(ctx, run, s.boundary.TakeWake(member.person), s.now().Local())
					s.mu.Lock()
					cycles := *s.state.Cycles + 1
					s.state.Cycles = &cycles
					s.mu.Unlock()
					if result == failed {
						record(member.lastSource, result)
					}
					selectWork = false
					continue
				}
				select {
				case done := <-completed:
					finish(done)
				case <-placing:
					placing, selectWork = nil, true
				case request := <-member.requests:
					request(ctx, placing == nil && !s.boundary.Waiting(member.person) && stop.Err() == nil)
				case <-tick:
					selectWork = true
				case <-stopSignal:
				}
			}
		})
	}
	workers.Wait()
	run.stop()
	reception.Wait()
	run.interrupt()
	run.cancel(nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	stopped := base.FormatRFC3339(s.now().UTC())
	s.state.Stopped, s.state.Running = &stopped, false
	s.state.State, s.state.Error = "stopped", nil
	if panicked.Load() {
		message := base.T("en", "app_api.errors.service_worker_failed")
		s.state.State, s.state.Error = "failed", &message
	}
	run.announce(s.state)
	if run.settings.EventQueue {
		run.announceEvents("stopped", s.state)
	}
	if run.ownSession {
		if err := run.events.Diagnostics.FinishSystemSession(); err != nil {
			run.opts.Setting.Log.Warn("cannot finish system transcript", "error", err)
		}
	}
	run.lock.Release()
	s.current = nil
	close(run.done)
}

func (s *Service) Stop(force, interrupt bool) {
	s.mu.Lock()
	drainedSignal := s.boundary.Drain()
	idle := drainedSignal
	if force {
		s.boundary.Cancel()
	}
	run := s.current
	var stopped <-chan struct{}
	if run != nil {
		run.stop()
		if force {
			run.cancel(context.Canceled)
		} else if interrupt {
			run.interrupt()
		}
		if s.state.State != "stopping" {
			s.state.State = "stopping"
			run.announce(s.state)
			if run.settings.EventQueue {
				run.announceEvents("stopping", s.state)
			}
		}
		stopped = run.done
	}
	s.mu.Unlock()
	drained := func() {
		if stopped != nil {
			<-stopped
		}
		<-idle
		s.boundary.Reopen(drainedSignal)
	}
	if !force {
		drained()
		return
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for stopped != nil || idle != nil {
		select {
		case <-stopped:
			stopped = nil
		case <-idle:
			idle = nil
		case <-timer.C:
			s.mu.Lock()
			if run != nil && s.current == run {
				message := base.T("en", "app_api.errors.service_stop_timeout")
				s.state.State, s.state.Error = "failed", &message
				run.announce(s.state)
			}
			s.mu.Unlock()
			go func(stopped, idle <-chan struct{}) {
				if stopped != nil {
					<-stopped
				}
				if idle != nil {
					<-idle
				}
				s.boundary.Reopen(drainedSignal)
			}(stopped, idle)
			return
		}
	}
	s.boundary.Reopen(drainedSignal)
}

func statusObject(status Status) map[string]any {
	raw, _ := json.Marshal(status)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func (r *running) announce(status Status) {
	payload := statusObject(status)
	payload["target"] = "scheduler"
	r.events.Publish("scheduler."+status.State, payload, execution.Origin{Source: "scheduler", Attributes: map[string]any{"service_run_id": r.id}})
}

func (r *running) announceEvents(phase string, status Status) {
	payload := eventStatus(status, phase, r.receptionFailedAt)
	// Stopped, nothing is received any more.
	if r.opts.Chat != nil && phase != "stopped" {
		r.opts.Chat.Status(payload)
	}
	r.events.Publish("events."+phase, payload, execution.Origin{Source: "events", Attributes: map[string]any{"service_run_id": r.id}})
}

func eventStatus(status Status, phase, failedAt string) map[string]any {
	if phase == "running" && failedAt != "" {
		phase = "failed"
	}
	m := statusObject(Status{State: phase, Running: phase != "stopped" && phase != "failed"})
	if phase != "stopped" || status.EventQueue != nil && *status.EventQueue {
		m["started_at"], m["stopped_at"], m["cycle_count"] = status.Started, status.Stopped, status.Cycles
	}
	if phase == "failed" {
		m["stopped_at"], m["error"] = failedAt, base.T("en", "app_api.errors.service_worker_failed")
	}
	m["target"], m["subscription_count"], m["listener_count"], m["events_drained_count"] = "events", 0, 0, 0
	m["events_auth_failed_count"], m["events_auth_failed_persons"], m["events_chat_provider"] = 0, []string{}, ""
	m["events_missing_credential_count"], m["events_missing_credential_persons"] = 0, []string{}
	m["events_missing_channel_count"], m["events_missing_channel_persons"], m["events_error_count"] = 0, []string{}, 0
	return m
}

func (s *Service) View() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.state
	scheduled := statusObject(status)
	scheduled["target"] = "scheduler"
	for _, key := range []string{"subscription_count", "listener_count", "events_drained_count", "events_auth_failed_count", "events_missing_credential_count"} {
		scheduled[key] = nil
	}
	scheduled["events_auth_failed_persons"], scheduled["events_missing_credential_persons"], scheduled["events_chat_provider"] = []string{}, []string{}, ""
	routines := make([]heartbeat, 0)
	phase, failedAt := "stopped", ""
	if run := s.current; run != nil {
		if run.settings.EventQueue && status.State == "running" {
			phase, failedAt = "running", run.receptionFailedAt
		}
		for _, m := range run.members {
			if row := m.heartbeat.Load(); row != nil {
				routines = append(routines, *row)
			}
		}
	}
	scheduled["member_routines"] = routines
	events := eventStatus(status, phase, failedAt)
	if run := s.current; run != nil && run.opts.Chat != nil {
		run.opts.Chat.Status(events)
	}

	return map[string]any{"scheduler": scheduled, "events": events,
		"active_works": s.boundary.Active(), "has_active_work": status.Running || s.boundary.Busy()}
}

// RequestShutdown snapshots the service after any in-flight start and
// closes admission before another start or stop can change the result.
func (s *Service) RequestShutdown(request func(bool), force bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	running := s.state.State == "running"
	request(force)
	return running
}

// TicketLoad is the workspace's In progress tickets against the limit.
type TicketLoad struct {
	Count    int  `json:"count"`
	Limit    int  `json:"limit"`
	Deferred bool `json:"deferred"`
}

// TicketLoad is nil while no member runs.
func (s *Service) TicketLoad(ctx context.Context) (*TicketLoad, error) {
	s.mu.Lock()
	run := s.current
	s.mu.Unlock()
	if run == nil || len(run.members) == 0 {
		return nil, nil
	}
	// Every member reads the same workspace.
	tickets := run.members[0].tickets
	if tickets == nil {
		return nil, base.ServiceDiagnostic(base.ServiceUnsupported, "app_api.errors.code_host_not_configured", nil)
	}
	count, err := tickets.InProgressTicketCount(ctx)
	if err != nil {
		return nil, err
	}
	limit := int(run.settings.TicketLimit)
	return &TicketLoad{Count: count, Limit: limit, Deferred: count >= limit}, nil
}

func wakesPatrol(notice branvil.Notice) bool {
	if notice.Reset {
		return true
	}
	if notice.Change.Actor != nil && string(*notice.Change.Actor) == "agent" {
		return false
	}
	switch notice.Change.Kind {
	case "ticket", "pull", "repo", "check", "verification", "upstream":
		return true
	default:
		return false
	}
}

// WhileStopped excludes starting the service while its receive state is reset.
func (s *Service) WhileStopped(apply func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != nil {
		return ErrRunning
	}
	return apply()
}

var ErrRunning = errors.New("runtime_running")

// ActiveCount counts the runs that are still holding an execution lease.
func (s *Service) ActiveCount() int { return len(s.boundary.Active()) }
