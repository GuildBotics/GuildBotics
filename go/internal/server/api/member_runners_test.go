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

func TestManualCommandsCanUseARemoteRunnerAndReportsDisabledInBothLanguages(t *testing.T) {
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
			for _, command := range []string{scheduler.TicketCommand, probe} {
				response := f.Call(t, "POST", runPath, map[string]any{"command": command, "preflight": true, "person": member},
					"X-Guildbotics-Language", language)
				if remote {
					if response.Status != http.StatusOK {
						t.Errorf("remote-only %s preflight refused: %d %s", command, response.Status, response.Body)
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
