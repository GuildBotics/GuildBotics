package branvil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/branvil/store"
)

type previewFormat struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}
type previewStep struct {
	Version      uint64 `json:"manual_update_version"`
	Instructions string `json:"instructions"`
}
type previewManifest struct {
	Tag     string        `json:"tag"`
	Kind    string        `json:"kind"`
	SHA     string        `json:"sha"`
	Branvil previewFormat `json:"branvil"`
	Shared  previewFormat `json:"shared"`
	Local   previewFormat `json:"local"`
	// A Hub that failed a required start must try its first successor.
	Releases []string      `json:"release_commits"`
	Required []string      `json:"required_commits"`
	Manual   []previewStep `json:"manual_updates"`
}

func (a *App) previewNotes(ctx context.Context, repo *Repo, manifest previewManifest, previous string) (string, error) {
	var body strings.Builder
	body.WriteString("## 更新の前に必要な手作業\n\n")
	dir := a.Layout.RepoDir(repo.Path)
	var installed uint64
	if previous != "" {
		// A local release can predate the update declaration. Only a
		// successful tree lookup may establish that the file was absent.
		entry, err := a.git.runOK(ctx, dir, "ls-tree", "--name-only", previous, "--", "hub-update.json")
		if err != nil {
			return "", err
		}
		if entry != "" {
			raw, err := a.git.runOK(ctx, dir, "show", previous+":hub-update.json")
			if err != nil {
				return "", err
			}
			if installed, err = manualVersion(raw); err != nil {
				return "", errInvalidManifest
			}
		}
	}
	needed := false
	for _, step := range manifest.Manual {
		if step.Version <= installed {
			continue
		}
		needed = true
		fmt.Fprintf(&body, "- [手作業 %d](%s)\n", step.Version, step.Instructions)
	}
	if !needed {
		body.WriteString("ありません\n")
	}
	body.WriteString("\n## 前回のリリースからの変更\n\n")
	if previous == "" && manifest.Kind == "stable" {
		body.WriteString("最初の正式版です\n")
	} else {
		revision := manifest.SHA
		if previous != "" {
			revision = previous + ".." + revision
		}
		titles, err := a.git.runOK(ctx, dir, "log", "--first-parent", "--format=%s", revision, "--")
		if err != nil {
			return "", err
		}
		for _, title := range lines(titles) {
			if containsHubLink(title, a.BaseURL) {
				return "", errPreviewConflict
			}
			fmt.Fprintf(&body, "- %s\n", title)
		}
	}
	return body.String(), nil
}

func (a *App) previewUser(ctx context.Context, repo *Repo) (upstreamUser, error) {
	if repo.PreviewCredential == "" || a.secrets.Vault == nil {
		return upstreamUser{}, &githubError{403, "Missing publication credential"}
	}
	raw, ok, err := a.secrets.Vault.Get(repo.PreviewCredential)
	var app githubIdentity
	if err != nil || !ok || json.Unmarshal([]byte(raw), &app) != nil {
		return upstreamUser{}, &githubError{403, "Unavailable publication credential"}
	}
	jwt, err := githubJWT(&app, time.Now())
	if err != nil {
		return upstreamUser{}, err
	}
	_, name, _ := strings.Cut(repo.Upstream.Repository, "/")
	scope := map[string]any{"repositories": []string{name}, "permissions": map[string]string{"contents": "write"}}
	var token installationToken
	err = a.upstream.github.send(ctx, "POST", upstreamUser{token: jwt}, "/app/installations/"+app.InstallationID+"/access_tokens", scope, &token)
	if err != nil {
		return upstreamUser{}, err
	}
	if token.Token == "" || !time.Now().Before(token.Expires) {
		return upstreamUser{}, &githubError{401, "Missing installation token"}
	}
	return upstreamUser{token: token.Token}, nil
}

func (e *githubError) publicationReason() string {
	if e.status == 0 || e.status >= 500 || e.status == 408 || e.status == 429 {
		return "network"
	}
	return "permission"
}

func (p *previewPublication) fail(err error, at time.Time) {
	p.Status, p.Reason, p.NextAt = "stopped", "manifest", ""
	var remote *githubError
	switch {
	case errors.Is(err, errPreviewConflict):
		p.Reason = "conflict"
	case errors.As(err, &remote):
		p.Reason = remote.publicationReason()
		if p.Reason == "network" {
			p.Status, p.NextAt = "waiting", formatTime(at.Add(time.Minute))
		}
	}
}

// Serialize publication with changes of destination and App, but never
// hold the repository lock during a network request.
func (a *App) advancePreview(service context.Context, id string, at time.Time, build func(context.Context, *Repo, *releaseMain, string) (previewManifest, error)) error {
	started := time.Now()
	return a.Finish(service, func(ctx context.Context) error {
		unlock, err := a.upstream.previews.lock(service, id)
		if err != nil {
			return err
		}
		defer unlock()
		repo, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, id) })
		if err != nil || repo.Archived || !repo.PublishPreviews || repo.Upstream == nil {
			return err
		}
		m, err := a.releaseMain(ctx, repo)
		if err != nil {
			return err
		}
		tags := m.tags()
		previous := ""
		for _, sha := range slices.Backward(m.history) {
			for _, tag := range tags[sha] {
				p := m.state.Publications[tag]
				if p == nil {
					previous = sha
					continue
				}
				if !m.atDestination(repo, tag) {
					continue
				}
				if p.Status == "published" {
					previous = sha
					continue
				}
				if p.Status == "stopped" || p.NextAt > formatTime(at) {
					previous = sha
					continue
				}
				if !m.verified(sha) {
					continue
				}
				save := func() error {
					defer a.LockRepo(ctx, id)()
					state, err := read(a.Store, func(r *store.Reader) (*releaseState, error) { return releasesOf(r, id) })
					if err != nil {
						return err
					}
					state.Publications[tag] = p
					if err := a.putRelease(repo, state); err != nil {
						return err
					}
					a.Events.Publish("release", repo.Path, "")
					return nil
				}
				stage := func(step string) error {
					p.Status, p.Stage, p.Reason, p.NextAt = "running", step, "", ""
					return save()
				}
				run := func() error {
					if err := stage("assets"); err != nil {
						return err
					}
					manifest, err := build(ctx, repo, m, sha)
					if err != nil {
						return err
					}
					manifest.SHA, manifest.Tag, manifest.Kind = sha, tag, "preview"
					who, err := a.previewUser(service, repo)
					if err != nil {
						return err
					}
					if strings.HasPrefix(tag, "stable/") {
						previous = m.state.Released[m.latestStable(repo, tag)]
						source := manifest
						source.Tag = ""
						for _, name := range tags[sha] {
							if strings.HasPrefix(name, "preview/") {
								source.Tag = name
								break
							}
						}
						if err := a.upstream.github.previewPublished(service, who, p.Destination, source); err != nil {
							return err
						}
						manifest.Kind = "stable"
					}
					assets := []previewAsset{{"manifest.json", mustJSON(manifest)}}
					notes, err := a.previewNotes(ctx, repo, manifest, previous)
					if err != nil {
						return err
					}
					if err := stage("tag"); err != nil {
						return err
					}
					return a.upstream.github.publishPreview(service, who, p.Destination, tag, sha, notes, assets, stage)
				}
				if err := run(); err != nil {
					if service.Err() != nil {
						return service.Err()
					}
					p.fail(err, at.Add(time.Since(started)))
				} else {
					p.Status = "published"
					p.URL = a.upstream.github.web + "/" + p.Destination + "/releases/tag/" + githubEscape(tag, true)
				}
				return save()
			}
		}
		return nil
	})
}
