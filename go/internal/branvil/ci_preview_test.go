package branvil

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/branvil/store"
)

func TestPreviewQueuesOnlyNewVerifiedReleasesAndRetries(t *testing.T) {
	a, owner, repo, _ := pullFixture(t)
	ctx := t.Context()
	work := newWorkTree(t, a, "main")
	work.write(PipelinePath, "[release]\ntag_prefix='build/'\n[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n")
	old := work.commit("before enabling")
	work.write("file", "manual")
	manual := work.commit("manual")
	work.write("file", "scheduled")
	scheduled := work.commit("scheduled")
	work.push(repo, scheduled+":refs/heads/main")
	mark := func(sha string) {
		must[string](t)(a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
	}
	mark(old)
	view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{SHA: old, Name: ptr("old")}))
	if view.Releases[0].Name != "build/old" || view.Releases[0].Publication != nil {
		t.Fatal(view.Releases)
	}
	if _, err := a.updateRepo(ctx, owner, repo.Path, RepoPatch{Revision: repo.Revision, PublishPreviews: ptr(true)}); err == nil {
		t.Fatal("enabled without an App")
	}
	repo.Upstream = &Upstream{Provider: "github", Repository: "org/project"}
	repo.PublishPreviews = true
	repo.ReleasePlan = &ReleasePlan{[]string{"12:00"}, "UTC"}
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.Repos, idKey(repo.ID), repo) }); err != nil {
		t.Fatal(err)
	}
	input := &releaseInput{SHA: manual, Name: ptr("manual")}
	if _, err := a.releases(ctx, owner, repo.Path, nil, input); err == nil {
		t.Fatal("unverified release")
	}
	mark(manual)
	view = must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, input))
	if view.Releases[0].Name != "preview/manual" || view.Releases[0].Publication.Status != "running" {
		t.Fatal(view.Releases)
	}
	if _, err := a.releases(ctx, owner, repo.Path, nil, &releaseInput{Promote: "preview/manual", Confirm: "stable/1"}); err == nil {
		t.Fatal("promoted unpublished preview")
	}
	mark(scheduled)
	at := time.Date(2026, 12, 22, 11, 59, 0, 0, time.UTC)
	for _, when := range []time.Time{at, at.Add(time.Minute)} {
		if err := a.advanceRelease(ctx, repo, when); err != nil {
			t.Fatal(err)
		}
	}
	view = must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
	if len(view.Releases) != 3 || view.Releases[0].Publication == nil || view.Releases[2].Publication != nil {
		t.Fatal(view.Releases)
	}
	attempts := 0
	run := func(when time.Time) {
		if err := a.advancePreview(ctx, repo.ID, when, func(_ context.Context, _ *Repo, _ *releaseMain, sha string) (previewManifest, error) {
			attempts++
			if sha == manual {

				if attempts == 1 {
					return previewManifest{}, &githubError{503, "temporary"}
				}
				return previewManifest{}, errPreviewConflict
			}
			return previewManifest{}, errUnavailableClient
		}); err != nil {
			t.Fatal(err)
		}
	}
	run(at)
	run(at)
	run(at)
	if attempts != 2 {
		t.Fatal(attempts)
	}
	view = must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
	if view.Releases[1].Publication.Status != "waiting" || view.Releases[0].Publication.Status != "stopped" {
		t.Fatal(view.Releases)
	}
	run(at.Add(2 * time.Minute))
	if attempts != 3 {
		t.Fatal(attempts)
	}
	view = must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{Retry: "preview/manual"}))
	if view.Releases[1].Publication.Status != "running" {
		t.Fatal(view.Releases)
	}
}

func TestPreviewManifestUsesFirstContainingRelease(t *testing.T) {
	a, owner, repo, _ := pullFixture(t)
	ctx := t.Context()
	work := newWorkTree(t, a, "main")
	work.write("hub-update.json", `{"manual_update_version":null}`)
	before := work.commit("before baseline")
	work.write(previewBaseline, "package hubcli")
	work.write("go/internal/branvil/store/schema.go", "const SchemaVersion = 60")
	work.write("go/internal/base/files.go", "const SharedRecordSchemaVersion = 6")
	work.write("go/internal/base/local_schema.go", "const LocalRecordSchemaVersion = 6")
	work.write("hub-update.json", `{"manual_update_version":22,"instructions":"http://localhost/ticket"}`)
	base := work.commit("baseline")
	work.write("hub-required-runs", "one\n")
	work.commit("untagged declaration")
	work.write("hub-required-runs", "one\ntwo\n")
	work.commit("second untagged declaration")
	work.write("hub-updates/22.md", "First instructions")
	first := work.commit("first covering release")
	work.write("go/internal/base/files.go", "const SharedRecordSchemaVersion = 7")
	format := work.commit("format only")
	work.write("hub-required-runs", "one\ntwo\nthree\n")
	second := work.commit("another required release")
	work.write("hub-update.json", `{"manual_update_version":23}`)
	work.write("hub-updates/23.md", "Second instructions")
	latest := work.commit("latest")
	work.push(repo, latest+":refs/heads/main")
	repo.Upstream = &Upstream{Provider: "github", Repository: "org/project"}
	for _, sha := range []string{before, base, first, format, second, latest} {
		must[string](t)(a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
		must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{SHA: sha}))
	}
	m := must[*releaseMain](t)(a.releaseMain(ctx, repo))
	if _, err := a.previewHistory(ctx, repo, m, before); err == nil {
		t.Fatal("accepted pre-baseline release")
	}
	manifest := must[previewManifest](t)(a.previewHistory(ctx, repo, m, latest))
	if !slices.Equal(manifest.Releases, []string{base, first, format, second, latest}) {
		t.Fatal(manifest.Releases)
	}
	if len(manifest.Required) != 2 || manifest.Required[0] != first || manifest.Required[1] != second || manifest.Shared != (previewFormat{6, 7}) || len(manifest.Manual) != 2 || manifest.Manual[0].Instructions != "https://github.com/org/project/blob/"+latest+"/hub-updates/22.md" {
		t.Fatalf("%+v", manifest)
	}

	// Simulate publication records at successive points in the same history.
	m.state.Publications = map[string]*previewPublication{}
	publish := func(tag, sha string) {
		for _, old := range m.tags()[sha] {
			if strings.HasPrefix(old, "release/") {
				delete(m.state.Released, old)
			}
		}
		m.state.Released[tag] = sha
		m.refs["refs/tags/"+tag] = sha
		m.state.Publications[tag] = &previewPublication{Destination: repo.Upstream.Repository, Status: "published"}
	}
	repo.PublishPreviews = true
	legacy := promotion{}
	legacy.check(ctx, a, repo, m, "preview/2", format)
	if legacy.Reason != "conversion" {
		t.Errorf("legacy tag blocked first release: %+v", legacy)
	}
	publish("preview/1", first)
	publish("preview/2", second)
	publish("preview/3", latest)
	check := func() promotion {
		plan := promotion{Previous: m.latestStable(repo, "")}
		plan.check(ctx, a, repo, m, "preview/3", latest)
		return plan
	}
	if plan := check(); plan.Required != "preview/1" {
		t.Fatal(plan)
	}
	publish("stable/1", first)
	m.state.Publications["stable/1"].Destination = "org/old"
	m.state.Publications["preview/1"].Destination = "org/old"
	if plan := check(); plan.Previous != "" || plan.Required != "preview/2" || !m.eligible(repo, "preview/3", plan.Previous) {
		t.Errorf("wrong destination: %+v", plan)
	}
	publish("preview/1", first)
	publish("stable/1", first)
	if plan := check(); plan.Required != "preview/2" || len(plan.Manual) != 1 || plan.Manual[0].Version != 23 || len(plan.Changes) != 3 {
		t.Fatal(plan)
	}
	m.state.Publications["preview/2"].Destination = "org/old"
	if plan := check(); plan.Reason != "unavailable" || plan.Required != "preview/2" {
		t.Fatal(plan)
	}
	publish("preview/2", second)
	if m.eligible(repo, "preview/1", "stable/1") {
		t.Fatal("accepted same version")
	}
	plan := promotion{Previous: "stable/1"}
	plan.check(ctx, a, repo, m, "preview/2", second)
	if plan.Reason != "conversion" {
		t.Fatal(plan)
	}
	publish("stable/2", second)
	if plan := check(); plan.Required != "" || plan.Reason != "permission" {
		t.Fatal(plan)
	}
	manifest.SHA, manifest.Kind = latest, "preview"
	if _, err := a.previewNotes(ctx, repo, manifest, before); err != errInvalidManifest {
		t.Fatalf("broken declaration: %v", err)
	}
	initial := must[string](t)(a.previewNotes(ctx, repo, manifest, ""))
	if !strings.Contains(initial, "before baseline") || !strings.Contains(initial, "22.md") || !strings.Contains(initial, "23.md") {
		t.Fatal(initial)
	}
	notes := must[string](t)(a.previewNotes(ctx, repo, manifest, second))
	if strings.Contains(notes, "22.md") || !strings.Contains(notes, "23.md") || !strings.Contains(notes, "latest") || strings.Contains(notes, "another required release") {
		t.Fatal(notes)
	}
}

func TestPreviewSettingsDuringPublication(t *testing.T) {
	for _, tc := range []struct {
		name  string
		patch RepoPatch
		wait  bool
	}{
		{"approvals", RepoPatch{RequiredApprovals: ptr(uint64(1))}, false},
		{"archive", RepoPatch{Archived: ptr(true)}, true},
		{"publication", RepoPatch{PublishPreviews: ptr(false)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, owner, repo, _ := pullFixture(t)
			tc.patch.Revision = repo.Revision
			synctest.Test(t, func(t *testing.T) {
				unlock := must[func()](t)(a.upstream.previews.lock(t.Context(), repo.ID))
				done := make(chan error, 1)
				go func() {
					_, err := a.updateRepo(t.Context(), owner, repo.Path, tc.patch)
					done <- err
				}()
				synctest.Wait()
				waiting := len(done) == 0
				unlock()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if waiting != tc.wait {
					t.Errorf("waited for publication = %v, want %v", waiting, tc.wait)
				}
			})
		})
	}
}
