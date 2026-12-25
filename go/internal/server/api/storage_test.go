package api_test

import (
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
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
			if missing := strings.Contains(fmt.Sprint(refused), "no such file"); missing != (linked.link == "") {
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
	setupFixture{f}.request(t, "POST", "/scheduler/start", nil, 200)
	stopScheduler(t, f, true)
	if names := namesIn(t, outside); len(names) != 0 {
		t.Errorf("outside holds %v", names)
	}
}

// The team is the workspace's and the identity root's own: what a link in
// either leads to outside is not taken for it, one inside is.
func TestAnOpenedWorkspacesTeamIsReadOnlyFromItsOwnSettings(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, linked := range []struct {
		root, name string // what is moved and linked to
		inside     bool   // kept in the same settings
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
			status, active := "error", []any{}
			if linked.inside {
				status, active = "ok", []any{"alice"}
			}
			if row := diagnosticRow(t, answer["checks"], "code", "team_load"); row["status"] != status {
				t.Errorf("the team: %v", row)
			}
			if !reflect.DeepEqual(answer["active_members"], active) {
				t.Errorf("the active members are %v", answer["active_members"])
			}
		})
	}
}

// Members that cannot be listed are not a team without members.
func TestMembersThatCannotBeListedAreNotAnEmptyTeam(t *testing.T) {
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
				if target == "nowhere" { // the screen that repairs it opens
					f.request(t, "GET", "/team", nil, 200)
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
		{"directory", "", 60, true, 500},
		{"outside", "retention_days: 1\n", 10, true, 500},
		{"nowhere", "", 60, true, 500},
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
			f.request(t, "GET", "/transcripts/settings", nil, stored.settings)
			if stored.name == "nowhere" { // saving puts a file in the link's place
				f.request(t, "PUT", "/transcripts/settings", map[string]any{"detail": "standard", "retention_days": 90}, 200)
			}
		})
	}
}

// The debug flags are the workspace's own. Setting them puts a file in the
// place of a link to another.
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
	if debug := f.result(t, "PUT", "/runtime/debug", map[string]any{"enabled": true}, 200); debug["log_level"] != "DEBUG" {
		t.Errorf("the flags set are %v", debug)
	}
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
	fileBytes(t, filepath.Join(disk, "local", "run", "diagnostics.jsonl"))
	fileBytes(t, filepath.Join(disk, "local", "cache", "task-runs", "index.jsonl"))
}

// A clone may hold directories without write permission (Go's module cache),
// and names in any encoding.
// The move still completes, and so does one stopped after its commit.
func TestAMoveRemovesAnyCloneAndTouchesNoOtherWorkspace(t *testing.T) {
	t.Parallel()
	f, root, other, move := storageFixture(t)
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
