package branvil

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// Workspaces and their repositories: creation of managed bare repositories,
// settings, branches, and commits.

// RepoView is a repository as the API shows it.
type RepoView struct {
	PublishPreviews   bool         `json:"publish_previews,omitzero"`
	PreviewRegistered bool         `json:"preview_registered,omitzero"`
	Path              string       `json:"path"`
	DefaultBranch     string       `json:"default_branch"`
	CloneURL          string       `json:"clone_url"`
	URL               string       `json:"url"`
	ProtectedBranches []string     `json:"protected_branches"`
	RequiredApprovals uint64       `json:"required_approvals"`
	ReleasePlan       *ReleasePlan `json:"release_plan,omitempty"`
	AutoLand          bool         `json:"auto_land"`
	HoldWhileFailing  bool         `json:"hold_while_failing"`
	ReviewRounds      uint32       `json:"review_rounds"`
	CINetwork         bool         `json:"ci_network"`
	Responder         Responder    `json:"responder"`
	Labels            []string     `json:"labels"`
	// Upstream is the upstream it follows and publishes to, with what the
	// last poll found.
	Upstream *upstreamView `json:"upstream"`
	Archived bool          `json:"archived"`
	Revision uint64        `json:"revision"`
}

func (a *App) repoView(r *store.Reader, repo *Repo) (RepoView, error) {
	responder, err := a.responderFor(r, repo, nil)
	return RepoView{
		PublishPreviews: repo.PublishPreviews, PreviewRegistered: repo.PreviewCredential != "",
		Path: repo.Path, DefaultBranch: repo.DefaultBranch, CloneURL: a.BaseURL + "/git/" + repo.Path + ".git",
		URL: a.BaseURL + "/" + repo.Path, ProtectedBranches: repo.Protected(), RequiredApprovals: repo.RequiredApprovals,
		ReleasePlan: repo.ReleasePlan, AutoLand: repo.AutoLand, HoldWhileFailing: repo.HoldWhileFailing, ReviewRounds: repo.ReviewRounds,
		Upstream: a.upstreamView(repo), CINetwork: repo.CINetwork, Responder: responder, Labels: repo.Labels, Archived: repo.Archived, Revision: repo.Revision,
	}, err
}

func (a *App) readRepoView(repo *Repo) (RepoView, error) {
	return read(a.Store, func(r *store.Reader) (RepoView, error) { return a.repoView(r, repo) })
}

func checkLabels(labels []string) error {
	for i, l := range labels {
		if strings.TrimSpace(l) == "" || len(l) > 64 || strings.ContainsFunc(l, unicode.IsControl) {
			return errInvalid("'%s' is not a valid label.", l)
		}
		if slices.Contains(labels[:i], l) {
			return errInvalid("Label '%s' is listed twice.", l)
		}
	}
	return nil
}

// visible loads a repository for the owner or an agent.
func (a *App) visible(c *caller, path string) (*Repo, error) {
	if err := c.requireAgentOrOwner(); err != nil {
		return nil, err
	}
	return read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByPath(r, path) })
}

func (a *App) getRepo(c *caller, path string) (RepoView, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return RepoView{}, err
	}
	return a.readRepoView(repo)
}

func (a *App) listRepos(c *caller, page *pageReq) (Page[RepoView], error) {
	if err := c.requireAgentOrOwner(); err != nil {
		return Page[RepoView]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[RepoView], error) {
		repos, err := store.PrefixAll[Repo](r, store.Repos, nil)
		if err != nil {
			return Page[RepoView]{}, err
		}
		items := make([]positioned[RepoView], len(repos))
		for i := range repos {
			view, err := a.repoView(r, &repos[i])
			if err != nil {
				return Page[RepoView]{}, err
			}
			items[i] = positioned[RepoView]{[]byte(fold(repos[i].Path)), view}
		}
		slices.SortStableFunc(items, func(x, y positioned[RepoView]) int { return strings.Compare(string(x.pos), string(y.pos)) })
		return slicePage(page, items), nil
	})
}

// NewRepo is a repository to create.
type NewRepo struct {
	Path          string   `json:"path"`
	DefaultBranch *string  `json:"default_branch"`
	Labels        []string `json:"labels,omitzero"`
}

func (a *App) createRepo(ctx context.Context, c *caller, input NewRepo) (RepoView, error) {
	actor := &c.member.Kind
	if err := c.requireOwner(); err != nil {
		return RepoView{}, err
	}
	if err := validatePath(input.Path); err != nil {
		return RepoView{}, err
	}
	if err := checkLabels(input.Labels); err != nil {
		return RepoView{}, err
	}
	branch := "main"
	if input.DefaultBranch != nil {
		branch = *input.DefaultBranch
	}
	if !validBranch(branch) {
		return RepoView{}, errInvalid("%s is not a valid branch name.", branch)
	}
	var repo *Repo
	// Repository creation is serialized so the disk and the path index agree.
	err := a.Locked(ctx, "<create>", func(ctx context.Context) (err error) {
		repo, err = a.createLocked(ctx, input.Path, branch, input.Labels)
		return err
	})
	if err != nil {
		return RepoView{}, err
	}
	a.Events.PublishAs("repo", repo.Path, "", actor)
	return a.readRepoView(repo)
}

func (a *App) createLocked(ctx context.Context, requested, branch string, labels []string) (*Repo, error) {
	ws, name, _ := strings.Cut(requested, "/")
	type found struct {
		workspace *Workspace
		taken     bool
	}
	f, err := read(a.Store, func(r *store.Reader) (found, error) {
		workspace, err := workspaceByName(r, ws)
		if err != nil {
			return found{}, err
		}
		_, taken, err := pathID(r, "repo", requested)
		return found{workspace, taken}, err
	})
	if err != nil {
		return nil, err
	}
	if f.taken {
		return nil, errConflict("Repository %s already exists.", requested)
	}
	// The path spells the workspace as the workspace does.
	path := f.workspace.Name + "/" + name
	dir := a.Layout.RepoDir(path)
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		return nil, errConflict("%s exists on disk without a repository record; move it away first.", dir)
	}
	if err := a.git.initBare(ctx, dir, branch); err != nil {
		return nil, err
	}
	repo := &Repo{
		ID: newID("repo"), Path: path, Workspace: f.workspace.ID, DefaultBranch: branch, ProtectedBranches: []string{},
		RequiredApprovals: 1, ReviewRounds: 3, Labels: append([]string{}, labels...), Revision: 1, CreatedAt: now(),
	}
	err = a.Store.Write(func(w *store.Writer) error {
		current, err := workspaceByName(&w.Reader, ws)
		if err != nil {
			return err
		}
		if current.ID != repo.Workspace {
			return errConflict("Workspace %s changed.", ws)
		}
		return putIndexed(w, store.Repos, idKey(repo.ID), nil, repo, repoIndex(repo))
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return repo, nil
}

// RepoPatch changes a repository's settings at its revision.
type RepoPatch struct {
	PublishPreviews   *bool           `json:"publish_previews,omitempty"`
	PreviewApp        *githubIdentity `json:"preview_app,omitempty"`
	previewKey        string
	Revision          uint64             `json:"revision"`
	DefaultBranch     *string            `json:"default_branch"`
	RequiredApprovals *uint64            `json:"required_approvals"`
	ReleasePlan       *ReleasePlan       `json:"release_plan,omitempty"`
	AutoLand          *bool              `json:"auto_land"`
	HoldWhileFailing  *bool              `json:"hold_while_failing"`
	ReviewRounds      *uint32            `json:"review_rounds"`
	ProtectedBranches *[]string          `json:"protected_branches"`
	CINetwork         *bool              `json:"ci_network"`
	Responder         base.Maybe[string] `json:"responder,omitzero"`
	Labels            *[]string          `json:"labels"`
	Archived          *bool              `json:"archived"`
}

func (a *App) updateRepo(ctx context.Context, c *caller, path string, patch RepoPatch) (RepoView, error) {
	actor := &c.member.Kind
	if err := c.requireOwner(); err != nil {
		return RepoView{}, err
	}
	repo, err := a.visible(c, path)
	if err != nil {
		return RepoView{}, err
	}
	branches := []string{}
	if patch.DefaultBranch != nil {
		branches = append(branches, *patch.DefaultBranch)
	}
	if patch.ProtectedBranches != nil {
		branches = append(branches, *patch.ProtectedBranches...)
	}
	for _, b := range branches {
		if !validBranch(b) {
			return RepoView{}, errInvalid("%s is not a valid branch name.", b)
		}
	}
	if patch.Labels != nil {
		if err := checkLabels(*patch.Labels); err != nil {
			return RepoView{}, err
		}
	}
	if n := patch.ReviewRounds; n != nil && (*n < 1 || *n > 20) {
		return RepoView{}, errInvalid("review_rounds must be within 1–20.")
	}
	// HEAD follows the default branch: under the lock, to its end.
	var updated *Repo
	err = a.Finish(ctx, func(ctx context.Context) (err error) {
		if patch.PublishPreviews != nil || patch.PreviewApp != nil || patch.Archived != nil {
			release, err := a.upstream.previews.lock(ctx, repo.ID)
			if err != nil {
				return err
			}
			defer release()
		}
		unlock, err := a.upstream.settings.lock(ctx, repo.ID)
		if err != nil {
			return err
		}
		defer unlock()
		defer a.LockRepo(ctx, repo.ID)()
		if patch.PreviewApp != nil {
			if patch.PublishPreviews == nil || !*patch.PublishPreviews || repo.Upstream == nil {
				return errInvalid("Enable GitHub releases for a repository with an upstream.")
			}
			if err := checkRepoRevision(repo, &patch.Revision); err != nil {
				return err
			}
			if err := (upstreamCredential{App: patch.PreviewApp}).validate(); err != nil {
				return err
			}
			if _, err := githubJWT(patch.PreviewApp, time.Now()); err != nil {
				return errInvalid("Invalid GitHub App identity.")
			}
			if a.secrets.Vault == nil {
				return errUnavailable("GitHub credential vault unavailable.")
			}
			patch.previewKey = a.secrets.name("preview", repo.ID, newID("credential"))
			if err := a.secrets.Vault.Set(patch.previewKey, string(mustJSON(patch.PreviewApp))); err != nil {
				return err
			}
		}
		if updated, err = a.updateRecord(repo.ID, patch); err != nil {
			if patch.previewKey != "" {
				err = errors.Join(err, a.secrets.Vault.Delete(patch.previewKey))
			}
			return err
		}
		if patch.previewKey != "" && repo.PreviewCredential != "" {
			if err := a.secrets.Vault.Delete(repo.PreviewCredential); err != nil {
				return err
			}
		}
		if updated.DefaultBranch != repo.DefaultBranch {
			return a.git.setHead(ctx, a.Layout.RepoDir(updated.Path), updated.DefaultBranch)
		}
		return nil
	})
	if err != nil {
		return RepoView{}, err
	}
	a.Events.PublishAs("repo", updated.Path, "", actor)
	return a.readRepoView(updated)
}

func (a *App) updateRecord(id string, patch RepoPatch) (*Repo, error) {
	return write(a.Store, func(w *store.Writer) (*Repo, error) {
		r, err := repoByID(&w.Reader, id)
		if err != nil {
			return nil, err
		}
		if r.Revision != patch.Revision {
			return nil, errConflict("Repository %s is at revision %d, not %d.", r.Path, r.Revision, patch.Revision)
		}
		// An archived repository changes only by being unarchived.
		if patch.Archived == nil || *patch.Archived {
			if err := writable(r); err != nil {
				return nil, err
			}
		}
		if patch.Archived != nil {
			r.Archived = *patch.Archived
			if r.Archived {
				if err := StopArchived(w, r, now()); err != nil {
					return nil, err
				}
			}
		}
		if b := patch.DefaultBranch; b != nil && *b != r.DefaultBranch {
			if r.Upstream != nil {
				return nil, errConflict("%s follows its upstream's default branch; remove the upstream to change it.", r.Path)
			}
			r.DefaultBranch = *b
		}
		if patch.Responder.Set {
			r.Responder = nil
			if name := patch.Responder.Value; name != nil {
				var m Member
				found, err := w.Get(store.Members, memberKey(*name), &m)
				if err != nil || !found {
					return nil, cmpErr(err, errInvalid("Responder must be an existing agent."))
				}
				if m.Kind != MemberAgent {
					return nil, errInvalid("Responder must be an agent.")
				}
				r.Responder = &m.Name
			}
		}
		set(&r.RequiredApprovals, patch.RequiredApprovals)
		set(&r.HoldWhileFailing, patch.HoldWhileFailing)
		set(&r.ReviewRounds, patch.ReviewRounds)
		if plan := patch.ReleasePlan; plan != nil {
			rule, why := plan.rule()
			if why != "" {
				return nil, errInvalid("%s", why)
			}
			old, _ := r.ReleasePlan.rule()
			if old.scheduleKey() != rule.scheduleKey() {
				r.ReleasePlan = &ReleasePlan{rule.schedule, rule.zone.String()}
				state, err := releasesOf(&w.Reader, id)
				if err != nil {
					return nil, err
				}
				state.reset(rule, time.Now())
				if err = w.Put(store.CIReleases, idKey(id), state); err != nil {
					return nil, err
				}
			}
		}
		if patch.previewKey != "" {
			r.PreviewCredential = patch.previewKey
		}
		set(&r.PublishPreviews, patch.PublishPreviews)
		if r.PublishPreviews && (r.Upstream == nil || r.Upstream.Provider != "github" || r.PreviewCredential == "") {
			return nil, errInvalid("GitHub releases require an upstream and a dedicated GitHub App.")
		}
		set(&r.AutoLand, patch.AutoLand)
		set(&r.ProtectedBranches, patch.ProtectedBranches)
		set(&r.CINetwork, patch.CINetwork)
		set(&r.Labels, patch.Labels)
		r.Revision++
		return r, w.Put(store.Repos, idKey(r.ID), r)
	})
}

// set sets *field to *value when value is given.
func set[T any](field *T, value *T) {
	if value != nil {
		*field = *value
	}
}

// BranchView is a branch and its tip.
type BranchView struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

func (a *App) branch(ctx context.Context, c *caller, path, branch string) (BranchView, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return BranchView{}, err
	}
	notFound := errNotFound("Branch %s was not found in %s.", branch, repo.Path)
	if !validBranch(branch) {
		return BranchView{}, notFound
	}
	tips, err := a.git.branchTips(ctx, a.Layout.RepoDir(repo.Path))
	if err != nil {
		return BranchView{}, err
	}
	sha, ok := tips[branch]
	if !ok {
		return BranchView{}, notFound
	}
	return BranchView{branch, sha}, nil
}

// CommitView is a commit as the API shows it.
type CommitView struct {
	SHA          string   `json:"sha"`
	Message      string   `json:"message"`
	Author       string   `json:"author"`
	AuthorMember *string  `json:"author_member"`
	AuthoredAt   string   `json:"authored_at"`
	Parents      []string `json:"parents"`
}

func (a *App) commit(ctx context.Context, c *caller, path, sha string) (CommitView, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return CommitView{}, err
	}
	notFound := errNotFound("Commit %s was not found in %s.", sha, repo.Path)
	if !isSHA(sha) {
		return CommitView{}, notFound
	}
	info, err := a.git.commitInfo(ctx, a.Layout.RepoDir(repo.Path), sha)
	if err != nil || info == nil {
		return CommitView{}, cmpErr(err, notFound)
	}
	at, err := parseTime(info.AuthoredAt)
	if err != nil {
		at = info.AuthoredAt
	}
	authors, err := a.commitAuthors()
	if err != nil {
		return CommitView{}, err
	}
	return CommitView{SHA: info.SHA, Message: info.Message, Author: info.Author, AuthorMember: authors.member(info.AuthorEmail), AuthoredAt: at, Parents: info.Parents}, nil
}

// ---------------------------------------------------------------- workspaces

// WorkspaceView is a workspace as the API shows it.
type WorkspaceView struct {
	Name string `json:"name"`
	// Lanes are the lanes of its board.
	Lanes []string `json:"lanes"`
}

func workspaceView(w *Workspace) WorkspaceView { return WorkspaceView{w.Name, lanes} }

func (a *App) getWorkspace(c *caller, name string) (WorkspaceView, error) {
	w, err := a.visibleWorkspace(c, name)
	if err != nil {
		return WorkspaceView{}, err
	}
	return workspaceView(w), nil
}

// visibleWorkspace loads a workspace for the owner or an agent.
func (a *App) visibleWorkspace(c *caller, name string) (*Workspace, error) {
	if err := c.requireAgentOrOwner(); err != nil {
		return nil, err
	}
	return read(a.Store, func(r *store.Reader) (*Workspace, error) { return workspaceByName(r, name) })
}

func (a *App) listWorkspaces(c *caller, page *pageReq) (Page[WorkspaceView], error) {
	if err := c.requireAgentOrOwner(); err != nil {
		return Page[WorkspaceView]{}, err
	}
	all, err := read(a.Store, func(r *store.Reader) ([]Workspace, error) {
		return store.PrefixAll[Workspace](r, store.Workspaces, nil)
	})
	if err != nil {
		return Page[WorkspaceView]{}, err
	}
	items := make([]positioned[WorkspaceView], len(all))
	for i := range all {
		items[i] = positioned[WorkspaceView]{[]byte(fold(all[i].Name)), workspaceView(&all[i])}
	}
	slices.SortStableFunc(items, func(x, y positioned[WorkspaceView]) int { return strings.Compare(string(x.pos), string(y.pos)) })
	return slicePage(page, items), nil
}

// NewWorkspace is a workspace to create.
type NewWorkspace struct {
	Name string `json:"name"`
}

func (a *App) createWorkspace(c *caller, input NewWorkspace) (WorkspaceView, error) {
	if err := c.requireOwner(); err != nil {
		return WorkspaceView{}, err
	}
	return write(a.Store, func(w *store.Writer) (WorkspaceView, error) {
		if _, taken, err := pathID(&w.Reader, "workspace", input.Name); err != nil || taken {
			return WorkspaceView{}, cmpErr(err, errConflict("Workspace %s already exists.", input.Name))
		}
		ws, err := InsertWorkspace(w, input.Name, nil)
		if err != nil {
			return WorkspaceView{}, err
		}
		return workspaceView(ws), nil
	})
}

// InsertWorkspace inserts a workspace in a write transaction.
func InsertWorkspace(w *store.Writer, name string, executionRoot *string) (*Workspace, error) {
	if !validName(name) {
		return nil, errInvalid("'%s' is not a valid workspace name.", name)
	}
	ws := &Workspace{ID: newID("ws"), Name: name, ExecutionRoot: executionRoot, CreatedAt: now()}
	return ws, putIndexed(w, store.Workspaces, idKey(ws.ID), nil, ws, workspaceIndex(ws))
}
