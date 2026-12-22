package branvil

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/protocol"
)

func TestPreviewRecoversAfterLostUploadResponse(t *testing.T) {
	for _, mode := range []string{"manual", "scheduled"} {
		t.Run(mode, func(t *testing.T) { testPreviewPublication(t, mode) })
	}
}
func testPreviewPublication(t *testing.T, mode string) {
	a, owner, repo, _ := pullFixture(t)
	ctx := t.Context()
	work := newWorkTree(t, a, "main")
	work.write("file", "before GitHub publication")
	if mode == "scheduled" {
		work.write("hub-update.json", `{"manual_update_version":22}`)
	}
	legacy := work.commit("local release")
	work.push(repo, legacy+":refs/heads/main")
	must[string](t)(a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "refs/branvil/verified/"+legacy, legacy, zeroSHA))
	must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{SHA: legacy}))
	work.write(previewBaseline, "package hubcli")
	work.write("go/internal/branvil/store/schema.go", "const SchemaVersion = 60")
	work.write("go/internal/base/files.go", "const SharedRecordSchemaVersion = 6")
	work.write("go/internal/base/local_schema.go", "const LocalRecordSchemaVersion = 6")
	work.write("hub-update.json", `{"manual_update_version":22}`)
	work.write("hub-updates/22.md", "Enable the new permission.")
	sha := work.commit("preview changes")
	work.push(repo, sha+":refs/heads/main")
	must[string](t)(a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
	repo.Upstream = &Upstream{Provider: "github", Repository: "org/project"}
	repo.ReleasePlan = &ReleasePlan{[]string{"12:00"}, "UTC"}
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.Repos, idKey(repo.ID), repo) }); err != nil {
		t.Fatal(err)
	}
	key := must[*rsa.PrivateKey](t)(rsa.GenerateKey(rand.Reader, 2048))
	app := &githubIdentity{AppID: "42", InstallationID: "7", PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	must[RepoView](t)(a.updateRepo(ctx, owner, repo.Path, RepoPatch{Revision: repo.Revision, PublishPreviews: ptr(true), PreviewApp: app}))
	repo = must[*Repo](t)(a.visible(owner, repo.Path))
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	tag := "preview/2026-12-22-1"
	if mode == "manual" {
		must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{SHA: sha, Name: ptr("2026-12-22-1")}))
	} else {
		for _, when := range []time.Time{at.Add(-time.Minute), at} {
			if err := a.advanceRelease(ctx, repo, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	remote := map[string][]byte{}
	var ref string
	var rows []githubRelease
	var tags, drafts, uploads, publishes int
	starter := ""
	attempts := 0
	tokenStatus := 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/7/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if tokenStatus == -1 {
			panic(http.ErrAbortHandler)
		}
		if tokenStatus != 0 {
			w.WriteHeader(tokenStatus)
			return
		}
		var scope struct {
			Repositories []string
			Permissions  map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.Repositories) != 1 || scope.Repositories[0] != "project" || len(scope.Permissions) != 1 || scope.Permissions["contents"] != "write" {
			t.Error("invalid scope")
		}
		json.NewEncoder(w).Encode(installationToken{Token: "fixture", Expires: time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /repos/org/project/git/ref/tags/{tag...}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tag") != tag && strings.HasPrefix(r.PathValue("tag"), "preview/") {
			json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": sha, "type": "commit"}})
			return
		}
		if ref == "" {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": ref, "type": "commit"}})
	})
	mux.HandleFunc("POST /repos/org/project/git/refs", func(w http.ResponseWriter, r *http.Request) {
		tags++
		var in struct{ Ref, SHA string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Ref != "refs/tags/"+tag || in.SHA != sha {
			t.Error(in)
		}
		ref = in.SHA
		json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": ref, "type": "commit"}})
	})
	mux.HandleFunc("GET /repos/org/project/releases", func(w http.ResponseWriter, r *http.Request) {
		if starter != "" {
			json.NewEncoder(w).Encode([]map[string]any{{"id": 7, "tag_name": tag, "draft": true, "prerelease": true, "body": rows[0].Body, "assets": []map[string]any{{"id": 91, "name": starter, "state": "starter", "size": 0}}}})
			return
		}
		json.NewEncoder(w).Encode(rows)
	})
	mux.HandleFunc("DELETE /repos/org/project/releases/assets/91", func(w http.ResponseWriter, r *http.Request) {
		if starter == "" || !rows[0].Draft {
			t.Error("unexpected delete")
		}
		starter = ""
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /repos/org/project/releases", func(w http.ResponseWriter, r *http.Request) {
		drafts++
		var item githubRelease
		json.NewDecoder(r.Body).Decode(&item)
		if !item.Draft || item.Prerelease != strings.HasPrefix(tag, "preview/") || item.Tag != tag {
			t.Error(item)
		}
		item.ID = 7
		rows = append(rows, item)
		json.NewEncoder(w).Encode(item)
	})
	mux.HandleFunc("POST /repos/org/project/releases/7/assets", func(w http.ResponseWriter, r *http.Request) {
		if mode == "scheduled" && uploads == 0 && starter == "" && attempts == 0 {
			attempts++
			starter = r.URL.Query().Get("name")
			w.WriteHeader(502)
			return
		}
		uploads++
		data, _ := io.ReadAll(r.Body)
		remote[r.URL.Query().Get("name")] = data
		rows[0].Assets = append(rows[0].Assets, githubReleaseAsset{ID: int64(uploads), Name: r.URL.Query().Get("name"), Digest: "sha256:" + protocol.ClientDigest(data), State: "uploaded"})
		if uploads%4 == 1 && mode == "manual" {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(201)
	})
	mux.HandleFunc("GET /repos/org/project/releases/7", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(rows[0]) })
	mux.HandleFunc("PATCH /repos/org/project/releases/7", func(w http.ResponseWriter, r *http.Request) {
		publishes++
		if len(rows[0].Assets) != 4 {
			t.Error("incomplete release")
		}
		var change struct {
			Draft, Prerelease bool
			Latest            string `json:"make_latest"`
		}
		json.NewDecoder(r.Body).Decode(&change)
		rows[0].Draft = change.Draft
		rows[0].Prerelease = change.Prerelease
		if strings.HasPrefix(tag, "stable/") && (change.Prerelease || change.Latest != "true") {
			t.Error("expected latest release")
		}
		json.NewEncoder(w).Encode(rows[0])
	})
	g := newGitHub(GitHubConfig{APIURL: "http://github.test"})
	g.http = basetest.ServeInMemory(t, mux)
	a.upstream.github = g
	for _, target := range protocol.ClientTargets {
		name := target.Artifact
		attempt := &Attempt{ID: newID("att"), Repo: repo.ID, SHA: sha, Purpose: PurposeCheck, Status: "completed", Conclusion: ptr("success"), Artifacts: []ArtifactMeta{{Name: name}}}
		attempt.Job.Name = name
		if err := a.Store.Write(func(w *store.Writer) error { return putAttempt(w, nil, attempt) }); err != nil {
			t.Fatal(err)
		}
		var raw bytes.Buffer
		z := zip.NewWriter(&raw)
		for path, content := range map[string]string{target.Binary: name, "commit": sha, "sha256": protocol.ClientDigest([]byte(name))} {
			file, err := z.Create("client-release/" + path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(file, content); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(a.ArtifactDir(attempt.ID), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.ArtifactPath(attempt.ID, name), raw.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i, status := range []string{"waiting", "published", "published"} {
		if err := a.advancePreview(ctx, repo.ID, at.Add(time.Duration(i)*2*time.Minute), a.previewHistory); err != nil {
			t.Fatal(err)
		}
		view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
		if len(view.Releases) != 2 || view.Releases[0].Publication.Status != status {
			t.Fatalf("step %d: %+v", i, view.Releases[0].Publication)
		}
	}
	if !strings.Contains(rows[0].Body, "preview changes") || strings.Contains(rows[0].Body, "local release") || strings.Contains(rows[0].Body, "22.md") != (mode == "manual") {
		t.Error(rows[0].Body)
	}
	var assets []previewAsset
	for name, data := range remote {
		assets = append(assets, previewAsset{name, data})
	}
	run := func() error {
		return g.publishPreview(ctx, upstreamUser{}, "org/project", tag, sha, rows[0].Body, assets, func(string) error { return nil })
	}
	if err := os.RemoveAll(a.Layout.CIArtifacts()); err != nil {
		t.Fatal(err)
	}
	var manifest previewManifest
	if err := json.Unmarshal(remote["manifest.json"], &manifest); err != nil || len(manifest.Clients) != 3 || manifest.SHA != sha {
		t.Fatalf("manifest: %+v %v", manifest, err)
	}
	for _, client := range manifest.Clients {
		if data := remote[client.Name]; len(data) == 0 || protocol.ClientDigest(data) != client.SHA256 {
			t.Fatal(client.Name)
		}
	}
	ref = "2222222222222222222222222222222222222222"
	if !errors.Is(run(), errPreviewConflict) {
		t.Fatal("different tag accepted")
	}
	ref = sha
	digest := rows[0].Assets[0].Digest
	rows[0].Assets[0].Digest = "sha256:other"
	if !errors.Is(run(), errPreviewConflict) {
		t.Fatal("different asset accepted")
	}
	if tags != 1 || drafts != 1 || uploads != 4 || publishes != 1 {
		t.Fatal(tags, drafts, uploads, publishes)
	}

	if mode == "manual" {
		source := rows[0]
		files := remote
		mux.HandleFunc("GET /repos/org/project/releases/tags/{tag...}", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("tag") != source.Tag {
				t.Error(r.URL.Path)
			}
			json.NewEncoder(w).Encode(source)
		})
		mux.HandleFunc("GET /repos/org/project/releases/assets/{id}", func(w http.ResponseWriter, r *http.Request) {
			id, _ := strconv.Atoi(r.PathValue("id"))
			w.Write(files[source.Assets[id-1].Name])
		})
		input := &releaseInput{Promote: tag}
		if _, err := a.releases(ctx, &caller{member: &Member{}}, repo.Path, nil, input); err == nil {
			t.Fatal("non-owner accepted")
		}
		check := func() *promotion {
			return must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, input)).Promotion
		}
		for _, status := range []int{-1, 401, 403, 404, 408, 422, 429, 503} {
			tokenStatus = status
			want := "network"
			if status == 401 || status == 403 || status == 404 || status == 422 {
				want = "permission"
			}
			if why := check().Reason; why != want {
				t.Errorf("token HTTP %d: %s", status, why)
			}
		}
		tokenStatus = 0
		plan := check()
		if plan.Reason != "files" {
			t.Fatalf("bad digest: %+v", plan)
		}
		input.Confirm = plan.Name
		if _, err := a.releases(ctx, owner, repo.Path, nil, input); err == nil {
			t.Fatal("invalid files accepted")
		}
		input.Confirm = ""
		source.Assets[0].Digest = digest
		plan = check()
		if plan.Reason != "" || len(plan.Manual) != 1 {
			t.Fatalf("plan: %+v", plan)
		}
		input.Confirm = plan.Name
		must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, input))
		if _, err := a.releases(ctx, owner, repo.Path, nil, input); err == nil {
			t.Fatal("duplicate accepted")
		}
		tag, ref, rows, remote = plan.Name, "", nil, map[string][]byte{}
		name := manifest.Clients[0].Name
		original := files[name]
		files[name] = []byte("changed binary")
		if err := a.advancePreview(ctx, repo.ID, at, a.previewHistory); err != nil {
			t.Fatal(err)
		}
		stopped := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
		if tags != 1 || drafts != 1 || uploads != 4 || stopped.Releases[0].Publication.Status != "stopped" || stopped.PendingStable != tag {
			t.Fatal("published changed bytes")
		}
		files[name] = original
		must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{Retry: tag}))
		for i, status := range []string{"waiting", "published", "published"} {
			if err := a.advancePreview(ctx, repo.ID, at.Add(time.Duration(i)*2*time.Minute), a.previewHistory); err != nil {
				t.Fatal(err)
			}
			view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
			if len(view.Releases) != 3 || view.Releases[0].Publication.Status != status {
				t.Fatalf("step %d: %+v", i, view.Releases[0].Publication)
			}
		}
		if must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil)).PendingStable != "" {
			t.Fatal("published stable still pending")
		}
		if !strings.Contains(rows[0].Body, "最初の正式版です") || strings.Contains(rows[0].Body, "preview changes") || strings.Contains(rows[0].Body, "local release") || !strings.Contains(rows[0].Body, "22.md") {
			t.Error(rows[0].Body)
		}
		if tags != 2 || drafts != 2 || uploads != 8 || publishes != 2 || ref != sha || rows[0].Prerelease || !source.Prerelease {
			t.Fatal(tags, drafts, uploads, publishes)
		}
		if err := json.Unmarshal(remote["manifest.json"], &manifest); err != nil || manifest.Kind != "stable" || manifest.Tag != tag || manifest.SHA != sha {
			t.Fatal(manifest)
		}
		for _, client := range manifest.Clients {
			if !bytes.Equal(remote[client.Name], files[client.Name]) {
				t.Fatal(client.Name)
			}
		}
	}
	credential := repo.PreviewCredential
	vault := a.secrets.Vault
	if mode == "scheduled" {
		a.secrets.Vault = failingPreviewDelete{vault}
	}
	must[RepoView](t)(a.setUpstream(ctx, owner, repo.Path, nil, nil))
	if mode == "scheduled" {
		a.secrets.Vault = vault
		a.sweepLanding(ctx, repo.Path, true)
	}
	if _, found, err := a.secrets.Vault.Get(credential); err != nil || found {
		t.Error("credential not removed")
	}
}

func TestPreviewUploadTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGitHub(GitHubConfig{APIURL: "http://github.test"})
		g.http.Transport = basetest.ServeInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			select {
			case <-time.After(90 * time.Second):
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(201)
		})).Transport
		asset := previewAsset{"client", make([]byte, 1<<20)}
		if err := g.uploadPreview(t.Context(), upstreamUser{}, "/test", asset); err != nil {
			t.Error(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		start := time.Now()
		if err := g.uploadPreview(ctx, upstreamUser{}, "/test", asset); err == nil || time.Since(start) > 2*time.Second {
			t.Error("cancellation ignored")
		}
	})
}

type failingPreviewDelete struct{ Vault }

func (failingPreviewDelete) Delete(string) error { return os.ErrPermission }
