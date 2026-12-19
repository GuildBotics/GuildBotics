package branvil_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	bt "guildbotics/go/internal/branvil/branviltest"
)

// CI records, logs and artifacts across a backup and restore.

// ciLog is the log line the job writes before the backup.
const ciLog = "kept in the backup\n"

// ciZip is an empty zip archive.
func ciZip() []byte { return append([]byte("PK\x05\x06"), make([]byte, 18)...) }

// restoredCI is a pull request whose required check logged a line and
// uploaded an artifact, backed up (without its CI files when asked) after
// or, unless finished, before the check finished, and restored into a new
// data directory that a server now serves as the same address.
type restoredCI struct {
	t             *testing.T
	w             *bt.World
	runner        *bt.Runner
	claim         bt.J
	head, backup  string
	manifest      bt.J
	before, after bt.J
}

func restoreCI(t *testing.T, withoutCIFiles, finished bool) *restoredCI {
	t.Helper()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "runner1")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.ArtifactPipeline("test")}}, nil)
	runner.Drain("success")
	w.SyncMain()
	head := w.PushChange("feature", "f.txt", "1\n")
	n := numberOf(w.OpenPull("feature", []any{}))
	claim := runner.Claim()
	if claim == nil {
		t.Fatal("nothing to claim")
	}
	runner.Raw("POST", *claim, "log", []byte(ciLog))
	if status, body := runner.Raw("PUT", *claim, "artifacts/report", ciZip()); status != 200 {
		t.Fatalf("artifact: %d %s", status, body)
	}
	if finished {
		if status, v := runner.Finish(*claim, "success"); status != 200 {
			t.Fatalf("finish: %d %v", status, v)
		}
		bt.Eventually(t, "the landing gate before backup", func() bool {
			return slices.ContainsFunc(w.Checks(n).Items("checks"), func(c bt.J) bool {
				return c.S("name") == "test" && c.S("conclusion") == "success"
			})
		})
	}
	before := w.Checks(n)

	backup := filepath.Join(w.Dir, "backup")
	request := map[string]any{"to": backup, "link_ci_artifacts": !withoutCIFiles}
	if withoutCIFiles {
		request["without_ci_files"] = true
	}
	manifest := w.Want(200, "POST", "/admin/backup", w.Owner, request)
	if counts := bt.TableCounts(t, branvil.Layout(backup).DB()); !reflect.DeepEqual(manifest.At("tables").V, counts) {
		t.Errorf("manifest tables %v, not %v", manifest.At("tables"), counts)
	}
	if !withoutCIFiles {
		id := claim.S("attempt_id")
		if err := os.Remove(filepath.Join(w.Data, "ci/artifacts", id, "report.zip")); err != nil {
			t.Fatal(err)
		}
		log, err := os.OpenFile(filepath.Join(w.Data, "ci/logs", id+".log"), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = log.WriteString("after backup")
		if closeErr := log.Close(); err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
	}
	if !finished {
		// The backup leaves the running job of the live service alone.
		if status, _ := runner.Raw("POST", *claim, "log", []byte("after the backup\n")); status != 200 {
			t.Errorf("log after the backup: %d", status)
		}
	}
	target := filepath.Join(t.TempDir(), "data")
	var out strings.Builder
	if _, err := branvil.Restore(t.Context(), backup, target, bt.GitPath(t), &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	address := w.URL
	w.Stop()
	w.Server = bt.StartAs(t, target, w.Vault, address)
	return &restoredCI{t: t, w: w, runner: bt.RunnerAt(t, w.URL, runner.Token), claim: *claim, head: head,
		backup: backup, manifest: manifest, before: before, after: w.Checks(n)}
}

// log is the log of the job that ran before the backup.
func (r *restoredCI) log() bt.J {
	return r.w.OK(r.w.RepoPath()+"/jobs/"+r.claim.S("attempt_id")+"/log", r.w.Mira)
}

// artifactStatus is the status of the report download of the head.
func (r *restoredCI) artifactStatus() int {
	status, _ := r.w.Artifact(r.head, "report", r.w.Mira)
	return status
}

// wantPrunedLog requires the log of the job that ran before the backup to
// be pruned, and its artifact gone.
func (r *restoredCI) wantPrunedLog() {
	r.t.Helper()
	if log := r.log(); log.S("log") != "" || !log.B("pruned") {
		r.t.Errorf("log: %v", log)
	}
	if status := r.artifactStatus(); status == 200 {
		r.t.Error("the artifact is still served")
	}
}

func (r *restoredCI) wantLeftOutCIFiles() {
	r.t.Helper()
	for _, dir := range []string{"ci/logs", "ci/artifacts"} {
		if _, err := os.Stat(filepath.Join(r.backup, dir)); !os.IsNotExist(err) {
			r.t.Errorf("%s is in the backup: %v", dir, err)
		}
	}
	if !slices.ContainsFunc(r.manifest.Items("excluded"), func(e bt.J) bool { return strings.HasPrefix(e.S(), "CI logs and artifacts") }) {
		r.t.Errorf("excluded: %v", r.manifest.At("excluded"))
	}
}

func TestCIRecordsLogsAndArtifactsSurviveABackupAndRestore(t *testing.T) {
	t.Parallel()
	r := restoreCI(t, false, true)
	if info, err := os.Stat(filepath.Join(r.backup, "ci/logs")); err != nil || !info.IsDir() {
		t.Errorf("ci/logs in the backup: %v", err)
	}
	if !reflect.DeepEqual(r.after.At("checks").V, r.before.At("checks").V) {
		t.Errorf("checks %v, before %v", r.after.At("checks"), r.before.At("checks"))
	}
	if log := r.log(); log.S("log") != ciLog || log.B("pruned") {
		t.Errorf("log: %v", log)
	}
	if status, body := r.w.Artifact(r.head, "report", r.w.Mira); status != 200 || string(body) != string(ciZip()) {
		t.Errorf("artifact: %d %q", status, body)
	}
}

func TestABackupWithoutCIFilesRestoresTheResultsWithTheirFilesPruned(t *testing.T) {
	t.Parallel()
	r := restoreCI(t, true, true)
	r.wantLeftOutCIFiles()
	// The checks keep their results, as after retention deleted the files.
	result := func(checks bt.J) [][3]string {
		var out [][3]string
		for _, c := range checks.Items("checks") {
			out = append(out, [3]string{c.S("name"), c.S("status"), c.S("conclusion")})
		}
		return out
	}
	if after, before := result(r.after), result(r.before); !reflect.DeepEqual(after, before) {
		t.Errorf("results %v, before %v", after, before)
	}
	if names := bt.Check(t, r.after, "test").At("artifact_names").V; !reflect.DeepEqual(names, []any{}) {
		t.Errorf("artifact names %v", names)
	}
	r.wantPrunedLog()
}

func TestABackupWithoutCIFilesInterruptsARunningJobAndQueuesItAgain(t *testing.T) {
	t.Parallel()
	// The job had uploaded its artifact but not finished at backup time.
	r := restoreCI(t, true, false)
	r.wantLeftOutCIFiles()
	if names := bt.Check(t, r.before, "test").At("artifact_names").V; !reflect.DeepEqual(names, []any{"report"}) {
		t.Errorf("artifact names before %v", names)
	}
	again := bt.Check(t, r.after, "test")
	if again.S("status") != "queued" || again.S("attempt_id") == r.claim.S("attempt_id") {
		t.Errorf("after the restore: %v", again)
	}
	r.wantPrunedLog()
	// The runner's lease ended with the backup: nothing it sends lands.
	if status, _ := r.runner.Raw("POST", r.claim, "log", []byte("late\n")); status != 409 {
		t.Errorf("late log: %d", status)
	}
	if status, _ := r.runner.Finish(r.claim, "success"); status != 409 {
		t.Errorf("late finish: %d", status)
	}
	if log := r.log().S("log"); log != "" {
		t.Errorf("log %q", log)
	}
	// The job queued again is not pruned: what it writes is its own.
	next := r.runner.NextClaim()
	if next.S("attempt_id") != again.S("attempt_id") {
		t.Errorf("claimed %v, not %v", next, again)
	}
	if status, _ := r.runner.Raw("POST", next, "log", []byte("after the restore\n")); status != 200 {
		t.Errorf("log: %d", status)
	}
	if log := r.w.OK(r.w.RepoPath()+"/jobs/"+next.S("attempt_id")+"/log", r.w.Mira); log.S("log") != "after the restore\n" || log.B("pruned") {
		t.Errorf("log: %v", log)
	}
}
