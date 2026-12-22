package branvil

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

type promotion struct {
	Name     string        `json:"name"`
	Previous string        `json:"previous"`
	Changes  []string      `json:"changes"`
	Manual   []previewStep `json:"manual"`
	Reason   string        `json:"reason,omitempty"`
	Required string        `json:"required,omitempty"`
}

func (m *releaseMain) latestStable(except string) string {
	tags := m.tags()
	for _, sha := range m.history {
		for _, tag := range tags[sha] {
			if tag != except && strings.HasPrefix(tag, "stable/") && m.state.Publications[tag] != nil {
				return tag
			}
		}
	}
	return ""
}

func (m *releaseMain) eligible(repo *Repo, tag, latest string) bool {
	p := m.state.Publications[tag]
	sha := m.state.Released[tag]
	if !repo.PublishPreviews || repo.Upstream == nil || !strings.HasPrefix(tag, "preview/") || p == nil || p.Status != "published" || p.Destination != repo.Upstream.Repository || m.refs["refs/tags/"+tag] != sha || !m.verified(sha) {
		return false
	}
	index := slices.Index(m.history, sha)
	if index < 0 || latest == "" {
		return index >= 0
	}
	last := m.state.Publications[latest]
	return last.Status == "published" && last.Destination == p.Destination && index < slices.Index(m.history, m.state.Released[latest])
}

func (a *App) promote(ctx context.Context, c *caller, path string, input *releaseInput) (*releaseView, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	unlock, err := a.upstream.previews.lock(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	repo, err = read(a.Store, func(r *store.Reader) (*Repo, error) { return writableByID(r, repo.ID) })
	if err != nil {
		return nil, err
	}
	m, err := a.releaseMain(ctx, repo)
	if err != nil {
		return nil, err
	}
	latest := m.latestStable("")
	if !m.eligible(repo, input.Promote, latest) {
		return nil, errConflictCode("promotion_blocked", "The preview cannot be promoted.")
	}
	rule, _, err := a.releaseRuleAt(ctx, repo, m.tip)
	if err != nil {
		return nil, err
	}
	rule.prefix = "stable/"
	plan := promotion{Name: m.nextName(rule, time.Now()), Previous: latest, Changes: []string{}, Manual: []previewStep{}}
	sha := m.state.Released[input.Promote]
	plan.check(ctx, a, repo, m, input.Promote, sha)
	if input.Confirm == "" {
		return &releaseView{Promotion: &plan}, nil
	}
	if plan.Reason != "" || input.Confirm != plan.Name {
		return nil, errConflictCode("promotion_blocked", "Cannot publish this stable release.")
	}
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		current, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return writableByID(r, repo.ID) })
		if err != nil {
			return err
		}
		fresh, err := a.releaseMain(ctx, current)
		if err != nil {
			return err
		}
		if current.Revision != repo.Revision || fresh.latestStable("") != latest || !fresh.eligible(current, input.Promote, latest) || fresh.state.Released[input.Promote] != sha {
			return errConflictCode("promotion_blocked", "Release history changed.")
		}
		return a.releaseCommit(ctx, current, fresh, plan.Name, sha)
	})
	if err != nil {
		return nil, err
	}
	return a.releases(ctx, c, path, nil, nil)
}

func (p *promotion) check(ctx context.Context, a *App, repo *Repo, m *releaseMain, tag, sha string) {
	p.Reason = "manifest"
	manifest, err := a.previewHistory(ctx, repo, m, sha)
	if err != nil {
		return
	}
	dir := a.Layout.RepoDir(repo.Path)
	previous := m.state.Released[p.Previous]
	from := [3]uint64{manifest.Branvil.From, manifest.Shared.From, manifest.Local.From}
	var version uint64
	if previous != "" {
		prior, err := a.previewHistory(ctx, repo, m, previous)
		if err != nil {
			return
		}
		from = [3]uint64{prior.Branvil.To, prior.Shared.To, prior.Local.To}
		if n := len(prior.Manual); n > 0 {
			version = prior.Manual[n-1].Version
		}
		titles, err := a.git.runOK(ctx, dir, "log", "--first-parent", "--format=%s", previous+".."+sha, "--")
		if err != nil {
			return
		}
		p.Changes = lines(titles)
	}
	for _, step := range manifest.Manual {
		if step.Version > version {
			p.Manual = append(p.Manual, step)
		}
	}
	tags := m.tags()
	for _, required := range manifest.Required {
		if required == sha || previous != "" && slices.Index(m.history, required) >= slices.Index(m.history, previous) {
			continue
		}
		for _, name := range tags[required] {
			if strings.HasPrefix(name, "preview/") {
				p.Reason = "required"
				p.Required = name
				return
			}
		}
		return
	}
	path, err := a.git.runOK(ctx, dir, "show", sha+":"+previewBaseline)
	if err != nil || base.MissingConversion(path, from, [3]uint64{manifest.Branvil.To, manifest.Shared.To, manifest.Local.To}) != "" {
		p.Reason = "conversion"
		return
	}
	manifest.Tag, manifest.SHA, manifest.Kind = tag, sha, "preview"
	who, err := a.previewUser(ctx, repo)
	if err != nil {
		p.Reason = "permission"
		return
	}
	if _, err = a.upstream.github.previewFiles(ctx, who, repo.Upstream.Repository, &manifest, false); err != nil {
		p.Reason = "files"
		if errors.Is(err, errInvalidManifest) {
			p.Reason = "manifest"
		}
		var remote *githubError
		if errors.As(err, &remote) && !githubMissing(err) {
			p.Reason = "network"
			if remote.status == 401 || remote.status == 403 {
				p.Reason = "permission"
			}
		}
		return
	}
	if _, err = a.previewNotes(ctx, repo, manifest, previous); err != nil {
		return
	}
	p.Reason = ""
}
