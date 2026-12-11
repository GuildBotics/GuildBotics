package branvil_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bt "guildbotics/go/internal/branvil/branviltest"
)

// junitZip is an artifact archive holding a failed case in the declared
// report and another in a file that is not the report.
func junitZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, report := range map[string]string{
		"other.xml":     `<testsuite><testcase name='ignored'><failure/></testcase></testsuite>`,
		"out/junit.xml": `<testsuite><testcase name='suite::case[1] &amp; more'><failure/></testcase></testsuite>`,
	} {
		f, err := z.Create(name)
		if err == nil {
			_, err = f.Write([]byte(report))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The failed cases of a job's declared JUnit report become its test-failure
// history when the runner finishes the attempt, and stay after the
// artifact is gone; members read it, runners cannot.
func TestRecordsTestFailuresWhenARunnerFinishesItsAttempt(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "junit-runner")
	pipeline := strings.ReplaceAll(bt.Pipeline("test"), "\ncommands =",
		"\nartifacts = [{name = \"results\", paths = [\"out/junit.xml\"], junit = \"out/junit.xml\"}]\ncommands =")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
	runner.Drain("success")
	w.SyncMain()
	head := w.PushChange("feature", "f.txt", "1\n")
	w.OpenPull("feature", []any{})
	attempt := claimed(t, runner)
	if got := attempt.At("job", "artifacts"); !bt.Same(got, `[{"name":"results","paths":["out/junit.xml"]}]`) {
		t.Errorf("older runners receive the same artifact contract: %v", got)
	}
	if status, body := runner.Raw("PUT", attempt, "artifacts/results", junitZip(t)); status != http.StatusOK {
		t.Fatalf("artifact: %d %s", status, body)
	}
	lookup := w.RepoPath() + "/test-failures?name=" + url.QueryEscape("suite::case[1] & more")
	if got := w.OK(lookup, w.Rowan); !bt.Same(got, `[]`) {
		t.Errorf("before the finish: %v", got)
	}
	finished := finishOK(t, runner, attempt, "failure")
	id := attempt.S("attempt_id")
	if err := os.Remove(filepath.Join(w.Data, "ci", "artifacts", id, "results.zip")); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal([]map[string]any{{
		"attempt_id": id, "job": "test", "runner": "junit-runner", "sha": head,
		"finished_at": finished.S("finished_at"), "url": w.URL + "/workspaces/acme/repos/demo/jobs/" + id,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.OK(lookup, w.Rowan); !bt.Same(got, string(want)) {
		t.Errorf("history %v, want %s", got, want)
	}
	if got := w.OK(w.RepoPath()+"/test-failures?name=ignored", w.Rowan); !bt.Same(got, `[]`) {
		t.Errorf("a file other than the report: %v", got)
	}
	w.Want(http.StatusForbidden, "GET", lookup, runner.Token, nil)
}
