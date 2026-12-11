package branvil

import (
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

func TestAClaimedAttemptFinishesOnlyWithItsCurrentLease(t *testing.T) {
	t.Parallel()
	s := ciStore(t, func(w *store.Writer) error {
		_, err := Register(w, reg("s1", "feature", "test"), 10, ciT0)
		return err
	})
	c := must[*Claimed](t)(write(s, func(w *store.Writer) (*Claimed, error) { return claim(w, "runner1", 60, ciT0) }))
	if c == nil || c.Attempt.Status != "in_progress" {
		t.Fatalf("claimed %+v", c)
	}
	if again := must[*Claimed](t)(write(s, func(w *store.Writer) (*Claimed, error) { return claim(w, "runner1", 60, ciT0) })); again != nil {
		t.Fatalf("claimed twice: %+v", again)
	}
	finishWith := func(lease, conclusion string, details *string, info ci.ResultInfo) (*Attempt, error) {
		return write(s, func(w *store.Writer) (*Attempt, error) {
			return Finish(w, c.Attempt.ID, lease, conclusion, details, info, ciT1)
		})
	}
	if _, err := finishWith("bvl_other", "success", nil, ci.ResultInfo{}); errCode(err) != "conflict" {
		t.Errorf("another lease: %v", err)
	}
	if _, err := finishWith(c.Lease, "success", nil, ci.ResultInfo{ImageDigest: ptr("sha256:x")}); errCode(err) != "invalid" {
		t.Errorf("a junk digest: %v", err)
	}
	done := must[*Attempt](t)(finishWith(c.Lease, "failure", ptr("exit 1"), ci.ResultInfo{ImageDigest: ptr(ciDigest)}))
	if *done.Conclusion != "failure" || *done.ImageDigest != ciDigest {
		t.Errorf("finished %+v", done)
	}
	// The lease is gone with the conclusion: a late repeat changes nothing.
	if _, err := finishWith(c.Lease, "success", nil, ci.ResultInfo{}); errCode(err) != "conflict" {
		t.Errorf("a late repeat: %v", err)
	}
	latest := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return latestAttempts(r, "repo_1", "s1") }))
	if *latest[0].Conclusion != "failure" {
		t.Errorf("latest %+v", latest[0])
	}
	noIndexProblems(t, s)
}
