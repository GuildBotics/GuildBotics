package branviltest_test

import (
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

func TestEventMatchingUsesOneJSONPayloadAndToleratesAdditionalFields(t *testing.T) {
	t.Parallel()
	expected := map[string]any{"kind": "ticket", "path": "acme/demo", "id": "3", "actor": "agent"}
	complete := "data: {\"id\":\"3\",\"actor\":\"agent\",\"extra\":true,\"path\":\"acme/demo\",\"kind\":\"ticket\"}\n\n"
	if !branviltest.HasChange(complete, expected) {
		t.Error("a payload with an additional field did not match")
	}
	if branviltest.HasChange("data: {\"kind\":\"ticket\",\"path\":\"acme/demo\"}\n\ndata: {\"id\":\"3\",\"actor\":\"agent\"}\n\n", expected) {
		t.Error("two payloads matched together")
	}
	if branviltest.HasChange(complete[:len(complete)/2], expected) {
		t.Error("half a payload matched")
	}
}
