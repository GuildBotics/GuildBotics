package cifile

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/runner/ci"
)

// parseCI is the `[ci]` table of a configuration text.
func parseCI(text []byte) (ci.Config, error) {
	var document struct {
		CI map[string]any `toml:"ci"`
	}
	if err := toml.Unmarshal(text, &document); err != nil {
		return ci.Config{}, err
	}
	return ci.ParseConfig(document.CI)
}

func validateCI(text []byte) error {
	_, err := parseCI(text)
	return err
}

func mustParseCI(t *testing.T, text string) ci.Config {
	t.Helper()
	config, err := parseCI([]byte(text))
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return config
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newControl(file string) *Control { return NewControl(file, ci.DefaultConfig(), validateCI) }

func limits() ci.JobLimits {
	return ci.JobLimits{
		MaxCPUs: 8, MaxMemoryMiB: 8192, WorkQuotaMiB: 32768, MaxTimeoutSecs: 5400, CacheMaxMiB: 4096,
		MaxJobs: 3, MemoryReservePercent: 15, MaxMemberRuns: 2, MemberCPUs: 3, MemberMemoryMiB: 8000,
	}
}

func defaultLimits() ci.JobLimits {
	executor := ci.DefaultExecutorConfig()
	return executor.Limits()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestHubSwitchUsesTheLegacyValueAndRunnersDefaultToOn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text    string
		enabled bool
	}{
		{"", false},
		{"[ci]\nqueue_max = 48", false},
		{"[ci]\nrunner = \"auto\"", true},
		{"[ci]\nrunner = \"off\"", false},
		{"[ci]\nrunner = \"off\"\n[ci.runner_limits.hub-runner]\nci_enabled = true", true},
	} {
		control := NewControl("config.toml", mustParseCI(t, c.text), validateCI)
		if control.CIEnabled(AutoRunner) != c.enabled || !control.CIEnabled("other") {
			t.Errorf("%q: the Hub's runner %v, another %v", c.text, control.CIEnabled(AutoRunner), control.CIEnabled("other"))
		}
	}
}

func TestMemberSwitchesHaveIndependentDefaultsAndSurviveReopening(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, file, "[ci]\nrunner = \"off\"\n")
	control := NewControl(file, mustParseCI(t, "[ci]\nrunner = \"off\"\n"), validateCI)
	if !control.MemberRunsEnabled(AutoRunner) || control.MemberRunsEnabled("remote") {
		t.Fatal("the defaults are not on for the Hub's runner and off for the others")
	}
	must(t, control.SetMemberRunsEnabled(AutoRunner, false))
	must(t, control.SetMemberRunsEnabled("remote", true))
	control = NewControl(file, mustParseCI(t, readFile(t, file)), validateCI)
	if control.MemberRunsEnabled(AutoRunner) || !control.MemberRunsEnabled("remote") ||
		control.CIEnabled(AutoRunner) || !control.CIEnabled("remote") || !control.RemoteMemberRunsEnabled() {
		t.Errorf("reopened settings differ:\n%s", readFile(t, file))
	}
}

// A deleted runner's own job resources leave the file, and nothing else
// does: the other runners' resources, the defaults, and the comments. Until
// the runner is deleted, claims keep reading them: a runner that comes back
// meanwhile, whose deletion is then refused, runs with its own resources,
// and the refusal writes them back to the file.
func TestRemovingARunnersLimitsKeepsTheRestOfTheFile(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, file, "# Branvil\n[ci]\n# who runs jobs\nrunner = \"off\"\n")
	control := newControl(file)
	must(t, control.SetLimits("Old-Runner", limits()))
	must(t, control.SetCIEnabled("old-runner", false))
	must(t, control.SetLimits("kept", limits()))
	before := readFile(t, file)
	own := func(name string) *ci.JobLimits {
		if l, source := control.RunnerLimits(name); source == LimitsRunner {
			return &l
		}
		return nil
	}
	hasOwn := func(name string) bool { l := own(name); return l != nil && *l == limits() }
	runnerLimits := func(text string) map[string]ci.RunnerSettings { return mustParseCI(t, text).RunnerLimits }
	online := errors.New("runner_online")

	// Refused: the runner reported while it was being deleted.
	err := control.RemoveLimits("old-runner", func() error {
		if !hasOwn("old-runner") {
			t.Error("a claim meanwhile has no resources of the runner's own")
		}
		if strings.Contains(readFile(t, file), "old-runner") {
			t.Error("the runner's settings are still in the file")
		}
		return online
	})
	if !errors.Is(err, online) || !hasOwn("old-runner") {
		t.Fatalf("refused deletion: %v; own resources %v", err, own("old-runner"))
	}
	if after := runnerLimits(readFile(t, file)); !maps.EqualFunc(after, runnerLimits(before), sameSettings) {
		t.Fatalf("written back:\n%s\nbefore:\n%s", readFile(t, file), before)
	}

	must(t, control.SetLimits("", limits()))
	must(t, control.RemoveLimits("old-runner", func() error {
		if !hasOwn("old-runner") {
			t.Error("a claim meanwhile has no resources of the runner's own")
		}
		return nil
	}))
	text := readFile(t, file)
	parsed := mustParseCI(t, text)
	if !strings.Contains(text, "# Branvil") || !strings.Contains(text, "# who runs jobs") {
		t.Errorf("comments are lost:\n%s", text)
	}
	if names := slices.Sorted(maps.Keys(parsed.RunnerLimits)); !slices.Equal(names, []string{"kept"}) || parsed.Executor.MaxCPUs != 8 {
		t.Errorf("runners %v, default CPUs %d", names, parsed.Executor.MaxCPUs)
	}
	if own("old-runner") != nil || !hasOwn("kept") {
		t.Errorf("own resources: deleted %v, kept %v", own("old-runner"), own("kept"))
	}

	// A runner without resources of its own leaves the file as it is.
	must(t, control.RemoveLimits("old-runner", func() error { return nil }))
	if readFile(t, file) != text {
		t.Errorf("the file changed:\n%s", readFile(t, file))
	}

	// The last one takes the emptied table with it.
	must(t, control.RemoveLimits("kept", func() error { return nil }))
	if text := readFile(t, file); strings.Contains(text, "runner_limits") || !strings.Contains(text, "[ci.executor]") {
		t.Errorf("after the last runner:\n%s", text)
	}

	// A refusal whose write-back fails too leaves the runner with the
	// defaults, as the file says, so that saving them again writes them.
	must(t, control.SetLimits("back", limits()))
	err = control.RemoveLimits("back", func() error {
		writeFile(t, file, "listen = \n")
		return online
	})
	if !errors.Is(err, online) || own("back") != nil {
		t.Errorf("refused deletion: %v; own resources %v", err, own("back"))
	}
}

func sameSettings(a, b ci.RunnerSettings) bool {
	same := func(x, y *bool) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return same(a.CIEnabled, b.CIEnabled) && same(a.MemberRunsEnabled, b.MemberRunsEnabled) &&
		(a.Limits == nil && b.Limits == nil || a.Limits != nil && b.Limits != nil && *a.Limits == *b.Limits)
}

func TestSettingsAlreadyInEffectChangeNothing(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.toml")
	control := newControl(file)
	must(t, control.SetCIEnabled(AutoRunner, false))
	must(t, control.SetLimits("", defaultLimits()))
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the file is written: %v", err)
	}
	must(t, control.SetLimits("", limits()))
	must(t, os.Remove(file))
	must(t, control.SetLimits("", limits()))
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the limits in effect are written again: %v", err)
	}
}

func TestInlineTablesAreTablesToo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, text := range []string{
		"ci = { runner = \"off\" }\n",
		"[ci]\nexecutor = { max_cpus = 2 }\n",
		"ci.runner = \"off\"\n",
	} {
		file := filepath.Join(dir, "config.toml")
		writeFile(t, file, text)
		control := newControl(file)
		must(t, control.SetCIEnabled(AutoRunner, true))
		must(t, control.SetLimits("", limits()))
		parsed := mustParseCI(t, readFile(t, file))
		if enabled := parsed.RunnerLimits[AutoRunner].CIEnabled; enabled == nil || !*enabled || parsed.Executor.MaxCPUs != 8 {
			t.Errorf("%q became:\n%s", text, readFile(t, file))
		}
	}
}

func TestAMissingFileIsCreated(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.toml")
	must(t, newControl(file).SetCIEnabled(AutoRunner, true))
	if enabled := mustParseCI(t, readFile(t, file)).RunnerLimits[AutoRunner].CIEnabled; enabled == nil || !*enabled {
		t.Errorf("written:\n%s", readFile(t, file))
	}
}

func TestTheWorkQuotaAcceptsBothSupportedBounds(t *testing.T) {
	t.Parallel()
	control := newControl(filepath.Join(t.TempDir(), "config.toml"))
	for _, quota := range []uint64{1024, 1 << 20} {
		want := limits()
		want.WorkQuotaMiB = quota
		must(t, control.SetLimits("", want))
		if control.Limits() != want {
			t.Errorf("limits %+v, want %+v", control.Limits(), want)
		}
	}
}

func TestLimitsOutOfRangeChangeNothing(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.toml")
	control := newControl(file)
	for _, change := range []func(*ci.JobLimits){
		func(l *ci.JobLimits) { l.MaxCPUs = 65 },
		func(l *ci.JobLimits) { l.WorkQuotaMiB = 1023 },
		func(l *ci.JobLimits) { l.WorkQuotaMiB = 1<<20 + 1 },
		func(l *ci.JobLimits) { l.CacheMaxMiB = 1<<20 + 1 },
	} {
		bad := limits()
		change(&bad)
		var refusal *Error
		if err := control.SetLimits("", bad); !errors.As(err, &refusal) || refusal.Kind != Invalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the file is written: %v", err)
	}
	if control.Limits() != defaultLimits() {
		t.Errorf("limits %+v", control.Limits())
	}
}

func TestAnUnreadableFileIsNotOverwritten(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, file, "listen = \n")
	control := newControl(file)
	if err := control.SetCIEnabled(AutoRunner, true); err == nil {
		t.Error("an unreadable file is updated")
	}
	if text := readFile(t, file); text != "listen = \n" || control.CIEnabled(AutoRunner) {
		t.Errorf("the file became %q, the Hub's runner %v", text, control.CIEnabled(AutoRunner))
	}
}

func TestOneImageOperationAtATime(t *testing.T) {
	t.Parallel()
	control := newControl("/nonexistent")
	must(t, control.Begin("load", "/a.tar"))
	var refusal *Error
	if err := control.Begin("pull", "x"); !errors.As(err, &refusal) || refusal.Kind != Conflict {
		t.Fatalf("a second operation: %v", err)
	}
	control.End(nil, errors.New("broken"))
	// Loaded is a list ([], never null) while running and after a failure.
	if op := control.Operation(); op.State != "failed" || op.Detail == nil || *op.Detail != "broken" || op.Loaded == nil {
		t.Errorf("operation %+v", op)
	}
	must(t, control.Begin("pull", "x"))
}
