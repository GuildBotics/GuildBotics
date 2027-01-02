package api_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

const schedulerURL = api.Prefix + "/scheduler"
const patrol = "workflows/ticket_driven_workflow"

func replaceFixtureFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setRoutine(t *testing.T, f *servertest.Fixture, line string, limit int) {
	t.Helper()
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"),
		fmt.Sprintf("scheduled: false\nevent_queue: false\nmax_consecutive_errors: %d\nroutine_interval_minutes: 60\n", limit))
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"),
		"is_active: true\nroutine_commands:\n  - "+line+"\n")
}

func serviceState(t *testing.T, f *servertest.Fixture) map[string]any {
	t.Helper()
	return f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["scheduler"].(map[string]any)
}

func stopScheduler(t *testing.T, f *servertest.Fixture, force bool) map[string]any {
	t.Helper()
	r := f.Call(t, "POST", schedulerURL+"/stop", map[string]any{"force": force})
	if r.Status != http.StatusOK {
		t.Fatalf("scheduler stop: %d %s", r.Status, r.Body)
	}
	return r.JSON(t)
}

func TestKeepAwakeFollowsReadableSettingsAndReleasesItsHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started, released := 0, 0
		pkg := must(filepath.Abs("../../../../guildbotics"))
		f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, HoldAwake: func() func() {
			started++
			return func() { released++ }
		}}), pkg)
		path := filepath.Join(f.Workspace(), ".guildbotics/local/service.yml")
		save := func(value string) {
			t.Helper()
			if err := base.AtomicWrite(path, []byte("routine: false\nevent_queue: false\nkeep_awake: "+value)); err != nil {
				t.Fatal(err)
			}
		}
		save("true")
		f.RunService(t)
		check := func(wantStart, wantRelease int) {
			t.Helper()
			synctest.Wait()
			if started != wantStart || released != wantRelease {
				t.Fatalf("holds started %d released %d, want %d and %d", started, released, wantStart, wantRelease)
			}
		}
		check(1, 0)
		update := func(value string, starts, releases int) {
			t.Helper()
			save(value)
			time.Sleep(time.Second)
			check(starts, releases)
		}
		update("true\n", 1, 0)
		update("[broken", 1, 0)
		update("false", 1, 1)
		update("true", 2, 1)
		stopScheduler(t, f, false)
		check(2, 2)
	})
}

func TestSchedulerRejectsStartBeforeAdmissionWithoutChangingStatus(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	before := must(json.Marshal(f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t), json.Deterministic(true)))
	unauthed := f.Do(t, f.Request(t, "POST", schedulerURL+"/start", map[string]any{}))
	if unauthed.Status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated start: %d", unauthed.Status)
	}
	lock := must(base.TryLock(filepath.Join(f.Data(), "run/service.lock")))
	if lock == nil {
		t.Fatal("service lock unavailable")
	}
	denied := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
	lock.Release()
	if denied.Status != http.StatusConflict || denied.JSON(t)["code"] != "service_already_running" {
		t.Fatalf("%d %s", denied.Status, denied.Body)
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "[invalid")
	denied = f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
	if denied.Status != http.StatusBadRequest || denied.JSON(t)["code"] != "service_settings_invalid" {
		t.Fatalf("%d %s", denied.Status, denied.Body)
	}
	after := must(json.Marshal(f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t), json.Deterministic(true)))
	if !bytes.Equal(before, after) {
		t.Fatalf("status changed: %s -> %s", before, after)
	}
}

func TestSchedulerStartWithoutWorkspaceAndWhileStopping(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	denied := f.Call(t, "POST", schedulerURL+"/start", nil)
	if denied.Status != http.StatusBadRequest || denied.JSON(t)["code"] != "config_not_found" {
		t.Fatalf("%d %s", denied.Status, denied.Body)
	}
	f.API.Shutdown.Request(false)
	denied = f.Call(t, "POST", schedulerURL+"/start", nil)
	if denied.Status != http.StatusServiceUnavailable || denied.JSON(t)["code"] != "server_stopping" {
		t.Fatalf("%d %s", denied.Status, denied.Body)
	}
}

func TestConfigBrokenMemberShowsTheProblemOnTheTeam(t *testing.T) {
	f, _ := runFixture(t, nil)
	path := filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml")
	replaceFixtureFile(t, path, "routine_commands: [unclosed")
	response := f.Call(t, "GET", api.Prefix+"/team", nil)
	if response.Status != 200 || !strings.Contains(response.JSON(t)["problem"].(string), "member.yml") {
		t.Fatalf("team: %d %s", response.Status, response.Body)
	}
}

func TestSchedulerReportsBrokenMemberFileAndCanStartAfterItIsFixed(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	path := filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml")
	for _, contents := range []string{"routine_commands: [unclosed", "is_active: true\ntask_schedules: [{command: functions/talk_as hi, schedules: [at noon]}]"} {
		replaceFixtureFile(t, path, contents)
		denied := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
		body := denied.JSON(t)
		if denied.Status != http.StatusBadRequest || body["code"] != "member_config_invalid" || body["context"].(map[string]any)["path"] != path {
			t.Fatalf("%d %s", denied.Status, denied.Body)
		}
		if status := serviceState(t, f); status["state"] != "failed" || status["running"] != false {
			t.Fatal(status)
		}
	}
	replaceFixtureFile(t, path, "is_active: true\ntask_schedules: [{command: functions/talk_as hi, schedules: ['0 0 1 1 *']}]")
	view := f.RunService(t)
	if view["scheduler"].(map[string]any)["running"] != true {
		t.Fatal(view)
	}
	_ = stopScheduler(t, f, false)
	system, err := filepath.Glob(filepath.Join(f.Workspace(), ".guildbotics/local/run/sessions/system-*.jsonl"))
	if err != nil || len(system) != 3 {
		t.Fatalf("%v %v", system, err)
	}
	var transitions []string
	var ids []any
	for _, path := range system {
		for line := range strings.Lines(string(must(os.ReadFile(path)))) {
			var event map[string]any
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if typ, _ := event["type"].(string); strings.HasPrefix(typ, "scheduler.") {
				transitions = append(transitions, typ)
				ids = append(ids, event["attributes"].(map[string]any)["service_run_id"])
			}
		}
	}
	if !slices.Equal(transitions, []string{"scheduler.starting", "scheduler.failed", "scheduler.starting", "scheduler.failed", "scheduler.starting", "scheduler.running", "scheduler.stopping", "scheduler.stopped"}) ||
		ids[0] != ids[1] || ids[0] == ids[4] {
		t.Fatalf("%v %v", transitions, ids)
	}
}

func TestSchedulerRecordsRoutineSlotAndStopsAfterRepeatedFailure(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				given := make(chan environment.Entry, 1)
				f, _ := runFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
					given <- e
					if failure {
						return wire.CommandReplyJson{}, errors.New("fixture failure")
					}
					return wire.CommandReplyJson{}, nil
				})
				setRoutine(t, f, "functions/talk_as hello", 1)
				f.RunService(t)
				entry := <-given
				request := must(envtest.Request(entry))
				synctest.Wait()
				runs := must(observability.OpenRunStore(f.Workspace()).Records())
				if request.Name != "functions/talk_as" || !slices.Equal(request.Args, []string{"hello"}) || len(runs) != 1 {
					t.Fatalf("%+v %+v", request, runs)
				}
				run := runs[0]
				if run.MemberID != member || run.Source != "routine" || run.WorkKind != "functions/talk_as hello" ||
					run.WorkIdentity["slot_kind"] != "routine" || len(run.WorkIdentity["slot"]) != len("2006-01-02T15:04:05") {
					t.Fatal(run)
				}
				state := serviceState(t, f)
				if failure {
					if run.Status != observability.Failed || state["cycle_failure_count"] != float64(1) || state["worker_count"] != float64(0) {
						t.Fatalf("%+v %v", run, state)
					}
				} else if run.Status != observability.Succeeded || len(state["member_routines"].([]any)) != 1 {
					t.Fatalf("%+v %v", run, state)
				}
				stopScheduler(t, f, false)
			})
		})
	}
}

func TestScheduledFailuresLeaveOtherCommandsAndPatrolRunning(t *testing.T) {
	t.Parallel()
	entered, release := make(chan string, 3), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	guest := envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, err := envtest.Request(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if request.Name == "check" {
			return wire.CommandReplyJson{}, nil
		}
		entered <- request.Name
		select {
		case <-ctx.Done():
			return wire.CommandReplyJson{}, ctx.Err()
		case <-release:
			return wire.CommandReplyJson{}, nil
		}
	})
	f, clock, tick := scheduledFixture(t, guest, "routine_interval_minutes: 1\nmax_consecutive_errors: 1\n", `routine_commands: [check]
task_schedules:
  - {command: long, schedules: ['* * * * *']}
  - {command: nonexistent-command, schedules: ['* * * * *']}
  - {command: another-missing-command, schedules: ['* * * * *']}
  - {command: later, schedules: ['* * * * *']}
`)
	t.Cleanup(unblock)
	for _, name := range []string{"long", "later", "check"} {
		replaceFixtureFile(t, configPath(f, "commands/"+name+".md"), "---\nbrain: none\n---\n")
	}
	f.RunService(t)
	awaitRun(t, f, member)
	clock.Advance(time.Minute)
	tick()
	select {
	case name := <-entered:
		if name != "long" {
			t.Fatalf("ran %s before the long work", name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("scheduled work did not start")
	}
	waitForScheduler(t, f, "keep patrolling", func(state map[string]any) bool {
		if state["worker_count"] == float64(0) {
			t.Fatal("scheduled failure stopped patrol")
		}
		rows := state["member_routines"].([]any)
		return len(rows) == 1 && rows[0].(map[string]any)["last_routine_at"] == base.FormatRFC3339(clock.Now())
	})
	unblock()
	until(t, "second patrol", func() bool { return len(must(observability.OpenRunStore(f.Workspace()).MemberRecords(member))) == 6 })
	stopScheduler(t, f, false)
	records := must(observability.OpenRunStore(f.Workspace()).MemberRecords(member))
	status := map[string]observability.RunState{}
	for _, record := range records {
		status[record.WorkKind] = record.Status
	}
	if len(status) != 5 || status["long"] != observability.Succeeded || status["later"] != observability.Succeeded || status["check"] != observability.Succeeded || status["nonexistent-command"] != observability.Failed || status["another-missing-command"] != observability.Failed {
		t.Fatalf("scheduled results %v", status)
	}
}

func TestSchedulerDrainsOrForcesARunningCommand(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprint(force), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			f, _ := runFixture(t, func(ctx context.Context, _ environment.Entry) (wire.CommandReplyJson, error) {
				close(started)
				select {
				case <-release:
					return wire.CommandReplyJson{}, nil
				case <-ctx.Done():
					return wire.CommandReplyJson{}, ctx.Err()
				}
			})
			replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/commands/hold.en.md"),
				"---\nname: hold\nread_only: false\n---\nHold for the fixture.\n")
			setRoutine(t, f, "hold", 3)
			f.RunService(t)
			<-started
			status := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)
			if len(status["active_works"].([]any)) != 1 {
				t.Fatalf("active work: %v", status)
			}
			result := make(chan servertest.Response, 1)
			go func() { result <- f.Call(t, "POST", schedulerURL+"/stop", map[string]any{"force": force}) }()
			if !force {
				deadline := time.Now().Add(5 * time.Second)
				for serviceState(t, f)["state"] != "stopping" {
					if time.Now().After(deadline) {
						t.Fatal("service did not start draining")
					}
					time.Sleep(time.Millisecond)
				}
				select {
				case <-result:
					t.Fatal("stop returned while its worker was active")
				default:
				}
				response := f.Call(t, "POST", api.Prefix+"/shutdown", map[string]any{"interrupt": true})
				close(release)
				if response.Status != http.StatusAccepted || response.JSON(t)["service_running"] != false {
					t.Fatalf("%d %s", response.Status, response.Body)
				}
			}
			stopped := (<-result).JSON(t)
			if stopped["has_active_work"] != false {
				t.Fatal(stopped)
			}
			runs := must(observability.OpenRunStore(f.Workspace()).Records())
			want := observability.Succeeded
			if force {
				want = observability.Cancelled
			}
			if len(runs) != 1 || runs[0].Status != want {
				t.Fatal(runs)
			}

		})
	}
}

// Finish the server's stop during the hub status announcement, before
// the shutdown handler can send its response.
type shutdownHost struct {
	http.Handler
	server *api.API
}

func (h shutdownHost) MemberApp() *branvil.App {
	if h.server.Shutdown.Stopping() {
		h.server.StopService(false, h.server.Shutdown.Interrupting())
	}
	return nil
}

func TestShutdownReportsServiceBeforeDrain(t *testing.T) {
	f, _ := runFixture(t, nil)
	f.RunService(t)
	f.API.AttachCodeHost(shutdownHost{http.NotFoundHandler(), f.API})
	response := f.Call(t, "POST", api.Prefix+"/shutdown", map[string]any{"interrupt": true, "reason": "update"})
	if response.Status != http.StatusAccepted || response.JSON(t)["service_running"] != true {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	if state := serviceState(t, f); state["state"] != "stopped" {
		t.Fatalf("shutdown did not finish during announcement: %v", state)
	}
}

type schedulerBranvil struct{ *branvil.Service }

func (h schedulerBranvil) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Service.Handler().ServeHTTP(w, r)
}
func (h schedulerBranvil) MemberApp() *branvil.App { return h.App }

func patrolFixture(t *testing.T, f *servertest.Fixture) (*branviltest.Server, string) {
	t.Helper()
	return patrolOn(t, f, branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{}))
}

// patrolOn is patrolFixture with the code host server.
func patrolOn(t *testing.T, f *servertest.Fixture, server *branviltest.Server) (*branviltest.Server, string) {
	t.Helper()
	ws := f.Workspace()
	if err := server.Service.Store.Write(func(w *store.Writer) error {
		_, err := branvil.InsertWorkspace(w, "testing", &ws)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	server.Member(branviltest.OwnerToken, member, "agent")
	const repo = "testing/demo"
	server.Want(201, "POST", "/repos", branviltest.OwnerToken, map[string]any{"path": repo})
	f.API.AttachCodeHost(schedulerBranvil{server.Service})
	replaceFixtureFile(t, filepath.Join(ws, ".guildbotics/config/team/project.yml"),
		"language: en\nservices:\n  ticket_service: {name: branvil}\n  code_hosting_service: {name: branvil}\n  chat_service: {name: local}\n")
	return server, "/repos/" + branviltest.Encode(repo) + "/tickets"
}

func readyFixtureTicket(t *testing.T, s *branviltest.Server, path, title string) string {
	t.Helper()
	return s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": title, "lane": "ready", "assignee": member}).S("url")
}

var hostCall = envtest.HostCall

func hostMember(ctx context.Context, e environment.Entry, stdin string, args ...string) error {
	facts, err := envtest.Facts(e)
	if err != nil {
		return err
	}
	status, answer, err := hostCall(ctx, e, "member", map[string]any{"arguments": append(args, "--person", facts.PersonID, "--content-stdin"), "stdin": stdin})
	if err != nil {
		return err
	}
	result, _ := answer["result"].(map[string]any)
	if status != 200 || result["exit_code"] != float64(0) {
		return fmt.Errorf("%v %d %v", args, status, answer)
	}
	return nil
}

func TestSchedulerPatrolRunsTicketThroughGuestWindowAndRecordsCompletion(t *testing.T) {
	t.Parallel()
	entered := make(chan error, 1)
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		work := func() error {
			facts, err := envtest.Facts(e)
			if err != nil {
				return err
			}
			request, err := envtest.Request(e)
			if err != nil {
				return err
			}
			if request.Invocation == nil || request.Invocation.TriggerType != "ticket" || !slices.Equal(request.Args, []string{"--quick"}) {
				return fmt.Errorf("wrong workflow request: %s %v", request.Name, request.Args)
			}
			var task branvil.Task
			if err := json.Unmarshal(request.Invocation.Payload["task"], &task); err != nil {
				return err
			}
			if len(task.Comments) != 1 || task.Comments[0].Author != "Rowan Release" {
				return fmt.Errorf("ticket comments: %v", task.Comments)
			}
			if status, _, err := hostCall(ctx, e, "require_completion", map[string]any{}); err != nil || status == 200 {
				return fmt.Errorf("completion before member call: %d %v", status, err)
			}
			if err := hostMember(ctx, e, "Fixed.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
				return err
			}
			if err := hostMember(ctx, e, "Done.", "task", "complete", "--status", "done"); err != nil {
				return err
			}
			if status, _, err := hostCall(ctx, e, "record_completed", map[string]any{"attempt": 1}); err != nil || status != 200 {
				return fmt.Errorf("record_completed: %d %v", status, err)
			}
			return nil
		}()
		entered <- work
		return wire.CommandReplyJson{}, work
	})
	s, path := patrolFixture(t, f)
	setRoutine(t, f, patrol+" --quick", 3)
	replaceFixtureFile(t, configPath(f, "team/members/rowan/member.yml"), "is_active: false\n")
	replaceFixtureFile(t, filepath.Join(f.Root, "identity/.guildbotics/config/team/members/rowan/identity.yml"), "person_id: rowan\nname: Rowan Release\nperson_type: agent\n")
	rowan := s.Member(branviltest.OwnerToken, "rowan", "agent")
	ticket := readyFixtureTicket(t, s, path, "Fix login")
	s.Want(201, "POST", path+ticket[strings.LastIndex(ticket, "/"):]+"/comments", rowan, map[string]any{"body": "Earlier review"})
	f.RunService(t)
	select {
	case err := <-entered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("patrol did not start")
	}
	if state := serviceState(t, f); state["active_member_count"] != float64(1) {
		t.Fatalf("active members: %v", state["active_member_count"])
	}
	load := f.Call(t, "GET", api.Prefix+"/service/ticket-load", nil)
	if load.Header.Get("Cache-Control") != "no-store" {
		t.Fatal(load.Header)
	}
	if row := load.JSON(t); row["count"] != float64(1) || row["limit"] != float64(5) || row["deferred"] != false {
		t.Fatal(row)
	}
	stopScheduler(t, f, false)
	if stopped := f.Call(t, "GET", api.Prefix+"/service/ticket-load", nil); stopped.Status != 200 || strings.TrimSpace(string(stopped.Body)) != "null" {
		t.Fatalf("stopped load: %d %s", stopped.Status, stopped.Body)
	}
	runs := must(observability.OpenRunStore(f.Workspace()).Records())
	if len(runs) != 1 {
		t.Fatal(runs)
	}
	run := runs[0]
	if run.Status != observability.Succeeded || run.SafeSummary != "Done." || run.Source != "routine" ||
		run.MemberID != member || run.WorkIdentity["ticket_url"] != ticket || run.Result == nil || run.Result.SubjectURL != ticket {
		t.Fatal(run)
	}
}

func TestTicketLoadExplainsTheMissingTicketService(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	f.RunService(t)
	load := f.Call(t, "GET", api.Prefix+"/service/ticket-load", nil)
	if load.Status != 400 || load.JSON(t)["message"] != base.T("en", "app_api.errors.code_host_not_configured") {
		t.Fatalf("%d %s", load.Status, load.Body)
	}
}

func TestGuestRequiredIOStoresFullMaskedReplayAndRefusesDuplicateOrLockedRedaction(t *testing.T) {
	t.Parallel()
	const example = "synthetic-example-value"
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		input := strings.Repeat("α", 600) + example
		payload := map[string]any{"record_id": "abcd", "payload": map[string]any{"prompt": input}}
		if status, _, err := hostCall(ctx, e, "required_io", payload); status != 200 || err != nil {
			return wire.CommandReplyJson{}, fmt.Errorf("required IO: %d %v", status, err)
		}
		if status, _, err := hostCall(ctx, e, "required_io", payload); status == 200 || err != nil {
			return wire.CommandReplyJson{}, fmt.Errorf("duplicate IO: %d %v", status, err)
		}
		return wire.CommandReplyJson{}, nil
	})
	writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())
	secret := must(config.NewSecretStore(writes, config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := secret.Set("SYNTHETIC_TEST_VALUE", example); err != nil {
		t.Fatal(err)
	}
	if r := f.Call(t, "POST", runPath, map[string]any{"command": probe}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	path := filepath.Join(f.Workspace(), ".guildbotics/local/run/required-io/abcd.json")
	data := must(os.ReadFile(path))
	if bytes.Contains(data, []byte(example)) || !bytes.Contains(data, []byte(strings.Repeat("α", 600)+"***")) {
		t.Fatal("the replay was truncated or did not mask the test value")
	}
	f.Keys.Set(servertest.Locked)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if r := f.Call(t, "POST", runPath, map[string]any{"command": probe}); r.Status == 200 {
		t.Fatal("the guest accepted IO with an inaccessible redaction store")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestGuestTranscriptKeepsLocalIOAndBoundsDecisionMetadata(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-recording-value"
	long := strings.Repeat("あ", 900)
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		for _, call := range []struct {
			name string
			args any
		}{
			{"record", map[string]any{"entries": []any{map[string]any{
				"type": "io", "io_type": "llm.response", "payload": map[string]any{"body": long + marker},
				"span": map[string]any{"span_id": "fixture-span", "parent_id": "outer", "call_id": "call", "name": "inference"},
			}}}},
			{"decision_evaluated", map[string]any{"payload": map[string]any{
				"evaluation_id": "fixture-evaluation", "reason": long + " api_key=" + marker,
				"route": "agent", "response_effort": "high", "unneeded": "private",
			}}},
			{"record_completion_missing", map[string]any{"attempt": 1, "max_attempts": 3, "error": "sample " + marker}},
		} {
			code, _, err := hostCall(ctx, e, call.name, call.args)
			if err != nil || code != 200 {
				return wire.CommandReplyJson{}, fmt.Errorf("%s: %d %v", call.name, code, err)
			}
		}
		return wire.CommandReplyJson{TextOutput: facts.TraceID}, nil
	})
	writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())
	secret := must(config.NewSecretStore(writes, config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := secret.Set("TEST_RECORDING_VALUE", marker); err != nil {
		t.Fatal(err)
	}
	reply := f.Call(t, "POST", runPath, map[string]any{"command": probe})
	if reply.Status != 200 {
		t.Fatalf("%d %s", reply.Status, reply.Body)
	}
	id := reply.JSON(t)["trace_id"].(string)
	path := filepath.Join(f.Workspace(), ".guildbotics/local/run/sessions", id+".jsonl")
	raw := must(os.ReadFile(path))
	if bytes.Contains(raw, []byte(marker)) {
		t.Fatal("transcript retained the synthetic secret")
	}
	var seenIO, seenDecision, seenLedger bool
	for line := range strings.Lines(string(raw)) {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		payload, _ := row["payload"].(map[string]any)
		switch row["type"] {
		case "llm.response":
			seenIO = row["kind"] == "io" && row["span_id"] == "fixture-span" && payload["body"] == long+"***"
		case "decision.evaluated":
			seenDecision = row["trace_id"] == id && row["person_id"] == member && row["command"] == probe &&
				payload["evaluation_id"] == "fixture-evaluation" && payload["unneeded"] == nil && payload["reason"] == long+" api_key=***"
		case "workflow.completion_missing":
			seenLedger = payload["attempt"] == float64(1) && payload["max_attempts"] == float64(3) && payload["error"] == "sample ***"
		}
	}
	if !seenIO || !seenDecision || !seenLedger {
		t.Fatalf("trace entries IO=%t decision=%t ledger=%t", seenIO, seenDecision, seenLedger)
	}
}

func TestSchedulerRunsDueCommandsBeforeTheNextRoutine(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Minute)
	var shift atomic.Int64
	guest := envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{}, nil
	})
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg,
		Now: func() time.Time { return start.Add(time.Duration(shift.Load())) },
	}), pkg)
	want := []string{"first", "cron", "second"}
	for _, name := range want {
		replaceFixtureFile(t, configPath(f, "commands/"+name+".md"), "---\nbrain: none\n---\n")
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"),
		"event_queue: false\nroutine_interval_minutes: 1\n")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"),
		"is_active: true\nroutine_commands: [first, second]\ntask_schedules: [{command: cron, schedules: ['* * * * *']}]\n")
	f.RunService(t)
	// Keep the scheduler clock fixed while real network and lock waits
	// progress independently. Both commands become due on the same tick.
	awaitRun(t, f, member)
	shift.Store(int64(time.Minute))
	store := observability.OpenRunStore(f.Workspace())
	until(t, "three scheduler runs settle", func() bool {
		records := must(store.Records())
		return len(records) >= 3 && !slices.ContainsFunc(records, func(r observability.RunRecord) bool {
			return r.FinishedAt == nil
		})
	})
	stopScheduler(t, f, false)

	// Starts are recorded before placement allows another selection.
	// Concurrent guests can reach the fixture in either order.
	var got []string
	for _, event := range diagnostics(t, f, "command.started") {
		got = append(got, event["command"].(string))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("command starts %v, want %v", got, want)
	}
	records := must(store.Records())
	if len(records) != 3 {
		t.Fatal(records)
	}
	var cronRuns int
	for _, record := range records {
		if record.Status != observability.Succeeded {
			t.Fatal(record)
		}
		if record.WorkKind == "cron" {
			cronRuns++
			if record.Source != "scheduled" || record.WorkIdentity["slot_kind"] != "scheduled" {
				t.Fatal(record)
			}
		}
	}
	if cronRuns != 1 {
		t.Fatalf("cron ran %d times", cronRuns)
	}
}

func TestSchedulerRecordsMalformedRoutineWithoutStartingTheGuest(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("malformed command started the guest")
		return wire.CommandReplyJson{}, errors.New("unexpected guest")
	})
	setRoutine(t, f, "functions/talk_as \"unclosed", 1)
	f.RunService(t)
	record := awaitRun(t, f, member)
	stopScheduler(t, f, false)
	if record.Source != "routine" || record.Status != observability.Failed {
		t.Fatal(record)
	}
	trace := observability.NewRecorder(nil).Diagnostics(f.Workspace())
	fact := must(trace.Event(record.RunID, "command.failed"))
	if payload, _ := fact["payload"].(map[string]any); payload["message"] != base.T("ja", "cli.server.command_line_unreadable") {
		t.Fatalf("malformed command diagnostic: %v", fact)
	}
}

func TestSchedulerForceTimeoutKeepsItsLockUntilTheGuestSettles(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	f, _ := runFixture(t, func(_ context.Context, _ environment.Entry) (wire.CommandReplyJson, error) {
		close(entered)
		<-release
		return wire.CommandReplyJson{}, nil
	})
	setRoutine(t, f, "functions/talk_as hello", 3)
	f.RunService(t)
	defer close(release)
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("worker did not enter")
	}
	timeout := stopScheduler(t, f, true)["scheduler"].(map[string]any)
	if timeout["state"] != "failed" || timeout["error"] != base.T("en", "app_api.errors.service_stop_timeout") || timeout["running"] != true {
		t.Fatal(timeout)
	}
	if lock := must(base.TryLock(filepath.Join(f.Data(), "run/service.lock"))); lock != nil {
		lock.Release()
		t.Fatal("service let go of its machine lock before the guest settled")
	}
	other := filepath.Join(f.Root, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	response := f.Call(t, "POST", api.Prefix+"/workspace", map[string]any{"workspace_dir": other})
	answer := response.JSON(t)
	if response.Status != 409 || answer["code"] != "workspace_switch_blocked_by_active_work" {
		t.Fatalf("switch while forced stop has work: %d %v", response.Status, answer)
	}
	assertMissing(t, filepath.Join(f.Data(), "active-workspace.json"))
	if got := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)["workspace"]; got != f.Workspace() {
		t.Fatalf("refused switch selected %v", got)
	}
}

func TestShutdownDuringServiceStart(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var starting, shuttingDown atomic.Bool
	now := func() time.Time {
		if starting.CompareAndSwap(true, false) {
			// Start holds the scheduler lock until it succeeds or fails.
			close(entered)
			<-release
		} else if shuttingDown.CompareAndSwap(true, false) {
			// The shutdown handler timestamps the draining phase.
			close(release)
		}
		return time.Now()
	}
	setup := newSetupFixture(t, servertest.Options{Now: now})
	setup.init(t, nil)
	setup.add(t, agentSetup("alice"))
	f := setup.Fixture
	defer f.API.StopService(true, false)
	started := make(chan servertest.Response, 1)
	starting.Store(true)
	go func() { started <- f.Call(t, "POST", schedulerURL+"/start", nil) }()
	select {
	case <-entered:
	case response := <-started:
		t.Fatalf("start returned early: %s", response.Body)
	}
	shuttingDown.Store(true)
	response := f.Call(t, "POST", api.Prefix+"/shutdown", map[string]any{"reason": "update"})
	if start := <-started; start.Status != http.StatusOK {
		t.Fatalf("start: %s", start.Body)
	}
	if response.Status != http.StatusAccepted || response.JSON(t)["service_running"] != true {
		t.Fatalf("shutdown: %d %s", response.Status, response.Body)
	}
	denied := f.Call(t, "POST", schedulerURL+"/start", nil)
	if denied.Status != http.StatusServiceUnavailable || denied.JSON(t)["code"] != "server_stopping" {
		t.Fatalf("%d %s", denied.Status, denied.Body)
	}
}

func TestSchedulerAcceptedStartOutlivesClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		var gate sync.Once
		var starting atomic.Bool
		now := func() time.Time {
			if starting.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
			return time.Now()
		}
		setup := newSetupFixture(t, servertest.Options{Now: now})
		setup.init(t, nil)
		setup.add(t, agentSetup("alice"))
		f := setup.Fixture
		defer f.API.StopService(true, false)
		unblock := func() { gate.Do(func() { close(release) }) }
		defer unblock()
		replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics", "local", "service.yml"),
			"scheduled: true\nroutine: false\nevent_queue: false\n")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request := f.Request(t, "POST", schedulerURL+"/start", nil, "Authorization", "Bearer "+f.Token).WithContext(ctx)
		result := make(chan error, 1)
		starting.Store(true)
		go func() {
			response, err := f.Client.Do(request)
			if response != nil {
				response.Body.Close()
			}
			result <- err
		}()
		select {
		case <-entered:
		case err := <-result:
			t.Fatalf("start returned before reaching the service clock: %v", err)
		}
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("client error = %v", err)
		}
		f.API.Work.Close()
		unblock()
		f.API.Work.Wait()
		if state := serviceState(t, f); state["running"] != true {
			t.Fatalf("accepted start did not complete: %v", state)
		}
	})
}

func controlRun(t *testing.T, f *servertest.Fixture, id, action string) {
	t.Helper()
	r := f.Call(t, "POST", api.Prefix+"/members/runs/"+id+"/"+action, nil)
	if r.Status != 200 {
		t.Fatalf("%s: %d %s", action, r.Status, r.Body)
	}
	if action == "stop" && finished(t, f, id).Status != observability.Cancelled {
		t.Fatal("run not cancelled")
	}
}

func TestOwnerStopsScheduledCommand(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 5, 10, 0, 0, 0, time.Local)
	var shift atomic.Int64
	started := make(chan string, 4)
	guest := envtest.Guest(func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if req.Name == "cron" {
			started <- req.Invocation.RunID
			<-ctx.Done()
			return wire.CommandReplyJson{}, ctx.Err()
		}
		return wire.CommandReplyJson{}, nil
	})
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg,
		Now: func() time.Time { return start.Add(time.Duration(shift.Load())) },
	}), pkg)
	host, _ := patrolFixture(t, f)
	calls := workStopHook(t, host)
	for _, name := range []string{"cron", "marker"} {
		replaceFixtureFile(t, configPath(f, "commands/"+name+".md"), "---\nbrain: none\n---\n")
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "event_queue: false\nroutine_interval_minutes: 1\n")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"), "is_active: true\nroutine_commands: [marker, "+patrol+"]\ntask_schedules: [{command: cron, schedules: ['1 * * * *']}]\n")
	f.RunService(t)
	awaitRun(t, f, member)
	next := func() string {
		t.Helper()
		select {
		case id := <-started:
			return id
		case <-time.After(10 * time.Second):
			t.Fatal("scheduled command did not start")
			return ""
		}
	}
	// Only one occurrence is due. A fresh schedule cannot mask a lost retry.
	shift.Store(int64(time.Minute))
	id := next()
	controlRun(t, f, id, "stop")
	until(t, "first patrol after cron", func() bool {
		rows := serviceState(t, f)["member_routines"].([]any)
		return len(rows) == 1 && rows[0].(map[string]any)["last_routine_at"] == base.FormatRFC3339(start.Add(time.Minute))
	})
	// The next routine runs only after the scheduler tries the deferred slot.
	shift.Store(int64(2 * time.Minute))
	until(t, "marker after skipped command", func() bool {
		count := 0
		for _, r := range must(observability.OpenRunStore(f.Workspace()).Records()) {
			if r.WorkKind == "cron" && r.RunID != id {
				t.Fatal("paused command restarted")
			}
			if r.WorkKind == "marker" {
				count++
			}
		}
		return count == 2
	})
	// The paused retry must survive a restart without firing before resume.
	stopScheduler(t, f, false)
	f.RunService(t)
	waitForScheduler(t, f, "start after the pause", func(s map[string]any) bool { return len(s["member_routines"].([]any)) == 1 })
	controlRun(t, f, id, "resume")
	shift.Store(int64(3 * time.Minute))
	next()
	for _, event := range diagnostics(t, f, "command.failed") {
		if event["command"] == patrol {
			t.Fatalf("unexpected failure after scheduled resume: %v", event["command"])
		}
	}
	stopScheduler(t, f, true)
	if len(calls) != 0 {
		t.Fatal("cancelled command notified")
	}
}

func TestRunRecordsOnlyCLISummaryUsage(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		for _, turn := range []struct {
			slot, tool string
			input      int
		}{
			{"agent", "codex", 850},
			{"default", "openai", 9000},
			{"agent", "codex", 8},
		} {
			summary := map[string]any{
				"type": "summary", "status": "finished", "slot": turn.slot, "tool": turn.tool,
				"model_specified": true, "span": nil,
				"usage": map[string]int{
					"input_tokens": turn.input, "cached_input_tokens": 100, "cache_creation_input_tokens": 50,
					"output_tokens": 10, "context_used_tokens": turn.input + 150,
				},
			}
			if code, _, err := hostCall(ctx, e, "record", map[string]any{"entries": []any{summary}}); err != nil || code != 200 {
				return wire.CommandReplyJson{}, fmt.Errorf("record %s: %d %v", turn.tool, code, err)
			}
		}
		return wire.CommandReplyJson{}, nil
	})
	reply := f.Call(t, "POST", runPath, map[string]any{"command": probe})
	if reply.Status != 200 {
		t.Fatalf("%d %s", reply.Status, reply.Body)
	}
	run := must(observability.OpenRunStore(f.Workspace()).Read(reply.JSON(t)["trace_id"].(string)))
	if run == nil || run.Status != observability.Succeeded {
		t.Fatal(run)
	}
	for key, want := range map[string]string{
		"usage.input_tokens": "858", "usage.cached_input_tokens": "200",
		"usage.cache_creation_input_tokens": "100", "usage.output_tokens": "20",
		"usage.context_used_tokens": "",
	} {
		if got := run.Attributes[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestSchedulerReloadsMemberSchedules(t *testing.T) {
	t.Parallel()
	clock := &manualClock{now: time.Date(2026, 1, 12, 10, 0, 0, 0, time.Local)}
	ticks := make(chan time.Time)
	started, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{
		Package: pkg, Now: clock.Now, SchedulerTick: func(time.Duration) <-chan time.Time { return ticks },
		Guest: envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			request, err := envtest.Request(entry)
			if err != nil {
				return wire.CommandReplyJson{}, err
			}
			if request.Name == "original" {
				started <- struct{}{}
				select {
				case <-ctx.Done():
					return wire.CommandReplyJson{}, ctx.Err()
				case <-release:
				}
			}
			return wire.CommandReplyJson{}, nil
		}),
	}), pkg)
	for _, name := range []string{"original", "keep", "move", "add"} {
		replaceFixtureFile(t, configPath(f, "commands/"+name+".md"), "---\nbrain: none\n---\n")
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "routine: false\nevent_queue: false\n")
	save := func(rows string) {
		replaceFixtureFile(t, configPath(f, "team/members/"+member+"/member.yml"), "is_active: true\ntask_schedules:\n"+rows)
	}
	const keep = "  - {command: keep, schedules: ['?(5-5) * * * *']}\n"
	save(keep + "  - {command: original, schedules: ['3,5 * * * *']}\n  - {command: move, schedules: ['5 * * * *']}\n")
	f.API.StartSystemSession()
	f.RunService(t)
	t.Cleanup(unblock)
	tick := func() {
		t.Helper()
		select {
		case ticks <- clock.Now():
		case <-time.After(10 * time.Second):
			t.Fatal("scheduler stopped taking ticks")
		}
	}
	// The unbuffered tick waits for the preceding cycle to finish.
	advance := func() {
		clock.Advance(time.Minute)
		tick()
		tick()
	}
	tick()
	save("  - {command: move, schedules: ['bad']}\n")
	advance()
	advance()
	save("  [unclosed")
	advance()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("previous schedule did not run with malformed YAML")
	}
	save("  - {command: add, schedules: ['4,6 * * * *']}\n  - {command: move, schedules: ['7 * * * *']}\n" + keep)
	advance()
	unblock()
	if record := awaitRun(t, f, member); record.Status != observability.Succeeded {
		t.Fatalf("removed command ended with %v", record.Status)
	}
	runNext := func(count int) {
		t.Helper()
		advance()
		until(t, "scheduled work settles", func() bool {
			records := must(observability.OpenRunStore(f.Workspace()).Records())
			return len(records) >= count && !slices.ContainsFunc(records, func(r observability.RunRecord) bool { return r.FinishedAt == nil })
		})
	}
	for count := 2; count <= 4; count++ {
		runNext(count)
	}
	// The retained rule runs once an hour, even after a reload.
	save(keep)
	clock.Advance(56 * time.Minute)
	advance() // 11:04
	runNext(5)
	stopScheduler(t, f, false)
	var got []string
	for _, event := range diagnostics(t, f, "command.started") {
		got = append(got, event["command"].(string))
	}
	if !slices.Equal(got, []string{"original", "keep", "add", "move", "keep"}) {
		t.Errorf("command starts %v", got)
	}
	if !slices.ContainsFunc(must(observability.OpenRunStore(f.Workspace()).Records()), func(r observability.RunRecord) bool {
		return r.WorkKind == "keep" && r.WorkIdentity["slot"] == "2026-01-12T11:05:00"
	}) {
		t.Error("missing 11:05 occurrence")
	}
	logs := f.Call(t, "GET", api.Prefix+"/diagnostics/global", nil)
	var warnings []string
	for _, raw := range logs.JSON(t)["records"].([]any) {
		row := raw.(map[string]any)
		if message, _ := row["message"].(string); row["level"] == "WARNING" && strings.Contains(message, "member.yml") {
			warnings = append(warnings, message)
		}
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "exactly 5 fields required") || !strings.Contains(warnings[1], "YAML mapping") {
		t.Errorf("schedule warnings %v", warnings)
	}
}

func TestSchedulerKeepsRunningWithInvalidMemberSettings(t *testing.T) {
	t.Parallel()
	clock := &manualClock{now: time.Date(2026, 1, 12, 10, 0, 0, 0, time.Local)}
	ticks := make(chan time.Time)
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{
		Package: pkg, Now: clock.Now, SchedulerTick: func(time.Duration) <-chan time.Time { return ticks },
		Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, nil
		}),
	}), pkg)
	for _, name := range []string{"patrol", "old", "new"} {
		replaceFixtureFile(t, configPath(f, "commands/"+name+".md"), "---\nbrain: none\n---\n")
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "event_queue: false\nroutine_interval_minutes: 1\nmax_consecutive_errors: 2\n")
	path := configPath(f, "team/members/"+member+"/member.yml")
	replaceFixtureFile(t, path, "is_active: true\nroutine_commands: [patrol]\ntask_schedules: [{command: old, schedules: ['3 * * * *']}]")
	f.RunService(t)
	awaitRun(t, f, member)
	store := observability.OpenRunStore(f.Workspace())
	// Keep patrol running past the failure limit, then let the previous
	// schedule fire while the file is still unreadable.
	advance := func(contents string, count int) {
		t.Helper()
		if contents != "" {
			replaceFixtureFile(t, path, contents)
		}
		clock.Advance(time.Minute)
		select {
		case ticks <- clock.Now():
		case <-time.After(10 * time.Second):
			t.Fatal("worker stopped")
		}
		until(t, "routine and scheduled commands settle", func() bool {
			state := serviceState(t, f)
			if state["running"] != true || state["cycle_failure_count"] != float64(0) {
				t.Fatalf("worker failed at %v: %v", clock.Now(), state["cycle_failure_count"])
			}
			records := must(store.Records())
			return len(records) >= count && !slices.ContainsFunc(records, func(r observability.RunRecord) bool { return r.FinishedAt == nil })
		})
	}
	advance("task_schedule: []", 2)
	advance("is_active: ture", 3)
	advance("task_schedules: [", 5)
	advance("is_active: true\ntask_schedules: [{command: new, schedules: ['5 * * * *']}]", 6)
	advance("", 8)
	stopScheduler(t, f, false)
	var got []string
	for _, event := range diagnostics(t, f, "command.started") {
		got = append(got, event["command"].(string))
	}
	if !slices.Equal(got, []string{"patrol", "patrol", "patrol", "old", "patrol", "patrol", "new", "patrol"}) {
		t.Fatalf("command starts %v", got)
	}
}

func TestGuestTranscriptDetailControlsStderrAndDeltas(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-transcript-value"
	tail := strings.Repeat("a", 8192-len("***"))
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		key := map[string]any{"person_id": facts.PersonID, "work_kind": facts.WorkKind, "work_identity": facts.WorkIdentity, "adapter": "codex"}
		fragment := func(name, message string) any {
			return map[string]any{"type": "event", "conversation": key, "event": map[string]any{"kind": "assistant", "name": name, "message": message}}
		}
		for _, entries := range [][]any{
			{map[string]any{"type": "io", "io_type": "cli_agent.response", "payload": map[string]any{"stderr": "prefix" + tail + marker}},
				fragment("delta", "partial "+marker[:10]), fragment("thinking", "thought "+marker[:12])},
			{fragment("thinking", marker[12:]), fragment("delta", marker[10:]), fragment("delta", " password="+marker[:12])},
		} {
			if status, _, err := hostCall(ctx, e, "record", map[string]any{"entries": entries}); status != 200 || err != nil {
				return wire.CommandReplyJson{}, fmt.Errorf("record: %d %v", status, err)
			}
		}
		return wire.CommandReplyJson{}, nil
	})
	writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())
	secrets := must(config.NewSecretStore(writes, config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := secrets.Set("TEST_TRANSCRIPT_VALUE", marker); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set("TEST_SHORT_VALUE", marker[:10]); err != nil {
		t.Fatal(err)
	}
	for _, detail := range []string{"standard", "full"} {
		if r := f.Call(t, "PUT", api.Prefix+"/transcripts/settings", map[string]any{"detail": detail, "retention_days": 7}); r.Status != 200 {
			t.Fatal(r.Status)
		}
		reply := f.Call(t, "POST", runPath, map[string]any{"command": probe})
		if reply.Status != 200 {
			t.Fatalf("%d %s", reply.Status, reply.Body)
		}
		id := reply.JSON(t)["trace_id"].(string)
		raw := string(must(os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics/local/run/sessions", id+".jsonl"))))
		full := detail == "full"
		if strings.Contains(raw, marker) || !strings.Contains(raw, tail+"***") {
			t.Errorf("%s: stderr tail missing or secret unmasked", detail)
		}
		if strings.Contains(raw, "prefix"+tail) != full {
			t.Errorf("%s: unexpected stderr prefix visibility", detail)
		}
		trace := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+id, nil)
		if trace.Status != 200 {
			t.Fatal(trace.Status)
		}
		for source, data := range map[string]string{"session": raw, "trace": string(trace.Body)} {
			if strings.Contains(data, marker[:12]) || strings.Contains(data, marker[12:]) {
				t.Errorf("%s %s: exposed a fragment", detail, source)
			}
			messages := []string{"partial ", "thought ", "password=***"}
			if source == "trace" {
				messages = []string{"partial ***", "thought ***", "password=***"}
			}
			for _, message := range messages {
				if strings.Contains(data, message) != full {
					t.Errorf("%s %s: unexpected visibility of %q", detail, source, message)
				}
			}
		}
	}
}

func scheduledFixture(t *testing.T, guest envtest.Guest, settings, participation string) (*servertest.Fixture, *manualClock, func()) {
	t.Helper()
	clock := &manualClock{now: time.Date(2026, 1, 12, 10, 0, 0, 0, time.Local)}
	ticks := make(chan time.Time)
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{
		Package: pkg, Guest: guest, Now: clock.Now, Inherited: func(key string) (string, bool) { return "fixture-secret", key == "OPENAI_API_KEY" }, SchedulerTick: func(time.Duration) <-chan time.Time { return ticks },
	}), pkg)
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "event_queue: false\n"+settings)
	replaceFixtureFile(t, configPath(f, "team/members/"+member+"/member.yml"), "is_active: true\n"+participation)
	return f, clock, func() {
		t.Helper()
		select {
		case ticks <- clock.Now():
		case <-time.After(10 * time.Second):
			t.Fatal("scheduler stopped taking ticks")
		}
	}
}

func TestSchedulerRetriesOnlyRetainedOccurrences(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan string, 4)
		finish := make(chan struct{})
		const rule = "  - {command: report, schedules: ['?(1-1) * * * *']}\n"
		const schedules = "task_schedules:\n"
		f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
			req, err := envtest.Request(e)
			if err != nil {
				return wire.CommandReplyJson{}, err
			}
			started <- req.Invocation.RunID
			select {
			case <-finish:
			case <-ctx.Done():
			}
			return wire.CommandReplyJson{}, ctx.Err()
		}, "routine: false\n", schedules+rule)
		replaceFixtureFile(t, configPath(f, "commands/report.md"), "---\nbrain: none\n---\n")
		path := configPath(f, "team/members/"+member+"/member.yml")
		f.RunService(t)
		tick()
		step := func(minutes int) {
			t.Helper()
			clock.Advance(time.Duration(minutes) * time.Minute)
			tick()
			tick()
		}
		next := func(slot string) string {
			t.Helper()
			step(1)
			select {
			case id := <-started:
				if got := must(observability.OpenRunStore(f.Workspace()).Read(id)).WorkIdentity["slot"]; got != slot {
					t.Fatalf("slot %s, want %s", got, slot)
				}
				return id
			case <-time.After(5 * time.Second):
				t.Fatalf("missing slot %s", slot)
				return ""
			}
		}
		pauseAndResume := func(id string) {
			t.Helper()
			controlRun(t, f, id, "stop")
			synctest.Wait()
			controlRun(t, f, id, "resume")
		}
		const first = "2026-01-12T10:01:00"
		id := next(first)
		// Reload while the first occurrence runs and its next boundary advances.
		replaceFixtureFile(t, path, "is_active: true\n"+schedules+"  - {command: later, schedules: ['0 15 * * *']}\n"+rule)
		step(1)
		pauseAndResume(id)
		pauseAndResume(next(first))
		// Removing the rule discards the queued retry.
		replaceFixtureFile(t, path, "is_active: true\ntask_schedules: []\n")
		step(1)
		replaceFixtureFile(t, path, "is_active: true\n"+schedules+rule)
		step(56) // 11:00, one minute before the next occurrence.
		id = next("2026-01-12T11:01:00")
		// A completion after removal must not recreate the retry either.
		replaceFixtureFile(t, path, "is_active: true\ntask_schedules: []\n")
		step(1)
		pauseAndResume(id)
		close(finish)
		step(1)
		synctest.Wait()
		stopScheduler(t, f, false)
		if len(started) != 0 || len(must(observability.OpenRunStore(f.Workspace()).Records())) != 3 {
			t.Fatal("unexpected run after schedule removal")
		}
	})
}

func TestScheduledFailuresNotifyOnceUntilSuccess(t *testing.T) {
	t.Parallel()
	var succeed atomic.Bool
	f, clock, tick := scheduledFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		if succeed.Load() {
			return wire.CommandReplyJson{}, nil
		}
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "ValueError", Message: "private reason with fixture-secret and private-argument"}}, nil
	}, "routine: false\n", `task_schedules:
  - {command: broken limit=private-argument, schedules: ['1,3,5,7 * * * *']}
  - {command: report topic=private-argument, schedules: ['1,3,5,7 * * * *']}
`)
	host, _ := patrolFixture(t, f)
	calls := workStopHook(t, host)
	replaceFixtureFile(t, filepath.Join(f.Root, "identity/.guildbotics/config/team/members", member, "identity.yml"), "person_id: "+member+"\nname: Fixture Member fixture-secret\nperson_type: agent\n")
	replaceFixtureFile(t, configPath(f, "commands/broken.md"), "---\ndescription: invalid: yaml\n---\n")
	replaceFixtureFile(t, configPath(f, "commands/report.md"), "---\nbrain: none\n---\n")
	store := observability.OpenRunStore(f.Workspace())
	for i := range 4 {
		succeed.Store(i == 2)
		f.RunService(t)
		tick()
		clock.Advance(time.Minute)
		tick()
		until(t, "both schedules settle", func() bool {
			rows := must(store.MemberRecords(member))
			return len(rows) == 2*(i+1) && !slices.ContainsFunc(rows, func(r observability.RunRecord) bool { return r.FinishedAt == nil })
		})
		stopScheduler(t, f, false)
		var messages []string
		for len(calls) > 0 {
			messages = append(messages, <-calls)
		}
		if len(messages) != []int{2, 0, 0, 1}[i] {
			t.Fatalf("round %d: notices %v", i, messages)
		}
		for _, row := range must(store.MemberRecords(member)) {
			if row.WorkIdentity["slot"] != clock.Now().Format("2006-01-02T15:04:05") || i != 0 && (i != 3 || !strings.HasPrefix(row.WorkKind, "report")) {
				continue
			}
			name := strings.Fields(row.WorkKind)[0]
			kind := "command_error"
			if name == "report" {
				event := must(observability.NewRecorder(nil).Diagnostics(f.Workspace()).Event(row.RunID, "command.failed"))
				if payload, _ := event["payload"].(map[string]any); payload["message"] != "private reason with *** and ***" {
					t.Fatal(payload)
				}
				kind = "internal_error"
			}
			link := host.Service.BaseURL + "/workspaces/testing/diagnostics?tab=executions&trace_id=" + row.RunID
			sent := slices.IndexFunc(messages, func(msg string) bool {
				return strings.Contains(msg, name) && strings.Contains(msg, "Fixture Member") && strings.Contains(msg, kind) &&
					strings.Contains(msg, link) && !strings.Contains(msg, "private") && !strings.Contains(msg, "fixture-secret")
			})
			if sent < 0 {
				t.Fatalf("missing safe notice for %s: %q", name, messages)
			}
			wantNotice(t, host, "testing", "automation", messages[sent], link)
		}
		alerts := f.Call(t, "GET", api.Prefix+"/system-alerts", nil).JSON(t)["alerts"]
		commands := map[string]bool{}
		for _, raw := range diagnosticRows(t, alerts) {
			if a := diagnosticFields(t, raw); a["code"] == "command_failed" {
				commands[a["command"].(string)] = true
			}
		}
		if !commands["broken"] || commands["report"] == succeed.Load() {
			t.Fatalf("round %d: warnings %v", i, commands)
		}
		clock.Advance(time.Minute)
	}
}

func TestSchedulerRecoversMissedAndInterruptedOccurrencesOnce(t *testing.T) {
	t.Parallel()
	var count atomic.Int32
	started := make(chan struct{})
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		if count.Add(1) == 1 {
			close(started)
			select {
			case <-ctx.Done():
				return wire.CommandReplyJson{}, ctx.Err()
			case <-e.Stop.Interrupted:
				return wire.CommandReplyJson{}, errors.New("shutdown")
			}
		}
		return wire.CommandReplyJson{}, nil
	}, "routine: false\n", "task_schedules: [{command: report, schedules: ['1,3,5 * * * *','4 * * * *']}]\n")
	replaceFixtureFile(t, configPath(f, "commands/report.md"), "---\nbrain: none\n---\n")
	host, _ := patrolFixture(t, f)
	calls := workStopHook(t, host)
	f.RunService(t)
	tick()
	stopScheduler(t, f, false)
	clock.Advance(6 * time.Minute)
	f.RunService(t)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no catch-up after crossing scheduled times")
	}
	stopped := make(chan struct{})
	go func() { f.API.StopService(false, true); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled work did not interrupt")
	}
	if record := awaitRun(t, f, member); record.Status != observability.Interrupted {
		t.Fatalf("stopped run %v", record.Status)
	}
	f.RunService(t)
	waitForScheduler(t, f, "retry interrupted work", func(state map[string]any) bool { return count.Load() >= 2 })
	stopScheduler(t, f, false)
	f.RunService(t)
	tick()
	clock.Advance(time.Minute)
	tick()
	tick()
	stopScheduler(t, f, false)
	if count.Load() != 2 || len(calls) != 0 {
		t.Fatalf("runs %d, notices %d", count.Load(), len(calls))
	}
}

func TestScheduledWorkReopenedAfterAbruptShutdown(t *testing.T) {
	t.Parallel()
	var count atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, _ environment.Entry) (wire.CommandReplyJson, error) {
		if count.Add(1) == 1 {
			close(started)
			select {
			case <-finish:
			case <-ctx.Done():
				return wire.CommandReplyJson{}, ctx.Err()
			}
		}
		return wire.CommandReplyJson{}, nil
	}, "routine: false\n", "task_schedules: [{command: report, schedules: ['1 * * * *']}]\n")
	replaceFixtureFile(t, configPath(f, "commands/report.md"), "---\nbrain: none\n---\n")
	f.RunService(t)
	tick()
	clock.Advance(time.Minute)
	tick()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled command did not start")
	}
	// Both copies have an unsettled slot. Only one has a finished run.
	copyDir := func(root, dir string) {
		t.Helper()
		if err := os.CopyFS(filepath.Join(root, ".guildbotics", dir), os.DirFS(filepath.Join(f.Workspace(), ".guildbotics", dir))); err != nil {
			t.Fatal(err)
		}
	}
	running, done := filepath.Join(f.Root, "running"), filepath.Join(f.Root, "done")
	for _, root := range []string{running, done} {
		for _, dir := range []string{"config", "local/agent_environment", "local/schedules"} {
			copyDir(root, dir)
		}
		replaceFixtureFile(t, filepath.Join(root, ".guildbotics/local/service.yml"), "routine: false\nevent_queue: false\n")
	}
	snapshot := filepath.Join(f.Root, "snapshot")
	copyDir(snapshot, "state/task-runs")
	close(finish)
	awaitRun(t, f, member)
	stopScheduler(t, f, false)
	copyDir(done, "state/task-runs")
	open := func(root string) {
		t.Helper()
		if res := f.Call(t, "POST", api.Prefix+"/workspace", map[string]any{"workspace_dir": root}); res.Status != 200 {
			t.Fatalf("open workspace: %d %s", res.Status, res.Body)
		}
	}
	// An unfinished run can still be present when startup recovery could
	// not write. Keep its slot until the workspace can be recovered.
	open(running)
	if err := os.CopyFS(running, os.DirFS(snapshot)); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		f.RunService(t)
		tick()
		waitForScheduler(t, f, "check saved slot", func(s map[string]any) bool { return s["cycle_count"].(float64) >= 2 })
		stopScheduler(t, f, false)
	}
	run()
	for _, root := range []string{done, running} {
		open(root)
		run()
		rows := must(observability.OpenRunStore(root).MemberRecords(member))
		if root == done && (count.Load() != 1 || len(rows) != 1 || rows[0].Status != observability.Succeeded) {
			t.Fatalf("completed slot: %d runs, %d calls", len(rows), count.Load())
		}
		if root == running && (len(rows) != 2 || !slices.ContainsFunc(rows, func(r observability.RunRecord) bool { return r.Status == observability.Interrupted })) {
			t.Fatalf("interrupted slot: %d runs, %d calls", len(rows), count.Load())
		}
	}
	if count.Load() != 2 {
		t.Fatalf("scheduled calls %d", count.Load())
	}
}

func TestScheduledPatrolReportsEachFailedTicketOnce(t *testing.T) {
	t.Parallel()
	f, clock, tick := scheduledFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err == nil && req.Name == patrol {
			return wire.CommandReplyJson{}, errors.New("private failure")
		}
		return wire.CommandReplyJson{}, err
	}, "routine: false\n", "task_schedules: [{command: "+patrol+", schedules: ['* * * * *']}]\n")
	host, path := patrolFixture(t, f)
	calls := workStopHook(t, host)
	for i, title := range []string{"First", "Second"} {
		if i == 1 {
			host.Want(200, "PATCH", path+"/1", branviltest.OwnerToken, map[string]any{"state": "closed", "state_reason": "completed"})
		}
		url := readyFixtureTicket(t, host, path, title)
		f.RunService(t)
		tick()
		if i == 1 {
			// Keep the safe execution link even when a comment cannot be masked.
			replaceFixtureFile(t, configPath(f, "secrets.yml"), "[invalid")
		}
		clock.Advance(time.Minute)
		tick()
		until(t, "failed scheduled patrol", func() bool {
			rows := must(observability.OpenRunStore(f.Workspace()).MemberRecords(member))
			return len(rows) == i+1 && !slices.ContainsFunc(rows, func(r observability.RunRecord) bool { return r.FinishedAt == nil })
		})
		stopScheduler(t, f, false)
		if len(calls) != 1 {
			t.Fatalf("%s: got %d notices", title, len(calls))
		}
		for _, row := range must(observability.OpenRunStore(f.Workspace()).MemberRecords(member)) {
			event, err := observability.NewRecorder(nil).Diagnostics(f.Workspace()).Event(row.RunID, "work_stop.notified")
			if err != nil || event["source"] != "scheduled" {
				t.Errorf("work stop source %v: %v", event["source"], err)
			}
		}
		msg := <-calls
		if !strings.Contains(msg, title) || !strings.Contains(msg, patrol) ||
			!strings.Contains(msg, "trace_id=") || !strings.Contains(msg, "internal_error") || strings.Contains(msg, "private") {
			t.Errorf("%s: %s", title, msg)
		}
		wantNotice(t, host, "testing", "stopped", msg, url)
	}
}

func TestSchedulerNotifiesWhenPatrolStops(t *testing.T) {
	t.Parallel()
	f, clock, tick := scheduledFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{}, errors.New("private failure")
	}, "routine_interval_minutes: 1\nmax_consecutive_errors: 2\n", "routine_commands: [functions/talk_as hello]\n")
	host, _ := patrolFixture(t, f)
	calls := workStopHook(t, host)
	f.RunService(t)
	awaitRun(t, f, member)
	clock.Advance(time.Minute)
	tick()
	waitForScheduler(t, f, "stop", func(s map[string]any) bool { return s["state"] == "stopped" })
	if len(calls) != 1 {
		t.Fatalf("worker notices %d", len(calls))
	}
	msg := <-calls
	if !strings.Contains(msg, "Fixture Member") || !strings.Contains(msg, "2") || strings.Contains(msg, "private") {
		t.Fatal(msg)
	}
	wantNotice(t, host, "testing", "automation", msg, "")
}

// A failure whose delivery failed is sent again at the next one, and one kept
// without a webhook never is. Either way the owner's screen shows it once.
func TestSchedulesContinueAfterMissingAndFailedWebhook(t *testing.T) {
	for _, missing := range []bool{true, false} {
		t.Run(map[bool]string{true: "missing", false: "failed"}[missing], func(t *testing.T) {
			t.Parallel()
			f, clock, tick := scheduledFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
				return wire.CommandReplyJson{}, errors.New("fixture failure")
			}, "routine: false\nmax_consecutive_errors: 1\n", "task_schedules: [{command: report, schedules: ['* * * * *']}]\n")
			replaceFixtureFile(t, configPath(f, "commands/report.md"), "---\nbrain: none\n---\n")
			host, _ := patrolFixture(t, f)
			var failed atomic.Int32
			if !missing {
				hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					failed.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer hook.Close()
				host.Want(200, "PUT", "/admin/webhook", branviltest.OwnerToken, map[string]any{"url": hook.URL})
			}
			f.RunService(t)
			tick()
			advance := func(want float64) {
				t.Helper()
				clock.Advance(time.Minute)
				tick()
				waitForScheduler(t, f, "record failure", func(s map[string]any) bool { return s["cycle_failure_count"] == want })
				tick()
			}
			advance(1)
			calls := workStopHook(t, host)
			advance(2)
			advance(3)
			stopScheduler(t, f, false)
			sends := 1
			if missing {
				sends = 0
			}
			if int(failed.Load()) != sends || len(calls) != sends {
				t.Fatalf("failed sends %d, delivered %d", failed.Load(), len(calls))
			}
			got := host.OK("/workspaces/testing/notices", branviltest.OwnerToken).Items("items")
			if len(got) != 1 {
				t.Fatalf("shown notices: %v", got)
			}
			if !missing {
				wantNotice(t, host, "testing", "automation", <-calls, got[0].S("url"))
			}
		})
	}
}
