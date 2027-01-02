package api_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/workspace"
)

// treeOf is what each name under dir holds.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		text := d.Type().String()
		if d.Type().IsRegular() {
			text += string(must(os.ReadFile(path)))
		}
		tree[must(filepath.Rel(dir, path))] = text
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tree
}

// Opening a workspace prunes its old transcripts, appends to its diagnostics
// and rebuilds its run index: never where a link in it leads outside.
func TestOpeningAWorkspaceChangesNoFileItsLinksLeadTo(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, linked := range []struct{ link, target, file string }{
		{"run/sessions", "", "old.jsonl"},
		{"run/diagnostics.jsonl", "notes.jsonl", "notes.jsonl"},
		{"cache", "", "task-runs/index.jsonl"},
	} {
		t.Run(linked.link, func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{})
			outside, opened := filepath.Join(f.Root, "outside"), filepath.Join(f.Root, "opened")
			file, link := filepath.Join(outside, linked.file), filepath.Join(opened, ".guildbotics", "local", linked.link)
			replaceFixtureFile(t, file, "someone's\n")
			if err := os.Chtimes(file, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, linked.target), link); err != nil {
				t.Fatal(err)
			}
			before := treeOf(t, outside)
			f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
			f.request(t, "GET", "/system-alerts", nil, 200)
			if after := treeOf(t, outside); !maps.Equal(before, after) {
				t.Errorf("outside was %q, is %q", before, after)
			}
		})
	}
}

// A workspace whose lock would be made or held elsewhere is not opened.
func TestAWorkspaceIsNotOpenedWhereItsLockLeadsElsewhere(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, linked := range []struct{ link, target string }{
		{"", "missing"}, // a disk that is not mounted
		{"local", ""},
		{"local/run", ""},
		{"local/run/shared-write.lock", "notes"},
		{"local/run/shared-write.lock", "missing"},
	} {
		t.Run(linked.link+" to "+linked.target, func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{})
			outside, opened := filepath.Join(f.Root, "outside"), filepath.Join(f.Root, "opened")
			replaceFixtureFile(t, filepath.Join(outside, "notes"), "someone's\n")
			link := filepath.Join(opened, ".guildbotics", linked.link)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, linked.target), link); err != nil {
				t.Fatal(err)
			}
			before := treeOf(t, outside)
			refused := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 400)
			wantConfigCode(t, refused, "unsafe_host_path")
			// Only .guildbotics itself may be a link, so that refusal is about
			// what is missing.
			if missing := strings.Contains(fmt.Sprint(refused), "the link leads nowhere"); missing != (linked.link == "") {
				t.Errorf("the refusal is %v", refused)
			}
			if after := treeOf(t, outside); !maps.Equal(before, after) {
				t.Errorf("outside was %q, is %q", before, after)
			}
			// The real directory in the link's place is what the refusal asks for.
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
		})
	}
}

// recoveredWorkspace is a workspace not opened yet, whose run "own" was left
// running from 09:00 and has a fact of 10:00. The place outside it is the
// identity's, which the recovery's writer may change.
func recoveredWorkspace(t *testing.T) (f setupFixture, state, outside string) {
	t.Helper()
	f = newSetupFixture(t, servertest.Options{})
	state = filepath.Join(f.Root, "opened", ".guildbotics", "state")
	replaceFixtureFile(t, filepath.Join(state, "task-runs", "own", "result.json"), leftRunning("own"))
	replaceFixtureFile(t, filepath.Join(state, "events", "2026", "11", "own.json"), factOf("own", "10"))
	outside = filepath.Join(filepath.Dir(f.identity()), "outside")
	if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
		t.Fatal(err)
	}
	return f, state, outside
}

func leftRunning(id string) string {
	return `{"run_id":"` + id + `","work_kind":"ticket","execution_mode":"autonomous","member_id":"member-of-` + id +
		`","device_id":"device","started_at":"2026-11-01T09:00:00Z","status":"running"}`
}

func factOf(run, hour string) string {
	return `{"local_trace_id":"` + run + `","occurred_at":"2026-11-01T` + hour + `:00:00Z"}`
}

// wantEndedAtItsFact is that the run of recoveredWorkspace was recovered.
func wantEndedAtItsFact(t *testing.T, path string) {
	t.Helper()
	run := must(observability.ParseRunRecord(fileBytes(t, path)))
	if run.Status != observability.Interrupted || run.FinishedAt == nil || *run.FinishedAt != "2026-11-01T10:00:00+00:00" {
		t.Errorf("the workspace's own run is %s", fileBytes(t, path))
	}
}

// Opening a workspace ends its own runs, at its own facts. What a link leads
// outside to is neither, whether or not the run index names it.
func TestOpeningAWorkspaceRecoversOnlyItsOwnRecords(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, c := range []struct{ link, target string }{
		{"task-runs/strange", "strange"},
		{"task-runs/strange/result.json", "strange/result.json"},
		{"events/2027", "2027"},
		{"events/2026/12", "2027/01"},
		{"events/2026/11/strange.json", "2027/01/strange.json"},
	} {
		for _, indexed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s indexed=%t", c.link, indexed), func(t *testing.T) {
				t.Parallel()
				f, state, outside := recoveredWorkspace(t)
				replaceFixtureFile(t, filepath.Join(outside, "strange", "result.json"), leftRunning("strange"))
				replaceFixtureFile(t, filepath.Join(outside, "2027", "01", "strange.json"), factOf("own", "23"))
				link := filepath.Join(state, c.link)
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(outside, c.target), link); err != nil {
					t.Fatal(err)
				}
				index := filepath.Join(filepath.Dir(state), "local", "cache", "task-runs", "index.jsonl")
				if indexed {
					lines := `{"version":1}` + "\n"
					for _, id := range []string{"own", "strange"} {
						lines += `{"id":"` + id + `","keys":{"member":"` + id + `","identity":null,"started":"2026-11-01T09:00:00Z","finished":null,"running":true}}` + "\n"
					}
					replaceFixtureFile(t, index, lines)
				}
				before := treeOf(t, outside)
				f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": filepath.Join(f.Root, "opened")}, 200)
				wantEndedAtItsFact(t, filepath.Join(state, "task-runs", "own", "result.json"))
				if !maps.Equal(before, treeOf(t, outside)) {
					t.Error("the recovery changed a file outside")
				}
				if !indexed && strings.Contains(string(fileBytes(t, index)), "member-of-strange") {
					t.Error("the index holds an entry from outside")
				}
			})
		}
	}
}

// Records that cannot be listed are not an absence of runs left running, nor
// of facts about them: the workspace is not opened, and nothing is ended.
func TestAWorkspaceWhoseRecordsCannotBeListedIsNotOpened(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, place string
		damage      func(state, outside string) error
	}{
		{"runs outside", "task-runs", func(state, outside string) error {
			// Even with no run left running there.
			return errors.Join(linkAway(filepath.Join(state, "task-runs"), outside),
				os.Remove(filepath.Join(outside, "own", "result.json")), os.Rename(filepath.Join(outside, "own"), filepath.Join(outside, "strange")))
		}},
		{"facts outside", "events", func(state, outside string) error { return linkAway(filepath.Join(state, "events"), outside) }},
		{"runs not a directory", "task-runs", func(state, outside string) error {
			return errors.Join(os.Rename(filepath.Join(state, "task-runs"), outside), os.WriteFile(filepath.Join(state, "task-runs"), nil, 0o644))
		}},
		{"unreadable month", "events/2026/11", func(state, _ string) error { return os.Chmod(filepath.Join(state, "events", "2026", "11"), 0) }},
		// Its entries' names are listed, and nothing more is known of them.
		{"unreadable year's entries", "events/2026", func(state, _ string) error { return os.Chmod(filepath.Join(state, "events", "2026"), 0o444) }},
		{"unreadable runs' entries", "task-runs", func(state, _ string) error { return os.Chmod(filepath.Join(state, "task-runs"), 0o444) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" {
				t.Skip("the links and modes are Unix ones")
			}
			if strings.HasPrefix(c.name, "unreadable") && os.Geteuid() == 0 {
				t.Skip("root reads any directory")
			}
			f, state, outside := recoveredWorkspace(t)
			t.Cleanup(func() {
				for _, dir := range []string{"task-runs", "events/2026", "events/2026/11"} {
					_ = os.Chmod(filepath.Join(state, dir), 0o755)
				}
			})
			selected := f.API.Selected().Workspace
			if err := c.damage(state, outside); err != nil {
				t.Fatal(err)
			}
			refused := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": filepath.Join(f.Root, "opened")}, 400)
			wantConfigCode(t, refused, "unsafe_host_path")
			if place := filepath.Join(state, c.place); !strings.Contains(refused["message"].(string), place) {
				t.Errorf("the refusal does not name %s: %v", place, refused)
			}
			if c.name == "runs outside" {
				// Not even listed to index them.
				assertMissing(t, filepath.Join(filepath.Dir(state), "local", "cache", "task-runs", "index.jsonl"))
			}
			if now := f.API.Selected().Workspace; now != selected {
				t.Errorf("selected %q", now)
			}
			for _, dir := range []string{filepath.Join(state, "task-runs"), outside} {
				if data, err := os.ReadFile(filepath.Join(dir, "own", "result.json")); err == nil && string(data) != leftRunning("own") {
					t.Errorf("the run was ended: %s", data)
				}
			}
		})
	}
}

// linkAway moves dir to outside and leaves a link to it.
func linkAway(dir, outside string) error {
	return errors.Join(os.Rename(dir, outside), os.Symlink(outside, dir))
}

// The service runs without the records it may not write.
func TestTheServiceStartsWhereItsDiagnosticsLeadOutside(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	f, _ := runFixture(t, nil)
	outside, run := filepath.Join(f.Root, "outside"), filepath.Join(f.Workspace(), ".guildbotics", "local", "run")
	for _, dir := range []string{outside, run} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(run, "sessions")); err != nil {
		t.Fatal(err)
	}
	f.RunService(t)
	setupFixture{Fixture: f}.request(t, "POST", "/scheduler/start", nil, 200)
	stopScheduler(t, f, true)
	if names := namesIn(t, outside); len(names) != 0 {
		t.Errorf("outside holds %v", names)
	}
}

// The team is the workspace's and the identity root's own: a link in either
// is not followed, wherever it leads.
func TestAnOpenedWorkspacesTeamIsReadOnlyFromItsOwnSettings(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, linked := range []struct {
		root, name string // what is moved and linked to
		inside     bool   // the target is in the same settings
	}{
		{"opened", "team", false},
		{"opened", "team/project.yml", false},
		{"opened", "team/members", false},
		{"opened", "team/members/alice/member.yml", false},
		{"identity", "team/members", false},
		{"identity", "team/members/alice/identity.yml", false},
		{"opened", "team", true},
		{"opened", "team/members/alice/member.yml", true},
		{"identity", "team/members/alice/identity.yml", true},
	} {
		t.Run(fmt.Sprint(linked), func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{})
			opened := filepath.Join(f.Root, "opened")
			settings := filepath.Join(opened, ".guildbotics", "config")
			replaceFixtureFile(t, filepath.Join(settings, "team", "project.yml"), "language: ja\n")
			replaceFixtureFile(t, filepath.Join(settings, "team", "members", "alice", "member.yml"), "is_active: true\n")
			replaceFixtureFile(t, filepath.Join(f.identity(), "team", "members", "alice", "identity.yml"), "person_id: alice\nname: Alice\nperson_type: agent\n")
			if linked.root == "identity" {
				settings = f.identity()
			}
			target := filepath.Join(f.Root, "outside")
			if linked.inside {
				target = filepath.Join(settings, "stored")
			}
			link := filepath.Join(settings, linked.name)
			if err := os.Rename(link, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
			answer := f.result(t, "POST", "/verify", nil, 200)
			if row := diagnosticRow(t, answer["checks"], "code", "team_load"); row["status"] != "error" || !strings.Contains(fmt.Sprint(row["message"]), link) {
				t.Errorf("the team: %v", row)
			}
			if !reflect.DeepEqual(answer["active_members"], []any{}) {
				t.Errorf("the active members are %v", answer["active_members"])
			}
		})
	}
}

// Members that cannot be listed are not a team without members.
func TestMembersThatCannotBeListedAreNotAnEmptyTeam(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows reports a file in the place of a folder as missing")
	}
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	opened := filepath.Join(f.Root, "opened")
	team := filepath.Join(opened, ".guildbotics", "config", "team")
	replaceFixtureFile(t, filepath.Join(team, "project.yml"), "language: en\n")
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
	for _, want := range []string{"ok", "error"} { // without members, then with a file in their place
		answer := f.result(t, "POST", "/verify", nil, 200)
		if row := diagnosticRow(t, answer["checks"], "code", "team_load"); row["status"] != want {
			t.Errorf("the team, want %s: %v", want, row)
		}
		replaceFixtureFile(t, filepath.Join(team, "members"), "")
	}
}

// A member without a file is left out of the team. One whose file or
// directory is a link that leads nowhere is not: the team cannot be read.
func TestATeamWithABrokenLinkIsNotOneWithoutTheMember(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, place := range []struct{ root, name string }{
		{"opened", "team/members"},
		{"opened", "team/members/alice"},
		{"opened", "team/members/alice/member.yml"},
		{"identity", "team/members"},
		{"identity", "team/members/alice"},
		{"identity", "team/members/alice/identity.yml"},
	} {
		for _, target := range []string{"", "nowhere", "itself"} {
			t.Run(fmt.Sprint(place, target), func(t *testing.T) {
				t.Parallel()
				f := newSetupFixture(t, servertest.Options{})
				opened := filepath.Join(f.Root, "opened")
				settings := filepath.Join(opened, ".guildbotics", "config")
				replaceFixtureFile(t, filepath.Join(settings, "team", "project.yml"), "language: ja\n")
				replaceFixtureFile(t, filepath.Join(settings, "team", "members", "alice", "member.yml"), "is_active: true\n")
				replaceFixtureFile(t, filepath.Join(f.identity(), "team", "members", "alice", "identity.yml"), "person_id: alice\nname: Alice\nperson_type: agent\n")
				if place.root == "identity" {
					settings = f.identity()
				}
				path, status := filepath.Join(settings, place.name), "ok"
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
				if target != "" {
					status = "error"
					if target == "itself" {
						target = filepath.Base(path)
					}
					if err := os.Symlink(target, path); err != nil {
						t.Fatal(err)
					}
				}
				f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
				answer := f.result(t, "POST", "/verify", nil, 200)
				if row := diagnosticRow(t, answer["checks"], "code", "team_load"); row["status"] != status {
					t.Errorf("the team, want %s: %v", status, row)
				}
				if !reflect.DeepEqual(answer["active_members"], []any{}) {
					t.Errorf("the active members are %v", answer["active_members"])
				}
				if target == "nowhere" { // the screen tells which link to repair
					response := f.Call(t, "GET", api.Prefix+"/team", nil)
					if want := base.T("en", "safe_paths.managed_link", "path", path); !strings.Contains(string(response.Body), want) {
						t.Errorf("the answer is %d %s", response.Status, response.Body)
					}
				}
			})
		}
	}
}

// Transcripts are removed for the age the workspace's own settings give, or
// the default without any: never where they cannot be read.
func TestOpeningAWorkspaceKeepsTranscriptsWhenTheirRetentionIsUnreadable(t *testing.T) {
	t.Parallel()
	for _, stored := range []struct {
		name, text string
		age        int // of the transcript, in days
		kept       bool
		settings   int // the status of reading the settings
	}{
		{"missing", "", 60, false, 200},
		{"own", "retention_days: 90\n", 60, true, 200},
		{"malformed", "retention_days: [\n", 60, true, 200},
		{"list", "- retention_days: 90\n", 60, true, 200},
		{"invalid days", "retention_days: many\n", 60, true, 200},
		{"directory", "", 60, true, 400},
		{"outside", "retention_days: 1\n", 10, true, 400},
		{"nowhere", "", 60, true, 400},
	} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			if (stored.name == "outside" || stored.name == "nowhere") && runtime.GOOS == "windows" {
				t.Skip("the link is a Unix one")
			}
			f := newSetupFixture(t, servertest.Options{})
			opened := filepath.Join(f.Root, "opened")
			old := filepath.Join(opened, ".guildbotics", "local", "run", "sessions", "old.jsonl")
			replaceFixtureFile(t, old, "{}\n")
			changed := time.Now().AddDate(0, 0, -stored.age)
			if err := os.Chtimes(old, changed, changed); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(opened, ".guildbotics", "config", "transcripts.yml")
			replaceFixtureFile(t, filepath.Join(filepath.Dir(file), "team", "project.yml"), "language: en\n")
			var err error
			switch stored.name {
			case "missing":
			case "directory":
				err = os.Mkdir(file, 0o755)
			case "outside":
				outside := filepath.Join(f.Root, "outside.yml")
				replaceFixtureFile(t, outside, stored.text)
				err = os.Symlink(outside, file)
			case "nowhere":
				err = os.Symlink("nowhere.yml", file)
			default:
				replaceFixtureFile(t, file, stored.text)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
			if _, err := os.Stat(old); (err == nil) != stored.kept {
				t.Errorf("the transcript, kept %v: %v", stored.kept, err)
			}
			status := f.result(t, "GET", "/transcripts/settings", nil, stored.settings)
			if stored.settings == 200 {
				warning, _ := status["read_error"].(string)
				if strings.Contains(warning, file) != (stored.kept && stored.name != "own") {
					t.Errorf("settings for %s: %v", stored.name, status)
				}
			}
			if stored.name == "nowhere" { // saving does not put a file in the link's place
				f.request(t, "PUT", "/transcripts/settings", map[string]any{"detail": "standard", "retention_days": 90}, 400)
			}
		})
	}
}

// The debug flags are the workspace's own: a link to another's file is
// neither read nor replaced.
func TestAnOpenedWorkspacesDebugFlagsAreNotReadFromOutside(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the link is a Unix one")
	}
	f := newSetupFixture(t, servertest.Options{})
	outside, opened := filepath.Join(f.Root, "outside.env"), filepath.Join(f.Root, "opened")
	const text = "LOG_LEVEL=TRACE\nAGNO_DEBUG=true\n"
	replaceFixtureFile(t, outside, text)
	local := filepath.Join(opened, ".guildbotics", "local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(local, "debug.env")); err != nil {
		t.Fatal(err)
	}
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
	if debug := f.result(t, "GET", "/runtime/debug", nil, 200); debug["log_level"] != "INFO" || debug["enabled"] != false {
		t.Errorf("the flags are %v", debug)
	}
	wantConfigCode(t, f.result(t, "PUT", "/runtime/debug", map[string]any{"enabled": true}, 400), "unsafe_host_path")
	if got := string(fileBytes(t, outside)); got != text {
		t.Errorf("outside became %q", got)
	}
}

// The whole .guildbotics may be on another disk.
func TestAWorkspaceKeptOnAnotherDiskIsRecordedThere(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	f := newSetupFixture(t, servertest.Options{})
	disk, opened := filepath.Join(f.Root, "disk"), filepath.Join(f.Root, "opened")
	old := filepath.Join(disk, "local", "run", "sessions", "old.jsonl")
	own := filepath.Join(disk, "state", "task-runs", "own", "result.json")
	replaceFixtureFile(t, own, leftRunning("own"))
	replaceFixtureFile(t, filepath.Join(disk, "state", "events", "2026", "11", "own.json"), factOf("own", "10"))
	replaceFixtureFile(t, old, "{}\n")
	if err := os.Chtimes(old, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(opened, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, filepath.Join(opened, ".guildbotics")); err != nil {
		t.Fatal(err)
	}
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
	if names := namesIn(t, filepath.Dir(old)); len(names) != 1 || names[0] == "old.jsonl" {
		t.Errorf("the transcripts are %v", names)
	}
	wantEndedAtItsFact(t, own)
	fileBytes(t, filepath.Join(disk, "local", "run", "diagnostics.jsonl"))
	fileBytes(t, filepath.Join(disk, "local", "cache", "task-runs", "index.jsonl"))
}

// A clone may hold directories without write permission (Go's module cache),
// and names in any encoding.
// The move still completes, and so does one stopped after its commit.
func TestAMoveRemovesAnyCloneAndTouchesNoOtherWorkspace(t *testing.T) {
	t.Parallel()
	f, root, other, move := storageFixture(t)
	// One that was never set up moves too.
	fresh := f.result(t, "POST", "/workspace/storage", map[string]any{"name": "fresh", "action": "create"}, 200)["workspace"]
	f.request(t, "POST", "/workspace/storage", map[string]any{"name": "fresh", "action": "move", "from": fresh, "to": t.TempDir()}, 200)
	target := t.TempDir()
	untouched := treeOf(t, other)
	pkg := filepath.Join(root, ".guildbotics", "local", "clones", "alex", "mod", "pkg")
	replaceFixtureFile(t, filepath.Join(pkg, "a.go"), "package a\n")
	if err := os.Chmod(pkg, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pkg, 0o755) })
	odd := "odd"
	if runtime.GOOS == "linux" {
		odd += "\xff" // Not UTF-8, which io/fs refuses and macOS cannot store.
	}
	replaceFixtureFile(t, filepath.Join(filepath.Dir(pkg), odd, "b.go"), "package b\n")
	move(target, 200)
	fileBytes(t, filepath.Join(target, ".guildbotics", "local", "clones", "alex", "mod", "pkg", "a.go"))
	fileBytes(t, filepath.Join(target, ".guildbotics", "local", "clones", "alex", "mod", odd, "b.go"))
	if _, err := os.Lstat(filepath.Join(root, ".guildbotics")); !os.IsNotExist(err) {
		t.Errorf("the source remains: %v", err)
	}

	// Stopped after the commit: the source is the copy to discard.
	for _, dir := range []string{root, target} {
		replaceFixtureFile(t, filepath.Join(dir, ".guildbotics", ".move-example"), "")
	}
	replaceFixtureFile(t, filepath.Join(root, ".guildbotics", "state", "old"), "")
	replaceFixtureFile(t, filepath.Join(root, "keep"), "")
	if err := workspace.Register(f.Data(), root); err != nil {
		t.Fatal(err)
	}
	journal := must(json.Marshal(map[string]any{"Name": "example", "From": root, "To": target, "Marker": ".move-example", "Selected": false}))
	replaceFixtureFile(t, filepath.Join(f.Data(), "workspace-move.json"), string(journal))
	moved := treeOf(t, filepath.Join(target, ".guildbotics", "config"))
	if err := f.API.RecoverStorage(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(moved, treeOf(t, filepath.Join(target, ".guildbotics", "config"))) || !maps.Equal(untouched, treeOf(t, other)) {
		t.Error("the recovery changed a workspace it does not discard")
	}
	if left := namesIn(t, root); len(left) != 1 || left[0] != "keep" {
		t.Errorf("the source still holds %v", left)
	}
}

func TestMoveDoesNotClaimAReplacementWhileRegistering(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows prevents renaming the open directory")
	}
	f, from, _, _ := storageFixture(t)
	to := t.TempDir()
	dir := filepath.Join(to, ".guildbotics")
	lock := must(base.TryLock(filepath.Join(f.Data(), "workspaces.lock")))
	done := make(chan servertest.Response, 1)
	go func() {
		done <- f.Call(t, "POST", api.Prefix+"/workspace/storage", map[string]any{"name": "example", "action": "move", "from": from, "to": to})
	}()
	before := func() map[string]string {
		defer lock.Release()
		eventually(t, "destination not created", func() bool {
			entries, err := os.ReadDir(dir)
			return err == nil && len(entries) != 0
		})
		if err := os.Rename(dir, dir+".original"); err != nil {
			t.Fatal(err)
		}
		// Leave config free so a misplaced copy would succeed there.
		replaceFixtureFile(t, filepath.Join(dir, "local", "keep"), "other")
		return treeOf(t, dir)
	}()
	if response := <-done; response.Status != 409 {
		t.Fatalf("move returned %d", response.Status)
	}
	if after := treeOf(t, dir); !maps.Equal(before, after) {
		t.Errorf("replacement changed from %q to %q", before, after)
	}
}

func TestMoveRecoveryRemovesMarkersOnlyInTheDirectoriesItChecked(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows prevents renaming the open directories")
	}
	f, from, _, _ := storageFixture(t)
	to := t.TempDir()
	if err := workspace.Register(f.Data(), to); err != nil {
		t.Fatal(err)
	}
	const marker = ".move-example"
	dirs := []string{filepath.Join(from, ".guildbotics"), filepath.Join(to, ".guildbotics")}
	for _, dir := range dirs {
		replaceFixtureFile(t, filepath.Join(dir, marker), "")
	}
	part := filepath.Join(dirs[1], "local")
	replaceFixtureFile(t, filepath.Join(part, "copy"), "")
	journal := must(json.Marshal(map[string]any{"Name": "example", "From": from, "To": to, "Marker": marker}))
	replaceFixtureFile(t, filepath.Join(f.Data(), "workspace-move.json"), string(journal))

	// Hold recovery between discarding the incomplete copy and removing the markers.
	lock := must(base.TryLock(filepath.Join(f.Data(), "workspaces.lock")))
	done := make(chan error, 1)
	go func() { done <- f.API.RecoverStorage() }()
	func() {
		defer lock.Release()
		eventually(t, "incomplete copy still present", func() bool {
			_, err := os.Lstat(part)
			return os.IsNotExist(err)
		})
		if err := os.Rename(dirs[0], dirs[0]+".original"); err != nil {
			t.Fatal(err)
		}
		replaceFixtureFile(t, filepath.Join(dirs[0], marker), "unrelated")
		if err := os.Rename(dirs[1], dirs[1]+".original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dirs[1], 0700); err != nil {
			t.Fatal(err)
		}
		old := filepath.Join(dirs[1]+".original", marker)
		if err := os.Rename(old, old+".saved"); err != nil {
			t.Fatal(err)
		}
		replaceFixtureFile(t, old, "unrelated")
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{dirs[0], dirs[1] + ".original"} {
		if data, err := os.ReadFile(filepath.Join(dir, marker)); err != nil || string(data) != "unrelated" {
			t.Errorf("replacement in %s changed: %q, %v", dir, data, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dirs[0]+".original", marker)); !os.IsNotExist(err) {
		t.Errorf("original marker remains: %v", err)
	}
	if _, err := os.Stat(dirs[1]); err != nil {
		t.Errorf("replacement directory removed: %v", err)
	}
}

// storageFixture is a server with the workspaces example and other, and what
// asks it to move example.
func storageFixture(t *testing.T) (f setupFixture, from, other string, move func(to string, want int)) {
	t.Helper()
	f = newSetupFixture(t, servertest.Options{CodeHost: true})
	host := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(schedulerBranvil{host.Service})
	create := func(name string) string {
		root := f.result(t, "POST", "/workspace/storage", map[string]any{"name": name, "action": "create"}, 200)["workspace"].(string)
		replaceFixtureFile(t, filepath.Join(root, ".guildbotics", "config", "team", "project.yml"), "name: "+name+"\n")
		return root
	}
	from, other = create("example"), create("other")
	return f, from, other, func(to string, want int) {
		t.Helper()
		f.request(t, "POST", "/workspace/storage", map[string]any{"name": "example", "action": "move", "from": from, "to": to}, want)
	}
}

// refusesMoves is that example stays as it is, with everything a move to one
// of the places would overlap.
func refusesMoves(t *testing.T, f setupFixture, move func(string, int), places ...string) {
	t.Helper()
	state := func() map[string]string {
		tree := treeOf(t, filepath.Join(f.Root, "machine", "workspaces"))
		maps.Copy(tree, treeOf(t, filepath.Join(f.Root, "identity")))
		tree["registry"] = string(fileBytes(t, filepath.Join(f.Data(), "workspaces.json")))
		tree["details"] = string(f.request(t, "GET", "/device/workspaces/details", nil, 200).Body)
		return tree
	}
	before := state()
	for _, to := range places {
		t.Log(to)
		move(to, 409)
		if after := state(); !maps.Equal(before, after) {
			t.Errorf("the refused move to %s left %q, was %q", to, after, before)
		}
		if _, err := os.Lstat(filepath.Join(f.Data(), "new")); !os.IsNotExist(err) {
			t.Errorf("the refused move to %s touched the data directory: %v", to, err)
		}
	}
}

// Another spelling is the same directory on one volume, such as macOS' own,
// and a separate one on another.
func TestAMoveTellsAnOverlapFromASeparateDirectoryInAnotherSpelling(t *testing.T) {
	t.Parallel()
	f, from, other, move := storageFixture(t)
	respelled := func(path string) string {
		return filepath.Join(f.Root, strings.ToUpper(must(filepath.Rel(f.Root, path))))
	}
	if _, err := os.Stat(respelled(from)); err == nil {
		refusesMoves(t, f, move,
			respelled(from),
			filepath.Dir(respelled(from)),
			filepath.Join(respelled(from), "new", "place"),
			filepath.Join(respelled(from), ".guildbotics", "local", "new"),
			respelled(other),
			filepath.Join(respelled(other), "new"),
			filepath.Join(respelled(f.Data()), "new"),
			filepath.Join(respelled(filepath.Join(f.Root, "identity")), "new"),
		)
	} else if runtime.GOOS != "linux" {
		t.Fatal(err)
	}
	to := filepath.Join(filepath.Dir(respelled(from)), "SEPARATE", "new")
	move(to, 200)
	fileBytes(t, filepath.Join(to, ".guildbotics", "config", "team", "project.yml"))
	if _, err := os.Lstat(filepath.Join(from, ".guildbotics")); !os.IsNotExist(err) {
		t.Errorf("the source remains: %v", err)
	}
}

// What a move must not overlap may be on another disk, whole or only its
// .guildbotics, with a link in its place.
func TestAMoveRefusesOverlapsWithWhatALinkLeadsTo(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	f, from, other, move := storageFixture(t)
	disk := filepath.Join(filepath.Dir(other), "disk")
	kept := filepath.Join(disk, "kept")
	if err := os.Mkdir(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(f.Root, "identity", ".guildbotics")
	if err := os.MkdirAll(identity, 0o755); err != nil {
		t.Fatal(err)
	}
	relink := func(link string) {
		t.Helper()
		if err := os.Rename(link, kept); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(kept, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []string{other, filepath.Join(other, ".guildbotics"), identity} {
		relink(link)
		places := []string{kept, filepath.Join(kept, "new")}
		if link != identity {
			places = append(places, disk)
		}
		refusesMoves(t, f, move, places...)
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(kept, link); err != nil {
			t.Fatal(err)
		}
	}

	// The move would remove what is kept in its source.
	kept = filepath.Join(from, ".guildbotics", "local", "kept")
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	relink(filepath.Join(other, ".guildbotics"))
	refusesMoves(t, f, move, filepath.Join(disk, "new"))
}

// A workspace's secrets are its own: none are taken from where a link leads,
// and a refused read is no empty store that saving would replace.
func TestAWorkspacesSecretsAreReadOnlyFromItsOwnFiles(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	sealed, namespace, index := "local/secrets.enc.json", "local/secrets.json", "config/secrets.yml"
	for _, linked := range []struct {
		target string // where the links lead
		names  []string
		read   bool
	}{
		{"another workspace", []string{sealed, namespace}, false},
		{"another workspace", []string{sealed, namespace, index}, false},
		{"outside", []string{sealed}, false},
		{"outside", []string{namespace}, false},
		{"outside", []string{index}, false},
		{"nowhere", []string{sealed, namespace, index}, false},
		{"inside", []string{sealed, namespace, index}, false},
		{"outside", []string{"."}, true}, // the settings kept on another disk
	} {
		t.Run(fmt.Sprint(linked), func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{})
			f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "sk-synthetic-own"}})
			another := filepath.Join(f.Root, "another")
			store := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), another), config.WorkspaceScope,
				config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
			if err := store.Set("OPENAI_API_KEY", "sk-synthetic-another"); err != nil {
				t.Fatal(err)
			}
			settings := filepath.Join(f.Workspace(), ".guildbotics")
			for _, name := range linked.names {
				link := filepath.Join(settings, name)
				target := filepath.Join(f.Root, "outside-"+filepath.Base(link))
				switch linked.target {
				case "another workspace":
					target = filepath.Join(another, ".guildbotics", name)
				case "inside", "nowhere":
					target = link + ".stored"
				}
				var err error
				if linked.target == "outside" || linked.target == "inside" {
					err = os.Rename(link, target)
				} else {
					err = os.Remove(link)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			}
			before := fixtureFiles(t, f.Workspace(), another)
			update := map[string]any{"config_dir": f.config(), "language": "en", "description": "changed",
				"provider_api_keys": map[string]string{"gemini": "sk-synthetic-new"}}
			if linked.read {
				view := f.result(t, "GET", "/config/project", nil, 200)
				if view["provider_api_keys"].(map[string]any)["openai"] != true {
					t.Error("the workspace's own key is missing")
				}
				f.request(t, "PUT", "/config/project", update, 200)
				return
			}
			for _, response := range []servertest.Response{
				f.request(t, "GET", "/config/project", nil, 503),
				f.request(t, "PUT", "/config/project", update, 503),
			} {
				wantConfigCode(t, response.JSON(t), "secret_store_unavailable")
				if strings.Contains(string(response.Body), "sk-synthetic") {
					t.Error("the answer holds a secret")
				}
			}
			if after := fixtureFiles(t, f.Workspace(), another); !maps.Equal(after, before) {
				t.Error("a refused store changed a workspace's files")
			}
			names := 200
			if slices.Contains(linked.names, index) {
				names = 500
			}
			response := f.Do(t, f.Request(t, "GET", api.Prefix+"/member/redaction-keys", nil, "Authorization", "Bearer "+f.AppToken(t, "Laptop")))
			if response.Status != names {
				t.Errorf("the secret names: %d, want %d", response.Status, names)
			}
		})
	}
}

// fixtureFiles are the durable files and links under roots, with what they
// hold or lead to.
func fixtureFiles(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "run" {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				files[path], err = os.Readlink(path)
				return err
			}
			data, err := os.ReadFile(path)
			files[path] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}
