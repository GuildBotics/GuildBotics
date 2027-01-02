package branvil_test

import (
	"net/http"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// checkPipelineOnMain lands the one-job pipeline on main and returns main.
func checkPipelineOnMain(w *branviltest.World) string {
	w.T.Helper()
	return w.Land("pipeline", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: imagePipeline}}, nil)
}

// conclude claims head's attempt and finishes it with conclusion; "" leaves
// it queued.
func conclude(t *testing.T, runner *branviltest.Runner, head, conclusion string) {
	t.Helper()
	if conclusion == "" {
		return
	}
	if status, v := runner.Finish(runner.ClaimHead(head), conclusion); status != http.StatusOK {
		t.Fatalf("finish: %d %v", status, v)
	}
}

func TestPreparingOneHeadsResultKeepsOtherHeadsPending(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "runner1")
	base := checkPipelineOnMain(w)
	numbers := map[string]uint64{}
	// The concluded head first: the runner takes queued work in order.
	for _, c := range []struct{ branch, conclusion string }{{"success", "success"}, {"pending", ""}} {
		w.Git("checkout", "-q", base)
		head := w.PushChange(c.branch, c.branch, c.branch)
		numbers[c.branch] = uint64(w.OpenPull(c.branch, []any{}).N("number"))
		conclude(t, runner, head, c.conclusion)
	}
	pending := w.Checks(numbers["pending"]).At("checks", 0)
	success := w.Checks(numbers["success"]).At("checks", 0)
	if pending.S("status") != "queued" || !pending.Null("conclusion") {
		t.Errorf("pending %v", pending)
	}
	if success.S("status") != "completed" || success.S("conclusion") != "success" {
		t.Errorf("success %v", success)
	}
}
