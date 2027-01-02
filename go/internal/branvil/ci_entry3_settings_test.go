package branvil_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The owner's CI settings (`/api/v1/admin/ci`, Settings → Machines) against a real
// service: only the owner reads or changes them, the runner mode and the job
// limits are written to `config.toml` and survive a restart, an image the
// default branches' pipelines name and the cache lacks is listed with its
// repositories, and image operations refuse what is not an image reference
// or a regular file.

const settingsLimits = `{"max_cpus": 8, "max_memory_mib": 8192, "work_quota_mib": 32768, "max_timeout_secs": 5400, "cache_max_mib": 4096, "max_jobs": 3, "memory_reserve_percent": 15, "max_member_runs":2,"member_cpus":3,"member_memory_mib":6144}`

// imagePipeline is the pipeline of one job, test, in RunnerImage.
const imagePipeline = "[[jobs]]\nname = \"test\"\nimage = \"" + branviltest.RunnerImage + "\"\ncommands = [\"true\"]\n"

// object is the JSON object text as a value to send.
func object(t *testing.T, text string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// worldWithConfig is a world whose `config.toml` is text, with a runtime
// home of the Hub's runner where none is installed.
func worldWithConfig(t *testing.T, text string) *branviltest.World {
	t.Helper()
	return branviltest.NewWorld(t, func(data string) {
		text += branviltest.IsolatedRuntime(filepath.Dir(data))
		if err := os.WriteFile(filepath.Join(data, "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

// landPipeline lands `.guildbotics-ci.toml` on main through a merged pull
// request.
func landPipeline(w *branviltest.World) {
	w.T.Helper()
	head, p := queuePipeline(w, "ci")
	w.Want(http.StatusOK, "POST", pullAt(w, uint64(p.N("number")))+"/merge", w.Owner,
		map[string]any{"expected_head": head, "expected_base": p.S("base_sha")})
	w.SyncMain()
}

// queuePipeline queues the job of `.guildbotics-ci.toml` on the head of a
// pull request of branch, and returns the head and the pull request.
func queuePipeline(w *branviltest.World, branch string) (string, branviltest.J) {
	w.T.Helper()
	head := w.PushChange(branch, ".guildbotics-ci.toml", imagePipeline)
	return head, w.OpenPull(branch, []any{})
}

// pullAt is the API path of pull request n.
func pullAt(w *branviltest.World, n uint64) string { return landPath(w, int(n)) }

func configText(t *testing.T, w *branviltest.World) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(w.Data, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// superviseRunner runs the Hub's runner and waits until it has contacted
// the service.
func superviseRunner(t *testing.T, w *branviltest.World) {
	t.Helper()
	w.SuperviseHubRunner(branviltest.HubRunnerChild(t))
	branviltest.Eventually(t, "the supervised runner to contact the service", func() bool {
		for _, row := range w.CISettings().Items("runner", "runners") {
			if row.S("name") == "hub-runner" && row.S("connection") == "online" {
				return true
			}
		}
		return false
	})
}

func TestTheOwnerChangesTheRunnerAndLimitsAndTheySurviveARestart(t *testing.T) {
	t.Parallel()
	hubSwitch := "/admin/ci/runners/hub-runner/ci"
	// A setting of the file before the owner changes any.
	w := worldWithConfig(t, "# kept\n[limits]\ngit_concurrency = 8\n\n[ci]\nrunner = \"off\"\n")
	superviseRunner(t, w)
	landPipeline(w)

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/admin/ci", nil},
		{"PUT", hubSwitch, map[string]any{"enabled": true}},
		{"POST", "/admin/ci/images/pull", map[string]any{"reference": branviltest.RunnerImage}},
	} {
		if status, v := w.Call(c.method, c.path, w.Rowan, c.body); status != http.StatusForbidden {
			t.Errorf("%s %s: %d %v", c.method, c.path, status, v)
		}
	}

	v := w.CISettings()
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.Data), "work", "runner.lock")); err != nil {
		t.Fatal(err)
	}
	if got := v.S("executor", "home"); got != filepath.Join(filepath.Dir(w.Data), "msb-home") {
		t.Fatal(got)
	}
	if state := branviltest.RunnerRow(t, v, "hub-runner").S("ci_state"); state != "disabled" {
		t.Errorf("hub-runner: %s", state)
	}
	if !branviltest.Same(v.At("limits"), `{"max_cpus": 4, "max_memory_mib": 4096, "work_quota_mib": 16384, "max_timeout_secs": 3600, "cache_max_mib": 16384, "max_jobs": 1, "memory_reserve_percent": 10, "max_member_runs":1,"member_cpus":2,"member_memory_mib":4096}`) {
		t.Errorf("limits %v", v.At("limits"))
	}
	// No runtime in the isolated home, so the image the pipeline names is
	// missing.
	if !branviltest.Same(v.At("images", "missing"), `[{"image": "`+branviltest.RunnerImage+`", "repositories": [{"repository": "acme/demo", "jobs": ["test"]}]}]`) ||
		!branviltest.Same(v.At("images", "cached"), `[]`) || !v.Null("operation") {
		t.Errorf("images %v, operation %v", v.At("images"), v.At("operation"))
	}

	v = w.Want(http.StatusOK, "PUT", hubSwitch, w.Owner, map[string]any{"enabled": true})
	if state := branviltest.RunnerRow(t, v, "hub-runner").S("ci_state"); state != "enabled" {
		t.Errorf("hub-runner after the switch: %s", state)
	}
	if text := configText(t, w); !strings.Contains(text, "ci_enabled = true") {
		t.Errorf("config.toml:\n%s", text)
	}

	limits := object(t, `{"max_cpus": 8, "max_memory_mib": 8192, "work_quota_mib": 32768, "max_timeout_secs": 5400, "cache_max_mib": 4096, "max_jobs": 2, "memory_reserve_percent": 15, "max_member_runs":2,"member_cpus":2,"member_memory_mib":4096}`)
	limitsText, _ := json.Marshal(limits)
	v = w.Want(http.StatusOK, "PUT", "/admin/ci/limits", w.Owner, limits)
	if !branviltest.Same(v.At("limits"), string(limitsText)) {
		t.Errorf("limits %v", v.At("limits"))
	}
	for field, value := range map[string]any{
		"max_cpus": 0, "max_memory_mib": 64, "work_quota_mib": 512, "max_timeout_secs": 0, "max_jobs": 0,
		"max_member_runs": 0, "member_cpus": 0, "member_memory_mib": 0,
	} {
		bad := object(t, string(limitsText))
		bad[field] = value
		if status, v := w.Put("/admin/ci/limits", w.Owner, bad); status != http.StatusBadRequest {
			t.Errorf("%s: %d %v", field, status, v)
		}
	}
	for _, field := range []string{"max_jobs", "work_quota_mib", "max_member_runs", "member_cpus", "member_memory_mib"} {
		bad := object(t, string(limitsText))
		delete(bad, field)
		if status, v := w.Put("/admin/ci/limits", w.Owner, bad); status != http.StatusBadRequest {
			t.Errorf("missing %s: %d %v", field, status, v)
		}
	}

	config := filepath.Join(w.Data, "config.toml")
	saved := configText(t, w)
	for _, invalid := range []string{"[broken", "unknown_setting = 1\n"} {
		if err := os.WriteFile(config, []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		updated := object(t, string(limitsText))
		updated["max_cpus"] = 1
		status, body := w.Put("/admin/ci/limits", w.Owner, updated)
		branviltest.WantError(t, status, body, http.StatusConflict, "conflict", invalid)
		if text := configText(t, w); text != invalid {
			t.Errorf("%q was overwritten: %q", invalid, text)
		}
		if got := w.CISettings().At("limits"); !branviltest.Same(got, string(limitsText)) {
			t.Errorf("limits after %q: %v", invalid, got)
		}
	}
	// Keep comments and unrelated settings; the old runner key was migrated.
	if !strings.Contains(saved, "# kept") || !strings.Contains(saved, "git_concurrency = 8") || strings.Contains(saved, "runner =") {
		t.Errorf("saved:\n%s", saved)
	}
	if err := os.WriteFile(config, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	superviseRunner(t, w)
	v = w.CISettings()
	if state := branviltest.RunnerRow(t, v, "hub-runner").S("ci_state"); state != "enabled" || !branviltest.Same(v.At("limits"), string(limitsText)) {
		t.Errorf("after the restart: %s %v", state, v.At("limits"))
	}

	v = w.Want(http.StatusOK, "PUT", hubSwitch, w.Owner, map[string]any{"enabled": false})
	if row := branviltest.RunnerRow(t, v, "hub-runner"); row.S("ci_state") != "disabled" || row.S("connection") != "online" {
		t.Errorf("hub-runner switched off: %v", row)
	}
	diagnostics := w.OK("/admin/diagnostics", w.Owner)
	if state := branviltest.RunnerRow(t, diagnostics, "hub-runner").S("ci_state"); state != "disabled" {
		t.Errorf("diagnostics: %s", state)
	}
	status, body := w.Delete("/admin/ci/runners/hub-runner", w.Owner)
	branviltest.WantError(t, status, body, http.StatusConflict, "runner_builtin", "deleting the automatic runner")
}

func TestDisabledRunnerKeepsItsLeaseAndFailsNewPRAttemptsUntilEnabled(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "worker")
	if state := branviltest.RunnerRow(t, w.CISettings(), "worker").S("ci_state"); state != "enabled" {
		t.Errorf("worker: %s", state)
	}
	queuePipeline(w, "setup")
	held := runner.NextClaim()

	path := "/admin/ci/runners/worker/ci"
	view := w.Want(http.StatusOK, "PUT", path, w.Owner, map[string]any{"enabled": false})
	if row := branviltest.RunnerRow(t, view, "worker"); row.S("ci_state") != "draining" || row.S("connection") != "online" {
		t.Errorf("draining: %v", row)
	}

	head := w.PushChange("feature", "feature.txt", "changed\n")
	w.OpenPull("feature", []any{})
	checks := w.RepoPath() + "/commits/" + head + "/checks"
	if c := runner.Claim(); c != nil {
		t.Fatalf("a disabled runner claimed %v", c)
	}
	if status, v := runner.Heartbeat(held); status != http.StatusOK {
		t.Errorf("heartbeat: %d %v", status, v)
	}
	if status, v := runner.Finish(held, "success"); status != http.StatusOK {
		t.Errorf("finish: %d %v", status, v)
	}
	if row := branviltest.RunnerRow(t, w.CISettings(), "worker"); row.S("ci_state") != "disabled" || row.S("connection") != "online" {
		t.Errorf("drained: %v", row)
	}

	// The polling limit is shorter than the default 120-second absence timeout.
	branviltest.Eventually(t, "explicit CI shutdown failure", func() bool {
		return w.OK(checks, w.Rowan).S("checks", 0, "conclusion") == "startup_failure"
	})
	failed := w.OK(checks, w.Rowan).At("checks", 0)
	if !branviltest.Same(failed.At("ci_disabled_runners"), `["worker"]`) || !strings.Contains(failed.S("details"), "Settings → Machines") {
		t.Errorf("failed %v", failed)
	}

	w.Want(http.StatusOK, "PUT", path, w.Owner, map[string]any{"enabled": true})
	if c := runner.Claim(); c != nil {
		t.Errorf("PR heads require a manual retry: %v", c)
	}
	job := w.RepoPath() + "/jobs/" + failed.S("attempt_id")
	if got := w.OK(job, w.Rowan).At("ci_disabled_runners"); !branviltest.Same(got, `["worker"]`) {
		t.Errorf("job %v", got)
	}
	w.Want(http.StatusOK, "POST", job+"/retry", w.Rowan, map[string]any{})
	retry := runner.ClaimHead(head)
	if retry.N("attempt") != 2 {
		t.Errorf("retry %v", retry)
	}
	if status, v := runner.Finish(retry, "success"); status != http.StatusOK {
		t.Errorf("finish: %d %v", status, v)
	}
}

func TestRunnerDiskUsesHubReceiptTime(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "remote")
	report := branviltest.RunnerReport()
	report.Machine = &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 8192}
	for _, skew := range []time.Duration{-20 * time.Second, 20 * time.Second} {
		for _, free := range []uint64{52, 64, 80} {
			measured := time.Now().UTC().Add(skew)
			report.Machine.Disk = &ci.Disk{Total: 256 << 30, Available: free << 30, MeasuredAt: measured}
			runner.ClaimWith(report)
			row := branviltest.RunnerRow(t, w.CISettings(), "remote")
			disk := row.At("machine", "disk")
			if disk.N("available") != float64(free<<30) || disk.S("measured_at") != measured.Format(time.RFC3339Nano) || row.B("disk_paused") != (free < 80) {
				t.Fatalf("skew=%v free=%d: %v", skew, free, row)
			}
		}
	}
}

func TestTheRunnerListCombinesMembersReportsAttemptsAndSavedLimits(t *testing.T) {
	t.Parallel()
	w := worldWithConfig(t, "[ci.executor]\nmax_cpus = 6\n")
	remote := w.Member(w.Owner, "remote-runner", "runner")
	idle := w.Member(w.Owner, "idle-runner", "runner")
	landPipeline(w)
	w.PushChange("change", "change.txt", "change\n")
	w.OpenPull("change", []any{})

	v := w.CISettings()
	if n := len(v.Items("runner", "runners")); n != 2 {
		t.Errorf("%d runners: %v", n, v.At("runner"))
	}
	if row := branviltest.RunnerRow(t, v, "idle-runner"); row.S("connection") != "never_seen" || !row.Null("last_seen_at") ||
		row.N("limits", "max_cpus") != 6 {
		t.Errorf("idle %v", row)
	}

	path := "/admin/ci/runners/idle-runner/limits"
	limits := object(t, settingsLimits)
	for _, token := range []string{w.Rowan, remote} {
		if status, _ := w.Put(path, token, limits); status != http.StatusForbidden {
			t.Errorf("a member set the limits: %d", status)
		}
	}
	if status, _ := w.Put("/admin/ci/runners/rowan/limits", w.Owner, limits); status != http.StatusNotFound {
		t.Errorf("an agent's limits: %d", status)
	}
	if status, _ := w.Get("/runner/health", w.Owner); status != http.StatusForbidden {
		t.Errorf("the owner's runner health: %d", status)
	}
	// A member of another kind is refused before its body is read.
	for _, path := range []string{"/runner/cache", "/runner/claim", "/runner/attempts/x/heartbeat", "/runner/attempts/x/finish"} {
		if status, _ := w.Post(path, w.Rowan, map[string]any{}); status != http.StatusForbidden {
			t.Errorf("an agent's empty body to %s: %d", path, status)
		}
	}
	// Only an image for the reporting runner's CPU counts.
	digest := "sha256:" + strings.Repeat("a", 64)
	report := object(t, `{"executor": "fixture", "executor_state": "ready", "version": "older-build",
		"max_jobs": 1, "running_jobs": 0, "accept": true, "architecture": "amd64",
		"images": [{"reference": "`+branviltest.RunnerImage+`", "architecture": "arm64", "digest": "`+digest+`"}]}`)
	claim := func(token string, report map[string]any) (int, branviltest.J) {
		t.Helper()
		status, v := w.Post("/runner/claim", token, report)
		return status, branviltest.J{V: v}
	}
	if status, v := claim(remote, report); status != http.StatusNoContent {
		t.Fatalf("claim: %d %v", status, v)
	}
	v = w.CISettings()
	if row := branviltest.RunnerRow(t, v, "remote-runner"); row.S("connection") != "online" || row.S("last_seen_at") == "" ||
		row.S("executor_state") != "ready" || row.At("version_matches").V != false ||
		!branviltest.Same(row.At("missing_images"), `["`+branviltest.RunnerImage+`"]`) || !branviltest.Same(row.At("running"), `[]`) {
		t.Errorf("remote %v", row)
	}
	for _, info := range []branviltest.J{v.At("runner"), w.OK("/admin/diagnostics", w.Owner).At("runner")} {
		detail := info.S("detail")
		if info.S("state") != "executor_unavailable" ||
			!branviltest.Same(info.At("version_mismatch"), `{"name": "remote-runner", "version": "older-build"}`) ||
			!strings.Contains(detail, "remote-runner") || !strings.Contains(detail, "older-build") {
			t.Errorf("runner info %v", info)
		}
	}

	// Explicit settings remain an override even when they equal the defaults.
	v = w.Want(http.StatusOK, "PUT", path, w.Owner, v.At("limits").V)
	if source := branviltest.RunnerRow(t, v, "idle-runner").S("limits_source"); source != "runner" {
		t.Errorf("source %s", source)
	}
	v = w.Want(http.StatusOK, "PUT", path, w.Owner, limits)
	if row := branviltest.RunnerRow(t, v, "idle-runner"); !branviltest.Same(row.At("limits"), settingsLimits) || row.S("limits_source") != "runner" {
		t.Errorf("idle %v", row)
	}
	if n := w.OK("/runner/health", idle).N("max_jobs"); n != 3 {
		t.Errorf("idle's health: max_jobs %v", n)
	}
	if c := branviltest.RunnerRow(t, w.CISettings(), "idle-runner").S("connection"); c != "never_seen" {
		t.Errorf("idle: %s", c)
	}

	// A usable runner takes precedence over a simultaneously online mismatch.
	peer := object(t, mustJSON(t, report))
	peer["accept"] = false
	if status, v := claim(idle, peer); status != http.StatusNoContent {
		t.Fatalf("peer claim: %d %v", status, v)
	}
	report["version"] = base.BuildVersion()
	report["images"].([]any)[0].(map[string]any)["architecture"] = "amd64"
	report["running_jobs"] = 1
	if status, v := claim(remote, report); status != http.StatusNoContent {
		t.Fatalf("busy claim: %d %v", status, v)
	}
	report["running_jobs"] = 0
	report["machine"] = map[string]any{"logical_cpus": 4, "total_memory_mib": 10000, "available_memory_mib": 3000}
	if status, v := claim(remote, report); status != http.StatusNoContent {
		t.Fatalf("short claim: %d %v", status, v)
	}
	waiting := branviltest.RunnerRow(t, w.CISettings(), "remote-runner").At("resource_wait")
	if waiting.S("job") != "test" || waiting.N("memory_shortfall_mib") != 2096 {
		t.Errorf("resource wait %v", waiting)
	}
	report["machine"] = nil
	status, claimed := claim(remote, report)
	if status != http.StatusOK || claimed.N("limits", "max_cpus") != 6 || claimed.N("limits", "max_jobs") != 1 {
		t.Fatalf("claim: %d %v", status, claimed)
	}
	v = w.CISettings()
	if row := branviltest.RunnerRow(t, v, "remote-runner"); row.At("version_matches").V != true ||
		!branviltest.Same(row.At("missing_images"), `[]`) || len(row.Items("running")) != 1 || row.S("running", 0, "id") != claimed.S("attempt_id") ||
		row.S("running", 0, "job") != "test" || row.S("running", 0, "repo") != branviltest.Repo || row.S("running", 0, "sha") == "" || !row.Null("machine") ||
		!row.Null("resource_wait") {
		t.Errorf("remote %v", row)
	}
	if v.S("runner", "state") != "ready" || !v.Null("runner", "version_mismatch") {
		t.Errorf("runner %v", v.At("runner"))
	}
	if row := branviltest.RunnerRow(t, v, "idle-runner"); row.S("connection") != "online" || row.At("version_matches").V != false {
		t.Errorf("idle %v", row)
	}

	phase := `{"disk_write_bytes": 0, "cpu_time_ms": 250, "host_cpu_average_bps": 2000, "host_cpu_peak_bps": 3500}`
	resources := `{"restore": ` + phase + `, "commands": ` + phase + `, "save": ` + phase + `, "guest_peak_memory_mib": 1700}`
	result := w.Want(http.StatusOK, "POST", "/runner/attempts/"+claimed.S("attempt_id")+"/finish", remote, map[string]any{
		"lease": claimed.S("lease"), "conclusion": "success", "details": "finished", "image_digest": digest,
		"peak_memory_mib": 5000, "resources": object(t, resources),
	})
	if !branviltest.Same(result.At("allocation"), `{"cpus": 6, "vm_memory_mib": 4096, "reserved_memory_mib": 4096}`) ||
		result.N("peak_memory_mib") != 5000 || !branviltest.Same(result.At("resources"), resources) {
		t.Errorf("result %v", result)
	}
	if saved := w.OK(w.RepoPath()+"/jobs/"+claimed.S("attempt_id"), w.Rowan); !branviltest.Same(saved.At("resources"), resources) {
		t.Errorf("job %v", saved)
	}
	if n := branviltest.RunnerRow(t, w.CISettings(), "remote-runner").Items("running"); len(n) != 0 {
		t.Errorf("running %v", n)
	}

	w.Restart()
	v = w.CISettings()
	if row := branviltest.RunnerRow(t, v, "remote-runner"); row.S("connection") != "never_seen" || row.S("limits_source") != "default" || !row.Null("version") {
		t.Errorf("remote after a restart %v", row)
	}
	if row := branviltest.RunnerRow(t, v, "idle-runner"); !branviltest.Same(row.At("limits"), settingsLimits) || row.S("limits_source") != "runner" {
		t.Errorf("idle after a restart %v", row)
	}
	if n := w.OK("/runner/health", idle).N("max_jobs"); n != 3 {
		t.Errorf("idle's health after a restart: max_jobs %v", n)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestJobDetailsKeepTheClaimAndTheOtherRunnersShortfall(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	small := w.Member(w.Owner, "small", "runner")
	large := w.Member(w.Owner, "large", "runner")
	queuePipeline(w, "ci")
	report := object(t, `{"executor": "fixture", "executor_state": "ready", "version": "`+base.BuildVersion()+`",
		"max_jobs": 1, "running_jobs": 0, "accept": true, "architecture": "amd64",
		"images": [{"reference": "`+branviltest.RunnerImage+`", "architecture": "amd64", "digest": "sha256:`+strings.Repeat("a", 64)+`"}],
		"machine": {"logical_cpus": 8, "total_memory_mib": 10000, "available_memory_mib": 3000}}`)
	if status, v := w.Post("/runner/claim", small, report); status != http.StatusNoContent {
		t.Fatalf("small: %d %v", status, v)
	}
	report["machine"].(map[string]any)["available_memory_mib"] = 8000
	claim := w.Want(http.StatusOK, "POST", "/runner/claim", large, report)
	id := claim.S("attempt_id")
	job := w.OK(w.RepoPath()+"/jobs/"+id, w.Rowan)
	if job.S("runner") != "large" || !branviltest.Same(job.At("runner_claim"), `{
		"machine": {"logical_cpus": 8, "total_memory_mib": 10000, "available_memory_mib": 8000, "commit_available_mib": null},
		"memory_samples": 0,
		"budget": {"memory_reserve_mib": 1000, "remaining_cpus": 0, "remaining_memory_mib": 2904, "remaining_commit_mib": null}}`) {
		t.Errorf("job %v", job)
	}
	deferrals, _ := job.At("runner_deferrals").V.(map[string]any)
	wait := job.At("runner_deferrals", "small")
	if len(deferrals) != 1 || wait.S("attempt_id") != id || wait.N("cpu_shortfall") != 0 || wait.N("memory_shortfall_mib") != 2096 ||
		wait.N("machine", "available_memory_mib") != 3000 || wait.S("at") == "" {
		t.Errorf("deferrals %v", job.At("runner_deferrals"))
	}
}

func TestImageOperationsTakeOnlyImageReferencesAndRegularFiles(t *testing.T) {
	t.Parallel()
	w := worldWithConfig(t, "")
	dir := w.Dir
	if err := os.MkdirAll(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "image.tar"), []byte("not really"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{"image.tar", filepath.Join(dir, "missing.tar"), filepath.Join(dir, "folder")}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(dir, "image.tar"), filepath.Join(dir, "link.tar")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir, filepath.Join(dir, "folder", "up")); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.Join(dir, "link.tar"), filepath.Join(dir, "folder", "up", "image.tar"))
	}

	digest := "alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8"
	for _, reference := range []string{"", "-x", "alpine@sha256:short", digest, "a b"} {
		if status, v := w.Post("/admin/ci/images/pull", w.Owner, map[string]any{"reference": reference}); status != http.StatusBadRequest {
			t.Errorf("%q: %d %v", reference, status, v)
		}
	}
	for _, path := range paths {
		if status, v := w.Post("/admin/ci/images/load", w.Owner, map[string]any{"path": path}); status != http.StatusBadRequest {
			t.Errorf("%s: %d %v", path, status, v)
		}
	}
	if op := w.CISettings().At("operation"); op.V != nil {
		t.Errorf("operation %v", op)
	}

	// A regular file is accepted and the operation reported; what the
	// runtime makes of it (here: nothing, or no runtime at all) ends it as
	// failed.
	v := w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": filepath.Join(dir, "image.tar")})
	if v.S("operation", "kind") != "load" {
		t.Errorf("operation %v", v.At("operation"))
	}
	op := v.At("operation")
	branviltest.Eventually(t, "the load to end", func() bool {
		op = w.CISettings().At("operation")
		return op.S("state") != "running"
	})
	if op.S("state") != "failed" || op.S("detail") == "" {
		t.Errorf("operation %v", op)
	}
}

// A runner that is no longer used can be deleted once it
// has stopped: its token stops working, it leaves the list and
// `config.toml`, the jobs it ran keep its name, and it can join again.
func TestTheOwnerDeletesAStoppedRunnerAndItCanJoinAgain(t *testing.T) {
	t.Parallel()
	w := worldWithConfig(t, "# kept\n[limits]\ngit_concurrency = 8\n\n[ci]\nrunner_absent_secs = 2\nlease_secs = 600\n")
	w.PushChange("ci", ".guildbotics-ci.toml", imagePipeline)
	w.OnTestClock(t, deleteStoppedRunner)
}

func deleteStoppedRunner(t *testing.T, w *branviltest.World) {
	runner := branviltest.NewRunner(w, "old-runner")
	token := runner.Token
	other := w.Member(w.Owner, "kept-runner", "runner")
	for _, name := range []string{"old-runner", "kept-runner"} {
		w.Want(http.StatusOK, "PUT", "/admin/ci/runners/"+name+"/limits", w.Owner, object(t, settingsLimits))
	}
	w.OpenPull("ci", []any{})
	claim := runner.NextClaim()
	path := "/admin/ci/runners/old-runner"
	health := func(token string) int {
		status, _ := w.Get("/runner/health", token)
		return status
	}

	// Running: it reported a moment ago.
	status, body := w.Delete(path, w.Owner)
	branviltest.WantError(t, status, body, http.StatusConflict, "runner_online", "deleting a running runner")
	// Stopped, but still holding the attempt it claimed.
	branviltest.Eventually(t, "the runner to go offline", func() bool {
		return branviltest.RunnerRow(t, w.CISettings(), "old-runner").S("connection") == "offline"
	})
	status, body = w.Delete(path, w.Owner)
	branviltest.WantError(t, status, body, http.StatusConflict, "runner_holds_attempts", "deleting a runner holding work")
	if s := health(token); s != http.StatusOK {
		t.Errorf("health: %d", s)
	}
	if !strings.Contains(configText(t, w), "old-runner") {
		t.Error("the refused deletion removed the runner's settings")
	}
	if status, v := runner.Finish(claim, "success"); status != http.StatusOK {
		t.Fatalf("finish: %d %v", status, v)
	}

	// Only the owner deletes, and only runners.
	for _, caller := range []string{w.Rowan, token, other} {
		if status, _ := w.Delete(path, caller); status != http.StatusForbidden {
			t.Errorf("a member deleted a runner: %d", status)
		}
	}
	for _, name := range []string{"rowan", "missing"} {
		if status, _ := w.Delete("/admin/ci/runners/"+name, w.Owner); status != http.StatusNotFound {
			t.Errorf("%s: %d", name, status)
		}
	}

	v := w.Want(http.StatusOK, "DELETE", path, w.Owner, nil)
	var names []string
	for _, row := range v.Items("runner", "runners") {
		names = append(names, row.S("name"))
	}
	if !slices.Equal(names, []string{"kept-runner"}) {
		t.Errorf("runners %v", names)
	}
	if s := health(token); s != http.StatusUnauthorized {
		t.Errorf("the deleted runner's token: %d", s)
	}
	if text := configText(t, w); strings.Contains(text, "old-runner") || !strings.Contains(text, "# kept") ||
		!strings.Contains(text, "git_concurrency = 8") || !strings.Contains(text, "[ci.runner_limits.kept-runner]") {
		t.Errorf("config.toml:\n%s", text)
	}
	if status, _ := w.Delete(path, w.Owner); status != http.StatusNotFound {
		t.Errorf("deleted twice: %d", status)
	}

	// The job it ran keeps its name, in the job and in the commit's checks.
	if job := w.OK(w.RepoPath()+"/jobs/"+claim.S("attempt_id"), w.Rowan); job.S("runner") != "old-runner" {
		t.Errorf("job %v", job)
	}
	checks := w.OK(w.RepoPath()+"/commits/"+claim.S("sha")+"/checks", w.Rowan)
	if !slices.ContainsFunc(checks.Items("checks"), func(c branviltest.J) bool { return c.S("runner") == "old-runner" }) {
		t.Errorf("checks %v", checks)
	}

	// The same name joins again, as a new runner with the Hub defaults; the
	// old token stays revoked.
	joined := w.Member(w.Owner, "old-runner", "runner")
	if s := health(joined); s != http.StatusOK {
		t.Errorf("the new token: %d", s)
	}
	if s := health(token); s != http.StatusUnauthorized {
		t.Errorf("the old token: %d", s)
	}
	if again := branviltest.RunnerRow(t, w.CISettings(), "old-runner"); again.S("connection") != "never_seen" || again.S("limits_source") != "default" {
		t.Errorf("joined again %v", again)
	}
}

func TestCISettingsRemainAvailableWhenTheExecutorFails(t *testing.T) {
	t.Parallel()
	w := worldWithConfig(t, "")
	landPipeline(w)
	const problem = "runner storage is unsafe"
	w.Service.SetHubRunner(branvil.HubRunner{Execute: func(context.Context, branvil.RunnerOperation) (branvil.RunnerResult, error) {
		return branvil.RunnerResult{}, errors.New(problem)
	}})
	check := func(v branviltest.J) {
		t.Helper()
		if v.S("executor", "problem") != problem || v.S("executor", "home") != filepath.Join(filepath.Dir(w.Data), "msb-home") || !v.Null("executor", "msb") ||
			!branviltest.Same(v.At("images", "cached"), "[]") || v.S("images", "missing", 0, "image") != branviltest.RunnerImage || v.S("images", "missing", 0, "repositories", 0, "repository") != "acme/demo" {
			t.Fatalf("executor %v, images %v", v.At("executor"), v.At("images"))
		}
	}
	check(w.CISettings())
	changed := w.Want(http.StatusOK, "PUT", "/admin/ci/limits", w.Owner, object(t, settingsLimits))
	check(changed)
	if !branviltest.Same(changed.At("limits"), settingsLimits) || !strings.Contains(configText(t, w), "max_jobs = 3") {
		t.Fatal("updated limits missing from response or configuration")
	}
	check(w.Want(http.StatusAccepted, "POST", "/admin/ci/images/pull", w.Owner, map[string]any{"reference": branviltest.RunnerImage}))
	branviltest.Eventually(t, "the failed pull to be reported", func() bool {
		op := w.CISettings().At("operation")
		return op.S("state") == "failed" && op.S("detail") == problem
	})
}

func TestCapacityWithSuccessfulJob(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	worker := branviltest.NewRunner(w, "worker")
	queuePipeline(w, "setup")
	c := worker.NextClaim()
	resources := ci.AttemptResources{GuestPeakMemoryMiB: new(uint64(321)),
		Restore:  ci.PhaseResources{CPUTimeMs: new(uint64(100))},
		Commands: ci.PhaseResources{CPUTimeMs: new(uint64(1200))},
		Save:     ci.PhaseResources{CPUTimeMs: new(uint64(200))}}
	status, result := worker.Post(c, "finish", map[string]any{
		"lease": c.S("lease"), "conclusion": "success", "image_digest": branviltest.RunnerDigest, "resources": resources,
	})
	if status != http.StatusOK {
		t.Fatal(status, result)
	}
	// Fix the duration independently of the HTTP round trip. Only the original
	// execution should contribute, even with 20 newer reused results.
	id := c.S("attempt_id")
	err := w.Service.App.Store.Write(func(tx *store.Writer) error {
		job, err := branvil.GetAttempt(&tx.Reader, id)
		if err != nil {
			return err
		}
		job.StartedAt, job.FinishedAt = new("2026-01-01T00:00:00Z"), new("2026-01-01T00:00:01Z")
		put := func(a branvil.Attempt) error { return tx.Put(store.CIAttempts, branvil.AttemptKey(a.ID), &a) }
		if err := put(*job); err != nil {
			return err
		}
		other := *job
		other.ID, other.Runner = "other", new("other-runner")
		other.Resources = &ci.AttemptResources{GuestPeakMemoryMiB: new(uint64(2048))}
		if err := put(other); err != nil {
			return err
		}
		other.ID, other.Runner, other.Conclusion = "failed", job.Runner, new("failure")
		if err := put(other); err != nil {
			return err
		}
		reused := *job
		reused.Resources, reused.ReusedFrom, reused.FinishedAt = nil, &id, new("2026-01-01T00:00:02Z")
		for i := range 20 {
			reused.ID = fmt.Sprintf("reuse-%d", i)
			if err := put(reused); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	report := branviltest.RunnerReport()
	report.Machine = &ci.Machine{LogicalCPUs: 16, TotalMemoryMiB: 32768, AvailableMemoryMiB: 32768}
	worker.ClaimWith(report)
	limits := w.CISettings().At("limits").V.(map[string]any)
	limits["member_memory_mib"] = 1024
	limits["member_cpus"] = 1
	limits["max_jobs"] = 1
	limits["max_member_runs"] = 1
	input := map[string]any{"limits": limits, "ci_enabled": true, "member_runs_enabled": true}
	v := w.Want(http.StatusOK, "POST", "/admin/ci/runners/worker/capacity", w.Owner, input)
	if v.N("estimated_memory_mib") != 1345 || v.At("ci", "memory_fallback").V != false || v.At("ci", "cpu_fallback").V != false ||
		v.N("estimated_cpus") != 2.5 || v.N("full", "max_jobs") != 10 {
		t.Fatal(v)
	}

	for _, field := range []string{"max_cpus", "max_memory_mib"} {
		original := limits[field]
		limits[field] = original.(float64) + 1
		changed := w.Want(http.StatusOK, "POST", "/admin/ci/runners/worker/capacity", w.Owner, input)
		if !changed.B("ci", "cpu_fallback") || !changed.B("ci", "memory_fallback") {
			t.Errorf("%s: %v", field, changed)
		}
		limits[field] = original
	}
}

func TestCapacitySwitches(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	worker := branviltest.NewRunner(w, "worker")
	report := branviltest.RunnerReport()
	report.Machine = &ci.Machine{LogicalCPUs: 4, TotalMemoryMiB: 31324, AvailableMemoryMiB: 31324}
	worker.ClaimWith(report)
	limits := w.CISettings().At("limits").V.(map[string]any)
	limits["max_jobs"], limits["max_member_runs"] = 1, 1
	limits["max_cpus"], limits["member_cpus"] = 4, 2
	limits["max_memory_mib"], limits["member_memory_mib"] = 6144, 4096
	const path = "/admin/ci/runners/worker/capacity"
	input := map[string]any{"limits": limits, "ci_enabled": false, "member_runs_enabled": true}
	v := w.Want(http.StatusOK, "POST", path, w.Owner, input)
	if v.N("spare", "max_member_runs") != 1 || v.N("full", "max_member_runs") != 2 || v.N("allocated_cpus") != 2 || v.N("estimated_cpus") != 2 || v.N("estimated_memory_mib") != 4096 {
		t.Fatal(v)
	}

	input["ci_enabled"], input["member_runs_enabled"] = true, false
	v = w.Want(http.StatusOK, "POST", path, w.Owner, input)
	if v.N("full", "max_jobs") != 1 || v.N("estimated_cpus") != 4 || v.N("allocated_cpus") != 4 || v.N("estimated_memory_mib") != 6144 {
		t.Fatal(v)
	}
	checkSingleJob := func(v branviltest.J) {
		t.Helper()
		reason := v.At("spare", "job_shortfalls", 0)
		if reason.S("resource") != "cpu" || reason.N("estimate") != 4 || reason.N("limit") != 3 || reason.At("other_count").V != float64(0) {
			t.Fatal(reason)
		}
	}
	checkSingleJob(v)
	input["member_runs_enabled"] = true
	v = w.Want(http.StatusOK, "POST", path, w.Owner, input)
	checkSingleJob(v)
	reason := v.At("full", "run_shortfalls", 0)
	if reason.S("resource") != "cpu" || reason.N("estimate") != 6 || reason.N("limit") != 4 || reason.N("other_count") != 1 {
		t.Fatal(v)
	}

	limits["member_memory_mib"] = 24576
	v = w.Want(http.StatusOK, "POST", path, w.Owner, input)
	memory := v.At("full", "run_shortfalls", 1)
	if memory.S("resource") != "memory" || memory.N("estimate") != 30720 || memory.N("limit") != 28191 || memory.N("other_count") != 1 {
		t.Fatal(v)
	}
	memory = v.At("spare", "run_shortfalls", 1)
	if memory.S("resource") != "memory" || memory.N("estimate") != 24576 || memory.N("limit") != 21143 || memory.At("other_count").V != float64(0) {
		t.Fatal(memory)
	}
}

func TestSpaceHistoryTracksActualRunsAcrossRetries(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	worker := branviltest.NewRunner(w, "worker")
	queuePipeline(w, "setup")
	path := w.RepoPath() + "/ci-spaces"
	var id, first, latest string
	for i, peak := range []int{180, 185, 160, -1, 150, 140, 190} {
		if id != "" {
			w.Want(200, "POST", w.RepoPath()+"/jobs/"+id+"/retry", w.Rowan, map[string]any{})
		}
		c := worker.NextClaim()
		id = c.S("attempt_id")
		if i == 0 {
			first = id
		}
		spaces := &ci.Workspaces{Tmp: &ci.SpaceUsage{Peak: 85, Limit: 100}}
		if peak >= 0 {
			latest = id
			spaces.Work = &ci.SpaceUsage{Peak: uint64(peak), Limit: 200}
		}
		status, result := worker.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": "success", "image_digest": branviltest.RunnerDigest, "resources": ci.AttemptResources{Spaces: spaces}})
		if status != 200 {
			t.Fatal(status, result)
		}
		jobs := w.OK(path, w.Rowan).Items()
		if len(jobs) != 1 || jobs[0].N("runs") != float64(i+1) || jobs[0].Null("median") {
			t.Fatal(jobs)
		}
		rows := jobs[0].At("areas").Items()
		if rows[0].S("area") == "/work" {
			rows[0], rows[1] = rows[1], rows[0]
		}
		if len(rows) != 2 || rows[0].S("state") != "caution" || rows[1].N("latest", "limit") != 200 {
			t.Fatal(rows)
		}
		if rows[0].S("alert", "id") != first {
			t.Fatal("caution changed source", i, rows)
		}
		work := rows[1]
		if work.S("latest", "id") != latest {
			t.Fatal(i, work)
		}
		if peak == 140 {
			if work.S("state") != "normal" || !work.Null("alert") {
				t.Fatal(i, work)
			}
			continue
		}
		source := first
		if peak == 190 {
			source = id
		}
		if work.S("state") != "warning" || work.S("alert", "id") != source {
			t.Fatal(i, work)
		}
	}
	w.Restart()
	if rows := w.OK(path+"?attempt="+id, w.Rowan).Items(); len(rows) != 2 || rows[1].N("previous", "peak") != 140 || rows[1].N("latest", "percent") != 95 {
		t.Fatal(rows)
	}
}

func TestSpaceHistoryWindowAndExecutionMetrics(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "worker")
	queuePipeline(w, "setup")
	c := runner.NextClaim()
	status, result := runner.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": "success", "image_digest": branviltest.RunnerDigest})
	if status != 200 {
		t.Fatal(result)
	}
	id := c.S("attempt_id")
	today := time.Now().UTC().Truncate(24 * time.Hour)
	err := w.Service.Store.Write(func(tx *store.Writer) error {
		original, err := branvil.GetAttempt(&tx.Reader, id)
		if err != nil {
			return err
		}
		for i, kind := range []string{"success", "success", "failure", "timed_out", "startup_failure", "skipped", "cancelled", "success", "startup_failure", "success", "success", "success", "success"} {
			a := *original
			a.ID = fmt.Sprintf("%s-%d", id, i)
			if i == 0 {
				a.ID = id
			}
			a.Seq = uint64(i + 1)
			a.Conclusion = &kind
			end := today.AddDate(0, 0, -29).Add(time.Duration(i) * time.Minute)
			// Day 25 is outside both windows. Days 26–27 have 1/2 failures, days 28–29 have 2/3.
			end = end.AddDate(0, 0, []int{0, 26, 27, 28, 29, 29, 29, 29, 29, -2, -2, 25, 29}[i])
			if i == 9 || i == 10 {
				a.Job.Name = "inactive"
				a.Spaces = &ci.Workspaces{Work: &ci.SpaceUsage{Peak: uint64(i * 9), Limit: 100}}
				a.LogsPruned = true
			}
			a.StartedAt = new(end.Add(-time.Duration(10+i*2) * time.Second).Format(time.RFC3339))
			a.FinishedAt = new(end.Format(time.RFC3339))
			if i == 7 {
				a.ReusedFrom = &id
			}
			if i == 8 {
				a.Runner = nil
				a.StartedAt = nil
			}
			if i == 2 || i == 3 {
				a.Allocation = &branvil.Allocation{VMMemoryMiB: uint64(i * 100)}
				a.Resources = &ci.AttemptResources{GuestPeakMemoryMiB: new(uint64(150))}
			}
			if err := tx.Put(store.CIAttempts, branvil.AttemptKey(a.ID), &a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Restart()
	path := w.RepoPath() + "/ci-spaces"
	jobs := w.OK(path, w.Rowan).Items()
	if len(jobs) != 1 {
		t.Fatal(jobs)
	}
	j := jobs[0]
	if j.N("runs") != 7 || j.N("failed") != 3 || j.N("timeout") != 1 || j.N("startup") != 1 || j.S("recent", 0, "kind") != "startup_failure" || j.S("recent", 2, "kind") != "failure" {
		t.Fatal(j)
	}
	if j.N("median") != 22 || j.N("longest", "value") != 34 || j.N("memory", "value") != 75 || !j.Null("space") || j.N("times", 0) != 10 || !j.Null("times", 1) {
		t.Fatal(j)
	}
	if j.Null("failure_rates", 0) || j.N("failure_rates", 0) != 0 || !j.Null("failure_rates", 1) || j.N("failure_rates", 29) != 50 || j.N("recent_rate") != 66.67 || j.N("previous_rate") != 50 {
		t.Fatal(j)
	}
	rows := w.OK(path+"?attempt="+id+"-10", w.Rowan).Items()
	if len(rows) != 1 || rows[0].N("latest", "peak") != 90 || rows[0].N("previous", "peak") != 81 {
		t.Fatal(rows)
	}
}

func TestSpaceHistoryCountsCancelledMeasurementsOnlyForSpaces(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	worker := branviltest.NewRunner(w, "worker")
	queuePipeline(w, "setup")
	path := w.RepoPath() + "/ci-spaces"
	var id, trigger string
	for i, peak := range []uint64{95, 50, 50, 50, 95} {
		if id != "" {
			w.Want(200, "POST", w.RepoPath()+"/jobs/"+id+"/retry", w.Rowan, map[string]any{})
		}
		c := worker.NextClaim()
		id = c.S("attempt_id")
		kind := "cancelled"
		if i == 1 {
			kind = "success"
		}
		if peak == 95 {
			trigger = id
		}
		spaces := &ci.Workspaces{Work: &ci.SpaceUsage{Peak: peak, Limit: 100}}
		status, result := worker.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": kind, "image_digest": branviltest.RunnerDigest, "resources": ci.AttemptResources{Spaces: spaces}})
		if status != 200 {
			t.Fatal(status, result)
		}
		jobs := w.OK(path, w.Rowan).Items()
		if i == 0 {
			if len(jobs) != 0 {
				t.Fatal(jobs)
			}
			continue
		}
		if len(jobs) != 1 || jobs[0].N("runs") != 1 || jobs[0].N("failed") != 0 || jobs[0].N("space", "value") != 95 {
			t.Fatal(jobs)
		}
		detail := w.OK(path+"?attempt="+id, w.Rowan).At(0)
		for _, row := range []branviltest.J{jobs[0].At("areas", 0), detail} {
			if row.S("latest", "id") != id {
				t.Fatal(row)
			}
			if i == 3 {
				if row.S("state") != "normal" || !row.Null("alert") {
					t.Fatal(row)
				}
			} else if row.S("state") != "warning" || row.S("alert", "id") != trigger {
				t.Fatal(row)
			}
		}
	}
	w.Restart()
	if row := w.OK(path, w.Rowan).At(0, "areas", 0); row.S("alert", "id") != trigger {
		t.Fatal(row)
	}
}

func TestCheckEstimate(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "worker")
	head, _ := queuePipeline(w, "setup")
	c := runner.NextClaim()
	path := w.RepoPath() + "/commits/" + head + "/checks"
	if check := w.OK(path, w.Rowan).At("checks", 0); check.S("status") != "in_progress" || !check.Null("expected_secs") {
		t.Fatal(check)
	}
	id := c.S("attempt_id")
	if status, result := runner.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": "success", "image_digest": branviltest.RunnerDigest}); status != 200 {
		t.Fatal(result)
	}
	// Successes last 0, 2, ..., 40 seconds. Even the newest is outside the dashboard window.
	end := time.Now().UTC().AddDate(0, 0, -40)
	if err := w.Service.Store.Write(func(tx *store.Writer) error {
		original, err := branvil.GetAttempt(&tx.Reader, id)
		if err != nil {
			return err
		}
		for i := 0; i < 23; i++ {
			a := *original
			if i > 0 {
				a.ID = fmt.Sprintf("%s-%d", id, i)
			}
			a.Seq = uint64(i + 1)
			finish := end.Add(time.Duration(i) * time.Minute)
			a.StartedAt = new(finish.Add(-time.Duration(2*i) * time.Second).Format(time.RFC3339))
			a.FinishedAt = new(finish.Format(time.RFC3339))
			if i == 21 {
				a.ReusedFrom = &id
			}
			if i == 22 {
				a.Conclusion = new("failure")
			}
			if err := tx.Put(store.CIAttempts, branvil.AttemptKey(a.ID), &a); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	runner.URL = w.URL
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+id+"/retry", w.Rowan, map[string]any{})
	runner.NextClaim()
	if check := w.OK(path, w.Rowan).At("checks", 0); check.N("expected_secs") != 21 {
		t.Fatal(check)
	}
}

func TestCheckEstimateUnavailableWhenHistoryIsUnreadable(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	if err := w.Service.Store.Write(func(tx *store.Writer) error {
		return tx.Put(store.CIAttempts, branvil.AttemptKey("att_unreadable"), "invalid attempt")
	}); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	runner := branviltest.NewRunner(w, "worker")
	head := w.PushChange("setup", ".guildbotics-ci.toml", macJob("mac", "", "true")+imagePipeline)
	w.OpenPull("setup", []any{})
	// A new success cannot make the incomplete history trustworthy.
	c := runner.NextClaim()
	if status, result := runner.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": "success", "image_digest": branviltest.RunnerDigest}); status != 200 {
		t.Fatal(result)
	}
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+c.S("attempt_id")+"/retry", w.Rowan, map[string]any{})
	id := runner.NextClaim().S("attempt_id")
	w.Want(500, "GET", w.RepoPath()+"/ci-spaces", w.Rowan, nil)
	for _, path := range []string{"/commits/" + head + "/checks", "/pulls/1/checks"} {
		checks := w.OK(w.RepoPath()+path, w.Rowan).At("checks")
		if checks.S(1, "name") != "mac" || checks.S(1, "status") != "queued" {
			t.Fatal(checks)
		}
		check := checks.At(0)
		if check.S("attempt_id") != id || check.S("status") != "in_progress" || !check.Null("expected_secs") {
			t.Fatal(check)
		}
	}
}
