package api

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/server/ops/commands"
)

// A receipt keeps a run's answer as it was, a success or a failure, unless
// it is too large to keep, which it then answers as such in the caller's
// language.
func TestReceiptsKeepSuccessesAndFailuresAndBoundLargeResults(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		answer := answerOf(status, map[string]any{"output": "result"})
		if kept := retained(answer, "en"); kept.Status != status || string(kept.Body) != `{"output":"result"}` {
			t.Errorf("%d: %d %s", status, kept.Status, kept.Body)
		}
	}
	large := commands.Answer{Status: http.StatusOK, Body: jsontext.Value(`"` + strings.Repeat("x", commands.MaxResult) + `"`)}
	for _, language := range []string{"en", "ja"} {
		kept := retained(large, language)
		var body map[string]any
		if err := json.Unmarshal(kept.Body, &body); err != nil || kept.Status != http.StatusInternalServerError ||
			body["code"] != "command_result_too_large" || body["message"] != base.T(language, "app_api.errors.command_result_too_large") {
			t.Errorf("%s: %d %s", language, kept.Status, kept.Body[:min(len(kept.Body), 200)])
		}
	}
}
