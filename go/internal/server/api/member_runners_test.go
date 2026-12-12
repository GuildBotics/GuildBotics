package api_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/scheduler"
	"guildbotics/go/internal/wire"
)

// With the Hub taking no member runs, a manual run of the ticket workflow
// may still go to a runner on another machine; any other manual run, or
// the ticket workflow with no runner taking member runs, is refused with
// the sentence that says why, in the caller's language.
func TestManualTicketCanUseARemoteRunnerAndReportsDisabledInBothLanguages(t *testing.T) {
	t.Parallel()
	for _, remote := range []bool{false, true} {
		f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, nil
		})
		code := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
		code.Member(branviltest.OwnerToken, "runner-fixture", "runner")
		for runner, enabled := range map[string]bool{"hub-runner": false, "runner-fixture": remote} {
			if err := code.Service.App.SetRunnerMemberRuns(runner, enabled); err != nil {
				t.Fatal(err)
			}
		}
		f.API.AttachCodeHost(schedulerBranvil{code.Service})
		for language, text := range map[string]string{
			"en": "Member runs are disabled on every eligible machine.",
			"ja": "この実行を担当できるすべてのマシンでメンバーの run が停止中です。",
		} {
			for command, enabled := range map[string]bool{scheduler.TicketCommand: remote, "fixture": false} {
				response := f.Call(t, "POST", runPath, map[string]any{"command": command, "preflight": true, "person": member},
					"X-Guildbotics-Language", language)
				if enabled {
					if response.Status != http.StatusOK {
						t.Errorf("remote-only ticket preflight refused: %d %s", response.Status, response.Body)
					}
					continue
				}
				if response.Status != http.StatusServiceUnavailable || !strings.Contains(string(response.Body), text) {
					t.Errorf("%s, %s, remote %v: %d %s", language, command, remote, response.Status, response.Body)
				}
			}
		}
	}
}
