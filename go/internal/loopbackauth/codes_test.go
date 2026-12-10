package loopbackauth

import (
	"testing"
	"time"
)

func TestCodesWorkOnceAndExpire(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	later := now.Add(CodeLifetime)
	var codes Codes[string]
	live := codes.Issue("alice", now)
	old := codes.Issue("bob", now)
	if live == old {
		t.Fatal("two codes are equal")
	}
	if _, ok := codes.Take(old, later); ok {
		t.Error("an expired code works")
	}
	if _, ok := codes.Take("other", now); ok {
		t.Error("an unknown code works")
	}
	if value, ok := codes.Take(live, now); !ok || value != "alice" {
		t.Errorf("live code: %q, %v", value, ok)
	}
	if _, ok := codes.Take(live, now); ok {
		t.Error("a code works twice")
	}
	// Only hashes are kept, and issuing forgets the expired ones.
	codes.Issue("carol", now)
	kept := codes.Issue("dave", later)
	if len(codes.byDigest) != 1 {
		t.Errorf("kept %d codes, want 1", len(codes.byDigest))
	}
	if _, raw := codes.byDigest[kept]; raw {
		t.Error("the code itself is kept")
	}
	if _, hashed := codes.byDigest[Digest(kept)]; !hashed {
		t.Error("the code's digest is not kept")
	}
}
