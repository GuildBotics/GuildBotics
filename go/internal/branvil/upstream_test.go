package branvil_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

const fixtureReader = "fixture-reader"
const fixtureWriter = "fixture-writer"

func githubWorld(t *testing.T) (*branviltest.World, *branviltest.GitHub) {
	gh := branviltest.NewGitHub(t)
	w := branviltest.NewWorld(t, gh.Configure)
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	return w, gh
}

func upstreamSetting() map[string]any {
	return map[string]any{"provider": "github", "repository": branviltest.GitHubRepo}
}

func configureUpstream(w *branviltest.World) {
	w.Want(200, "PUT", "/members/alice/accounts/github", w.Owner, map[string]string{"token": fixtureReader})
	w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, upstreamSetting())
}

func TestGitHubAccountsValidateAndKeepCredentialsInVault(t *testing.T) {
	t.Parallel()
	w, _ := githubWorld(t)
	path := "/members/mira/accounts/github"
	w.Want(400, "PUT", path, w.Owner, map[string]any{"app": map[string]string{"app_id": "", "installation_id": "1", "private_key": "fixture"}})
	w.Member(w.Owner, "account-runner", "runner")
	w.Want(400, "PUT", "/members/account-runner/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.Want(400, "PUT", path, w.Owner, map[string]string{"token": "wrong"})
	w.Want(403, "PUT", path, w.Mira, map[string]string{"token": fixtureWriter})
	got := w.Want(200, "PUT", path, w.Owner, map[string]string{"token": fixtureWriter})
	if got.S("accounts", 0, "provider") != "github" || got.S("accounts", 0, "login") != "mira-bot" || got.S("accounts", 0, "kind") != "token" {
		t.Fatal(got)
	}
	members := w.OK("/members?limit=100", w.Owner)
	if strings.Contains(members.String(), fixtureWriter) {
		t.Fatal("an account response contains a credential")
	}
	key := branvil.NewSecrets(w.Vault, w.Data).Account("mira", "github")
	if value, found, err := w.Vault.Get(key); err != nil || !found || value != `{"token":"fixture-writer"}` {
		t.Fatal("incorrect vault record")
	}
	if err := filepath.WalkDir(w.Data, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), fixtureWriter) {
			return fmt.Errorf("stored credential outside vault: %s", entry.Name())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.Want(400, "DELETE", "/members/mira/accounts/gitlab", w.Owner, nil)
	if got = w.Want(200, "DELETE", path, w.Owner, nil); len(got.Items("accounts")) != 0 {
		t.Fatal(got)
	}
	if _, found, err := w.Vault.Get(key); err != nil || found {
		t.Fatal("credential survived deletion")
	}
}

func TestGitHubFollowsThroughAskpassAndRejectsDivergence(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	path := w.RepoPath() + "/upstream"
	w.Want(409, "POST", path+"/refresh", w.Mira, nil)
	status, out := w.Call("PUT", path, w.Owner, upstreamSetting())
	branviltest.WantError(t, status, out, 409, "no_account", "no reader")
	w.Want(200, "PUT", "/members/alice/accounts/github", w.Owner, map[string]string{"token": fixtureReader})
	w.Want(400, "PUT", path, w.Owner, map[string]string{"provider": "github", "repository": "octo/x/y"})
	v := w.Want(200, "PUT", path, w.Owner, upstreamSetting())
	if v.S("upstream", "host") != "GitHub" || v.S("upstream", "url") != "https://github.test/octo/demo" || v.S("upstream", "following", "tip") != w.Git("rev-parse", "main") {
		t.Fatal(v)
	}
	w.Want(409, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": v.N("revision"), "default_branch": "trunk"})
	theirs := gh.Commit("main", "merged elsewhere", true)
	result := w.Want(200, "POST", path+"/refresh", w.Mira, nil)
	if result.S("upstream", "following", "tip") != theirs || result.S("upstream", "following", "followed_at") == "" {
		t.Fatal(result)
	}
	if dir := branvil.Layout(w.Data).RepoDir(branviltest.Repo); gh.Git("--git-dir", dir, "rev-parse", "main") != theirs {
		t.Fatal("local default did not follow GitHub")
	}
	_, _, fetches, _, _ := gh.Counters()
	if fetches == 0 {
		t.Fatal("Git did not present the upstream credential over Basic auth")
	}
	gh.Commit("main", "rewritten", false)
	result = w.Want(200, "POST", path+"/refresh", w.Mira, nil)
	if !strings.Contains(result.S("upstream", "following", "stopped"), "following stopped") {
		t.Fatal(result)
	}
	if dir := branvil.Layout(w.Data).RepoDir(branviltest.Repo); gh.Git("--git-dir", dir, "rev-parse", "main") != theirs {
		t.Fatal("a rewritten upstream replaced the branch")
	}
}

func TestGitHubUpstreamChecksRevisionAndKeepsETags(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	path := w.RepoPath() + "/upstream"
	before := w.OK(w.RepoPath(), w.Owner)
	_, unchanged, _, _, _ := gh.Counters()
	for range 3 {
		w.Want(200, "POST", path+"/refresh", w.Mira, nil)
	}
	_, after, _, _, _ := gh.Counters()
	if after <= unchanged {
		t.Fatal("unchanged upstream response did not use If-None-Match")
	}
	stale := upstreamSetting()
	stale["revision"] = before.N("revision") - 1
	status, out := w.Call("PUT", path, w.Owner, stale)
	branviltest.WantError(t, status, out, 409, "repo_settings_changed", "stale update")
	status, out = w.Call("DELETE", fmt.Sprintf("%s?revision=%.0f", path, stale["revision"]), w.Owner, nil)
	branviltest.WantError(t, status, out, 409, "repo_settings_changed", "stale deletion")
	if got := w.Want(200, "DELETE", fmt.Sprintf("%s?revision=%.0f", path, before.N("revision")), w.Owner, nil); !got.Null("upstream") {
		t.Fatal(got)
	}
}

func TestGitHubPublicationUsesAuthorFollowsMergeAndKeepsCheckHistory(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	ticket := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": "upstream issue", "body": "test", "upstream_issue": "https://github.test/octo/demo/issues/12"})
	head := w.PushChange("feature", "f.txt", "x\n")
	pull := w.OpenPull("feature", []any{map[string]any{"url": ticket.S("url"), "closes": true}})
	path := landPath(w, 1)
	preview := w.OK(path+"/publish", w.Mira)
	if preview.S("body") != "body\n\nCloses #12" || preview.S("login") != "mira-bot" {
		t.Fatal(preview)
	}
	published := w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(pull))
	if published.S("upstream", "pushed") != head || published.N("upstream", "number") != 1 ||
		gh.Pull().S("user", "login") != "mira-bot" || gh.Pull().S("body") != preview.S("body") {
		t.Fatal(published)
	}
	_, _, _, writes, _ := gh.Counters()
	if writes == 0 || gh.RepoGit("rev-parse", "refs/heads/feature") != head {
		t.Fatal("Git was not pushed as the author's account")
	}
	gh.Checks("check_runs", []any{map[string]any{"id": 8, "name": "tests", "status": "completed", "conclusion": "success", "check_suite": map[string]int{"id": 4}}})
	gh.Checks("workflow_runs", []any{map[string]any{"id": 3, "name": "bad workflow", "status": "completed", "conclusion": "failure", "check_suite_id": 99}})
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	current := w.OK(path, w.Owner)
	if current.S("upstream", "checks", 0, "conclusion") != "success" ||
		current.S("upstream", "checks", 1, "conclusion") != "failure" {
		t.Fatal(current)
	}
	log := w.OK(w.RepoPath()+"/jobs/github-8/log?tail_bytes=10", w.Mira)
	if log.S("log") != "completed\n" || !log.B("truncated") || log.N("log_bytes") != 18 {
		t.Fatal(log)
	}
	gh.SetPull("state", "closed")
	gh.SetPull("merged", true)
	gh.SetPull("merge_commit_sha", head)
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	if early := w.OK(path, w.Owner); early.B("merged") || early.S("landing", "next") != "following" {
		t.Fatal(early)
	}
	gh.RepoGit("update-ref", "refs/heads/main", head)
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	if merged := w.OK(path, w.Owner); !merged.B("merged") || merged.S("merge_sha") != head {
		t.Fatal(merged)
	}
	if closed := w.OK(w.RepoPath()+"/tickets/1", w.Mira); closed.S("state") != "closed" {
		t.Fatal(closed)
	}
}

func TestGitHubAppReplacesTokenAndRenewsInstallationForGit(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh.App(&key.PublicKey, true)
	path := "/members/mira/accounts/github"
	w.Want(200, "PUT", path, w.Owner, map[string]string{"token": fixtureWriter})
	for _, pkcs8 := range []bool{false, true} {
		block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
		if pkcs8 {
			block.Type = "PRIVATE KEY"
			block.Bytes, err = x509.MarshalPKCS8PrivateKey(key)
			if err != nil {
				t.Fatal(err)
			}
		}
		app := map[string]string{"app_id": "42", "installation_id": "7", "private_key": string(pem.EncodeToMemory(block))}
		got := w.Want(200, "PUT", path, w.Owner, map[string]any{"app": app})
		if got.S("accounts", 0, "login") != "fixture[bot]" || got.S("accounts", 0, "kind") != "app" || len(got.Items("accounts")) != 1 {
			t.Fatal(got)
		}
	}
	w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, upstreamSetting())
	gh.Commit("main", "new tip", true)
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	w.Git("fetch", filepath.Join(w.Dir, "data", "repos", branviltest.Repo+".git"), "main")
	w.Git("reset", "--hard", "FETCH_HEAD")
	w.PushChange("feature", "f.txt", "x")
	p := w.OpenPull("feature", []any{})
	w.Want(200, "POST", landPath(w, 1)+"/publish", w.Owner, mergeInputFor(p))
	_, _, fetches, pushes, issued := gh.Counters()
	if fetches == 0 || pushes == 0 || issued < 4 || gh.Pull().S("user", "login") != "fixture[bot]" {
		t.Fatal("installation credentials did not renew for Git and REST")
	}
}

func TestGitHubPublicationNeverSendsHubLinks(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.PushChange("feature", "f.txt", "x")
	p := w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	for _, link := range []string{
		"![Screenshot](/api/v1/repos/demo%2Fproject/attachments/1)",
		"[Review][1]\n\n[1]: /workspaces/demo/repos/project/pulls/1",
		"<picture><source srcset='public.png 1x, /api/v1/members/alice/avatar 2x'><img src='public.png'></picture>",
		"<img src='&#47;api/v1/repos/demo/attachments/1'>",
		"[Review](" + w.URL + "/workspaces/demo)",
	} {
		result := w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "A title", "body": link}})
		_ = result
		status, _ := w.Post(path+"/publish", w.Owner, mergeInputFor(p))
		if status/100 == 2 {
			t.Fatalf("published a Hub link: %s", link)
		}
	}
	if _, _, _, writes, _ := gh.Counters(); writes != 0 {
		t.Fatal("a public text rejection pushed the branch")
	}
	w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "A title", "body": "[External](https://example.test/workspaces/demo)\n\n[Docs](docs/README.md)"}})
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
}

func TestGitHubPublicationUsesLeaseAndAdoptsAfterAnUncertainCreate(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	branch := "fix/c++#2"
	ours := w.PushChange(branch, "f.txt", "x\n")
	pull := w.OpenPull(branch, []any{})
	path := landPath(w, 1)
	main := gh.RepoGit("rev-parse", "refs/heads/main")
	gh.RepoGit("update-ref", "refs/heads/"+branch, main)
	status, out := w.Post(path+"/publish", w.Owner, mergeInputFor(pull))
	branviltest.WantError(t, status, out, 409, "upstream_refused", "upstream head is not ours")
	if tip := gh.RepoGit("rev-parse", "refs/heads/"+branch); tip != main {
		t.Fatal("first publish replaced unowned work")
	}
	gh.LoseCreateAnswer()
	w.Want(503, "POST", path+"/publish", w.Owner, mergeInputFor(pull))
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	got := w.OK(path, w.Owner)
	if got.N("upstream", "number") != 1 || got.S("upstream", "pushed") != ours || !got.Null("upstream", "error") {
		t.Fatal(got)
	}
	if tip := gh.RepoGit("rev-parse", "refs/heads/"+branch); tip != ours {
		t.Fatal("explicit republication did not replace the leased head")
	}
	if gh.Pull().S("title") != "PR "+branch {
		t.Fatal("the PR already opened by the author was not adopted")
	}
}

func TestGitHubPublicationStopsAtExternalHeadUntilRepublished(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.PushChange("feature", "f.txt", "x\n")
	p := w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
	theirs := gh.Commit("feature", "change on GitHub", true)
	ours := w.PushChange("feature", "f.txt", "y\n")
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	current := w.OK(path, w.Mira)
	if current.S("upstream", "stopped") == "" || gh.RepoGit("rev-parse", "feature") != theirs {
		t.Fatal(current)
	}
	got := w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(current))
	if !got.Null("upstream", "stopped") || gh.RepoGit("rev-parse", "feature") != ours {
		t.Fatal(got)
	}
}

func TestGitHubPublicationKeepsDestinationWhenUpstreamChanges(t *testing.T) {
	t.Parallel()
	for _, condition := range []string{"healthy", "stopped", "failed"} {
		t.Run(condition, func(t *testing.T) {
			w, gh := githubWorld(t)
			gh.SeedRepository(w, "octo/other")
			configureUpstream(w)
			w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
			w.PushChange("feature", "f.txt", "x\n")
			p := w.OpenPull("feature", []any{})
			path := landPath(w, 1)
			w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
			if condition == "stopped" {
				gh.Commit("feature", "host change", true)
				w.PushChange("feature", "f.txt", "two\n")
			}
			if condition == "failed" {
				gh.SetPull("mergeable_state", "blocked")
				gh.Checks("check_runs", []any{map[string]any{"id": 51, "name": "host-test", "status": "completed", "conclusion": "failure"}})
			}
			w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			if condition == "failed" {
				waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("unanswered", 0) })
				w.Want(201, "POST", path+"/comments", w.Mira, map[string]string{"body": "Acknowledged"})
			}

			w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, map[string]string{"provider": "github", "repository": "octo/other"})
			w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "Changed title", "body": "Changed description"}})
			w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			got := w.OK(path, w.Owner)
			if got.S("upstream", "repository") != "octo/demo" || got.S("landing", "next") != "owner_publish" || condition != "stopped" && gh.Pull().S("title") != "Changed title" {
				t.Fatal(got)
			}
			got = w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(got))
			if got.S("upstream", "repository") != "octo/other" || got.S("upstream", "url") != "https://github.test/octo/other/pull/1" {
				t.Fatal(got)
			}
		})
	}
}

func TestGitHubReaderStaysUntilSelectedAgainOrRemoved(t *testing.T) {
	t.Parallel()
	w, _ := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	path := w.RepoPath() + "/upstream"
	got := w.Want(200, "PUT", path, w.Owner, upstreamSetting())
	if got.S("upstream", "reader", "member") != "alice" {
		t.Fatal(got)
	}
	setting := upstreamSetting()
	setting["reader"] = nil
	got = w.Want(200, "PUT", path, w.Owner, setting)
	if got.S("upstream", "reader", "member") != "mira" || got.B("upstream", "reader", "chosen") {
		t.Fatal(got)
	}
	setting["reader"] = "alice"
	got = w.Want(200, "PUT", path, w.Owner, setting)
	if got.S("upstream", "reader", "member") != "alice" || !got.B("upstream", "reader", "chosen") {
		t.Fatal(got)
	}
	w.Want(200, "DELETE", "/members/alice/accounts/github", w.Owner, nil)
	got = w.OK(w.RepoPath(), w.Owner)
	if got.S("upstream", "reader", "member") != "mira" || got.B("upstream", "reader", "chosen") {
		t.Fatal(got)
	}
}

func TestGitHubDependabotCursorAndReadFailures(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	path := w.RepoPath() + "/upstream/dependency-alerts"
	endpoint := "/repos/octo/demo/dependabot/alerts"
	gh.Checks(endpoint+"?state=open&per_page=30", []any{})
	if got := w.OK(path, w.Mira); len(got.Items("items")) != 0 || !got.Null("next_cursor") {
		t.Fatal(got)
	}
	alert := func(id int, state string) map[string]any {
		return map[string]any{"number": id, "state": state, "created_at": "2026-10-20T08:00:00Z", "dependency": map[string]any{"package": map[string]string{"name": "pkg-1", "ecosystem": "npm"}, "manifest_path": "package-lock.json"},
			"security_vulnerability": map[string]any{"severity": "high", "first_patched_version": map[string]string{"identifier": "2.0.0"}}}
	}
	next := struct {
		Body any
		Link string
	}{[]any{alert(1, "open"), alert(3, "open")}, "<https://github.test/dependabot/alerts?after=cursor%2B1>; rel=\"next\""}
	gh.Checks(endpoint+"?state=open&per_page=2", next)
	gh.Checks(endpoint+"?state=open&per_page=2&after=cursor%2B1", []any{alert(5, "open")})
	first := w.OK(path+"?limit=2", w.Mira)
	if first.S("items", 0, "id") != "1" || first.S("items", 0, "patched_version") != "2.0.0" || first.S("items", 1, "id") != "3" {
		t.Fatal(first)
	}
	cursor := first.S("next_cursor")
	if cursor == "" {
		t.Fatal(first)
	}
	last := w.OK(path+"?limit=2&cursor="+cursor, w.Mira)
	if last.S("items", 0, "id") != "5" || !last.Null("next_cursor") {
		t.Fatal(last)
	}
	gh.Checks(endpoint+"?state=fixed&per_page=30", []any{alert(2, "fixed")})
	gh.Checks(endpoint+"?state=dismissed,auto_dismissed&per_page=30", []any{alert(4, "auto_dismissed"), alert(6, "dismissed")})
	if got := w.OK(path+"?state=resolved", w.Mira); got.S("items", 0, "state") != "resolved" {
		t.Fatal(got)
	}
	if got := w.OK(path+"?state=dismissed", w.Mira); got.S("items", 0, "state") != "dismissed" || got.S("items", 1, "id") != "6" {
		t.Fatal(got)
	}
	gh.Checks(endpoint+"/1?", alert(1, "open"))
	if got := w.OK(path+"/1", w.Mira); got.S("package") != "pkg-1" {
		t.Fatal(got)
	}
	next.Link = "<https://github.test/dependabot/alerts?page=2>; rel=\"next\""
	gh.Checks(endpoint+"?state=open&per_page=2", next)
	w.Want(503, "GET", path+"?limit=2", w.Mira, nil)
	status, out := w.Get(path+"/99", w.Mira)
	branviltest.WantError(t, status, out, 409, "upstream_refused", "read denied by upstream")
	key := branvil.NewSecrets(w.Vault, w.Data).Account("alice", "github")
	if err := w.Vault.Delete(key); err != nil {
		t.Fatal(err)
	}
	status, out = w.Get(path, w.Mira)
	branviltest.WantError(t, status, out, 409, "no_account", "selected reader's vault credential is missing")
}

func TestGitHubPublicationRecordsAfterClientCancellation(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.PushChange("feature", "f.txt", "x\n")
	p := w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	reached, release := gh.PauseCreate()
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body, err := json.Marshal(mergeInputFor(p))
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", w.URL+"/api/v1"+path+"/publish", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+w.Owner)
	ended := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if res != nil {
			res.Body.Close()
		}
		ended <- err
	}()
	select {
	case <-reached:
	case err := <-ended:
		t.Fatalf("publish ended before reaching GitHub: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("publish did not reach GitHub")
	}
	cancel()
	if err := <-ended; err == nil {
		t.Fatal("client did not cancel")
	}
	release()
	waitForLanding(t, w, func() bool { return w.OK(path, w.Owner).N("upstream", "number") == 1 })
	w.Restart()
	if got := w.OK(path, w.Owner); got.N("upstream", "number") != 1 || !got.Null("upstream", "error") {
		t.Fatal(got)
	}
}

func TestGitHubPublicationRewritesTicketAndPullReferences(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	issue := "https://github.test/octo/demo/issues/7"
	t1 := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]string{"title": "on GitHub", "upstream_issue": issue})
	t2 := w.Ticket("only here")
	w.PushChange("first", "a.txt", "a\n")
	first := w.OpenPull("first", []any{})
	w.Want(200, "POST", landPath(w, 1)+"/publish", w.Owner, mergeInputFor(first))
	w.Git("checkout", "-q", "main")
	w.PushChange("second", "b.txt", "b\n")
	source := fmt.Sprintf("Fixes #1 and #2, after !1 (not !9), like acme/demo#1 and octo/other#5.\n\n`#1` in code, [#2](https://example.test) as a link.\n\nSee %s, %s and %s.\n\nUse Vec<String> here.\n\nAfter #1 and !1.", t1.S("url"), t2.S("url"), first.S("url"))
	second := w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": "second", "title": "Internal", "public_text": map[string]string{"title": "Follow-up to #1", "body": source}}).At("pull")
	expected := fmt.Sprintf("Fixes #7 and `acme/demo#2`, after #1 (not !9), like #7 and octo/other#5.\n\n`#1` in code, [#2](https://example.test) as a link.\n\nSee %s, `acme/demo#2` and https://github.test/octo/demo/pull/1.\n\nUse Vec<String> here.\n\nAfter #7 and #1.", issue)
	preview := w.OK(landPath(w, 2)+"/publish", w.Owner)
	if preview.S("title") != "Follow-up to #7" || preview.S("body") != expected {
		t.Fatal(preview)
	}
	got := w.Want(200, "POST", landPath(w, 2)+"/publish", w.Owner, mergeInputFor(second))
	if got.N("upstream", "number") != 2 {
		t.Fatal(got)
	}
	w.Want(200, "PATCH", landPath(w, 1), w.Mira, map[string]any{"tickets": []any{map[string]any{"url": t1.S("url"), "closes": false}}})
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	if body := gh.Pull().S("body"); body != "body\n\nRefs #7" {
		t.Fatalf("public footer: %q", body)
	}
}

func TestGitHubPublicationUsesMovedTicketCurrentRepository(t *testing.T) {
	t.Parallel()
	w, _ := githubWorld(t)
	configureUpstream(w)
	w.Want(201, "POST", "/repos", w.Owner, map[string]string{"path": "acme/other"})
	w.Ticket("Moving")
	w.Want(200, "PUT", w.RepoPath()+"/tickets/1/repository", w.Mira, map[string]string{"repository": "acme/other"})
	w.PushChange("refers", "r.txt", "r\n")
	w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": "refers", "title": "Internal", "public_text": map[string]string{"title": "About #1", "body": "Fixes #1."}})
	preview := w.OK(landPath(w, 1)+"/publish", w.Owner)
	if preview.S("title") != "About `acme/other#1`" || preview.S("body") != "Fixes `acme/other#1`." {
		t.Fatal(preview)
	}
}

func TestGitHubMergeRecordsOnlyEvidenceForTheMergedHead(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"rebase", "host-only", "head-moved", "removed-upstream"} {
		t.Run(kind, func(t *testing.T) {
			w, gh := githubWorld(t)
			configureUpstream(w)
			w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
			w.PushChange("feature", "f.txt", "one\n")
			published := w.PushChange("feature", "g.txt", "two\n")
			p := w.OpenPull("feature", []any{})
			path := landPath(w, 1)
			w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
			if kind == "removed-upstream" {
				w.Want(200, "DELETE", w.RepoPath()+"/upstream", w.Owner, nil)
				later := w.PushChange("feature", "h.txt", "three\n")
				local := w.OK(path, w.Owner)
				got := w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(local))
				if got.S("head_sha") != later {
					t.Fatal(got)
				}
				w.Want(404, "GET", w.RepoPath()+"/branches/feature", w.Mira, nil)
				return
			}
			hostHead := published
			if kind == "host-only" {
				hostHead = gh.Commit("feature", "GitHub-only head", true)
			}
			if kind == "head-moved" {
				// Freeze the host's reported merge before the local head can be sent.
				gh.SetPull("head", map[string]string{"sha": published})
				gh.SetPull("merged", true)
				gh.SetPull("state", "closed")
				w.PushChange("feature", "h.txt", "three\n")
			}
			tree := gh.RepoGit("rev-parse", hostHead+"^{tree}")
			merged := gh.RepoGit("commit-tree", tree, "-p", "refs/heads/main", "-m", "rebased change")
			gh.SetPull("head", map[string]string{"sha": hostHead})
			gh.SetPull("merged", true)
			gh.SetPull("state", "closed")
			gh.SetPull("merge_commit_sha", merged)
			gh.RepoGit("update-ref", "refs/heads/main", merged)
			w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			got := w.OK(path, w.Mira)
			if !got.B("merged") || got.S("merge_sha") != merged || got.S("head_sha") != published {
				t.Fatal(got)
			}
			files := w.OK(path+"/files", w.Mira).Items("items")
			if len(files) != 2 || files[0].S("path") != "f.txt" || files[1].S("path") != "g.txt" {
				t.Fatal(files)
			}
			checks := w.OK(path+"/checks", w.Mira)
			if kind == "host-only" && !checks.Null("merge_checks") {
				t.Fatal(checks)
			}
			if kind != "host-only" && checks.S("merge_checks", "head_sha") != published {
				t.Fatal(checks)
			}
			if kind == "head-moved" {
				w.Want(200, "GET", w.RepoPath()+"/branches/feature", w.Mira, nil)
			}
		})
	}
}

func TestGitHubFeatureChildrenLandBeforeParentIsPublished(t *testing.T) {
	t.Parallel()
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			w, gh := githubWorld(t)
			configureUpstream(w)
			w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
			w.PushChange("feature", "f.txt", "one\n")
			w.OpenPull("feature", []any{})
			if auto {
				w.Want(200, "PATCH", landPath(w, 1), w.Owner, map[string]any{"draft": true})
			}
			childHead := w.PushChange("child", "g.txt", "two\n")
			w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": "child", "base": "feature", "title": "Child"})
			childPath := landPath(w, 2)
			if auto {
				repo := w.OK(w.RepoPath(), w.Owner)
				w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"auto_land": true, "revision": repo.N("revision")})
				waitForLanding(t, w, func() bool { return w.OK(childPath, w.Mira).B("merged") })
				if gh.Pull().N("number") != 0 {
					t.Fatal("child was published upstream")
				}
				w.Want(200, "PATCH", landPath(w, 1), w.Owner, map[string]any{"draft": false})
				waitForLanding(t, w, func() bool { return w.OK(landPath(w, 1), w.Mira).N("upstream", "number") == 1 })
			} else {
				child := w.OK(childPath, w.Owner)
				w.Want(409, "POST", childPath+"/publish", w.Owner, mergeInputFor(child))
				w.Want(200, "POST", childPath+"/merge", w.Owner, mergeInputFor(child))
				parent := w.OK(landPath(w, 1), w.Owner)
				w.Want(200, "POST", landPath(w, 1)+"/publish", w.Owner, mergeInputFor(parent))
			}
			if head := gh.RepoGit("rev-parse", "feature"); head != childHead {
				t.Fatalf("upstream feature tip %s, want %s", head, childHead)
			}
		})
	}
}

func TestGitHubAutolandNotifiesOnlyOnceForReadyHead(t *testing.T) {
	t.Parallel()
	for lang, want := range map[string]string{
		"en": "PR feature (acme/demo !1) is ready to merge on GitHub.",
		"ja": "「PR feature」（acme/demo !1）はマージできる状態になりました。GitHub でマージしてください。",
	} {
		t.Run(lang, func(t *testing.T) {
			w, gh := githubWorld(t)
			w.Want(200, "PUT", "/admin/language", w.Owner, map[string]any{"language": lang, "initialize": false})
			if got := w.OK("/admin/language", w.Owner).S("language"); got != lang {
				t.Fatal(got)
			}
			configureUpstream(w)
			w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
			w.PushChange("feature", "f.txt", "one\n")
			pull := w.OpenPull("feature", []any{})
			want += "\n" + pull.S("url") + "\nhttps://github.test/octo/demo/pull/1"
			path := landPath(w, 1)
			w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "Feature", "body": "[Hub](/api/v1/workspaces)"}})
			var notices atomic.Int32
			webhook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				var msg struct{ Text string }
				if json.NewDecoder(r.Body).Decode(&msg) != nil || msg.Text != want {
					t.Errorf("got %q, want %q", msg.Text, want)
				}
				notices.Add(1)
				out.WriteHeader(204)
			}))
			defer webhook.Close()
			w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]string{"url": webhook.URL})
			repo := w.OK(w.RepoPath(), w.Owner)
			w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"auto_land": true, "revision": repo.N("revision")})
			if got := w.OK(path, w.Mira); got.S("landing", "next") != "conditions" {
				t.Fatal(got)
			}
			w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "Feature", "body": "Public details"}})
			waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("landing", "notified_at") })
			p := w.OK(path, w.Mira)
			if !p.B("upstream", "auto") || gh.Pull().S("user", "login") != "mira-bot" || p.S("landing", "next") != "owner_merge_host" || notices.Load() != 1 {
				t.Fatal(p)
			}
			for range 2 {
				w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			}
			if notices.Load() != 1 {
				t.Fatalf("sent %d notifications", notices.Load())
			}
		})
	}
}

func TestGitHubCreationRetryKeepsEvidenceAndStopsAfterClose(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint(closed), func(t *testing.T) {
			w, gh := githubWorld(t)
			configureUpstream(w)
			w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
			head := w.PushChange("feature", "f.txt", "x\n")
			p := w.OpenPull("feature", []any{})
			path := landPath(w, 1)
			gh.RefuseCreation(true)
			w.Want(503, "POST", path+"/publish", w.Owner, mergeInputFor(p))
			w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			if gh.Creates() < 2 {
				t.Fatal("open pull was not retried")
			}
			if closed {
				w.Want(200, "POST", path+"/close", w.Owner, nil)
			}
			// The retry must use the pushed head's original publication snapshot.
			gh.Commit("main", "another merge", true)
			gh.RefuseCreation(false)
			before := gh.Creates()
			w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			if closed {
				w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
				if gh.Creates() != before {
					t.Fatal("poll attempted to open a closed pull")
				}
				return
			}
			if actual := w.OK(path, w.Mira); actual.N("upstream", "number") != 1 {
				t.Fatal(actual)
			}
			merged := gh.RepoGit("commit-tree", gh.RepoGit("rev-parse", head+"^{tree}"), "-p", "refs/heads/main", "-m", "squashed")
			gh.SetPull("merge_commit_sha", merged)
			gh.SetPull("merged", true)
			gh.SetPull("state", "closed")
			gh.RepoGit("update-ref", "refs/heads/main", merged)
			w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
			checks := w.OK(path+"/checks", w.Mira)
			if checks.S("merge_checks", "base_sha") != p.S("base_sha") {
				t.Fatal(checks)
			}
		})
	}
}

func TestGitHubPublicationBlocksHubURLAfterTargetDeletion(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	ticket := w.Ticket("public target")
	w.PushChange("feature", "f.txt", "one\n")
	p := w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "Feature", "body": "See " + ticket.S("url")}})
	if preview := w.OK(path+"/publish", w.Mira); preview.S("body") != "See `acme/demo#1`" {
		t.Fatal(preview)
	}
	w.Want(204, "DELETE", w.RepoPath()+"/tickets/1", w.Owner, nil)
	status, out := w.Post(path+"/publish", w.Owner, mergeInputFor(p))
	branviltest.WantError(t, status, out, 400, "public_text_hub_links", "deleted ticket URL is still a Hub URL")
	if gh.Creates() != 0 {
		t.Fatal("the broken Hub link reached GitHub")
	}
}

type unavailableUpstreamVault struct {
	branvil.Vault
	unreadable string
}

func (v unavailableUpstreamVault) Get(key string) (string, bool, error) {
	if key == v.unreadable || strings.HasPrefix(key, "webhook_") {
		return "", false, fmt.Errorf("fixture vault read failure")
	}
	return v.Vault.Get(key)
}
func (v unavailableUpstreamVault) Set(string, string) error {
	return fmt.Errorf("fixture vault write failure")
}

func TestGitHubVaultFailureIsReportedAtTheAPI(t *testing.T) {
	t.Parallel()
	w, _ := githubWorld(t)
	configureUpstream(w)
	key := branvil.NewSecrets(w.Vault, w.Data).Account("alice", "github")
	w.Stop()
	w.Server = branviltest.Start(t, w.Data, unavailableUpstreamVault{w.Vault, key})
	hook := "/admin/webhook"
	if got := w.OK(hook, w.Owner); !strings.Contains(got.S("problem"), "fixture vault read failure") {
		t.Error(got)
	}
	target := "https://example.invalid/private-hook"
	if got := w.Want(503, "PUT", hook, w.Owner, map[string]string{"url": target}); !strings.Contains(got.S("error", "message"), "fixture vault write failure") || strings.Contains(got.String(), target) {
		t.Error(got)
	}
	status, out := w.Call("PUT", w.RepoPath()+"/upstream", w.Owner, upstreamSetting())
	branviltest.WantError(t, status, out, 409, "no_account", "unreadable credential")
	if !strings.Contains(fmt.Sprint(out), "fixture vault read failure") {
		t.Error(out)
	}
	if got := w.Want(503, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter}); !strings.Contains(got.String(), "fixture vault write failure") {
		t.Error(got)
	}
	if m := w.OK("/members/mira", w.Owner); len(m.Items("accounts")) != 0 {
		t.Fatal(m)
	}
}

func TestGitHubPollFinishesAnInFlightPublicationBeforeShutdown(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.PushChange("feature", "f.txt", "x\n")
	p := w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	gh.RefuseCreation(true)
	w.Want(503, "POST", path+"/publish", w.Owner, mergeInputFor(p))
	reached, release := gh.PauseCreate()
	defer release()
	gh.RefuseCreation(false)
	finished := make(chan struct{})
	go func() {
		req, err := http.NewRequest("POST", w.URL+"/api/v1"+w.RepoPath()+"/upstream/refresh", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+w.Owner)
			if out, err := http.DefaultClient.Do(req); err == nil {
				out.Body.Close()
			}
		}
		close(finished)
	}()
	select {
	case <-reached:
	case <-finished:
		t.Fatal("refresh ended before the upstream responded")
	case <-time.After(10 * time.Second):
		t.Fatal("refresh did not reach GitHub")
	}
	stopped := make(chan struct{})
	go func() { w.Stop(); close(stopped) }()
	release()
	<-stopped
	<-finished
	w.Restart()
	if got := w.OK(path, w.Owner); got.N("upstream", "number") != 1 {
		t.Fatal(got)
	}
}

func TestGitHubCheckHistoryKeepsRerunsAndPreviousHeads(t *testing.T) {
	t.Parallel()
	gh := branviltest.NewGitHub(t)
	w := branviltest.NewWorld(t, func(data string) {
		gh.Configure(data)
		path := branvil.Layout(data).ConfigFile()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		raw = []byte(strings.Replace(string(raw), "[upstream]", "[upstream]\nchecks_registration_secs=0", 1))
		if err = os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	head := w.PushChange("feature", "f.txt", "one\n")
	p := w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
	checkPath := "/repos/octo/demo/commits/" + head + "/check-runs?"
	refresh := func() { w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil) }
	check := func(id int, status, conclusion, stamp string) map[string]any {
		return map[string]any{"id": id, "name": "clippy-macos", "status": status, "conclusion": conclusion, "completed_at": stamp}
	}
	canceled := check(41, "completed", "cancelled", "2026-10-15T08:11:54Z")
	passed := check(42, "completed", "success", "2026-10-15T08:17:00Z")
	running := check(44, "queued", "", "")
	gh.Checks(checkPath, []any{canceled})
	refresh()
	if current := w.OK(path, w.Mira); !current.Null("upstream", "checks_passed_at") {
		t.Fatal(current)
	}
	gh.Checks(checkPath, []any{passed})
	gh.Checks(checkPath+"all", []any{canceled, passed, running})
	refresh()
	if current := w.OK(path, w.Mira); current.S("upstream", "checks_passed_at") != "2026-10-15T08:17:00+00:00" {
		t.Fatal(current)
	}
	if current := w.OK(path+"/checks", w.Mira); len(current.Items("checks")) != 1 || current.S("checks", 0, "conclusion") != "success" {
		t.Fatal(current)
	}
	newHead := w.PushChange("feature", "f.txt", "two\n")
	refresh()
	if current := w.OK(path, w.Mira); current.S("upstream", "pushed") != newHead || len(current.Items("upstream", "checks")) != 3 {
		t.Fatal(current)
	}
	gh.Checks(checkPath+"all", []any{canceled, passed, check(44, "completed", "failure", "2026-10-15T08:23:00Z")})
	refresh()
	if current := w.OK(path, w.Mira); current.S("upstream", "checks", 2, "conclusion") != "failure" {
		t.Fatal(current)
	}
}

func TestGitHubAccountChangesKeepVaultAndMemberRecordTogether(t *testing.T) {
	t.Parallel()
	w, _ := githubWorld(t)
	path := "/members/mira/accounts/github"
	for range 3 {
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.Want(200, "PUT", path, w.Owner, map[string]string{"token": fixtureWriter})
		}()
		w.Want(200, "DELETE", path, w.Owner, nil)
		<-done
		key := branvil.NewSecrets(w.Vault, w.Data).Account("mira", "github")
		_, kept, err := w.Vault.Get(key)
		if err != nil || kept != (len(w.OK("/members/mira", w.Owner).Items("accounts")) == 1) {
			t.Fatal("vault and account record diverged")
		}
	}
}

func TestGitHubCommitAuthorsUseConfiguredAccountAndLocalMember(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	gh.Account(fixtureWriter, "Example-app[bot]")
	gh.Account(fixtureReader, "ExampleLogin")
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.Want(200, "PUT", "/members/alice/accounts/github", w.Owner, map[string]string{"token": fixtureReader})
	for _, fixture := range []struct{ email, member string }{
		{"123+example-app[bot]@users.noreply.github.com", "mira"},
		{"EXAMPLELOGIN@USERS.NOREPLY.GITHUB.COM", "alice"},
		{"alice@guildbotics.local", "alice"},
		{"bad+examplelogin@users.noreply.github.com", ""},
		{"examplelogin@users.noreply.github.com.example.invalid", ""},
	} {
		w.Git("commit", "--allow-empty", "-m", "fixture", "--author=Example <"+fixture.email+">")
		w.PushTo(branviltest.Repo, "+HEAD:refs/heads/identities")
		sha := w.Git("rev-parse", "HEAD")
		if got := w.OK(w.RepoPath()+"/commits/"+sha, w.Owner).S("author_member"); got != fixture.member {
			t.Errorf("%s: %q", fixture.email, got)
		}
	}
}

func TestGitHubConnection(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	w := branviltest.NewWorld(t, func(data string) {
		if err := os.WriteFile(branvil.Layout(data).ConfigFile(), fmt.Appendf(nil, "[upstream.github]\napi_url=%q\n", server.URL), 0600); err != nil {
			t.Fatal(err)
		}
	})
	got := w.Want(503, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	if !strings.Contains(got.String(), "connection refused") || strings.Contains(got.String(), fixtureWriter) {
		t.Error(got)
	}
}

func TestGitHubPublicationNeedsAccountAndActions(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.PushChange("feature", "f.txt", "x\n")
	pull := w.OpenPull("feature", nil)
	path := landPath(w, 1)
	status, out := w.Call("POST", path+"/publish", w.Owner, mergeInputFor(pull))
	branviltest.WantError(t, status, out, 409, "no_account", "missing author account")
	if !strings.Contains(fmt.Sprint(out), "mira") {
		t.Error(out)
	}
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	gh.Checks("workflow_runs", http.StatusForbidden)
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(pull))
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	if reason := w.OK(path, w.Owner).S("upstream", "error"); !strings.Contains(reason, "Actions") {
		t.Errorf("checks: %q", reason)
	}
}

func TestGitHubSyncClosesFromEitherSideAndReopensFromGuildBotics(t *testing.T) {
	t.Parallel()
	w, gh, path := publishedFeature(t)
	check := func(state string) {
		t.Helper()
		refreshGitHub(w)
		if p := w.OK(path, w.Owner); p.S("state") != state || p.S("upstream", "state") != state || gh.Pull().S("state") != state {
			t.Fatalf("want %s, states=%s/%s/%s", state, p.S("state"), p.S("upstream", "state"), gh.Pull().S("state"))
		}
	}
	for _, local := range []bool{false, true} {
		if local {
			w.Want(200, "POST", path+"/close", w.Owner, nil)
		} else {
			gh.SetPull("state", "closed")
		}
		check("closed")
		// Polling stops once both sides are closed.
		reopened := w.Want(200, "POST", path+"/reopen", w.Owner, nil)
		if got := reopened.S("landing", "next"); got != "host_closed" {
			t.Errorf("before the upstream reopens: %s", got)
		}
		check("open")
	}
}

func TestGitHubPublicationDoesNotAdoptAnotherAuthorsPull(t *testing.T) {
	t.Parallel()
	w, gh := githubAutoland(t, nil)
	path := openAutolandPull(w, "feature")
	gh.RepoGit("fetch", w.Work, "feature:refs/heads/feature")
	gh.OpenPull("feature", "other-author")
	w.Want(503, "POST", path+"/publish", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	refreshGitHub(w)
	if p := w.OK(path, w.Mira); !p.Null("upstream", "number") || p.Null("upstream", "error") {
		t.Fatal(p.At("upstream"))
	}
}

func TestGitHubDefaultBranchRefusesLocalMergeAndPush(t *testing.T) {
	t.Parallel()
	w, _ := githubAutoland(t, nil)
	path := openAutolandPull(w, "feature")
	p := w.OK(path, w.Owner)
	status, out := w.Post(path+"/merge", w.Owner, mergeInputFor(p))
	branviltest.WantError(t, status, out, 409, "not_mergeable", "local merge")
	msg, err := branviltest.GitHTTP(t, w.Work, "alice", w.FixtureToken("alice", "push"), "push", w.URL+"/git/"+branviltest.Repo+".git", "HEAD:main")
	if err == nil || !strings.Contains(msg, "follows the upstream") {
		t.Fatalf("direct push: %v %s", err, msg)
	}
	if w.OK(path, w.Owner).S("base_sha") != p.S("base_sha") {
		t.Fatal("default branch moved")
	}
}

func TestGitHubRejectedAppKeyKeepsExistingAccount(t *testing.T) {
	t.Parallel()
	w, gh := githubAutoland(t, nil)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	app := map[string]string{"app_id": "42", "installation_id": "7", "private_key": string(pem.EncodeToMemory(block))}
	path := "/members/mira/accounts/github"
	status, out := w.Call("PUT", path, w.Owner, map[string]any{"app": app})
	if status != 400 || strings.Contains(fmt.Sprint(out), "PRIVATE KEY") {
		t.Fatalf("unsafe rejection or unexpected status %d", status)
	}

	feature := openAutolandPull(w, "preserved")
	w.Want(200, "POST", feature+"/publish", w.Owner, mergeInputFor(w.OK(feature, w.Owner)))
	if gh.Pull().S("user", "login") != "mira-bot" {
		t.Fatal("original token no longer usable")
	}
}

func TestGitHubUpstreamRetriesAfterStartup(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh.App(&key.PublicKey, false)
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	app := map[string]string{"app_id": "42", "installation_id": "7", "private_key": string(pem.EncodeToMemory(block))}
	w.Want(200, "PUT", "/members/alice/accounts/github", w.Owner, map[string]any{"app": app})
	w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, upstreamSetting())
	tip := w.Git("rev-parse", "main")
	w.Stop()

	var calls atomic.Int32
	var offline atomic.Bool
	offline.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		// Keep idle connections out of the virtual clock.
		out.Header().Set("Connection", "close")
		calls.Add(1)
		if offline.Load() {
			out.WriteHeader(http.StatusServiceUnavailable)
		} else if r.URL.Path == "/app/installations/7/access_tokens" {
			out.WriteHeader(http.StatusCreated)
			fmt.Fprint(out, `{"token":"fixture","expires_at":"2000-01-01T01:00:00Z"}`)
		} else {
			fmt.Fprintf(out, `{"object":{"sha":%q}}`, tip)
		}
	}))
	defer server.Close()
	cfg := w.Service.Config
	cfg.Upstream.GitHub.APIURL = server.URL
	cfg.Upstream.PollIdleSecs = 12
	synctest.Test(t, func(t *testing.T) {
		svc, err := branvil.Open(t.Context(), cfg, w.Vault, w.URL, branviltest.GitPath(t))
		if err != nil {
			t.Fatal(err)
		}
		defer svc.Close()
		svc.SetHost(branviltest.Host{})
		handler := svc.Handler()
		check := func(delay time.Duration, want int32, recovered bool) {
			t.Helper()
			time.Sleep(delay)
			synctest.Wait()
			req := httptest.NewRequest("GET", w.URL+branvil.APIPrefix+w.RepoPath(), nil)
			req.Header.Set("Authorization", "Bearer "+w.Owner)
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			var repo branviltest.J
			if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &repo.V) != nil {
				t.Fatal(out.Code, out.Body.String())
			}
			f := repo.At("upstream", "following")
			if calls.Load() != want || f.Null("error") != recovered || recovered && f.S("tip") != tip {
				t.Fatalf("at %v: calls=%d want %d, following=%v", time.Now(), calls.Load(), want, f)
			}
		}
		check(0, 1, false)
		check(5*time.Second, 2, false)
		check(9*time.Second, 2, false)
		check(time.Second, 3, false)
		offline.Store(false)
		check(11*time.Second, 3, false)
		check(time.Second, 5, true) // Installation token and branch tip.
		offline.Store(true)
		check(11*time.Second, 5, true)
		check(time.Second, 6, false)
		offline.Store(false)
		check(5*time.Second, 7, true)
	})
}

func TestMergedPublicationReportsStoppedFollowing(t *testing.T) {
	t.Parallel()
	w, gh, path := publishedFeature(t)
	head := gh.RepoGit("rev-parse", "feature")
	gh.SetPull("state", "closed")
	gh.SetPull("merged", true)
	gh.SetPull("merge_commit_sha", head)
	gh.Commit("main", "rewritten", false)
	refreshGitHub(w)
	if got := w.OK(path, w.Owner); got.S("landing", "next") != "owner_fix_following" || got.B("merged") {
		t.Fatalf("landing: %v", got.At("landing"))
	}
}
