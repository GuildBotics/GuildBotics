package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/wire"
)

func TestOnlyAnAITurnNeedsTicketCreationSteps(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		request := must(envtest.Request(e))
		args := []string{"ticket", "create", "--tracker", "testing/demo", "--title", request.Name, "--human-approved"}
		done := wire.CommandReplyJson{TextOutput: "done"}
		switch request.Name {
		case probe:
			if err := hostMember(ctx, e, "body", args...); err == nil || !strings.Contains(err.Error(), base.T("en", "cli.member.lease.invalid_delegation")) {
				return done, fmt.Errorf("read-only write: %v", err)
			}
			return done, nil
		case "ask":
			status, answer, err := hostCall(ctx, e, "begin_turn", map[string]string{"tool": "claude", "cwd": e.Process.Cwd})
			if err != nil || status != 200 {
				return done, fmt.Errorf("begin turn: %d %v", status, err)
			}
			defer hostCall(ctx, e, "end_turn", map[string]any{"turn_grant": answer["result"].(map[string]any)["turn_grant"]})
			// Even if the guest claims to be a script, this is a turn's write.
			status, answer, err = hostCall(ctx, e, "member", map[string]any{
				"arguments": append(args, "--person", member, "--content-stdin"), "stdin": "body", "script": true,
			})
			result, _ := answer["result"].(map[string]any)
			if err != nil || status != 200 || result["exit_code"] != float64(1) || !strings.Contains(fmt.Sprint(result["stderr"]), "#### Creating a ticket") {
				return done, fmt.Errorf("first write in turn: %d %v %v", status, result, err)
			}
		}
		return done, hostMember(ctx, e, "body", args...)
	})
	server, path := patrolFixture(t, f)
	replaceFixtureFile(t, configPath(f, "commands/report.py"), upkeepSource)
	run := func(command string, count int) {
		t.Helper()
		answer := f.Call(t, "POST", runPath, map[string]any{"command": command, "message": "hello", "person": member})
		if answer.Status != 200 || answer.JSON(t)["output"] != "done" {
			t.Errorf("%s: %d %.400s", command, answer.Status, answer.Body)
		}
		if got := len(server.OK(path, branviltest.OwnerToken).Items("items")); got != count {
			t.Errorf("%s: %d tickets, want %d", command, got, count)
		}
	}
	run(probe, 0)
	run("report", 1)
	pkg := claudeMember(t, f, memberruns.HubRunner)
	signedIn(t, f, environment.ClaudeReady, "one")
	recipe := must(environment.ClaudeRecipe(filepath.Join(pkg, "templates")))
	if err := os.MkdirAll(filepath.Join(environment.ClaudeSnapshotsDir(filepath.Join(f.Data(), "msb")), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	run("ask", 2)
}

const (
	upkeep       = "tools/upkeep"
	upkeepSource = "def main(context):\n    return 'done'\n"
)

type registeredWorld struct {
	*branviltest.World
	gh     *branviltest.GitHub
	config string
	plain  []byte
	// operations is how many changes the runs have on their records.
	operations int
	// run runs a command of the member, whose guest makes the calls of steps.
	run func(command string, steps func(call registeredCaller) error)
	// registration is the configuration's section for the source.
	registration func(source, more string) string
}

type registeredCaller func(operation string, arguments map[string]any) (any, string, error)

func newRegisteredWorld(t *testing.T) *registeredWorld {
	t.Helper()
	x := &registeredWorld{gh: branviltest.NewGitHub(t)}
	var steps func(registeredCaller) error
	f, id := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{TextOutput: "ended"}, steps(func(operation string, arguments map[string]any) (any, string, error) {
			payload := map[string]any{"operation": operation, "arguments": arguments}
			if operation == "begin_turn" {
				payload = arguments
			} else {
				operation = "registered"
			}
			_, answer, err := hostCall(ctx, e, operation, payload)
			if refused, ok := answer["error"].(map[string]any); ok {
				if message, _ := refused["message"].(string); message == "" {
					return nil, "", fmt.Errorf("%s refused without a reason", operation)
				}
				return nil, fmt.Sprint(refused["category"]), err
			}
			return answer["result"], "", err
		})
	})
	x.World = pullPatrolFixture(t, f, func(data string) {
		x.gh.Configure(data)
		x.config = branvil.Layout(data).ConfigFile()
		x.plain = must(os.ReadFile(x.config))
	})
	x.gh.Seed(x.World)
	x.gh.Account("fixture-token", "mira-bot")
	x.Want(200, "PUT", "/members/"+member+"/accounts/github", x.Owner, map[string]string{"token": "fixture-token"})
	x.Want(200, "PUT", x.RepoPath()+"/upstream", x.Owner, map[string]any{"provider": "github", "repository": branviltest.GitHubRepo})
	for name, source := range map[string]string{upkeep: upkeepSource, "tools/other": upkeepSource} {
		path := filepath.Join(f.Workspace(), ".guildbotics/config/commands", name+".py")
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(source), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	x.registration = func(source, more string) string {
		sum := sha256.Sum256([]byte(source))
		return "[[upstream.registered]]\nrepository='" + branviltest.GitHubRepo + "'\ncommand='" + upkeep + "'\nperson='" + member +
			"'\nsha256='" + hex.EncodeToString(sum[:]) + "'\nworkflow='scan.yml'\n" + more
	}
	x.run = func(command string, calls func(registeredCaller) error) {
		t.Helper()
		steps = calls
		response := f.Call(t, "POST", runPath, map[string]any{"command": command, "args": []string{}, "message": "", "expected_workspace": id})
		if response.Status != http.StatusOK || response.JSON(t)["output"] != "ended" {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
		trace := fmt.Sprint(response.JSON(t)["trace_id"])
		records := must(os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics/local/run/sessions", trace+".jsonl")))
		x.operations += strings.Count(string(records), `"type":"registered.operation"`)
	}
	return x
}

func (x *registeredWorld) configure(t *testing.T, sections string) {
	t.Helper()
	if err := os.WriteFile(x.config, append(slices.Clone(x.plain), sections...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantCategory(call registeredCaller, want, operation string, arguments map[string]any) error {
	out, category, err := call(operation, arguments)
	if err != nil || category != want {
		return fmt.Errorf("%s %v: %v, %q instead of %q, %v", operation, arguments, out, category, want, err)
	}
	return nil
}

const allAccounts = "read_account='" + member + "'\nrun_account='" + member + "'\nupdate_account='" + member + "'\n[upstream.registered.settings]\ncap=3\n"

// The registered version of a command maintains its repository with the
// operations the owner allowed, and what it changes is on its record.
func TestARegisteredCommandMaintainsItsRepository(t *testing.T) {
	t.Parallel()
	x := newRegisteredWorld(t)
	x.configure(t, x.registration(upkeepSource, allAccounts))
	x.gh.Checks("code-scanning/alerts/7", map[string]any{"number": 7, "state": "open", "updated_at": "2026-01-01T00:00:00Z"})
	x.gh.Checks("actions/runs/5", map[string]any{"path": ".github/workflows/scan.yml"})
	x.gh.Checks("actions/runs/6", map[string]any{"path": ".github/workflows/release.yml"})
	x.run(upkeep, func(call registeredCaller) error {
		about := func(more map[string]any) map[string]any {
			more["repository"] = branviltest.GitHubRepo
			return more
		}
		dismissal := func(updated string) map[string]any {
			return about(map[string]any{"number": 7, "state": "dismissed", "reason": "false positive", "comment": "why", "updated_at": updated})
		}
		listed, _, err := call("repositories", nil)
		if err != nil || !strings.Contains(fmt.Sprint(listed), "cap:3") {
			return fmt.Errorf("repositories %v %v", listed, err)
		}
		return errors.Join(
			wantCategory(call, "", "start", about(map[string]any{})),
			wantCategory(call, "", "retry", about(map[string]any{"number": 5, "state": "failed"})),
			wantCategory(call, "refused", "retry", about(map[string]any{"number": 6})),
			wantCategory(call, "conflict", "change_alert", dismissal("2025-12-31T00:00:00Z")),
			wantCategory(call, "", "change_alert", dismissal("2026-01-01T00:00:00Z")),
			wantCategory(call, "", "save", about(map[string]any{"revision": 0, "value": map[string]any{"told": "x"}})),
			// The loser of two parallel runs.
			wantCategory(call, "conflict", "save", about(map[string]any{"revision": 0, "value": map[string]any{}})),
			// Neither another repository, nor a request of its own making.
			wantCategory(call, "refused", "start", map[string]any{"repository": "elsewhere/demo"}),
			wantCategory(call, "refused", "alert", about(map[string]any{"number": 7, "url": "https://elsewhere.test"})),
			wantCategory(call, "refused", "delete", about(map[string]any{})),
			// No AI works in the run.
			wantCategory(call, "refused", "begin_turn", map[string]any{"tool": "claude", "cwd": "/"}),
		)
	})
	x.run(upkeep, func(call registeredCaller) error {
		state, _, err := call("state", map[string]any{"repository": branviltest.GitHubRepo})
		if err != nil || !strings.Contains(fmt.Sprint(state), "revision:1 value:map[told:x]") {
			return fmt.Errorf("state %v %v", state, err)
		}
		return nil
	})
	if got := x.gh.Maintained(); !slices.Equal(got, []string{"actions/workflows/scan.yml/dispatches main", "actions/runs/5/rerun-failed-jobs", "code-scanning/alerts/7 dismissed"}) {
		t.Fatalf("requests %q", got)
	}
	if x.operations != 6 {
		t.Fatalf("%d records of operations", x.operations)
	}
}

// Nothing but the registered version of the command has its operations, and
// only those the registration names an account for.
func TestOnlyTheRegisteredVersionOfACommandHasItsOperations(t *testing.T) {
	t.Parallel()
	x := newRegisteredWorld(t)
	x.gh.Checks("code-scanning/alerts/7", map[string]any{"number": 7, "state": "open", "updated_at": "2026-01-01T00:00:00Z"})
	about := map[string]any{"repository": branviltest.GitHubRepo}
	change := map[string]any{"repository": branviltest.GitHubRepo, "number": 7, "state": "open", "updated_at": "2026-01-01T00:00:00Z"}
	refused := func(call registeredCaller) error {
		return errors.Join(wantCategory(call, "refused", "repositories", nil), wantCategory(call, "refused", "start", about), wantCategory(call, "refused", "change_alert", change))
	}
	x.run(upkeep, refused)
	x.configure(t, x.registration(upkeepSource+"# another version\n", allAccounts))
	x.run(upkeep, refused)
	x.configure(t, x.registration(upkeepSource, "read_account='"+member+"'\n"))
	x.run("tools/other", refused)
	x.run(upkeep, func(call registeredCaller) error {
		err := errors.Join(wantCategory(call, "", "alert", map[string]any{"repository": branviltest.GitHubRepo, "number": 7}),
			wantCategory(call, "refused", "start", about), wantCategory(call, "refused", "change_alert", change))
		// Removing the registration stops the run that has begun.
		x.configure(t, "")
		return errors.Join(err, refused(call))
	})
	// Other commands go on while the configuration has a mistake.
	x.configure(t, "mistake=1\n")
	x.run("tools/other", refused)
	if got := x.gh.Maintained(); len(got) != 0 {
		t.Fatalf("changed %q", got)
	}
}
