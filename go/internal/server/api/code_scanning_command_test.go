package api_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/wire"
)

// The member's daily command reaches the default branch's analysis and
// findings through its window, and nothing of another repository.
func TestTheDailyCodeScanningCommandCompletesTheAnalysisThroughItsWindow(t *testing.T) {
	t.Parallel()
	const command = "tools/resolve-codeql-alerts"
	read := func(ctx context.Context, e environment.Entry, stdin string, args ...string) (string, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return "", err
		}
		_, answer, err := hostCall(ctx, e, "member", map[string]any{"arguments": append(args, "--person", facts.PersonID), "stdin": stdin})
		if err != nil {
			return "", err
		}
		result, _ := answer["result"].(map[string]any)
		text := fmt.Sprint(result["stdout"], result["stderr"])
		if result["exit_code"] != float64(0) {
			return text, errors.New(text)
		}
		return text, nil
	}
	var output []string
	f, id := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		for _, step := range []struct {
			stdin, want string
			args        []string
		}{
			{"", `"not_run"`, []string{"repo-info", "read", "--resource", "code_scanning_status", "--subject", branviltest.Repo}},
			{"", `"started"`, []string{"repo-info", "analyze", "--subject", branviltest.Repo}},
			{"", `"running"`, []string{"repo-info", "analyze", "--subject", branviltest.Repo}},
			{"", `"number":7`, []string{"repo-info", "read", "--resource", "code_scanning_alerts", "--subject", branviltest.Repo}},
		} {
			text, err := read(ctx, e, step.stdin, step.args...)
			if err != nil || !strings.Contains(strings.ReplaceAll(text, `": `, `":`), step.want) {
				return wire.CommandReplyJson{}, fmt.Errorf("%v: %s %v", step.args, text, err)
			}
			output = append(output, step.want)
		}
		if text, err := read(ctx, e, `{"verdict":"undecided","reason":"r"}`, "repo-info", "alert", "judge", "--subject", branviltest.Repo,
			"--alert", "7", "--head", strings.Repeat("a", 40), "--content-stdin"); err == nil {
			return wire.CommandReplyJson{}, fmt.Errorf("a commit that was not analyzed was judged: %s", text)
		}
		for _, args := range [][]string{{"analyze"}, {"read", "--resource", "code_scanning_alerts"}} {
			if text, err := read(ctx, e, "", append(append([]string{"repo-info"}, args...), "--subject", "elsewhere/demo")...); err == nil {
				return wire.CommandReplyJson{}, fmt.Errorf("another repository answered: %s", text)
			}
		}
		return wire.CommandReplyJson{TextOutput: "reported"}, nil
	})
	gh := branviltest.NewGitHub(t)
	w := pullPatrolFixture(t, f, func(data string) {
		gh.Configure(data)
		file := branvil.Layout(data).ConfigFile()
		text := must(os.ReadFile(file))
		text = append(text, "[[upstream.code_scanning]]\nrepository='"+branviltest.GitHubRepo+"'\naccount='"+member+"'\nworkflow='codeql.yml'\ncategories=['/language:go']\ndaily=true\n"...)
		if err := os.WriteFile(file, text, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	gh.Seed(w)
	gh.Account("fixture-token", "mira-bot")
	w.Want(200, "PUT", "/members/"+member+"/accounts/github", w.Owner, map[string]string{"token": "fixture-token"})
	w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, map[string]any{"provider": "github", "repository": branviltest.GitHubRepo})
	gh.Checks("base_alerts", []any{map[string]any{"number": 7, "state": "open", "html_url": "https://github.test/octo/demo/security/code-scanning/7",
		"updated_at": time.Now().UTC().Format(time.RFC3339), "rule": map[string]string{"id": "go/x", "severity": "error", "security_severity_level": "high"},
		"most_recent_instance": map[string]string{"ref": "refs/heads/main", "commit_sha": "main"}}})
	path := filepath.Join(f.Workspace(), ".guildbotics/config/commands", command+".md")
	definition := "---\nbrain: agent\nroutine: true\n---\nFollow the skill.\n"
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(definition), 0o600)); err != nil {
		t.Fatal(err)
	}
	response := f.Call(t, "POST", runPath, map[string]any{"command": command, "args": []string{}, "message": "", "expected_workspace": id})
	if response.Status != http.StatusOK || response.JSON(t)["output"] != "reported" {
		t.Fatalf("%d %s after %q", response.Status, response.Body, output)
	}
	if got := gh.Dispatches(); !slices.Equal(got, []string{"codeql.yml/dispatches main 1000"}) {
		t.Fatalf("requests %q", got)
	}
}
