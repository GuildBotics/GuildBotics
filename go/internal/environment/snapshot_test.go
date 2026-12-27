package environment

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

func TestSnapshotOfAnotherDiskLayoutNeedsRebuilding(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	const name = "guildbotics-0123456789abcdef"
	path := filepath.Join(SnapshotsDir(workspace), name)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, layout := range []string{"managed", "flat"} {
		data := []byte(`{"root_disk":{"layout":"` + layout + `"}}`)
		if err := os.WriteFile(filepath.Join(path, "snapshot.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		status, err := ReadSnapshotStatus(workspace, name)
		ready := (layout == "managed") == (runtime.GOOS == "darwin")
		if err != nil || (status.State == SnapshotReady) != ready || status.NeedsBuild(time.Time{}) == ready {
			t.Fatalf("%s: %+v %v", layout, status, err)
		}
	}
}

func TestBrokenSnapshotDescriptorReportsFailureAndAllowsRebuild(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	path := filepath.Join(SnapshotsDir(workspace), current)
	mkdir(t, path)
	write(t, filepath.Join(path, "snapshot.json"), "{")
	status := state(t, workspace, current)
	if status.State != SnapshotFailed || status.Detail == "" || !status.NeedsBuild(time.Time{}) {
		t.Fatalf("%+v", status)
	}
}

// Only the tools chosen are installed: a recipe names no other, and a snapshot
// built with others is not it.
func TestARecipeInstallsOnlyTheToolsChosen(t *testing.T) {
	t.Parallel()
	templates := filepath.Join("../../..", "guildbotics", "templates")
	names := map[string]bool{}
	for _, chosen := range [][]string{{}, {"codex"}, {"claude"}, {"grok"}, {"codex", "claude", "grok"}} {
		recipe, err := LoadRecipe(templates, chosen)
		if err != nil {
			t.Fatal(err)
		}
		var scripts strings.Builder
		for _, step := range recipe.Steps {
			scripts.WriteString(step.Script)
		}
		for tool, source := range map[string]string{"codex": "@openai/codex", "claude": "claude", "grok": "grok"} {
			if strings.Contains(scripts.String(), source) != slices.Contains(chosen, tool) {
				t.Errorf("%v: %s in %s", chosen, tool, scripts.String())
			}
		}
		names[recipe.Name("")] = true
	}
	if len(names) != 5 {
		t.Errorf("%d names", len(names))
	}
}

func TestRecipeMatchesTheFrozenPythonScriptsAndDigest(t *testing.T) {
	t.Parallel()
	const root = "../../.."
	data, err := os.ReadFile(filepath.Join(root, "records", "golden", "snapshot_recipe.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Image string `json:"image"`
		Steps []Step `json:"steps"`
		Names []struct {
			Held     *string `json:"held"`
			Expected string  `json:"expected"`
		} `json:"names"`
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	recipe, err := LoadRecipe(filepath.Join(root, "guildbotics", "templates"), []string{"codex", "claude", "grok"})
	if err != nil {
		t.Fatal(err)
	}
	if recipe.Image != golden.Image || len(recipe.Steps) != len(golden.Steps) {
		t.Fatalf("%s, %d steps", recipe.Image, len(recipe.Steps))
	}
	for i, step := range recipe.Steps {
		if step != golden.Steps[i] {
			t.Errorf("%s: %q", step.Label, step.Script)
		}
	}
	for _, name := range golden.Names {
		held := ""
		if name.Held != nil {
			held = *name.Held
		}
		if got := recipe.Name(held); got != name.Expected {
			t.Errorf("held %q: %s", held, got)
		}
	}
	changed := func(change func(*Recipe)) string {
		copied := Recipe{Image: recipe.Image, Steps: slices.Clone(recipe.Steps)}
		change(&copied)
		return copied.Name("")
	}
	for what, change := range map[string]func(*Recipe){
		"a dependency": func(r *Recipe) { r.Steps[2].Script += "\nchanged dependency" },
		"the image":    func(r *Recipe) { r.Image += "-new" },
		"a CLI pin":    func(r *Recipe) { r.Steps[4].Script += "\nchanged CLI pin" },
	} {
		if changed(change) == recipe.Name("") {
			t.Errorf("changing %s keeps the name", what)
		}
	}
}

func TestCurrentRecipeWinsOverOldSnapshotsAndFailures(t *testing.T) {
	t.Parallel()
	const name, other = "guildbotics-0123456789abcdef", "guildbotics-fedcba9876543210"
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	state := func() string {
		_, err := ReadySnapshot(workspace, name)
		if failure, ok := errors.AsType[*vm.Failure](err); ok {
			return failure.Key[len(snapshotKeys):]
		}
		if err != nil {
			t.Fatal(err)
		}
		return "ready"
	}
	write := func(file, text string) {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := state(); got != "missing" {
		t.Errorf("no snapshot: %s", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, other), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "stale" {
		t.Errorf("an old snapshot: %s", got)
	}
	write(other+".failed", "old failure")
	if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
		t.Fatal(err)
	}
	if path, err := ReadySnapshot(workspace, name); err != nil || path != filepath.Join(dir, name) {
		t.Errorf("the current snapshot: %s %v", path, err)
	}
	write(name+".failed", "current failure\n")
	_, err := ReadySnapshot(workspace, name)
	if failure, ok := errors.AsType[*vm.Failure](err); !ok ||
		!slices.Equal(failure.Params, []string{"detail", "current failure"}) {
		t.Errorf("a failed build: %v", err)
	}
	lock, err := base.TryLock(filepath.Join(dir, "build.lock"))
	if err != nil || lock == nil {
		t.Fatal(lock, err)
	}
	if got := state(); got != "building" {
		t.Errorf("a running build: %s", got)
	}
	lock.Release()
	if got := state(); got != "failed" {
		t.Errorf("after the build: %s", got)
	}
}

func TestUnreadableSnapshotsFailTheCommandInTheUsersLanguage(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	// A file where the snapshots' directory belongs.
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ReadySnapshot(workspace, "guildbotics-0123456789abcdef")
	failure, ok := errors.AsType[*vm.Failure](err)
	if !ok || failure.Key != "intelligences.agent_environment.filesystem.unavailable" {
		t.Fatalf("%#v", err)
	}
	if text := failure.Text("ja"); strings.Contains(text, failure.Key) || !strings.Contains(text, dir) {
		t.Errorf("%s", text)
	}
}
