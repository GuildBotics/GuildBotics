package branvil_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

type releaseWorld struct {
	*bt.World
	gh   *bt.GitHub
	path string
}

func newReleaseWorld(t *testing.T) releaseWorld {
	t.Helper()
	gh := bt.NewGitHub(t)
	w := bt.NewWorld(t, gh.Configure)
	return releaseWorld{w, gh, w.RepoPath() + "/releases"}
}

func (w releaseWorld) enable() {
	w.T.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		w.T.Fatal(err)
	}
	w.gh.ReleaseApp(&key.PublicKey)
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	app := map[string]string{"app_id": "42", "installation_id": "7", "private_key": string(pem.EncodeToMemory(block))}
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{
		"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "publish_previews": true, "preview_app": app,
	})
}

func (w releaseWorld) commit(title string, files ...string) string {
	w.T.Helper()
	for i := 0; i < len(files); i += 2 {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(w.Work, files[i])), 0o700); err != nil {
			w.T.Fatal(err)
		}
		ciWorld{w.World}.writeWork(files[i], files[i+1])
	}
	w.Git("commit", "-qm", title)
	return w.Git("rev-parse", "HEAD")
}

func (w releaseWorld) baseline() string {
	return w.commit("preview changes",
		"go/internal/hubcli/upgrade_path.go", "package hubcli",
		"go/internal/branvil/store/schema.go", "const SchemaVersion = 60",
		"go/internal/base/files.go", "const SharedRecordSchemaVersion = 6",
		"go/internal/base/local_schema.go", "const LocalRecordSchemaVersion = 6",
		"hub-update.json", `{"manual_update_version":22}`,
		"hub-updates/22.md", "First instructions")
}

// Seed both repositories with the same history. Each listed commit has
// already passed verification before the first release request.
func (w releaseWorld) verified(shas ...string) {
	w.T.Helper()
	w.Stop()
	args := []string{"--git-dir", branvil.Layout(w.Data).RepoDir(bt.Repo), "fetch", w.Work, "main:main"}
	for _, sha := range shas {
		args = append(args, sha+":refs/branvil/verified/"+sha)
	}
	w.Git(args...)
	w.gh.Seed(w.World)
	w.gh.Account(fixtureReader, "alice-gh")
	w.Restart()
	configureUpstream(w.World)
}

func (w releaseWorld) post(input map[string]string) bt.J {
	w.T.Helper()
	return w.Want(200, "POST", w.path, w.Owner, input)
}

func (w releaseWorld) await(tag, status string) bt.J {
	w.T.Helper()
	var view bt.J
	bt.Eventually(w.T, tag+" "+status, func() bool {
		view = w.OK(w.path, w.Owner)
		for _, row := range view.Items("releases") {
			if row.S("name") != tag {
				continue
			}
			got := row.S("publication", "status")
			if got == status {
				return true
			}
			if got != "running" && got != "waiting" {
				w.T.Fatalf("%s: %v", tag, row)
			}
		}
		return false
	})
	return view
}

func (w releaseWorld) preview() string {
	w.T.Helper()
	sha := w.baseline()
	w.verified(sha)
	w.enable()
	w.post(map[string]string{"sha": sha, "name": "one"})
	w.await("preview/one", "published")
	return sha
}

func (w releaseWorld) manifest(tag, sha, kind string) bt.J {
	w.T.Helper()
	r := w.gh.Release(tag)
	var m bt.J
	if err := json.Unmarshal([]byte(r.Manifest), &m.V); err != nil {
		w.T.Fatal(err)
	}
	if r.SHA != sha || r.Draft || r.Prerelease != (kind == "preview") || m.S("tag") != tag || m.S("kind") != kind || m.S("sha") != sha {
		w.T.Fatalf("release %s: %+v", tag, r)
	}
	return m
}

func TestPreviewResumesAfterLostUpload(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	old := w.Git("rev-parse", "main")
	sha := w.baseline()
	next := w.commit("next preview", "next", "change")
	w.verified(old, sha, next)
	w.post(map[string]string{"sha": old, "name": "local"})
	w.Want(400, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "publish_previews": true})
	w.enable()
	w.gh.Checks("upload_failure", "lost")
	tag := "preview/one"
	made := w.post(map[string]string{"sha": sha, "name": "one"})
	if made.S("releases", 0, "name") != tag || made.S("releases", 0, "publication", "status") != "running" || !made.Null("releases", 1, "publication") {
		t.Fatal(made)
	}
	waiting := w.await(tag, "waiting").At("releases", 0, "publication")
	if waiting.S("reason") != "network" || waiting.S("next_at") == "" || !w.gh.Release(tag).Draft {
		t.Fatal(waiting)
	}
	w.Want(409, "POST", w.path, w.Owner, map[string]string{"promote": tag})
	restart := func(due string) {
		w.Stop()
		bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIReleases, func(v map[string]any) {
			v["publications"].(map[string]any)[tag].(map[string]any)["next_at"] = due
		})
		w.Restart()
	}
	restart("2099-01-01T00:00:00Z")
	w.post(map[string]string{"sha": next, "name": "two"})
	if view := w.await("preview/two", "published"); view.S("releases", 1, "publication", "status") != "waiting" || !w.gh.Release(tag).Draft {
		t.Fatal(view)
	}
	restart("2000-01-01T00:00:00Z")
	view := w.await(tag, "published")
	if len(view.Items("releases")) != 3 || !view.Null("releases", 2, "publication") || w.gh.Release("release/local").SHA != "" {
		t.Fatal(view)
	}
	w.manifest(tag, sha, "preview")
	if body := w.gh.Release(tag).Body; !strings.Contains(body, "preview changes") || strings.Contains(body, "initial") || !strings.Contains(body, "22.md") {
		t.Fatal(body)
	}
}

func TestScheduledPreviewReplacesIncompleteUpload(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	legacy := w.commit("local release", "hub-update.json", `{"manual_update_version":22}`)
	sha := w.baseline()
	w.verified(legacy, sha)
	w.post(map[string]string{"sha": legacy})
	w.enable()
	w.gh.Checks("upload_failure", "starter")
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "release_plan": releasePlanInput("12:00", "UTC")})
	w.Stop()
	bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIReleases, func(v map[string]any) { v["last_slot"] = "2000-01-01T12:00:00Z" })
	w.Restart()
	var tag string
	bt.Eventually(t, "scheduled preview", func() bool {
		tag = w.OK(w.path, w.Owner).S("releases", 0, "name")
		return strings.HasPrefix(tag, "preview/")
	})
	w.await(tag, "waiting")
	w.post(map[string]string{"retry": tag})
	w.await(tag, "published")
	w.manifest(tag, sha, "preview")
	if body := w.gh.Release(tag).Body; strings.Contains(body, "22.md") || strings.Contains(body, "local release") || !strings.Contains(body, "preview changes") {
		t.Fatal(body)
	}
}

func TestPreviewRejectsConflictingUploads(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	sha := w.baseline()
	w.verified(sha)
	w.enable()
	tag := "preview/one"
	w.gh.Checks("upload_failure", "lost")
	w.post(map[string]string{"sha": sha, "name": "one"})
	w.await(tag, "waiting")
	for _, conflict := range []string{"tag", "asset"} {
		w.gh.EditRelease(tag, func(r *bt.Release) {
			if conflict == "tag" {
				r.SHA = strings.Repeat("2", 40)
			} else {
				r.SHA = sha
				r.Assets[0]["digest"] = "sha256:other"
			}
		})
		w.post(map[string]string{"retry": tag})
		row := w.await(tag, "stopped").At("releases", 0)
		if row.S("publication", "reason") != "conflict" || !w.gh.Release(tag).Draft {
			t.Fatalf("%s conflict: %v", conflict, row)
		}
	}
}

func TestPreviewPromotionChecksAccessAndFiles(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	w.preview()
	input := map[string]string{"promote": "preview/one"}
	w.Want(403, "POST", w.path, w.Mira, input)
	for _, tc := range []struct {
		status int
		reason string
	}{
		{-1, "network"}, {408, "network"}, {429, "network"}, {503, "network"}, {403, "permission"}, {404, "permission"},
	} {
		w.gh.Checks("installation_status", tc.status)
		if plan := w.post(input).At("promotion"); plan.S("reason") != tc.reason {
			t.Errorf("installation %d: %v", tc.status, plan)
		}
	}
	w.gh.Checks("installation_status", 0)
	w.gh.EditRelease("preview/one", func(r *bt.Release) { r.Assets[0]["digest"] = "sha256:other" })
	plan := w.post(input).At("promotion")
	if plan.S("reason") != "files" {
		t.Fatal(plan)
	}
	input["confirm"] = plan.S("name")
	w.Want(409, "POST", w.path, w.Owner, input)
}

func TestStableReleaseRechecksFilesAndPublishesOnce(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	sha := w.preview()
	tag := "preview/one"
	input := map[string]string{"promote": tag}
	plan := w.post(input).At("promotion")
	stable := plan.S("name")
	if !strings.HasPrefix(stable, "stable/") || plan.S("reason") != "" || len(plan.Items("manual")) != 1 {
		t.Fatal(plan)
	}
	input["confirm"] = stable
	w.Want(403, "POST", w.path, w.Mira, input)
	// GitHub serves the original at confirmation and different bytes to the publisher.
	original := w.gh.Release(tag)
	w.gh.Checks("change_after_download", true)
	w.post(input)
	w.Want(409, "POST", w.path, w.Owner, input)
	view := w.await(stable, "stopped")
	if view.S("pending_stable") != stable || view.S("releases", 0, "publication", "reason") != "conflict" || w.gh.Release(stable).SHA != "" {
		t.Fatal(view)
	}
	w.gh.Checks("change_after_download", false)
	w.gh.EditRelease(tag, func(r *bt.Release) { r.Manifest = original.Manifest })
	w.post(map[string]string{"retry": stable})
	view = w.await(stable, "published")
	if view.S("pending_stable") != "" || len(view.Items("releases")) != 2 || view.B("releases", 1, "promotable") {
		t.Fatal(view)
	}
	w.Want(409, "POST", w.path, w.Owner, map[string]string{"promote": tag})
	w.manifest(stable, sha, "stable")
	r := w.gh.Release(stable)
	if !w.gh.Release(tag).Prerelease || r.Latest != "true" || strings.Contains(r.Body, "preview changes") || strings.Contains(r.Body, "initial") || !strings.Contains(r.Body, "22.md") {
		t.Fatal(r)
	}
}

type unavailableDelete struct{ branvil.Vault }

func (unavailableDelete) Delete(string) error { return os.ErrPermission }

func TestRemovingUpstreamRetiresPublicationCredential(t *testing.T) {
	for _, retry := range []bool{false, true} {
		w := newReleaseWorld(t)
		w.verified()
		w.enable()
		w.Stop()
		key := bt.J{V: bt.Records(t, branvil.Layout(w.Data).DB(), store.Repos)[0]}.S("preview_credential")
		vault := w.Vault
		present := func() bool {
			_, ok, err := vault.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		if !present() {
			t.Fatal("publication credential not saved")
		}
		if retry {
			w.Vault = unavailableDelete{vault}
		}
		w.Restart()
		w.Want(200, "DELETE", w.RepoPath()+"/upstream", w.Owner, nil)
		if retry {
			if !present() {
				t.Fatal("expected failed deletion")
			}
			w.Vault = vault
			w.Restart()
		}
		bt.Eventually(t, "publication credential removed", func() bool { return !present() })
	}
}

func TestPreviewHistoryAndRequiredPromotions(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	base := w.baseline()
	w.commit("untagged declaration", "hub-required-runs", "one\n")
	w.commit("another declaration", "hub-required-runs", "one\ntwo\n")
	first := w.commit("first covering release", "feature", "1")
	format := w.commit("format only", "go/internal/base/files.go", "const SharedRecordSchemaVersion = 7")
	second := w.commit("second required release", "hub-required-runs", "one\ntwo\nthree\n")
	latest := w.commit("latest", "hub-update.json", `{"manual_update_version":23}`, "hub-updates/23.md", "Second instructions")
	w.verified(base, first, format, second, latest)
	w.enable()
	publish := func(sha, name string) {
		t.Helper()
		w.post(map[string]string{"sha": sha, "name": name})
		w.await("preview/"+name, "published")
	}
	publish(base, "base")
	if body := w.gh.Release("preview/base").Body; !strings.Contains(body, "initial") || !strings.Contains(body, "22.md") {
		t.Fatal(body)
	}
	publish(first, "first")
	publish(format, "format")
	publish(second, "second")
	publish(latest, "latest")
	m := w.manifest("preview/latest", latest, "preview")
	ciEqual(t, m.At("release_commits"), []string{base, first, format, second, latest}, "release history")
	ciEqual(t, m.At("required_commits"), []string{first, second}, "required releases")
	ciEqual(t, m.At("shared"), map[string]int{"from": 6, "to": 7}, "shared schema")
	if len(m.Items("manual_updates")) != 2 || m.S("manual_updates", 0, "instructions") != "https://github.test/octo/demo/blob/"+latest+"/hub-updates/22.md" {
		t.Fatal(m)
	}
	if body := w.gh.Release("preview/latest").Body; !strings.Contains(body, "latest") || strings.Contains(body, "second required release") || strings.Contains(body, "22.md") || !strings.Contains(body, "23.md") {
		t.Fatal(body)
	}

	plan := func(name string) bt.J { return w.post(map[string]string{"promote": "preview/" + name}).At("promotion") }
	if p := plan("latest"); p.S("required") != "preview/first" || p.S("reason") != "required" {
		t.Fatal(p)
	}
	stable := plan("first").S("name")
	w.post(map[string]string{"promote": "preview/first", "confirm": stable})
	w.await(stable, "published")
	p := plan("latest")
	if p.S("previous") != stable || p.S("required") != "preview/second" || len(p.Items("manual")) != 1 || p.N("manual", 0, "manual_update_version") != 23 {
		t.Fatal(p)
	}
	ciEqual(t, p.At("changes"), []string{"latest", "second required release", "format only"}, "changes since stable")
	if p := plan("second"); p.S("reason") != "conversion" {
		t.Fatal(p)
	}

	// An earlier publication may belong to a different upstream.
	otherDestination := func(tags ...string) {
		w.Stop()
		bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIReleases, func(v map[string]any) {
			for _, tag := range tags {
				v["publications"].(map[string]any)[tag].(map[string]any)["destination"] = "octo/old"
			}
		})
		w.Restart()
	}
	otherDestination("preview/second")
	if p := plan("latest"); p.S("reason") != "unavailable" || p.S("required") != "preview/second" {
		t.Fatal(p)
	}
	otherDestination(stable, "preview/first")
	if p := plan("latest"); p.S("previous") != "" || p.S("reason") != "conversion" {
		t.Fatal(p)
	}
}

func TestPreviewRefusesIncompleteUpdateHistory(t *testing.T) {
	t.Parallel()
	w := newReleaseWorld(t)
	before := w.commit("invalid declaration", "hub-update.json", `{"manual_update_version":null}`)
	base := w.baseline()
	w.verified(before, base)
	w.enable()
	w.post(map[string]string{"sha": before, "name": "old"})
	check := func(tag string) {
		t.Helper()
		view := w.await(tag, "stopped")
		if view.S("releases", 0, "publication", "reason") != "manifest" || w.gh.Release(tag).SHA != "" {
			t.Fatal(view)
		}
	}
	check("preview/old")
	// Even with a valid manifest the previous release must have a readable version.
	w.post(map[string]string{"sha": base, "name": "new"})
	check("preview/new")
}
