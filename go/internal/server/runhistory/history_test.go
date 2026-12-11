package runhistory

import (
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
)

func TestCompletedMentionsUseTheLatestStartForTheSameMemberAndTicket(t *testing.T) {
	identity := observability.WorkIdentity{"ticket_url": "ticket"}
	var records []observability.RunRecord
	for _, v := range []struct {
		who, at string
		done    bool
	}{
		{"alex", "2026-05-01T00:00:02Z", true},
		{"alex", "2026-05-01T00:00:01Z", true},
		{"alex", "2026-05-01T00:00:03Z", false},
		{"ben", "2026-05-01T00:00:04Z", true},
	} {
		r := observability.RunRecord{MemberID: v.who, WorkIdentity: identity, WorkKind: "ticket_mention", StartedAt: v.at}
		if v.done {
			r.Result = &observability.RunResult{Status: observability.Done}
		}
		records = append(records, r)
	}
	latest := Mentions("alex", records)
	mention := time.Date(2026, 5, 1, 0, 0, 2, 0, time.UTC)
	if !latest.Processed(&branvil.Task{URL: "ticket", MentionAt: &mention}) {
		t.Fatal("equal start should cover the mention")
	}
	mention = mention.Add(time.Millisecond)
	if latest.Processed(&branvil.Task{URL: "ticket", MentionAt: &mention}) {
		t.Fatal("a later mention was consumed")
	}
	if latest.Processed(&branvil.Task{URL: "other", MentionAt: &mention}) {
		t.Fatal("another ticket was consumed")
	}
}
