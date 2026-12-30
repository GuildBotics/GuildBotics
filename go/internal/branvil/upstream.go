package branvil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
)

type upstreamSync struct {
	github                                     *githubHost
	accounts, settings, pulls, polls, previews keyedLocks
	wake                                       chan struct{}
	mu                                         sync.Mutex
	following                                  map[string]followingView
}

type followingView struct {
	Tip        *string `json:"tip"`
	CheckedAt  *string `json:"checked_at"`
	FollowedAt *string `json:"followed_at"`
	Error      *string `json:"error"`
	Stopped    *string `json:"stopped"`
}

type upstreamView struct {
	Upstream
	Host      string        `json:"host"`
	URL       string        `json:"url"`
	Following followingView `json:"following"`
}

func (a *App) upstreamView(repo *Repo) *upstreamView {
	if repo.Upstream == nil {
		return nil
	}
	a.upstream.mu.Lock()
	defer a.upstream.mu.Unlock()
	return &upstreamView{*repo.Upstream, "GitHub", a.upstream.github.web + "/" + repo.Upstream.Repository, a.upstream.following[repo.ID]}
}

func (u *upstreamSync) signal() {
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func upstreamProvider(provider string) error {
	if provider != "github" {
		return errInvalid("Unknown upstream code host %s.", provider)
	}
	return nil
}

func noUpstreamAccount() error {
	return errConflictCode("no_account", "No member has an account on that host in GuildBotics to read it with; set one first (an agent's bot account is enough).")
}

func githubAccount(member *Member) (Account, bool) {
	for _, account := range member.Accounts {
		if account.Provider == "github" {
			return account, true
		}
	}
	return Account{}, false
}

func pickGitHubReader(r *store.Reader) (string, error) {
	members, err := store.PrefixAll[Member](r, store.Members, nil)
	if err != nil {
		return "", err
	}
	slices.SortFunc(members, func(a, b Member) int {
		if a.Kind == MemberOwner && b.Kind != MemberOwner {
			return 1
		}
		if a.Kind != MemberOwner && b.Kind == MemberOwner {
			return -1
		}
		return strings.Compare(fold(a.Name), fold(b.Name))
	})
	for _, member := range members {
		if _, ok := githubAccount(&member); ok {
			return member.Name, nil
		}
	}
	return "", nil
}

func (a *App) upstreamUser(ctx context.Context, name string) (upstreamUser, error) {
	unlock, err := a.upstream.accounts.lock(ctx, fold(name))
	if err != nil {
		return upstreamUser{}, err
	}
	defer unlock()
	m, err := read(a.Store, func(r *store.Reader) (*Member, error) { return memberByName(r, name) })
	if err != nil {
		return upstreamUser{}, noUpstreamAccount()
	}
	if _, ok := githubAccount(m); !ok {
		return upstreamUser{}, errConflictCode("no_account", "%s", base.T("en", "integrations.branvil.api.github_account_missing", "member", m.Name))
	}
	if a.secrets.Vault == nil {
		return upstreamUser{}, errConflictCode("no_account", "The GitHub credential vault is unavailable.")
	}
	raw, found, err := a.secrets.Vault.Get(a.secrets.Account(m.Name, "github"))
	if err != nil {
		return upstreamUser{}, errConflictCode("no_account", "%s", base.T("en", "integrations.branvil.api.github_read", "member", m.Name, "reason", err.Error()))
	}
	if !found {
		return upstreamUser{}, errConflictCode("no_account", "The GitHub credential of %s is not on this machine (backups do not carry it); set it again.", m.Name)
	}
	var c upstreamCredential
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return upstreamUser{}, errConflictCode("no_account", "%s",
			base.RecordDecodeError("", "GitHub credential for "+m.Name, err))
	}
	if c.validate() != nil {
		return upstreamUser{}, errConflictCode("no_account", "The GitHub credential of %s is malformed.", m.Name)
	}
	token, err := a.upstream.github.token(ctx, c)
	if err != nil {
		return upstreamUser{}, errConflictCode("no_account", "%s", err)
	}
	return upstreamUser{m.Name, token}, nil
}

func (a *App) changeGitHubAccount(ctx context.Context, c *caller, name, provider string, credential *upstreamCredential) (MemberView, error) {
	if err := c.requireOwner(); err != nil {
		return MemberView{}, err
	}
	if err := upstreamProvider(provider); err != nil {
		return MemberView{}, err
	}
	member, err := read(a.Store, func(r *store.Reader) (*Member, error) { return memberByName(r, name) })
	if err != nil {
		return MemberView{}, err
	}
	var account *Account
	if credential != nil {
		if member.Kind == MemberRunner {
			return MemberView{}, errInvalid("A runner has no upstream account.")
		}
		if err = credential.validate(); err != nil {
			return MemberView{}, err
		}
		login, err := a.upstream.github.check(ctx, member.Name, *credential)
		if err != nil {
			var hostErr *githubError
			if errors.As(err, &hostErr) && hostErr.status >= 400 && hostErr.status < 500 {
				return MemberView{}, errInvalid("%s", err)
			}
			return MemberView{}, errUnavailable("%s", err)
		}
		kind := "token"
		if credential.App != nil {
			kind = "app"
		}
		account = &Account{Provider: provider, Login: login, Kind: kind, SetAt: now()}
	}
	var affected []string
	err = a.Finish(ctx, func(ctx context.Context) error {
		unlock, err := a.upstream.accounts.lock(ctx, fold(member.Name))
		if err != nil {
			return err
		}
		defer unlock()
		vault := a.secrets.Vault
		if vault == nil {
			return errUnavailable("The GitHub credential vault is unavailable.")
		}
		key := a.secrets.Account(member.Name, provider)
		prior, found, err := vault.Get(key)
		if err != nil {
			return errUnavailable("%s", base.T("en", "integrations.branvil.api.github_read", "member", member.Name, "reason", err.Error()))
		}
		if credential == nil {
			err = vault.Delete(key)
		} else {
			err = vault.Set(key, string(mustJSON(credential)))
		}
		if err != nil {
			return errUnavailable("%s", base.T("en", "integrations.branvil.api.github_write", "member", member.Name, "reason", err.Error()))
		}
		updated, err := write(a.Store, func(w *store.Writer) (*Member, error) {
			m, err := memberByName(&w.Reader, member.Name)
			if err != nil {
				return nil, err
			}
			m.Accounts = slices.DeleteFunc(m.Accounts, func(a Account) bool { return a.Provider == provider })
			if account != nil {
				m.Accounts = append(m.Accounts, *account)
			}
			if err = w.Put(store.Members, memberKey(m.Name), m); err != nil {
				return nil, err
			}
			repos, err := store.PrefixAll[Repo](&w.Reader, store.Repos, nil)
			if err != nil {
				return nil, err
			}
			for _, r := range repos {
				u := r.Upstream
				if u == nil || u.Provider != provider {
					continue
				}
				affected = append(affected, r.Path)
				if (account == nil && u.Reader.Member == m.Name) || (account != nil && u.Reader.Member == "") {
					reader, err := pickGitHubReader(&w.Reader)
					if err != nil {
						return nil, err
					}
					u.Reader = UpstreamReader{Member: reader}
					r.Revision++
					if err = w.Put(store.Repos, idKey(r.ID), &r); err != nil {
						return nil, err
					}
				}
			}
			return m, nil
		})
		if err != nil {
			var restore error
			if found {
				restore = vault.Set(key, prior)
			} else {
				restore = vault.Delete(key)
			}
			if restore != nil {
				return errUnavailable("%s", base.T("en", "integrations.branvil.api.github_restore", "member", member.Name, "reason", restore.Error()))
			}
			return err
		}
		member = updated
		return nil
	})
	if err != nil {
		return MemberView{}, err
	}
	for _, repo := range affected {
		a.Events.Publish("repo", repo, "")
	}
	a.upstream.signal()
	return memberView(member), nil
}

type upstreamInput struct {
	Provider   string             `json:"provider"`
	Repository string             `json:"repository"`
	Revision   *uint64            `json:"revision"`
	Reader     base.Maybe[string] `json:"reader"`
}

func checkRepoRevision(repo *Repo, revision *uint64) error {
	if revision != nil && *revision != repo.Revision {
		return errConflictCode("repo_settings_changed", "Repository settings changed since they were loaded.")
	}
	return nil
}

func (a *App) setUpstream(ctx context.Context, c *caller, path string, input *upstreamInput, revision *uint64) (RepoView, error) {
	if err := c.requireOwner(); err != nil {
		return RepoView{}, err
	}
	repo, err := a.visible(c, path)
	if err != nil {
		return RepoView{}, err
	}
	id := repo.ID
	err = a.Finish(ctx, func(ctx context.Context) error {
		release, err := a.upstream.previews.lock(ctx, id)
		if err != nil {
			return err
		}
		defer release()
		unlock, err := a.upstream.settings.lock(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
		repo, err = read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, id) })
		if err != nil {
			return err
		}
		if err = writable(repo); err != nil {
			return err
		}
		if err = checkRepoRevision(repo, revision); err != nil {
			return err
		}
		var setting *Upstream
		keep := func() error {
			if repo.RetiredPreviewKey != "" {
				if err := a.removeRetiredPreviewKey(id, repo.RetiredPreviewKey); err != nil {
					return err
				}
			}
			repo, err = write(a.Store, func(w *store.Writer) (*Repo, error) {
				current, err := repoByID(&w.Reader, id)
				if err != nil {
					return nil, err
				}
				if err = checkRepoRevision(current, revision); err != nil {
					return nil, err
				}
				if equalPtr(current.Upstream, setting) {
					return current, nil
				}
				if current.Upstream != nil && (setting == nil || setting.Repository != current.Upstream.Repository) {
					if current.PreviewCredential != "" && a.secrets.Vault == nil {
						return nil, errUnavailable("GitHub credential vault unavailable.")
					}
					current.RetiredPreviewKey = current.PreviewCredential
					current.PublishPreviews = false
					current.PreviewCredential = ""
				}
				current.Upstream = setting
				current.Revision++
				return current, w.Put(store.Repos, idKey(id), current)
			})
			if err == nil && repo.RetiredPreviewKey != "" {
				if cleanup := a.removeRetiredPreviewKey(id, repo.RetiredPreviewKey); cleanup != nil {
					slog.Warn("preview credential cleanup pending", "repo", id)
				}
			}
			return err
		}
		if input != nil {
			if err = upstreamProvider(input.Provider); err != nil {
				return err
			}
			if !githubRepo.MatchString(input.Repository) {
				return errInvalid("'%s' is not a GitHub repository name (owner/name).", input.Repository)
			}
			setting = &Upstream{Provider: input.Provider, Repository: input.Repository}
			if input.Reader.Value != nil {
				member, err := read(a.Store, func(r *store.Reader) (*Member, error) { return memberByName(r, *input.Reader.Value) })
				if err != nil {
					return err
				}
				setting.Reader = UpstreamReader{Member: member.Name, Chosen: true}
			} else if !input.Reader.Set && repo.Upstream != nil && repo.Upstream.Provider == setting.Provider {
				setting.Reader = repo.Upstream.Reader
			} else {
				setting.Reader.Member, err = read(a.Store, pickGitHubReader)
				if err != nil {
					return err
				}
			}
			if setting.Reader.Member == "" {
				return noUpstreamAccount()
			}
			who, err := a.upstreamUser(ctx, setting.Reader.Member)
			if err != nil {
				return err
			}
			if err = a.followGitHub(ctx, repo, setting, who, keep); err != nil {
				return err
			}
		}
		if input == nil {
			defer a.LockRepo(ctx, id)()
			if err = keep(); err != nil {
				return err
			}
		}
		if setting == nil {
			a.upstream.mu.Lock()
			delete(a.upstream.following, id)
			a.upstream.mu.Unlock()
		}
		return err
	})
	if err != nil {
		return RepoView{}, err
	}
	a.Events.Publish("repo", repo.Path, "")
	a.upstream.signal()
	return a.readRepoView(repo)
}

func (g *Git) upstreamCommand(ctx context.Context, dir string, who upstreamUser, args ...string) (*Output, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, errInternal(err)
	}
	env := []string{"GIT_ASKPASS=" + exe, upstreamAskpassEnv + "=1", upstreamUsernameEnv + "=x-access-token", upstreamPasswordEnv + "=" + who.token, "GIT_SSH_COMMAND=ssh -o BatchMode=yes"}
	return g.runEnv(ctx, dir, env, append([]string{"-c", "credential.helper=", "-c", "core.askPass=", "-c", "protocol.allow=never", "-c", "protocol.http.allow=always", "-c", "protocol.https.allow=always"}, args...)...)
}

func upstreamGitFailure(out *Output, token string) string {
	first := ""
	for _, line := range lines(out.Stderr) {
		line = strings.TrimSpace(line)
		if first == "" {
			first = line
		}
		if strings.HasPrefix(line, "fatal:") || strings.HasPrefix(line, "error:") && !strings.Contains(line, "failed to push some refs") {
			return redactUpstream(line, token)
		}
	}
	if first == "" {
		first = "git failed without a message"
	}
	return redactUpstream(first, token)
}

func (a *App) followGitHub(ctx context.Context, repo *Repo, setting *Upstream, who upstreamUser, keep func() error) error {
	branch := repo.DefaultBranch
	tip, err := a.upstream.github.branchTip(ctx, who, setting.Repository, branch)
	var moved bool
	if err == nil && tip == "" {
		err = errUnavailable("GitHub %s has no branch %s.", setting.Repository, branch)
	}
	if err == nil {
		tip, moved, err = a.followGitHubTip(ctx, repo, setting, who, tip, keep)
	}
	at := now()
	a.upstream.mu.Lock()
	view := a.upstream.following[repo.ID]
	view.CheckedAt = &at
	view.Error, view.Stopped = nil, nil
	if err != nil {
		message := err.Error()
		if e, ok := err.(*AppError); ok {
			message = e.Message
		}
		if e, ok := err.(*AppError); ok && e.Code == "upstream_diverged" {
			view.Stopped = &message
		} else {
			view.Error = &message
		}
	} else {
		view.Tip = &tip
		if moved || view.FollowedAt == nil {
			view.FollowedAt = &at
		}
	}
	if keep == nil || err == nil {
		old := a.upstream.following[repo.ID]
		a.upstream.following[repo.ID] = view
		a.upstream.mu.Unlock()
		if !equalPtr(old.Tip, view.Tip) || !equalPtr(old.Error, view.Error) || !equalPtr(old.Stopped, view.Stopped) {
			a.Events.Publish("upstream", repo.Path, "")
		}
	} else {
		a.upstream.mu.Unlock()
	}
	if _, ok := err.(*githubError); ok {
		return errUnavailable("%s", err)
	}
	return err
}

func (a *App) followGitHubTip(ctx context.Context, repo *Repo, setting *Upstream, who upstreamUser, tip string, keep func() error) (string, bool, error) {
	dir := a.Layout.RepoDir(repo.Path)
	branch := repo.DefaultBranch
	ref := "refs/heads/" + branch
	tips, err := a.git.allRefs(ctx, dir)
	if err != nil {
		return "", false, err
	}
	hidden := "refs/branvil/upstream/" + branch
	theirs := tip
	if tips[ref] != tip {
		out, err := a.git.upstreamCommand(ctx, dir, who, "fetch", "--no-tags", "--quiet", "--", a.upstream.github.git+"/"+setting.Repository+".git", "+"+ref+":"+hidden)
		if err != nil {
			return "", false, err
		}
		if !out.ok() {
			return "", false, errUnavailable("%s", upstreamGitFailure(out, who.token))
		}
		theirs, err = a.git.runOK(ctx, dir, "rev-parse", hidden)
		if err != nil {
			return "", false, err
		}
	}
	defer a.LockRepo(ctx, repo.ID)()
	tips, err = a.git.allRefs(ctx, dir)
	if err != nil {
		return "", false, err
	}
	ours := tips[ref]
	if ours == theirs {
		if keep != nil {
			err = keep()
		}
		return theirs, false, err
	}
	// If the local branch changed after the first read, the expected tip must
	// still be an ancestor of the fetched tip. The update below uses a lease.
	if ours != "" {
		ok, err := a.git.ancestor(ctx, dir, ours, theirs)
		if err != nil {
			return "", false, err
		}
		if !ok {
			return "", false, errConflictCode("upstream_diverged", "This server's %s has commits GitHub's lacks; following stopped and nothing was overwritten.", branch)
		}
	} else {
		ours = zeroSHA
	}
	if _, err = a.git.runOK(ctx, dir, "update-ref", "-m", "branvil: follow upstream", ref, theirs, ours); err != nil {
		return "", false, err
	}
	if err = a.recordRefs(ctx, repo, nil); err == nil && keep != nil {
		err = keep()
	}
	return theirs, true, err
}

func (g *Git) ancestor(ctx context.Context, dir, older, newer string) (bool, error) {
	out, err := g.run(ctx, dir, "merge-base", "--is-ancestor", older, newer)
	if err != nil {
		return false, err
	}
	if !out.ok() && out.Status != 1 {
		return false, errInternal("git merge-base failed: " + gitDiagnostic(out.Stderr, older, newer))
	}
	return out.ok(), nil
}

// Polls of one repository take turns. Each network write and its record can
// finish independently if the service closes during the poll.
func (a *App) pollUpstream(ctx context.Context, id string) (*Repo, bool, error) {
	unlock, err := a.upstream.polls.lock(ctx, id)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	var repo *Repo
	err = a.withUpstreamSetting(ctx, id, func(ctx context.Context, current *Repo) error {
		repo = current
		if repo.Archived || repo.Upstream == nil {
			return nil
		}
		who, err := a.upstreamUser(ctx, repo.Upstream.Reader.Member)
		if err == nil {
			_ = a.followGitHub(ctx, repo, repo.Upstream, who, nil)
		} else {
			why := upstreamErrorMessage(err)
			a.upstream.mu.Lock()
			view := a.upstream.following[id]
			changed := view.Error == nil || *view.Error != why
			view.Error = &why
			a.upstream.following[id] = view
			a.upstream.mu.Unlock()
			if changed {
				a.Events.Publish("upstream", repo.Path, "")
			}
		}
		return nil
	})
	if err != nil || repo.Archived || repo.Upstream == nil {
		return repo, false, err
	}
	active, err := a.syncUpstreamPulls(ctx, repo)
	return repo, active, err
}

func (a *App) withUpstreamSetting(ctx context.Context, id string, op func(context.Context, *Repo) error) error {
	return a.Finish(ctx, func(ctx context.Context) error {
		unlock, err := a.upstream.settings.lock(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
		repo, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, id) })
		if err != nil {
			return err
		}
		return op(ctx, repo)
	})
}

func (a *App) runUpstream(ctx context.Context) {
	cfg := a.Config.Upstream
	const initialRetry = 5 * time.Second
	retry := initialRetry
	for ctx.Err() == nil {
		started := now()
		repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
		active, failed := false, err != nil
		if err != nil {
			slog.Warn("could not list upstream repositories", "error", err)
		}
		for _, repo := range repos {
			if ctx.Err() != nil {
				return
			}
			if repo.Archived || repo.Upstream == nil {
				continue
			}
			_, live, err := a.pollUpstream(ctx, repo.ID)
			active = active || live
			// Authentication and branch errors are reported in the repository view.
			failed = failed || err != nil || a.upstreamView(&repo).Following.Error != nil
			if err != nil {
				slog.Warn("could not poll upstream", "repository", repo.Path, "error", err)
			}
		}
		secs := cfg.PollIdleSecs
		if active {
			secs = cfg.PollActiveSecs
		}
		wait := time.Duration(max(1, secs)) * time.Second
		if failed {
			wait, retry = min(wait, retry), min(wait, retry*2)
		} else {
			retry = initialRetry
		}
		if due, err := a.upstreamRegistrationDue(started); err == nil && due != "" {
			if t, err := base.ParseRFC3339(due); err == nil {
				wait = min(wait, time.Until(t))
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-a.upstream.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (a *App) upstreamRoutes() []Route {
	member, owner := loopbackauth.MemberSession, loopbackauth.OwnerSession
	return []Route{
		{"PUT", "/members/{name}/accounts/{provider}", owner, ok(func(r *request) (MemberView, error) {
			raw, err := jsonBody(r)
			if err != nil {
				return MemberView{}, err
			}
			var input upstreamCredential
			if err = decodeBody(raw, &input); err != nil {
				return MemberView{}, errInvalid("The body is {\"token\": \"...\"} or {\"app\": {\"app_id\", \"installation_id\", \"private_key\"}}.")
			}
			return a.changeGitHubAccount(r.ctx(), r.caller, r.path("name"), r.path("provider"), &input)
		})},
		{"DELETE", "/members/{name}/accounts/{provider}", owner, ok(func(r *request) (MemberView, error) {
			return a.changeGitHubAccount(r.ctx(), r.caller, r.path("name"), r.path("provider"), nil)
		})},
		{"PUT", "/repos/{repo}/upstream", owner, ok(func(r *request) (RepoView, error) {
			input, err := decode[upstreamInput](r)
			if err != nil {
				return RepoView{}, err
			}
			return a.setUpstream(r.ctx(), r.caller, r.path("repo"), &input, input.Revision)
		})},
		{"DELETE", "/repos/{repo}/upstream", owner, ok(func(r *request) (RepoView, error) {
			var revision *uint64
			if raw := r.get("revision"); raw != nil {
				n, err := parseDecimal(*raw)
				if err != nil {
					return RepoView{}, errInvalid("Invalid repository revision.")
				}
				revision = &n
			}
			return a.setUpstream(r.ctx(), r.caller, r.path("repo"), nil, revision)
		})},
		{"POST", "/repos/{repo}/upstream/refresh", member, ok(func(r *request) (RepoView, error) {
			repo, err := a.visible(r.caller, r.path("repo"))
			if err != nil {
				return RepoView{}, err
			}
			if err = writable(repo); err != nil {
				return RepoView{}, err
			}
			if repo.Upstream == nil {
				return RepoView{}, errConflict("%s has no upstream.", repo.Path)
			}
			repo, _, err = a.pollUpstream(r.ctx(), repo.ID)
			if err != nil {
				return RepoView{}, err
			}
			return a.readRepoView(repo)
		})},
		{http.MethodGet, "/repos/{repo}/pulls/{number}/publish", member, pullOK(func(r *request, n uint64) (*publishPreview, error) {
			return a.previewUpstream(r.caller, r.path("repo"), n)
		})},
		{http.MethodPost, "/repos/{repo}/pulls/{number}/publish", owner, pullOK(func(r *request, n uint64) (*PullView, error) {
			input, err := decode[mergeInput](r)
			if err != nil {
				return nil, err
			}
			if err = r.caller.requireOwner(); err != nil {
				return nil, err
			}
			repo, err := a.visible(r.caller, r.path("repo"))
			if err != nil {
				return nil, err
			}
			return a.publishUpstream(r.ctx(), repo, n, input, false)
		})},
	}
}

const (
	upstreamAskpassEnv  = "GUILDBOTICS_UPSTREAM_ASKPASS"
	upstreamUsernameEnv = "GUILDBOTICS_UPSTREAM_USERNAME"
	upstreamPasswordEnv = "GUILDBOTICS_UPSTREAM_PASSWORD"
)

// RunUpstreamAskpass answers the prompts sent to the service by Git.
func RunUpstreamAskpass(args []string, env func(string) string, stdout io.Writer) (int, bool) {
	if env(upstreamAskpassEnv) == "" || len(args) != 1 {
		return 0, false
	}
	var key string
	switch {
	case strings.HasPrefix(args[0], "Username"):
		key = upstreamUsernameEnv
	case strings.HasPrefix(args[0], "Password"):
		key = upstreamPasswordEnv
	default:
		return 0, false
	}
	if value := env(key); value != "" {
		if _, err := fmt.Fprintln(stdout, value); err == nil {
			return 0, true
		}
	}
	return 1, true
}

func (g *githubHost) issue(raw string) (repository string, number uint64) {
	path, ok := strings.CutPrefix(raw, g.web+"/")
	if !ok {
		return "", 0
	}
	repo, n, ok := strings.Cut(path, "/issues/")
	if !ok || !githubRepo.MatchString(repo) {
		return "", 0
	}
	return repo, githubNumber(n)
}

func (g *githubHost) checkIssue(repo *Repo, raw string) (string, error) {
	if repo.Upstream == nil {
		return "", errInvalid("%s has no upstream, so its tickets name no upstream issue.", repo.Path)
	}
	if err := upstreamProvider(repo.Upstream.Provider); err != nil {
		return "", err
	}
	repository, number := g.issue(strings.TrimSpace(raw))
	if number == 0 {
		return "", errInvalid("This is not a GitHub issue URL.")
	}
	return fmt.Sprintf("%s/%s/issues/%d", g.web, repository, number), nil
}

func upstreamErrorMessage(err error) string {
	if e, ok := err.(*AppError); ok {
		return e.Message
	}
	if e, ok := err.(*githubError); ok {
		return e.message
	}
	return appError(err).Message
}

type upstreamProblem struct {
	Repository string `json:"repository"`
	Problem    string `json:"problem"`
}

type upstreamDiagnostics struct {
	State        string             `json:"state"`
	Repositories *int               `json:"repositories,omitempty"`
	Problems     *[]upstreamProblem `json:"problems,omitempty"`
}

func (a *App) describeUpstream(repos []Repo) upstreamDiagnostics {
	count := 0
	problems := []upstreamProblem{}
	for _, repo := range repos {
		if repo.Archived || repo.Upstream == nil {
			continue
		}
		count++
		if why := cmpFollowingError(a.upstreamView(&repo).Following); why != nil {
			problems = append(problems, upstreamProblem{repo.Path, *why})
		}
	}
	switch {
	case count == 0:
		return upstreamDiagnostics{State: "not_configured"}
	case len(problems) == 0:
		return upstreamDiagnostics{State: "following", Repositories: &count, Problems: &problems}
	default:
		return upstreamDiagnostics{State: "problems", Repositories: &count, Problems: &problems}
	}
}

// Keep the vault name until deletion succeeds, including across restarts.
// The caller holds the preview lock for this repository.
func (a *App) removeRetiredPreviewKey(id, key string) error {
	if a.secrets.Vault == nil {
		return errUnavailable("GitHub credential vault unavailable.")
	}
	if err := a.secrets.Vault.Delete(key); err != nil {
		return err
	}
	return a.Store.Write(func(w *store.Writer) error {
		current, err := repoByID(&w.Reader, id)
		if err != nil || current.RetiredPreviewKey != key {
			return err
		}
		current.RetiredPreviewKey = ""
		return w.Put(store.Repos, idKey(id), current)
	})
}
