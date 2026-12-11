package branviltest

import (
	"net/http"
	"testing"
)

const testPipeline = "[[jobs]]\nname = 'test'\nimage = '" + RunnerImage + "'\ncommands = ['true']\n"

// The scripted runner runs a pull request's job, and its check says so.
func TestTheScriptedRunnerConcludesAPullRequestsCheck(t *testing.T) {
	w := NewWorld(t, nil)
	runner := NewRunner(w, "runner1")
	head := w.PushChange("feature", ".guildbotics-ci.toml", testPipeline)
	n := uint64(w.OpenPull("feature", []any{}).N("number"))
	claim := runner.ClaimHead(head)
	if status, _ := runner.Heartbeat(claim); status != http.StatusOK {
		t.Fatalf("heartbeat: %d", status)
	}
	if status, v := runner.Finish(claim, "failure"); status != http.StatusOK {
		t.Fatalf("finish: %d %v", status, v)
	}
	check := Check(t, w.Checks(n), "test")
	if check.S("conclusion") != "failure" || check.S("details") != "scripted failure" || check.S("runner") != "runner1" {
		t.Errorf("%v", check)
	}
	if runner.Drain("success") != 0 {
		t.Error("work was left queued")
	}
}

// A stop waits for the running job at most `ci.stop_wait_secs`, then cuts
// it (exit status 3); a job that finishes in time is not cut.
func TestTerminateWaitsForRunningJobsAndCutsTheRest(t *testing.T) {
	for _, finished := range []bool{true, false} {
		w := NewWorld(t, func(data string) { SetCIConfig(t, data, map[string]any{"stop_wait_secs": 1}) })
		runner := NewRunner(w, "runner1")
		w.PushChange("feature", ".guildbotics-ci.toml", testPipeline)
		w.OpenPull("feature", []any{})
		claim := runner.NextClaim()
		stop := w.Terminate()
		if finished {
			if status, v := runner.Finish(claim, "success"); status != http.StatusOK {
				t.Fatalf("finish: %d %v", status, v)
			}
		}
		want := map[bool]int{true: 0, false: 3}[finished]
		if code := stop.Wait(); code != want {
			t.Errorf("finished=%v: exit %d, not %d", finished, code, want)
		}
	}
}
