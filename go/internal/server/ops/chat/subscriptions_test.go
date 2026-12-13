package chat

import (
	"encoding/json/v2"
	"testing"
)

func TestSubscriptionPolicies(t *testing.T) {
	var member map[string]any
	if err := json.Unmarshal([]byte(`{"message_channels":[
		{"name":"primary","chat":{"enabled":true,"participation":" SOCIAL "}},
		{"name":"disabled","chat":{"enabled":false}},
		{"name":"muted","channel_info":{"channel_id":"C2","chat":{"participation":"muted"}}},
		{"name":"unknown","chat":{"participation":"invalid"}},
		{"name":"not chat"}
	]}`), &member); err != nil {
		t.Fatal(err)
	}
	got := subscriptions(member)
	if len(got) != 3 || got[0].Name != "primary" || got[0].Participation != "social" ||
		got[1].ID != "C2" || got[1].Participation != "muted" || got[2].Participation != "strict" {
		t.Fatalf("subscriptions %+v", got)
	}
}
