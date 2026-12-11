package api

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
)

func TestOnlyAnAnswerOrOneToTenChangesIsAnAuthoringResult(t *testing.T) {
	t.Parallel()
	change := `{"operation": "create", "command": "a", "format": "shell", "content": "x"}`
	eleven := "[" + strings.TrimSuffix(strings.Repeat(change+",", 11), ",") + "]"
	for _, c := range []struct {
		result string
		valid  bool
	}{
		{`{"action": "answer", "message": "Hi."}`, true},
		{`{"action": "answer", "message": "Hi.", "changes": []}`, true},
		{`{"action": "answer", "message": "Hi.", "changes": [` + change + `]}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": []}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": [` + change + `]}`, true},
		{`{"action": "propose_changes", "message": "x", "changes": ` + eleven + `}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": [{"operation": "delete", "command": "a", "format": "shell", "content": "x"}]}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": [{"operation": "create", "command": "", "format": "shell", "content": "x"}]}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": [{"operation": "create", "command": "a", "format": "toml", "content": "x"}]}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": [{"operation": "create", "command": "a", "format": "shell", "content": ""}]}`, false},
		{`{"action": "propose_changes", "message": "x", "changes": [{"operation": "create", "command": "a", "format": "shell", "content": "x", "extra": 1}]}`, false},
		{`{"action": "answer", "message": "Hi.", "extra": 1}`, false},
		{`{"action": "answer"}`, false},
		{`{"action": "decide", "message": "Hi."}`, false},
		{`"plain text"`, false},
		{`null`, false},
	} {
		if got := authoringResult(jsontext.Value(c.result)); got != c.valid {
			t.Errorf("%s: %t", c.result, got)
		}
	}
}
