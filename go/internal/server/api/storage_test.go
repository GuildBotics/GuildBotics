package api_test

import (
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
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
