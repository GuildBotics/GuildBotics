package branvil_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func githubAutoland(t *testing.T, config func(string)) (*branviltest.World, *branviltest.GitHub) {
	t.Helper()
	gh := branviltest.NewGitHub(t)
	w := branviltest.NewWorld(t, func(data string) {
		gh.Configure(data)
		if config != nil {
			config(data)
		}
	})
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	configureUpstream(w)
	setAuthorGitHubAccount(w)
	return w, gh
}

func setAuthorGitHubAccount(w *branviltest.World) {
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
}

func setRepoAutoland(w *branviltest.World, path string, on bool) {
	repo := w.OK(path, w.Owner)
	w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": repo.N("revision"), "auto_land": on})
}

func refreshGitHub(w *branviltest.World) {
	w.Want(200, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
}

func openAutolandPull(w *branviltest.World, branch string) string {
	w.Git("checkout", "-q", "main")
	w.PushChange(branch, branch+".txt", "one\n")
	p := w.OpenPull(branch, []any{})
	return landPath(w, int(p.N("number")))
}

func waitForGitHubPull(t *testing.T, w *branviltest.World, path string) {
	t.Helper()
	waitForLanding(t, w, func() bool { return w.OK(path, w.Mira).N("upstream", "number") != 0 })
}

func setGitHubWebhook(w *branviltest.World, hook *httptest.Server) {
	w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]string{"url": hook.URL})
}

func notifyLanding(w *branviltest.World, path string) {
	w.Want(201, "POST", path+"/comments", w.Rowan, map[string]any{"body": "Checking again", "meta": map[string]string{"kind": "notice"}})
}

func TestGitHubAutolandLeavesAnUnownedBranchForTheOwner(t *testing.T) {
	t.Parallel()
	w, gh := githubAutoland(t, nil)
	old := gh.RepoGit("rev-parse", "main")
	theirs := gh.Commit("main", "someone's work", true)
	gh.RepoGit("update-ref", "refs/heads/feature", theirs)
	gh.RepoGit("update-ref", "refs/heads/main", old)
	setRepoAutoland(w, w.RepoPath(), true)
	path := openAutolandPull(w, "feature")
	waitForLanding(t, w, func() bool { return w.OK(path, w.Mira).S("upstream", "stopped") != "" })
	ours := w.PushChange("feature", "feature.txt", "two\n")
	refreshGitHub(w)
	p := w.OK(path, w.Mira)
	if !p.B("upstream", "auto") || p.S("landing", "next") != "owner_publish" || gh.Creates() != 0 || gh.RepoGit("rev-parse", "feature") != theirs {
		t.Fatal(p)
	}
	if got := ownerPulls(w)[branviltest.Repo]; got != 1 {
		t.Errorf("a publication left to the owner counts %v", got)
	}
	gh.Checks("mergeable_state", "blocked")
	manual := w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
	if manual.B("upstream", "auto") || manual.S("landing", "next") != "host_checks" || gh.Creates() != 1 || gh.RepoGit("rev-parse", "feature") != ours {
		t.Fatal(manual)
	}
	check := func(next string, count float64) {
		t.Helper()
		refreshGitHub(w)
		if p := w.OK(path, w.Mira); p.S("landing", "next") != next {
			t.Fatal(p)
		}
		if got := ownerPulls(w)[branviltest.Repo]; got != count {
			t.Errorf("%s counts %v, want %v", next, got, count)
		}
	}
	check("host_checks", 0)
	gh.SetPull("mergeable_state", "clean")
	check("owner_merge_host", 1)
}

func TestGitHubAutolandRetriesFailedNoticeAndSkipsManualPublication(t *testing.T) {
	t.Parallel()
	w, _ := githubAutoland(t, nil)
	var status, calls atomic.Int32
	status.Store(500)
	hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		out.WriteHeader(int(status.Load()))
	}))
	defer hook.Close()
	setGitHubWebhook(w, hook)
	setRepoAutoland(w, w.RepoPath(), true)
	path := openAutolandPull(w, "feature")
	// A failed webhook delivery records a problem without emitting a pull event.
	waitForGitHubPull(t, w, path)
	for !strings.Contains(w.OK("/admin/webhook", w.Owner).S("problem"), "500") {
		time.Sleep(10 * time.Millisecond)
	}
	if p := w.OK(path, w.Mira); !p.Null("landing", "notified_at") {
		t.Fatal(p)
	}
	status.Store(200)
	notifyLanding(w, path)
	waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("landing", "notified_at") })
	if calls.Load() < 2 || !w.OK("/admin/webhook", w.Owner).Null("problem") {
		t.Fatal("the failed notice was not retried successfully")
	}
	if got := shownNotices(w, "acme"); len(got) != 1 || got[0].S("kind") != "merge_ready" || got[0].S("url") != w.OK(path, w.Mira).S("url") || got[0].S("body") != w.OK(path, w.Mira).S("upstream", "url") {
		t.Fatalf("a retried notice is shown as %v", got)
	}
	sent := calls.Load()
	w.Want(200, "POST", path+"/close", w.Owner, nil)
	setRepoAutoland(w, w.RepoPath(), false)
	path = openAutolandPull(w, "manual")
	p := w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	setRepoAutoland(w, w.RepoPath(), true)
	later := openAutolandPull(w, "later")
	waitForLanding(t, w, func() bool { return !w.OK(later, w.Mira).Null("landing", "notified_at") })
	if p.B("upstream", "auto") || calls.Load() != sent+1 || !w.OK(path, w.Owner).Null("landing", "notified_at") {
		t.Fatal(p)
	}
}

func TestGitHubAutolandNoticesUseCurrentDestination(t *testing.T) {
	t.Parallel()
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			w, gh := githubAutoland(t, nil)
			gh.SeedRepository(w, "octo/other")
			var accepting atomic.Bool
			var delivered atomic.Int32
			hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
				if !accepting.Load() {
					out.WriteHeader(500)
					return
				}
				delivered.Add(1)
			}))
			defer hook.Close()
			setGitHubWebhook(w, hook)
			setRepoAutoland(w, w.RepoPath(), true)
			path := openAutolandPull(w, "feature")
			waitForGitHubPull(t, w, path)
			refreshGitHub(w)
			if p := w.OK(path, w.Mira); !p.B("upstream", "auto") || !p.Null("landing", "notified_at") {
				t.Fatal(p)
			}
			if change {
				w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, map[string]string{"provider": "github", "repository": "octo/other"})
			}
			accepting.Store(true)
			notifyLanding(w, path)
			if !change {
				waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("landing", "notified_at") })
				if delivered.Load() != 1 {
					t.Errorf("received %d notices", delivered.Load())
				}
				return
			}
			later := openAutolandPull(w, "later")
			waitForLanding(t, w, func() bool { return !w.OK(later, w.Mira).Null("landing", "notified_at") })
			p := w.OK(path, w.Mira)
			if p.S("landing", "next") != "owner_publish" || p.S("upstream", "repository") != "octo/demo" || !p.Null("landing", "notified_at") || gh.Creates() != 2 || delivered.Load() != 1 {
				t.Fatal(p)
			}
			manual := w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
			refreshGitHub(w)
			if delivered.Load() != 1 || manual.B("upstream", "auto") || manual.S("upstream", "repository") != "octo/other" || gh.Creates() != 3 {
				t.Fatal(manual)
			}
		})
	}
}

func TestGitHubAutolandRecordsMissingCredentialUntilManualRepair(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			w, gh := githubAutoland(t, nil)
			gh.SeedRepository(w, "octo/other")
			path := openAutolandPull(w, "feature")
			key := branvil.NewSecrets(w.Vault, w.Data).Account("mira", "github")
			if err := w.Vault.Delete(key); err != nil {
				t.Fatal(err)
			}
			setRepoAutoland(w, w.RepoPath(), true)
			waitForLanding(t, w, func() bool { return w.OK(path, w.Mira).S("landing", "next") == "owner_fix_auto" })
			p := w.OK(path, w.Mira)
			detail := p.S("landing", "next_detail")
			if !strings.Contains(detail, "no_account") || p.S("landing", "error") != detail {
				t.Fatal(p)
			}
			w.Stop()
			rows := branviltest.Records(t, branvil.Layout(w.Data).DB(), store.Landing)
			if len(rows) != 1 || (branviltest.J{V: rows[0]}).S("error") != detail {
				t.Fatal(rows)
			}
			w.Restart()
			if got := w.OK(path, w.Mira).S("landing", "next_detail"); got != detail {
				t.Errorf("after restart = %q", got)
			}
			setAuthorGitHubAccount(w)
			if change {
				w.Want(200, "PUT", w.RepoPath()+"/upstream", w.Owner, map[string]string{"provider": "github", "repository": "octo/other"})
				waitForGitHubPull(t, w, path)
				if p := w.OK(path, w.Mira); !p.B("upstream", "auto") || p.S("upstream", "repository") != "octo/other" {
					t.Fatal(p)
				}
			} else {
				w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
			}
			refreshGitHub(w)
			if p := w.OK(path, w.Mira); p.S("landing", "next") != "owner_merge_host" || !p.Null("landing", "error") || !p.Null("upstream", "error") {
				t.Fatal(p)
			}
		})
	}
}

func TestGitHubAutolandPublishesAllThreeReadyPulls(t *testing.T) {
	w, gh := githubAutoland(t, nil)
	var paths []string
	for n := 1; n <= 3; n++ {
		paths = append(paths, openAutolandPull(w, fmt.Sprintf("feature%d", n)))
	}
	setRepoAutoland(w, w.RepoPath(), true)
	for _, path := range paths {
		waitForGitHubPull(t, w, path)
		p := w.OK(path, w.Mira)
		if !p.B("upstream", "auto") || p.B("merged") || len(p.Items("landing", "blockers")) != 0 {
			t.Fatal(p)
		}
	}
	if gh.Creates() != 3 {
		t.Errorf("GitHub create count = %d", gh.Creates())
	}
	remote := w.URL + "/git/" + branviltest.Repo + ".git"
	if refs, err := branviltest.GitHTTP(t, w.Work, "mira", w.Mira, "ls-remote", remote, "refs/branvil/gate/*", "refs/branvil/failed-gate/*"); err != nil || refs != "" {
		t.Fatalf("remote gate refs = %q, err = %v", refs, err)
	}
}

func appendBranvilTestConfig(t *testing.T, data, addition string) {
	t.Helper()
	f, err := os.OpenFile(branvil.Layout(data).ConfigFile(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString(addition); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubRegistrationDeadlineRefreshesChecksWithoutGrantingMerge(t *testing.T) {
	t.Parallel()
	w, gh := githubAutoland(t, func(data string) {
		// The polling interval is one hour. Put a five-second registration window
		// in the upstream section, before its GitHub subsection.
		path := branvil.Layout(data).ConfigFile()
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		updated := strings.Replace(string(original), "[upstream]\n", "[upstream]\nchecks_registration_secs=5\n", 1)
		if err = os.WriteFile(path, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	gh.Checks("mergeable_state", "blocked")
	var notices atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		notices.Add(1)
		out.WriteHeader(200)
	}))
	defer hook.Close()
	setGitHubWebhook(w, hook)
	setRepoAutoland(w, w.RepoPath(), true)
	path := openAutolandPull(w, "feature")
	waitForGitHubPull(t, w, path)
	if v := w.OK(path+"/checks", w.Mira); v.S("checks", 0, "name") != "github" {
		t.Fatal(v)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !w.OK(path+"/checks", w.Mira).Null("checks", 0) {
		if time.Now().After(deadline) {
			t.Fatal("GitHub registration row outlived its deadline")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if p := w.OK(path, w.Mira); p.S("landing", "next") != "host_checks" || !p.Null("landing", "notified_at") || notices.Load() != 0 {
		t.Fatal(p)
	}
}

func TestGitHubAutolandRequiresCurrentHostVerdictAndAnsweredStatements(t *testing.T) {
	t.Parallel()
	for _, statement := range []bool{false, true} {
		t.Run(fmt.Sprint(statement), func(t *testing.T) {
			w, gh := githubAutoland(t, nil)
			var calls atomic.Int32
			hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				out.WriteHeader(200)
			}))
			defer hook.Close()
			setGitHubWebhook(w, hook)
			setRepoAutoland(w, w.RepoPath(), true)
			gh.Checks("mergeable_state", "blocked")
			path := openAutolandPull(w, "feature")
			waitForGitHubPull(t, w, path)
			if statement {
				w.Want(201, "POST", path+"/comments", w.Owner, map[string]string{"body": "Please also cover the empty case."})
				gh.SetPull("mergeable_state", "clean")
				refreshGitHub(w)
				if p := w.OK(path, w.Mira); p.S("landing", "next") != "conditions" || p.Null("unanswered", 0) || calls.Load() != 0 {
					t.Fatal(p)
				}
				w.Want(201, "POST", path+"/comments", w.Mira, map[string]string{"body": "Covered."})
			} else {
				check := func(id int, status, conclusion string) map[string]any {
					return map[string]any{"id": id, "name": "required", "status": status, "conclusion": conclusion}
				}
				gh.Checks("check_runs", []any{check(70, "completed", "success")})
				gh.Checks("check_suites", []any{map[string]any{"id": 1, "status": "completed", "latest_check_runs_count": 1}, map[string]any{"id": 9, "status": "queued", "latest_check_runs_count": 0}})
				refreshGitHub(w)
				if p := w.OK(path, w.Mira); p.S("landing", "next") != "host_checks" || calls.Load() != 0 {
					t.Fatal(p)
				}
				gh.Checks("pull_read_status", 503)
				refreshGitHub(w)
				if p := w.OK(path, w.Mira); p.S("landing", "next") != "host_checks" || p.S("upstream", "error") == "" || calls.Load() != 0 {
					t.Fatal(p)
				}
				gh.Checks("pull_read_status", nil)
				gh.Checks("workflow_runs", []any{map[string]any{"id": 3, "status": "pending"}})
				refreshGitHub(w)
				if p := w.OK(path, w.Mira); p.S("landing", "next") != "host_checks" || calls.Load() != 0 {
					t.Fatal(p)
				}
				gh.Checks("workflow_runs", []any{})
				gh.Checks("check_runs", []any{check(75, "completed", "failure")})
				refreshGitHub(w)
				waitForLanding(t, w, func() bool {
					p := w.OK(path, w.Mira)
					return p.S("landing", "next") == "conditions" && !p.Null("unanswered", 0)
				})
				if calls.Load() != 0 {
					t.Fatal("sent while host checks failed")
				}
				w.Want(201, "POST", path+"/comments", w.Mira, map[string]string{"body": "Rerun requested."})
				gh.Checks("check_runs", []any{check(76, "completed", "success")})
				gh.SetPull("mergeable_state", "clean")
				refreshGitHub(w)
			}
			waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("landing", "notified_at") })
			if calls.Load() != 1 {
				t.Errorf("received %d notices", calls.Load())
			}
			if statement {
				return
			}
			old := w.OK(path, w.Mira).S("head_sha")
			gh.Checks("pull_read_status", 503)
			refreshGitHub(w)
			if p := w.OK(path, w.Mira); p.S("landing", "next") != "host_checks" || p.S("upstream", "error") == "" {
				t.Fatal(p)
			}
			gh.Checks("pull_read_status", nil)
			gh.SetPull("reported_sha", old)
			head := w.PushChange("feature", "feature.txt", "two\n")
			refreshGitHub(w)
			if p := w.OK(path, w.Mira); p.S("upstream", "pushed") != head || p.S("landing", "next") != "host_checks" || !p.Null("landing", "notified_at") || calls.Load() != 1 {
				t.Fatal(p)
			}
			gh.SetPull("reported_sha", "")
			refreshGitHub(w)
			waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("landing", "notified_at") })
			if calls.Load() != 2 {
				t.Errorf("received %d notices across two heads", calls.Load())
			}
			// Ready again with the same head, it is told of again.
			w.Want(200, "POST", path+"/close", w.Owner, map[string]any{})
			w.Want(200, "POST", path+"/reopen", w.Owner, map[string]any{})
			refreshGitHub(w)
			waitForLanding(t, w, func() bool { return !w.OK(path, w.Mira).Null("landing", "notified_at") })
			if shown := shownNotices(w, "acme"); calls.Load() != 3 || len(shown) != 3 {
				t.Errorf("received %d notices after reopening, shown %v", calls.Load(), shown)
			}
		})
	}
}

func TestGitHubNoticeFinishesBeforeChangingItsSettings(t *testing.T) {
	t.Parallel()
	for _, destination := range []bool{false, true} {
		t.Run(fmt.Sprint(destination), func(t *testing.T) {
			w, gh := githubAutoland(t, nil)
			gh.SeedRepository(w, "octo/other")
			received, release := make(chan struct{}, 1), make(chan struct{})
			hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				select {
				case received <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-r.Context().Done():
				}
				out.WriteHeader(200)
			}))
			defer hook.Close()
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			setGitHubWebhook(w, hook)
			setRepoAutoland(w, w.RepoPath(), true)
			path := openAutolandPull(w, "feature")
			select {
			case <-received:
			case <-time.After(8 * time.Second):
				t.Fatal("webhook did not receive publication")
			}
			method, url := http.MethodPatch, w.RepoPath()
			var body any = map[string]any{"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "auto_land": false}
			if destination {
				method, url, body = http.MethodPut, url+"/upstream", map[string]string{"provider": "github", "repository": "octo/other"}
			}
			started, result := make(chan struct{}), make(chan int, 1)
			go func() {
				close(started)
				status, _ := w.Call(method, url, w.Owner, body)
				result <- status
			}()
			<-started
			select {
			case status := <-result:
				t.Fatalf("settings returned %d while their notice was still in flight", status)
			case <-time.After(200 * time.Millisecond):
			}
			close(release)
			select {
			case status := <-result:
				if status != 200 {
					t.Fatalf("settings returned %d after notice", status)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("change did not finish after its notice")
			}
			if p := w.OK(path, w.Mira); p.Null("landing", "notified_at") {
				t.Fatal(p)
			}
		})
	}
}

func openLocalLandingPull(w *branviltest.World, repo string) string {
	path := "/repos/" + branviltest.Encode(repo)
	w.Want(201, "POST", "/repos", w.Owner, map[string]string{"path": repo})
	rev := w.OK(path, w.Owner).N("revision")
	w.Want(200, "PATCH", path, w.Owner, map[string]any{"required_approvals": 0, "revision": rev})
	w.Git("checkout", "-q", "main")
	w.PushTo(repo, "main")
	branch := strings.ReplaceAll(repo, "/", "-")
	w.PushChange(branch, branch+".txt", "fix")
	w.PushTo(repo, branch)
	w.Want(201, "POST", path+"/pulls", w.Mira, map[string]any{"head": branch, "title": "Fix"})
	return path + "/pulls/1"
}

func TestGitHubLandingSweepRechecksSettingsAndContinuesAfterWebhookTimeout(t *testing.T) {
	t.Parallel()
	for _, stopOther := range []bool{false, true} {
		t.Run(fmt.Sprint(stopOther), func(t *testing.T) {
			timeout := 1
			if stopOther {
				timeout = 10
			}
			w, _ := githubAutoland(t, func(data string) {
				appendBranvilTestConfig(t, data, fmt.Sprintf("\n[limits]\nwebhook_timeout_secs=%d\n", timeout))
			})
			setRepoAutoland(w, w.RepoPath(), true)
			first := openAutolandPull(w, "one")
			second := openAutolandPull(w, "two")
			waitForGitHubPull(t, w, first)
			waitForGitHubPull(t, w, second)
			refreshGitHub(w)
			laterRepo := "acme/other"
			later := openLocalLandingPull(w, laterRepo)
			sentinel := openLocalLandingPull(w, "acme/zzz")
			w.Stop()
			branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Repos, func(r map[string]any) {
				if r["path"] == laterRepo || r["path"] == "acme/zzz" {
					r["auto_land"] = true
				}
			})
			// The server stopped before the notices were delivered.
			branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Landing, func(r map[string]any) { r["notified_at"] = nil })
			reached, release := make(chan struct{}), make(chan struct{})
			ready := make(chan struct{})
			var notices atomic.Int32
			var secondBeforeMerge atomic.Bool
			hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				if notices.Add(1) == 1 {
					close(reached)
				} else if !stopOther {
					select {
					case <-ready:
						if !w.OK(later, w.Mira).B("merged") {
							secondBeforeMerge.Store(true)
						}
					case <-r.Context().Done():
					}
				}
				select {
				case <-release:
				case <-r.Context().Done():
				}
				out.WriteHeader(200)
			}))
			defer hook.Close()
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			key := branvil.NewSecrets(w.Vault, w.Data).Webhook()
			if err := w.Vault.Set(key, hook.URL); err != nil {
				t.Fatal(err)
			}
			w.Restart()
			close(ready)
			select {
			case <-reached:
			case <-time.After(8 * time.Second):
				t.Fatal("startup sweep did not send its first notice")
			}
			if stopOther {
				setRepoAutoland(w, "/repos/"+branviltest.Encode(laterRepo), false)
				close(release)
			}
			waitForLanding(t, w, func() bool { return w.OK(sentinel, w.Mira).B("merged") })
			if p := w.OK(later, w.Mira); p.B("merged") == stopOther {
				t.Fatal(p)
			}
			if secondBeforeMerge.Load() {
				t.Fatal("a second webhook delivery delayed the other repository")
			}
		})
	}
}

func TestLocalAutolandRecordsMergeFailureUntilOwnerMerges(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	path := openAutolandPull(w, "feature")
	lock := branvil.Layout(w.Data).RepoDir(branviltest.Repo) + "/refs/heads/main.lock"
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setRepoAutoland(w, w.RepoPath(), true)
	waitForLanding(t, w, func() bool { return w.OK(path, w.Owner).S("landing", "next") == "owner_fix_auto" })
	p := w.OK(path, w.Owner)
	if detail := p.S("landing", "next_detail"); detail == "" || detail != p.S("landing", "error") {
		t.Fatal(p)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	got := w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(p))
	if !got.B("merged") || !got.Null("landing", "error") {
		t.Fatal(got)
	}
}

func publishedFeature(t *testing.T) (*branviltest.World, *branviltest.GitHub, string) {
	w, gh := githubAutoland(t, nil)
	gh.Checks("mergeable_state", "blocked")
	path := openAutolandPull(w, "feature")
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	refreshGitHub(w)
	return w, gh, path
}

func TestGitHubSyncResumesAfterLostPushResponse(t *testing.T) {
	t.Parallel()
	w, gh, path := publishedFeature(t)
	// Resume with both refs advanced but only the old push recorded.
	// Stop polling while the two repositories are updated separately.
	w.Stop()
	w.Git("commit", "--allow-empty", "-qm", "next")
	head := w.Git("rev-parse", "HEAD")
	gh.RepoGit("fetch", w.Work, "feature:refs/heads/feature")
	w.Git("--git-dir", branvil.Layout(w.Data).RepoDir(branviltest.Repo), "fetch", w.Work, "feature:refs/heads/feature")
	w.Restart()
	refreshGitHub(w)
	if p := w.OK(path, w.Owner); p.S("upstream", "pushed") != head || !p.Null("upstream", "stopped") {
		t.Fatal(p.At("upstream"))
	}
}

func TestGitHubSyncStillReadsChecks(t *testing.T) {
	t.Parallel()
	for _, problem := range []string{"account", "text", "close"} {
		t.Run(problem, func(t *testing.T) {
			w, gh, path := publishedFeature(t)
			body := "changed"
			if problem != "text" {
				if err := w.Vault.Delete(branvil.NewSecrets(w.Vault, w.Data).Account("mira", "github")); err != nil {
					t.Fatal(err)
				}
			} else {
				body = "[Hub](/api/v1/workspaces)"
			}
			var head string
			if problem == "close" {
				w.Want(200, "POST", path+"/close", w.Owner, nil)
			} else {
				w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "feature", "body": body}})
				head = w.PushChange("feature", "feature.txt", "two")
			}
			gh.Checks("check_runs", []any{map[string]any{"id": 71, "name": "tests", "status": "completed", "conclusion": "failure"}})
			refreshGitHub(w)
			p := w.OK(path, w.Mira).At("upstream")
			if p.S("error") == "" || p.S("checks", 0, "name") != "tests" || gh.Pull().S("body") != "body" {
				t.Error(p)
			}
			if problem == "text" && (p.S("pushed") != head || gh.RepoGit("rev-parse", "feature") != head) {
				t.Error("new head was not sent")
			}
		})
	}
}

func TestGitHubLandingReportsEachFailedCheckOnce(t *testing.T) {
	t.Parallel()
	w, gh, path := publishedFeature(t)
	var checks []any
	for i, name := range []string{"build", "lint"} {
		url := "https://github.test/log/" + name
		checks = append(checks, map[string]any{"id": 70 + i, "name": name, "status": "completed", "conclusion": "failure", "html_url": url})
		gh.Checks("check_runs", checks)
		refreshGitHub(w)
		comments := func() []branviltest.J { return w.OK(path+"/comments", w.Mira).Items("items") }
		waitForLanding(t, w, func() bool { return len(comments()) >= i+1 })
		got := comments()
		if len(got) != i+1 || !strings.Contains(got[i].S("body"), url) || i > 0 && strings.Contains(got[i].S("body"), "build") {
			t.Error(got)
		}
	}
}

func TestGitHubSyncSendsTextDespitePushError(t *testing.T) {
	t.Parallel()
	w, gh, path := publishedFeature(t)
	gh.Account(fixtureWriter, "api-only")
	w.PushChange("feature", "feature.txt", "two")
	w.Want(200, "PATCH", path, w.Mira, map[string]any{"public_text": map[string]string{"title": "New", "body": "updated"}})
	refreshGitHub(w)
	if p := w.OK(path, w.Mira); p.S("upstream", "error") == "" || gh.Pull().S("body") != "updated" {
		t.Fatalf("push error=%v, body=%s", !p.Null("upstream", "error"), gh.Pull().S("body"))
	}
}
