package memberruns

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/vm"
)

func packageDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnExpiredAssignmentCannotReturnAResultAndDefersWorkflowRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lease := NewLease("run", "test-runner", "test-slot", "recipe")
		packet, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
			Reply: memberrun.MemberReply{Failure: &memberrun.RemoteFailure{Runtime: true, Text: "fixture failure"}}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		log := slog.New(slog.DiscardHandler)
		finished, archive, err := finishResult(lease, log, packet)
		if err != nil || finished.Reply.Failure == nil || len(archive) != 0 {
			t.Fatalf("expected the VM failure: %+v %v", finished, err)
		}
		_, failed := replyOf(log, finished)
		if failure, ok := errors.AsType[*commands.PlacementFailure](failed); !ok || failure.Deferred {
			t.Fatalf("a failure on the runner defers the workflow: %v", failed)
		}

		time.Sleep(ci.MemberLeaseSecs * time.Second)
		_, _, err = finishResult(lease, log, packet)
		if failure, ok := errors.AsType[*commands.PlacementFailure](err); !ok || failure.Code != "member_runner_interrupted" || !failure.Deferred {
			t.Fatalf("the expired result was accepted: %v", err)
		}
	})
}

func TestCopiesOnlyTheSelectedSessionAndCannotOverwriteAnotherSessionsFiles(t *testing.T) {
	root := t.TempDir()
	source, stage, edited := filepath.Join(root, "sessions"), filepath.Join(root, "input"), filepath.Join(root, "returned")
	for _, dir := range []string{source, edited} {
		if err := os.MkdirAll(filepath.Join(dir, "2026", "11"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	selected, other := filepath.Join("2026", "11", "rollout-2026-11-28-one.jsonl"), filepath.Join("2026", "11", "rollout-2026-11-28-two.jsonl")
	write(filepath.Join(source, selected), "current")
	write(filepath.Join(source, other), "other")
	if _, err := memberrun.CopySession(source, stage, []string{"rollout-*-{id}.jsonl"}, "one"); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(stage, selected)) != "current" {
		t.Fatal("the selected session was not staged")
	}
	if _, err := os.Lstat(filepath.Join(stage, other)); err == nil {
		t.Fatal("another session was staged")
	}
	write(filepath.Join(edited, selected), "after cancellation")
	write(filepath.Join(edited, other), "unexpected")
	restored := &RestoredFiles{}
	if err := restored.restore(edited, source, stage); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(source, selected)) != "after cancellation" || read(filepath.Join(source, other)) != "other" ||
		read(filepath.Join(stage, selected)) != "current" {
		t.Fatal("only the selected session may change, and the baseline never")
	}

	// The final write-back can advance a file already saved by a checkpoint.
	write(filepath.Join(edited, selected), "finished")
	if err := restored.restore(edited, source, stage); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(source, selected)) != "finished" {
		t.Fatal("the final write-back did not advance the checkpoint")
	}

	write(filepath.Join(source, selected), "written by another run")
	write(filepath.Join(edited, selected), "outdated runner response")
	if err := restored.restore(edited, source, stage); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(source, selected)) != "written by another run" {
		t.Fatal("an outdated response overwrote another run's write")
	}

	grok := filepath.Join(source, "subfolder", "grok-one")
	if err := os.MkdirAll(grok, 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(grok, "chat_history.jsonl"), "history")
	if !memberrun.SessionPathMatches("{id}/", "grok-one", "grok-one", true) {
		t.Fatal("a session directory pattern does not match its directory")
	}
	if _, err := memberrun.CopySession(source, stage, []string{"{id}/"}, "grok-one"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(stage, "subfolder", "grok-one", "chat_history.jsonl")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the session directory was not staged: %v", err)
	}
}

// stagingRun is a run of aiko's ticket work in a workspace of its own,
// with the Hub's data and the bundled package.
func stagingRun(t *testing.T) (staging, string) {
	t.Helper()
	root := t.TempDir()
	s := staging{workspace: filepath.Join(root, "workspace"), person: "aiko", kind: "ticket", identity: "fixture",
		data: filepath.Join(root, "data"), pkg: packageDir(t)}
	return s, root
}

func guestPath(t *testing.T, path string) string {
	t.Helper()
	guest, err := environment.GuestPath(path)
	if err != nil {
		t.Fatal(err)
	}
	return guest
}

// The runner is given copies of only the read-only inputs the
// configuration and inspections share, and a tool login's stand-in; the
// clones and the build cache stay on disks of its own, and any other mount
// of the Hub is refused.
func TestStagingPreservesGuestMountsAndCopiesOnlyTheAllowedInputs(t *testing.T) {
	s, root := stagingRun(t)
	cloneRoot := filepath.Join(s.workspace, ".guildbotics", "local", "clones", "aiko")
	cache := environment.BuildCacheDir(s.workspace, "aiko")
	config := filepath.Join(s.workspace, ".guildbotics", "config")
	members := filepath.Join(root, "identity", ".guildbotics", "config", "team", "members")
	diagnostics := filepath.Join(s.workspace, ".guildbotics", "local", "run")
	resolved := filepath.Join(root, "resolved")
	cwd := filepath.Join(s.data, "run", "files", strings.Repeat("1", 32))
	standIn := filepath.Join(root, "stand-in")
	private := filepath.Join(s.data, "private")
	for _, dir := range []string{cloneRoot, cache, config, members, diagnostics, resolved, cwd, standIn, private} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	excluded := []string{"fixture-hub-only-credential", "fixture-identity-index", "fixture-host-checkout"}
	for path, content := range map[string]string{
		filepath.Join(cloneRoot, "local-only"):                               excluded[2],
		filepath.Join(diagnostics, "state"):                                  "fixture-diagnostic",
		filepath.Join(private, "credential"):                                 excluded[0],
		filepath.Join(root, "identity", ".guildbotics", "config", "secrets"): excluded[1],
		filepath.Join(standIn, "ready"):                                      "fixture-stand-in",
		filepath.Join(resolved, "resolved.json"):                             `{"fixture":"resolved"}`,
		filepath.Join(config, "team", "project.yml"):                         "language: en",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	codex := environment.GuestHome + "/.codex"
	readonly := []string{guestPath(t, config), guestPath(t, members), guestPath(t, diagnostics), "/run/guildbotics/resolved"}
	slot := strings.Repeat("f", 64)
	entry := environment.Entry{
		Boot: vm.Boot{Mounts: []vm.Mount{
			{Guest: environment.CodeRoot, Host: s.pkg, Readonly: true},
			{Guest: guestPath(t, cloneRoot), QuotaMiB: environment.CloneVolumeMiB, Volume: environment.CloneVolume(slot)},
			{Guest: guestPath(t, cache), QuotaMiB: environment.BuildCacheQuotaMiB, Volume: "go-build"},
			{Guest: guestPath(t, cwd), Host: cwd},
			{Guest: readonly[0], Host: config, Readonly: true},
			{Guest: readonly[1], Host: members, Readonly: true},
			{Guest: readonly[2], Host: diagnostics, Readonly: true},
			{Guest: readonly[3], Host: resolved, Readonly: true},
			{Guest: codex, Host: standIn},
		}},
		Process:    vm.Process{Cwd: guestPath(t, cwd), Env: map[string]string{"FIXTURE": "value"}},
		LentMounts: []string{codex},
		Shareable:  readonly,
	}
	staged := t.TempDir()
	mounts, _, err := stage(entry, s, staged)
	if err != nil {
		t.Fatal(err)
	}
	var sharedCopies []string
	var disks [][2]any
	for _, m := range mounts {
		switch m.Source {
		case memberrun.SourceReadOnly:
			sharedCopies = append(sharedCopies, m.At)
		case memberrun.SourceCheckout, memberrun.SourceBuildCache:
			disks = append(disks, [2]any{m.At, *m.QuotaMiB})
		}
	}
	if !slices.Equal(sharedCopies, readonly) {
		t.Fatalf("read-only copies %v", sharedCopies)
	}
	// The runner puts the clones and the build cache on disks of its own.
	if want := [][2]any{{guestPath(t, cloneRoot), environment.CloneVolumeMiB}, {guestPath(t, cache), environment.BuildCacheQuotaMiB}}; !slices.Equal(disks, want) {
		t.Fatalf("disks %v, want %v", disks, want)
	}
	if len(mounts) != len(entry.Boot.Mounts) {
		t.Fatalf("%d mounts staged of %d", len(mounts), len(entry.Boot.Mounts))
	}
	for index, sent := range mounts {
		guest := entry.Boot.Mounts[index]
		if sent.At != guest.Guest || (sent.QuotaMiB == nil) != (guest.QuotaMiB == 0) {
			t.Fatalf("mount %d: %+v for %+v", index, sent, guest)
		}
		_, err := os.Lstat(filepath.Join(staged, itoa(uint64(index))))
		if copied := sent.Source == memberrun.SourceReadOnly || sent.Source == memberrun.SourceStandIn; copied != (err == nil) {
			t.Fatalf("mount %d (%s) copied: %v", index, sent.Source, err == nil)
		}
	}
	indexOf := func(guest string) string {
		return itoa(uint64(slices.IndexFunc(mounts, func(m memberrun.Mount) bool { return m.At == guest })))
	}
	for path, want := range map[string]string{
		filepath.Join(indexOf("/run/guildbotics/resolved"), "resolved.json"): `{"fixture":"resolved"}`,
		filepath.Join(indexOf(readonly[2]), "state"):                         "fixture-diagnostic",
		filepath.Join(indexOf(codex), "ready"):                               "fixture-stand-in",
	} {
		if data, err := os.ReadFile(filepath.Join(staged, path)); err != nil || string(data) != want {
			t.Fatalf("%s: %q %v", path, data, err)
		}
	}
	sent, err := memberrun.Pack(staged)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range archiveContents(t, sent) {
		for _, marker := range excluded {
			if strings.Contains(content, marker) {
				t.Fatalf("%s was sent to the runner", marker)
			}
		}
	}

	entry.Boot.Mounts = append(entry.Boot.Mounts, vm.Mount{Guest: "/unauthorized-fixture", Host: private, Readonly: true})
	staged = t.TempDir()
	if _, _, err := stage(entry, s, staged); !errors.Is(err, errUnexpectedMount) {
		t.Fatalf("an unexpected mount was staged: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(staged, itoa(uint64(len(mounts))))); err == nil {
		t.Fatal("the unexpected mount was copied")
	}
}

func archiveContents(t *testing.T, archive []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(gz)
	var contents []string
	for {
		_, err := reader.Next()
		if err == io.EOF {
			return contents
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		contents = append(contents, string(data))
	}
}

// saveProviderSession saves the conversation of s's work with tool as
// resumable at session id, as a turn's save does.
func saveProviderSession(t *testing.T, s staging, tool, id string) {
	t.Helper()
	key := map[string]any{"person_id": s.person, "adapter": tool, "work_kind": s.kind, "work_identity": s.identity}
	before, _, err := commands.ProviderSessionID(s.workspace, s.person, tool, s.kind, s.identity)
	if err != nil || before == id {
		t.Fatalf("%q %v", before, err)
	}
	record := map[string]any{"key": key, "healthy": true, "provider_session_id": id, "version": 1}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := conversationPath(s, tool)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, found, err := commands.ProviderSessionID(s.workspace, s.person, tool, s.kind, s.identity); err != nil || !found || got != id {
		t.Fatalf("the saved session reads %q, %v", got, err)
	}
}

// conversationPath is where the run keeps its conversation with tool.
func conversationPath(s staging, tool string) string {
	sum := sha256Hex(strings.Join([]string{s.person, tool, s.kind, s.identity}, "\x00"))
	return filepath.Join(s.workspace, ".guildbotics", "local", "agent-runtime", "conversations", s.person, tool, sum+".json")
}

// A session saved at the end of a run is staged for its next run: only its
// own files, not another work's.
func TestStagingResumesSessionsSavedAtCompletion(t *testing.T) {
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
		if leaf == "" {
			t.Fatalf("%s persists no session directory", item.Name)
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
		writeFixture := func(files []string) {
			for _, relative := range files {
				path := filepath.Join(source, relative)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(item.Name), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		writeFixture(unrelated)
		guest := environment.GuestHome + "/" + item.Provision.StateRoot + "/" + leaf
		entry := environment.Entry{Boot: vm.Boot{Mounts: []vm.Mount{{Guest: guest, Host: source}}}, LentMounts: []string{guest}}
		stageSession := func() string {
			t.Helper()
			staged := t.TempDir()
			mounts, _, err := stage(entry, s, staged)
			if err != nil {
				t.Fatal(err)
			}
			if mounts[0].Source != memberrun.SourceSessionDir {
				t.Fatalf("%s: %s", item.Name, mounts[0].Source)
			}
			return filepath.Join(staged, "0")
		}
		if entries, err := os.ReadDir(stageSession()); err != nil || len(entries) != 0 {
			t.Fatalf("%s: a fresh run was given %v (%v)", item.Name, entries, err)
		}
		writeFixture(previous)
		saveProviderSession(t, s, item.Name, sessionID)
		staged := stageSession()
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

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestReadOnlyRunsNeverPublishNewToolState(t *testing.T) {
	s, _ := stagingRun(t)
	catalog, err := toolCatalog(s.pkg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog {
		if tool.Provision.StateRoot == "" {
			continue
		}
		guest := environment.GuestHome + "/" + tool.Provision.StateRoot
		entry := environment.Entry{ReadOnly: true, Boot: vm.Boot{Mounts: []vm.Mount{{Guest: guest, Host: t.TempDir()}}}, LentMounts: []string{guest}}
		mounts, outputs, err := stage(entry, s, t.TempDir())
		if err != nil || len(outputs) != 0 || len(mounts[0].Generated) != 0 {
			t.Errorf("%s: published %v (%v)", tool.Name, outputs, err)
		}
	}
}
