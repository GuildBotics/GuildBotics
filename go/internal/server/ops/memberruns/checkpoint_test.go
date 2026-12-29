package memberruns

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/protocol/memberrun/memberruntest"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// A session checkpointed from the runner while the run went on is staged
// for the next run after the runner disconnected: only its own files, not
// another work's.
func TestStagingResumesCheckpointedSessionsAfterRunnerDisconnect(t *testing.T) {
	s, root := stagingRun(t)
	catalog, err := toolCatalog(s.pkg)
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog %v", err)
	}
	for _, item := range catalog {
		if item.Name == environment.ClaudeTool {
			continue // Its sessions stay on the machine of its login.
		}
		leaf := ""
		for _, path := range item.Provision.Persisted {
			if trimmed, ok := strings.CutSuffix(path, "/"); ok {
				leaf = trimmed
				break
			}
		}
		source := filepath.Join(root, item.Name, leaf)
		sessionID := "previous-" + item.Name
		filesFor := func(id string) []string {
			var files []string
			for _, pattern := range item.Provision.SessionPaths {
				name := strings.ReplaceAll(strings.ReplaceAll(pattern, "{id}", id), "*", "fixture")
				path := filepath.Join("nested", name)
				if strings.HasSuffix(name, "/") {
					path = filepath.Join(path, "history.jsonl")
				}
				files = append(files, path)
			}
			return files
		}
		previous, unrelated := filesFor(sessionID), filesFor("other-work")
		if len(previous) == 0 {
			t.Fatalf("%s has no session paths", item.Name)
		}
		writeFiles(t, source, unrelated, item.Name)
		guest := environment.GuestHome + "/" + item.Provision.StateRoot + "/" + leaf
		entry := environment.Entry{Boot: vm.Boot{Mounts: []vm.Mount{{Guest: guest, Host: source}}}, LentMounts: []string{guest}}
		stageSession := func(dir string) (string, []output) {
			t.Helper()
			mounts, outputs, err := stage(entry, s, dir)
			if err != nil {
				t.Fatal(err)
			}
			if mounts[0].Source != memberrun.SourceSessionDir {
				t.Fatalf("%s: %s", item.Name, mounts[0].Source)
			}
			return filepath.Join(dir, "0"), outputs
		}
		fresh, outputs := stageSession(t.TempDir())
		if entries, err := os.ReadDir(fresh); err != nil || len(entries) != 0 {
			t.Fatalf("%s: a fresh run was given %v (%v)", item.Name, entries, err)
		}
		var out *output
		for i := range outputs {
			if outputs[i].path == source {
				out = &outputs[i]
			}
		}
		if out == nil {
			t.Fatalf("%s: no output for the session", item.Name)
		}
		checkpointThenDisconnect(t, s, *out, item.Name, sessionID, t.TempDir(), previous, unrelated)
		staged, _ := stageSession(t.TempDir())
		for _, relative := range previous {
			if data, err := os.ReadFile(filepath.Join(staged, relative)); err != nil || string(data) != item.Name {
				t.Fatalf("%s: %s: %q %v", item.Name, relative, data, err)
			}
		}
		for _, relative := range unrelated {
			if _, err := os.Lstat(filepath.Join(staged, relative)); err == nil {
				t.Fatalf("%s: another work's %s was staged", item.Name, relative)
			}
		}
	}
}

func writeFiles(t *testing.T, root string, files []string, contents string) {
	t.Helper()
	for _, relative := range files {
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// checkpointThenDisconnect saves tool's session id from the runner's
// session directory runner while the run goes on: before the tool wrote
// it, then twice as it grows, then once unchanged. The runner then
// disconnects, which interrupts the run.
func checkpointThenDisconnect(t *testing.T, s staging, out output, tool, sessionID, runner string, history, unrelated []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	relay, disconnect := context.WithCancel(ctx)
	defer disconnect()
	pair := memberruntest.Paired(t, relay, nil)
	lease := NewLease("run", "runner", "slot", "recipe")
	requests := make(chan checkpoint)
	log := slog.New(slog.DiscardHandler)
	b := &commandBridge{relay: pair.Hub, incoming: pair.HubIn, lease: lease, log: log,
		captures: &captures{lease: lease, outputs: []output{out}, restored: &RestoredFiles{}, requests: requests, log: log}}
	ran := make(chan error, 1)
	go func() {
		_, err := b.run(ctx, vm.Stop{Cancelled: relay.Done()}, nil, &settling{settle: func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
			return reply, err
		}})
		ran <- err
	}()
	// The runner's worker captures the session from its microVM's mount as
	// asked, until the relay closes.
	served := make(chan error, 1)
	go func() {
		served <- func() error {
			for packet := range pair.RunnerIn {
				control, _, err := memberrun.Decode(packet)
				if err != nil {
					return err
				}
				if control.Kind != memberrun.ControlCaptureSession || control.CaptureSession.Index != uint64(out.index) {
					return errors.New("unexpected runner member command")
				}
				var archive []byte
				captured, err := os.MkdirTemp(t.TempDir(), "session-")
				if err == nil {
					var copied bool
					copied, err = memberrun.CopySession(runner, captured, control.CaptureSession.Patterns, control.CaptureSession.ID)
					if err == nil && copied {
						archive, err = memberrun.Pack(captured)
					}
				}
				if err != nil {
					return err
				}
				reply, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlSessionCaptured}, archive)
				if err == nil {
					err = pair.Runner.SendControl(reply)
				}
				if err != nil {
					return err
				}
			}
			return errors.New("member relay closed")
		}()
	}()
	save := func() {
		t.Helper()
		request := checkpoint{tool: tool, id: sessionID, reply: make(chan checkpointResult, 1), persist: func() (any, error) {
			return "persisted", writeConversation(s, tool, sessionID)
		}}
		requests <- request
		if result := <-request.reply; result.err != nil {
			t.Fatalf("%s: the checkpoint failed: %v", tool, result.err)
		}
	}
	id := func() string {
		t.Helper()
		got, _, err := commands.ProviderSessionID(s.workspace, s.person, tool, s.kind, s.identity)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Nothing to save yet: the last resumable record stays.
	save()
	if got := id(); got != "" {
		t.Fatalf("%s: an empty checkpoint saved %q", tool, got)
	}
	writeFiles(t, runner, unrelated, "unrelated runner session")
	for _, contents := range []string{"first checkpoint", tool} {
		writeFiles(t, runner, history, contents)
		save()
		if got := id(); got != sessionID {
			t.Fatalf("%s: the checkpoint saved %q", tool, got)
		}
		for _, file := range history {
			if data, err := os.ReadFile(filepath.Join(out.path, file)); err != nil || string(data) != contents {
				t.Fatalf("%s: the Hub's %s: %q %v", tool, file, data, err)
			}
		}
	}
	hubHistory := filepath.Join(out.path, history[0])
	modified := time.Unix(86400, 0)
	if err := os.Chtimes(hubHistory, modified, modified); err != nil {
		t.Fatal(err)
	}
	save()
	if info, err := os.Stat(hubHistory); err != nil || !info.ModTime().Equal(modified) {
		t.Fatalf("%s: an unchanged checkpoint replaced the Hub's history: %v", tool, err)
	}
	for _, file := range history {
		if _, err := os.Lstat(filepath.Join(out.baseline, file)); err == nil {
			t.Fatalf("%s: the initial baseline changed", tool)
		}
	}
	for _, file := range unrelated {
		if data, err := os.ReadFile(filepath.Join(out.path, file)); err != nil || string(data) != tool {
			t.Fatalf("%s: another work's %s: %q %v", tool, file, data, err)
		}
	}
	disconnect()
	if err := <-ran; !errors.Is(err, ErrInterrupted) {
		t.Fatalf("%s: the run ended with %v", tool, err)
	}
	if err := <-served; err == nil {
		t.Fatalf("%s: the runner did not see the relay close", tool)
	}
}

// writeConversation saves s's conversation with tool as resumable at
// session id, as the conversation's save persists it.
func writeConversation(s staging, tool, id string) error {
	key := map[string]any{"person_id": s.person, "adapter": tool, "work_kind": s.kind, "work_identity": s.identity}
	data, err := json.Marshal(map[string]any{"key": key, "healthy": true, "provider_session_id": id, "version": 1})
	if err != nil {
		return err
	}
	path := conversationPath(s, tool)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func TestHubCheckpointsLiveWorkBeforeExit(t *testing.T) {
	s, root := stagingRun(t)
	if err := os.MkdirAll(filepath.Join(s.data, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "history")
	writeFiles(t, dir, []string{"other.jsonl"}, "private")
	g := &localGuest{staging: s}
	const guest = environment.GuestHome + "/.codex/sessions"
	const file = "rollout-today-fixture.jsonl"
	g.Guest = envtest.Guest(func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		path := e.Boot.Mounts[0].Host
		if files, err := os.ReadDir(path); err != nil || len(files) != 0 {
			t.Fatal("another conversation visible")
		}
		live := t.TempDir()
		e.LiveMount(path, live)
		writeFiles(t, live, []string{file}, "checkpoint")
		value, err := g.checkpoint(ctx, "codex", "fixture", func() (any, error) {
			data, err := os.ReadFile(filepath.Join(dir, file))
			return string(data), err
		})
		if err != nil || value != "checkpoint" {
			t.Fatalf("during work: %v %v", value, err)
		}
		writeFiles(t, path, []string{file}, "finished")
		return wire.CommandReplyJson{}, nil
	})
	_, err := g.Run(t.Context(), environment.Entry{LentMounts: []string{guest}, Boot: vm.Boot{Mounts: []vm.Mount{{Guest: guest, Host: dir}}}})
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{file: "finished", "other.jsonl": "private"} {
		if data, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(data) != want {
			t.Fatalf("%s: %q %v", file, data, err)
		}
	}
}
