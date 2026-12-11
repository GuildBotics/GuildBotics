package branvil

import (
	"testing"
)

func TestAttributionResetAndShutdownArePreserved(t *testing.T) {
	t.Parallel()
	events := NewEvents()
	s := events.Subscribe()
	owner, agent := MemberOwner, MemberAgent
	for _, actor := range []*MemberKind{&owner, &agent, nil} {
		events.PublishAs("ticket", "org/repo", "1", actor)
		n, ok := s.Next(t.Context())
		if !ok || n.Reset || n.Change.Actor != actor || n.Change.Path != "org/repo" || n.Change.ID != "1" {
			t.Fatalf("notice %+v, %v", n, ok)
		}
	}
	for range eventCapacity + 1 {
		events.Publish("check", "org/repo", "sha")
	}
	if n, ok := s.Next(t.Context()); !ok || !n.Reset {
		t.Fatalf("after falling behind: %+v, %v", n, ok)
	}
	for range eventCapacity {
		if n, ok := s.Next(t.Context()); !ok || n.Reset {
			t.Fatalf("a kept change: %+v, %v", n, ok)
		}
	}
	events.Close()
	if _, ok := s.Next(t.Context()); ok {
		t.Error("a notice after the close")
	}
	if _, ok := events.Subscribe().Next(t.Context()); ok {
		t.Error("a notice to a subscription after the close")
	}
}
