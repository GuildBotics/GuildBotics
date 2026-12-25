package branvil

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"guildbotics/go/internal/base"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/branvil/store"
)

type publishedPull struct {
	Provider           string                          `json:"provider"`
	Repository         string                          `json:"repository"`
	Account            string                          `json:"account"`
	Number             *uint64                         `json:"number"`
	URL                *string                         `json:"url"`
	State              string                          `json:"state"`
	Pushed             *string                         `json:"pushed"`
	MergeableHead      *string                         `json:"mergeable_head,omitempty"`
	PushedChecks       *jsontext.Value                 `json:"pushed_checks,omitempty"`
	SentTitle          string                          `json:"sent_title"`
	SentBody           string                          `json:"sent_body"`
	SentState          string                          `json:"sent_state"`
	Checks             []HostCheck                     `json:"checks"`
	CheckHistory       map[string]map[string]HostCheck `json:"check_history"`
	MergedAt           *string                         `json:"merged_at"`
	MergedHead         *string                         `json:"merged_head"`
	ChecksRegisteredBy *string                         `json:"checks_registered_by"`
	ChecksSettled      bool                            `json:"checks_settled"`
	PublishedAt        string                          `json:"published_at"`
	Error              *string                         `json:"error"`
	Stopped            *string                         `json:"stopped"`
	Auto               bool                            `json:"auto"`
	CodeScanning       *codeScanning                   `json:"code_scanning,omitempty"`
}

func publication(p *Pull) (*publishedPull, error) {
	if p.Upstream == nil {
		return nil, nil
	}
	var x publishedPull
	if err := json.Unmarshal(*p.Upstream, &x); err != nil {
		return nil, newError(http.StatusInternalServerError, "internal",
			base.RecordDecodeError("", fmt.Sprint("Branvil pull ", p.Repo, "#", p.Number, " upstream publication"), err).Error())
	}
	if x.CheckHistory == nil {
		x.CheckHistory = make(map[string]map[string]HostCheck)
	}
	if x.Checks == nil {
		x.Checks = []HostCheck{}
	}
	return &x, nil
}

func (p *publishedPull) matches(u *Upstream) bool {
	return u != nil && u.Provider == p.Provider && u.Repository == p.Repository
}

type githubPull struct {
	Number         uint64
	URL            string `json:"html_url"`
	User           struct{ Login string }
	Head           struct{ SHA string }
	State          string
	Draft          *bool
	Mergeable      bool
	MergeableState string `json:"mergeable_state"`
	Merged         bool
	MergedAt       *string `json:"merged_at"`
	MergeSHA       string  `json:"merge_commit_sha"`
}

func (p *githubPull) state() string {
	if p.Merged || p.MergedAt != nil {
		return "merged"
	}
	if p.State == "closed" {
		return "closed"
	}
	return "open"
}

func (p *githubPull) ready() bool {
	return p.state() == "open" && p.Draft != nil && !*p.Draft && p.Mergeable && p.MergeableState == "clean"
}

func (p *publishedPull) register(secs uint64) {
	p.MergeableHead = nil
	until := formatTime(time.Now().Add(time.Duration(secs) * time.Second))
	p.ChecksRegisteredBy = &until
}

type publishPreview struct {
	PublicPullText
	Host       string  `json:"host"`
	Repository string  `json:"repository"`
	Head       string  `json:"head"`
	Base       string  `json:"base"`
	Account    string  `json:"account"`
	Login      *string `json:"login"`
}

func (a *App) previewUpstream(c *caller, path string, number uint64) (*publishPreview, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	if repo.Upstream == nil {
		return nil, errConflict("%s has no upstream; merge instead.", repo.Path)
	}
	p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
	if err != nil {
		return nil, err
	}
	author, err := read(a.Store, func(r *store.Reader) (*Member, error) { return memberByName(r, p.Author) })
	if err != nil {
		return nil, err
	}
	out, err := a.composeUpstream(repo, p, repo.Upstream.Repository)
	if err != nil {
		return nil, err
	}
	preview := &publishPreview{PublicPullText: out, Host: "GitHub", Repository: repo.Upstream.Repository, Head: p.Head, Base: p.Base, Account: author.Name}
	if account, ok := githubAccount(author); ok {
		preview.Login = &account.Login
	}
	return preview, nil
}

func (a *App) pushGitHub(ctx context.Context, repo *Repo, who upstreamUser, repository, branch, head, lease string) (string, error) {
	ref := "refs/heads/" + branch
	out, err := a.git.upstreamCommand(ctx, a.Layout.RepoDir(repo.Path), who, "push", "--porcelain", "--no-verify",
		"--force-with-lease="+ref+":"+lease, "--", a.upstream.github.git+"/"+repository+".git", head+":"+ref)
	if err != nil {
		return "", err
	}
	for _, line := range lines(out.text()) {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || !strings.HasSuffix(fields[1], ":"+ref) {
			continue
		}
		switch fields[0] {
		case " ", "*", "+", "=":
			return "", nil
		case "!":
			return redactUpstream(fmt.Sprintf("The host refused the branch %s: %s.", branch, fields[2]), who.token), nil
		}
	}
	if out.ok() {
		return "", nil
	}
	return "", errUnavailable("%s", upstreamGitFailure(out, who.token))
}

func (a *App) openGitHub(ctx context.Context, repo *Repo, p *Pull, x *publishedPull, who upstreamUser, content PublicPullText) error {
	member, err := read(a.Store, func(r *store.Reader) (*Member, error) { return memberByName(r, who.member) })
	if err != nil {
		return err
	}
	account, _ := githubAccount(member)
	path := "/repos/" + x.Repository + "/pulls"
	owner, _, _ := strings.Cut(x.Repository, "/")
	var existing []githubPull
	if err = a.upstream.github.get(ctx, who, path+"?state=open&head="+githubEscape(owner+":"+p.Head, false), &existing); err != nil {
		return err
	}
	var host githubPull
	for _, candidate := range existing {
		if x.Pushed != nil && candidate.Head.SHA == *x.Pushed && strings.EqualFold(candidate.User.Login, account.Login) {
			host = candidate
			break
		}
	}
	if host.Number == 0 {
		input := map[string]string{"title": content.Title, "body": content.Body, "head": p.Head, "base": p.Base}
		if err = a.upstream.github.send(ctx, http.MethodPost, who, path, input, &host); err != nil {
			return err
		}
		x.SentTitle, x.SentBody = content.Title, content.Body
	}
	if host.Number == 0 {
		return errUnavailable("GitHub sent a pull request without a number.")
	}
	x.Number, x.URL, x.State = &host.Number, &host.URL, host.state()
	x.SentState = "open"
	x.register(a.Config.Upstream.ChecksRegistrationSecs)
	return nil
}

func (a *App) savePublication(repo *Repo, number uint64, x *publishedPull, open *bool) (*Pull, error) {
	encoded := jsontext.Value(stablePublication(x))
	changed := false
	p, err := write(a.Store, func(w *store.Writer) (*Pull, error) {
		old, err := loadPull(&w.Reader, repo, number)
		if err != nil {
			return nil, err
		}
		p := clonePull(old)
		if open != nil && !p.Merged && (*open != (p.State == "open")) {
			if *open {
				other, err := openPull(&w.Reader, repo, p.Head, p.Base)
				if err != nil {
					return nil, err
				}
				if other == nil {
					p.State, p.ClosedAt = "open", nil
				}
			} else {
				at := now()
				p.State, p.ClosedAt = "closed", &at
			}
		}
		if old.Upstream != nil && bytes.Equal(*old.Upstream, encoded) && p.State == old.State {
			return old, nil
		}
		p.Upstream = &encoded
		if x.Number != nil && x.Error == nil && x.Stopped == nil {
			key := itemKey(repo.ID, number)
			var entry landingRecord
			found, err := w.Get(store.Landing, key, &entry)
			if err != nil {
				return nil, err
			}
			if found && entry.Error != nil && entry.Head == deref(x.Pushed) {
				entry.Error, entry.ErrorUpstream = nil, nil
				if err = w.Put(store.Landing, key, entry); err != nil {
					return nil, err
				}
			}
		}
		p.UpdatedAt = now()
		p.Revision++
		changed = true
		return p, writePull(w, old, p)
	})
	if err == nil && changed {
		a.Events.Publish("pull", repo.Path, strconv.FormatUint(number, 10))
	}
	return p, err
}

func (a *App) publishUpstream(ctx context.Context, repo *Repo, number uint64, input mergeInput, auto bool) (*PullView, error) {
	id := repo.ID
	var p *Pull
	err := a.withUpstreamSetting(ctx, id, func(ctx context.Context, current *Repo) error {
		repo = current
		if err := writable(repo); err != nil {
			return err
		}
		unlock, err := a.upstream.pulls.lock(ctx, upstreamPullKey(repo.ID, number))
		if err != nil {
			return err
		}
		defer unlock()
		p, err = a.publishUpstreamLocked(ctx, repo, number, input, auto)
		if auto && err != nil && repo.Upstream != nil && repo.AutoLand {
			return a.rememberAutoPublishError(ctx, repo, number, input, err)
		}
		return err
	})
	if err != nil || auto {
		return nil, err
	}
	a.upstream.signal()
	return a.currentView(ctx, repo, p)
}

func (a *App) publishUpstreamLocked(ctx context.Context, repo *Repo, number uint64, input mergeInput, auto bool) (*Pull, error) {
	if repo.Upstream == nil {
		return nil, errConflict("%s has no upstream; merge instead.", repo.Path)
	}
	if auto && !repo.AutoLand {
		return nil, errConflictCode("not_mergeable", "Automatic landing is disabled.")
	}
	p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
	if err != nil {
		return nil, err
	}
	if p.State != "open" || p.Draft || p.Base != repo.DefaultBranch {
		return nil, errConflictCode("not_mergeable", "Only an open, ready pull request into %s can be published.", repo.DefaultBranch)
	}
	x, err := publication(p)
	if err != nil {
		return nil, err
	}
	if auto && x != nil {
		return nil, errConflictCode("not_mergeable", "The pull request has already been published.")
	}
	if x == nil || !x.matches(repo.Upstream) {
		x = &publishedPull{Provider: "github", Repository: repo.Upstream.Repository, Account: p.Author, State: "none", SentState: "open",
			PublishedAt: now(), Checks: []HostCheck{}, CheckHistory: make(map[string]map[string]HostCheck)}
	}
	v, err := func() (*PullView, error) {
		defer a.LockRepo(ctx, repo.ID)()
		return a.currentView(ctx, repo, p)
	}()
	if err != nil {
		return nil, err
	}
	if input.Head != v.HeadSHA {
		return nil, errConflictCode("head_moved", "The head of !%d moved. Nothing was written.", number)
	}
	if input.Base != v.BaseSHA {
		return nil, errConflictCode("base_moved", "The base of !%d moved. Nothing was written.", number)
	}
	if _, err := a.checkedUpstreamText(repo, p, x.Repository); err != nil {
		return nil, err
	}
	if len(v.Landing.Blockers) != 0 {
		reasons := make([]string, 0, len(v.Landing.Blockers))
		for _, b := range v.Landing.Blockers {
			reasons = append(reasons, b.Code+": "+b.Message)
		}
		return nil, errConflictCode("not_mergeable", "%s", strings.Join(reasons, "; "))
	}
	if x.Number != nil && x.Stopped == nil {
		return p, nil
	}
	content, err := a.checkedUpstreamText(repo, p, x.Repository)
	if err != nil {
		return nil, err
	}
	who, err := a.upstreamUser(ctx, p.Author)
	if err != nil {
		return nil, err
	}
	g := a.upstream.github
	theirs, err := g.branchTip(ctx, who, x.Repository, p.Head)
	if err != nil {
		return nil, errUnavailable("%s", err)
	}
	replace := x.Stopped != nil
	x.Auto, x.Stopped, x.Error = auto, nil, nil
	if theirs != input.Head {
		if theirs != "" && (x.Pushed == nil || *x.Pushed != theirs) && !replace {
			why := fmt.Sprintf("GitHub already has a branch %s that GuildBotics did not push for this pull request; publishing again replaces it.", p.Head)
			x.Stopped = &why
		} else {
			why, err := a.pushGitHub(ctx, repo, who, x.Repository, p.Head, input.Head, theirs)
			if err != nil {
				return nil, err
			}
			if why != "" {
				x.Stopped = &why
			}
		}
	}
	if x.Stopped == nil {
		if x.Pushed == nil || *x.Pushed != input.Head {
			snapshot := mergeChecks{Source: "publication", RequiredChecks: "passed", Head: input.Head, Base: input.Base, Checks: []MergeCheck{}}
			evidence := jsontext.Value(mustJSON(map[string]any{"source": "publication", "snapshot": snapshot}))
			x.PushedChecks = &evidence
			x.Pushed = &input.Head
			x.Checks = []HostCheck{}
			x.ChecksSettled = false
			x.register(a.Config.Upstream.ChecksRegistrationSecs)
		}
		// Persist the push before the API call so a lost reply can be recovered.
		if _, err = a.savePublication(repo, number, x, nil); err != nil {
			return nil, err
		}
		if x.Number == nil {
			if err = a.openGitHub(ctx, repo, p, x, who, content); err != nil {
				message := upstreamErrorMessage(err)
				x.Error = &message
			}
		}
	}
	saved, err := a.savePublication(repo, number, x, nil)
	a.upstream.signal()
	if err != nil {
		return nil, err
	}
	if x.Stopped != nil {
		return nil, errConflictCode("upstream_refused", "%s", *x.Stopped)
	}
	if x.Error != nil {
		return nil, errUnavailable("The branch is on GitHub, but opening the pull request failed: %s GuildBotics tries again.", *x.Error)
	}
	return saved, nil
}

func (a *App) syncUpstreamPulls(ctx context.Context, repo *Repo) (bool, error) {
	pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) {
		return store.PrefixAll[Pull](r, store.Pulls, idKey(repo.ID))
	})
	if err != nil {
		return false, err
	}
	active := false
	for _, p := range pulls {
		x, err := publication(&p)
		if err != nil {
			return active, err
		}
		if x == nil || p.Merged || (p.State != "open" && (x.Number == nil || x.State != "open")) {
			continue
		}
		active = active || x.State != "merged"
		if ctx.Err() != nil {
			return active, ctx.Err()
		}
		err = a.withUpstreamSetting(ctx, repo.ID, func(ctx context.Context, current *Repo) error {
			if current.Upstream == nil || current.Archived {
				return nil
			}
			return a.syncUpstreamPull(ctx, current, p.Number)
		})
		if err != nil {
			return active, err
		}
	}
	return active, nil
}

func (a *App) syncUpstreamPull(ctx context.Context, repo *Repo, number uint64) error {
	unlock, err := a.upstream.pulls.lock(ctx, upstreamPullKey(repo.ID, number))
	if err != nil {
		return err
	}
	defer unlock()
	p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
	if err != nil || p.Merged {
		return err
	}
	x, err := publication(p)
	if err != nil || x == nil {
		return err
	}
	x.MergeableHead = nil
	var open *bool
	fail := func(err error) error {
		why := upstreamErrorMessage(err)
		x.Error = &why
		_, err = a.savePublication(repo, p.Number, x, open)
		return err
	}
	reader, err := a.upstreamUser(ctx, repo.Upstream.Reader.Member)
	if err != nil {
		return fail(err)
	}
	path := "/repos/" + x.Repository + "/pulls/"
	g := a.upstream.github
	x.Error = nil
	if x.Number == nil {
		if x.Stopped != nil || x.Pushed == nil || p.State != "open" {
			return nil
		}
		who, err := a.upstreamUser(ctx, x.Account)
		if err != nil {
			return fail(err)
		}
		text, err := a.checkedUpstreamText(repo, p, x.Repository)
		if err != nil {
			return fail(err)
		}
		if err = a.openGitHub(ctx, repo, p, x, who, text); err != nil {
			return fail(err)
		}
		_, err = a.savePublication(repo, p.Number, x, nil)
		return err
	}
	var host githubPull
	path += strconv.FormatUint(*x.Number, 10)
	if err = g.get(ctx, reader, path, &host); err != nil {
		return fail(err)
	}
	if host.Number != *x.Number {
		return fail(errUnavailable("GitHub sent a different pull request."))
	}
	x.State = host.state()
	if host.ready() && oid(host.Head.SHA) {
		x.MergeableHead = &host.Head.SHA
	}
	if x.State == "merged" {
		x.MergedAt = host.MergedAt
		x.MergedHead = &host.Head.SHA
		if host.Head.SHA != "" && x.Pushed != nil && host.Head.SHA == *x.Pushed {
			a.readGitHubChecks(ctx, reader, x)
		}
		if x.matches(repo.Upstream) && oid(host.MergeSHA) && oid(host.Head.SHA) {
			return a.acceptUpstreamMerge(ctx, repo, p, x, &host)
		}
	} else {
		switch {
		case x.State != x.SentState:
			x.SentState = x.State
			state := x.State == "open"
			open = &state
			if state {
				x.register(a.Config.Upstream.ChecksRegistrationSecs)
			}
		case p.State != x.SentState:
			who, err := a.upstreamUser(ctx, x.Account)
			if err != nil {
				return fail(err)
			}
			var updated githubPull
			if err = g.send(ctx, http.MethodPatch, who, path, map[string]string{"state": p.State}, &updated); err != nil {
				return fail(err)
			}
			x.State, x.SentState = updated.state(), p.State
			if p.State == "open" {
				x.register(a.Config.Upstream.ChecksRegistrationSecs)
			}
		case x.State == "open":
			if err = a.sendUpstreamChanges(ctx, repo, p, x, reader, path); err != nil {
				return fail(err)
			}
		}
		check := a.readGitHubChecks(ctx, reader, x)
		a.readCodeScanning(ctx, reader, repo, x, &host, check)
		if err = a.recheckScans(ctx, repo, p, x); err != nil {
			return fail(err)
		}
	}
	_, err = a.savePublication(repo, p.Number, x, open)
	return err
}

func (a *App) sendUpstreamChanges(ctx context.Context, repo *Repo, p *Pull, x *publishedPull, reader upstreamUser, path string) error {
	if x.Stopped != nil {
		return nil
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return err
	}
	head := tips[p.Head]
	if x.Pushed == nil || head == "" {
		return nil
	}
	g := a.upstream.github
	theirs, err := g.branchTip(ctx, reader, x.Repository, p.Head)
	if err != nil {
		return err
	}
	if theirs != *x.Pushed {
		why := fmt.Sprintf("GitHub's branch %s moved after GuildBotics pushed it. Publishing again resumes sending.", p.Head)
		x.Stopped, x.MergeableHead = &why, nil
		return nil
	}
	text, err := a.composeUpstream(repo, p, x.Repository)
	if err != nil {
		return err
	}
	if text.Title != x.SentTitle || text.Body != x.SentBody {
		if _, err = a.checkedUpstreamText(repo, p, x.Repository); err != nil {
			return err
		}
	}
	who, err := a.upstreamUser(ctx, x.Account)
	if err != nil {
		return err
	}
	if head != *x.Pushed {
		why, err := a.pushGitHub(ctx, repo, who, x.Repository, p.Head, head, *x.Pushed)
		if err != nil {
			return err
		}
		if why != "" {
			x.Stopped, x.MergeableHead = &why, nil
			return nil
		}
		forwarded := jsontext.Value(mustJSON(map[string]any{"source": "forwarded", "base_sha": tips[p.Base]}))
		a.rememberGitHubHistory(ctx, reader, x, *x.Pushed)
		x.Pushed, x.PushedChecks = &head, &forwarded
		x.Checks = []HostCheck{}
		x.ChecksSettled = false
		x.register(a.Config.Upstream.ChecksRegistrationSecs)
		if _, err = a.savePublication(repo, p.Number, x, nil); err != nil {
			return err
		}
	}
	if text.Title != x.SentTitle || text.Body != x.SentBody {
		var updated githubPull
		if err = g.send(ctx, http.MethodPatch, who, path, text, &updated); err != nil {
			return err
		}
		x.SentTitle, x.SentBody = text.Title, text.Body
		x.register(a.Config.Upstream.ChecksRegistrationSecs)
	}
	return nil
}

func (a *App) acceptUpstreamMerge(ctx context.Context, repo *Repo, p *Pull, x *publishedPull, host *githubPull) error {
	defer a.LockRepo(ctx, repo.ID)()
	dir := a.Layout.RepoDir(repo.Path)
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return err
	}
	present, err := a.git.commitExists(ctx, dir, host.MergeSHA)
	if err != nil {
		return err
	}
	if tips[repo.DefaultBranch] == "" || !present {
		_, err = a.savePublication(repo, p.Number, x, nil)
		return err
	}
	here, err := a.git.ancestor(ctx, dir, host.MergeSHA, tips[repo.DefaultBranch])
	if err != nil || !here {
		_, savedErr := a.savePublication(repo, p.Number, x, nil)
		return savedErr
	}
	head := host.MergeSHA
	if x.Pushed != nil {
		head = *x.Pushed
	}
	base, err := a.git.runOK(ctx, dir, "merge-base", head, host.MergeSHA)
	if err != nil {
		return err
	}
	var evidence struct {
		Source   string
		Snapshot mergeChecks
		Base     string `json:"base_sha"`
	}
	var checks *mergeChecks
	if x.PushedChecks != nil && json.Unmarshal(*x.PushedChecks, &evidence) == nil {
		if base == head {
			switch {
			case evidence.Snapshot.Head == head && oid(evidence.Snapshot.Base):
				base = evidence.Snapshot.Base
			case oid(evidence.Base):
				base = evidence.Base
			}
		}
		if head == host.Head.SHA {
			if evidence.Snapshot.Head == head {
				checks = &evidence.Snapshot
			}
			if evidence.Base != "" {
				if checks, err = a.importedMergeChecks(ctx, repo, p, head, evidence.Base); err != nil {
					return err
				}
			}
		}
	}
	x.PushedChecks = nil
	if _, err = a.git.runOK(ctx, dir, "update-ref", fmt.Sprintf("refs/branvil/merged/%d", p.Number), head); err != nil {
		return err
	}
	encoded := jsontext.Value(stablePublication(x))
	merged, err := write(a.Store, func(w *store.Writer) (*Pull, error) {
		current, err := loadPull(&w.Reader, repo, p.Number)
		if err != nil || current.Merged {
			return current, err
		}
		return markMergedPull(w, repo, current, &encoded, head, base, host.MergeSHA, checks)
	})
	if err != nil {
		return err
	}
	a.merges.record(merged)
	a.Events.Publish("pull", repo.Path, strconv.FormatUint(p.Number, 10))
	for _, l := range merged.Tickets {
		if l.Closes && l.Local != nil {
			a.Events.Publish("ticket", repo.Path, strconv.FormatUint(l.Local.Number, 10))
		}
	}
	if err = a.retireMergedHead(ctx, repo, merged); err != nil {
		return err
	}
	return a.recordRefs(ctx, repo, nil)
}

type PublishedView struct {
	Provider       string      `json:"provider"`
	Host           string      `json:"host"`
	Checks         []HostCheck `json:"checks"`
	ChecksPassedAt *string     `json:"checks_passed_at"`
	MergedAt       *string     `json:"merged_at"`
	Repository     string      `json:"repository"`
	Account        string      `json:"account"`
	Number         *uint64     `json:"number"`
	URL            *string     `json:"url"`
	State          string      `json:"state"`
	Pushed         *string     `json:"pushed"`
	PublishedAt    string      `json:"published_at"`
	Error          *string     `json:"error"`
	Stopped        *string     `json:"stopped"`
	Auto           bool        `json:"auto"`
}

func (p *publishedPull) view() *PublishedView {
	v := &PublishedView{Provider: p.Provider, Host: "GitHub", Checks: []HostCheck{}, MergedAt: p.MergedAt, Repository: p.Repository,
		Account: p.Account, Number: p.Number, URL: p.URL, State: p.State, Pushed: p.Pushed, PublishedAt: p.PublishedAt, Error: p.Error, Stopped: p.Stopped, Auto: p.Auto}
	for _, head := range slices.Sorted(maps.Keys(p.CheckHistory)) {
		runs := p.CheckHistory[head]
		for _, id := range slices.Sorted(maps.Keys(runs)) {
			v.Checks = append(v.Checks, runs[id])
		}
	}
	eligible := p.State == "open" || p.State == "merged" && p.MergedHead != nil && equalPtr(p.MergedHead, p.Pushed)
	if !eligible || !p.ChecksSettled || p.ChecksRegisteredBy != nil {
		return v
	}
	var latest time.Time
	for _, c := range p.Checks {
		if !c.succeeded() || c.CompletedAt == nil {
			return v
		}
		at, err := base.ParseRFC3339(*c.CompletedAt)
		if err != nil {
			return v
		}
		if at.After(latest) {
			latest = at
		}
	}
	if !latest.IsZero() {
		at := base.FormatRFC3339(latest)
		v.ChecksPassedAt = &at
	}
	return v
}

func (a *App) upstreamLanding(repo *Repo, p *Pull, v *landingView) error {
	x, err := publication(p)
	if err != nil {
		return err
	}
	if x != nil && !x.matches(repo.Upstream) {
		x = nil
	}
	content, err := a.composeUpstream(repo, p, repo.Upstream.Repository)
	if err != nil {
		return err
	}
	if x == nil || x.Number == nil || x.Stopped != nil || x.SentTitle != content.Title || x.SentBody != content.Body {
		if _, err = a.checkedUpstreamText(repo, p, repo.Upstream.Repository); err != nil {
			e := appError(err)
			v.condition(false, e.Code, e.Message)
		}
	}
	hasAccount, err := read(a.Store, func(r *store.Reader) (bool, error) {
		m, err := memberByName(r, p.Author)
		if err != nil {
			return false, err
		}
		_, ok := githubAccount(m)
		return ok, nil
	})
	if err != nil {
		return err
	}
	if !hasAccount {
		v.condition(false, "publish_requirements", "Publishing requires the default base and an author account on the host.")
	}
	following := a.upstreamView(repo).Following
	if x != nil {
		v.HostURL = x.URL
		if deref(x.Pushed) == v.Head && x.MergeableHead == nil {
			scan := x.CodeScanning
			if scan != nil && scan.Head != v.Head {
				scan = nil
			}
			blocking := scan != nil && scan.State == scanBlocking
			if blocking {
				reason := v.condition(false, "code_scanning", "CodeQL findings block the merge on the host.")
				for _, alert := range scan.Alerts {
					reason.Jobs = append(reason.Jobs, fmt.Sprintf("#%d %s %s", alert.Number, alert.Rule, alert.place()))
				}
			}
			var failed []string
			for _, c := range x.Checks {
				if c.Status != "completed" || c.succeeded() {
					continue
				}
				// The verdict on the findings, not their check, calls the author.
				results := scan != nil && scan.CheckID == c.ID
				if !results || !blocking {
					failed = append(failed, c.Name)
				}
				if !results || scan.State == scanUnknown && len(scan.Undetermined) == 0 {
					v.failedJobs = append(v.failedJobs, c.Name)
				}
			}
			v.scanFailed = scan != nil && scan.State != scanNotBlocking && slices.Contains(v.failedJobs, codeQL)
			if len(failed) > 0 {
				v.condition(false, "host_failed", "The published head failed host checks.").Jobs = failed
			}
		}
	}
	v.Next, v.NextDetail = nextLanding(repo, p, v, x, following)
	return nil
}

// nextLanding derives the displayed action from this pull's conditions and
// its publication at the current destination.
func nextLanding(repo *Repo, p *Pull, v *landingView, x *publishedPull, following followingView) (string, *string) {
	var detail *string
	if x != nil {
		detail = x.Error
	}
	local := repo.Upstream == nil || p.Base != repo.DefaultBranch
	switch {
	case x != nil && x.State == "merged":
		if issue := cmpFollowingError(following); issue != nil {
			return "owner_fix_following", issue
		}
		return "following", nil
	case x != nil && x.State == "closed":
		return "host_closed", detail
	case len(v.Blockers) != 0:
		return "conditions", nil
	case !local && x != nil && x.Stopped != nil:
		return "owner_publish", x.Stopped
	case !local && x == nil && (!repo.AutoLand || p.Upstream != nil):
		return "owner_publish", nil
	case repo.AutoLand && v.Error != nil && (local || x == nil):
		return "owner_fix_auto", v.Error
	case local && repo.AutoLand:
		return "auto_merge", nil
	case local:
		return "owner_merge", nil
	case x == nil || x.Number == nil || deref(x.Pushed) != v.Head:
		return "publishing", detail
	case deref(x.MergeableHead) == v.Head && following.Error == nil:
		return "owner_merge_host", detail
	default:
		if detail == nil {
			detail = following.Error
		}
		return "host_checks", detail
	}
}

func cmpFollowingError(view followingView) *string {
	if view.Stopped != nil {
		return view.Stopped
	}
	return view.Error
}

// rememberAutoPublishError runs with the setting and pull locked by the
// publication. This prevents a delayed write after a close or destination change.
func (a *App) rememberAutoPublishError(ctx context.Context, repo *Repo, number uint64, input mergeInput, reason error) error {
	failure := appError(reason)
	if slices.Contains([]string{"head_moved", "base_moved", "not_mergeable", "repo_archived"}, failure.Code) {
		return nil
	}
	defer a.LockRepo(ctx, repo.ID)()
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return err
	}
	message := failure.Error()
	changed, err := write(a.Store, func(w *store.Writer) (bool, error) {
		p, err := loadPull(&w.Reader, repo, number)
		if err != nil || p.State != "open" || p.Upstream != nil || tips[p.Head] != input.Head || tips[p.Base] != input.Base {
			return false, err
		}
		var v landingRecord
		key := itemKey(repo.ID, number)
		if _, err = w.Get(store.Landing, key, &v); err != nil {
			return false, err
		}
		if v.Head != input.Head {
			v = landingRecord{landingState: landingState{Conflicts: []string{}, RequiredJobs: []string{}, Told: []string{}}}
		}
		v.Repo, v.Number, v.Head, v.Base, v.Error = repo.ID, number, input.Head, input.Base, &message
		v.ErrorUpstream = &repo.Upstream.Repository
		return true, w.Put(store.Landing, key, v)
	})
	if changed && err == nil {
		a.Events.Publish("pull", repo.Path, strconv.FormatUint(number, 10))
	}
	return err
}

func (a *App) notifyUpstreamMerge(ctx context.Context, repo *Repo, number uint64, input mergeInput, notify *bool) error {
	return a.Finish(ctx, func(ctx context.Context) error {
		unlock, err := a.upstream.settings.lock(ctx, repo.ID)
		if err != nil {
			return err
		}
		defer unlock()
		repo, err = read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, repo.ID) })
		if err != nil || repo.Archived || !repo.AutoLand || repo.Upstream == nil {
			return err
		}
		until, err := a.upstream.pulls.lock(ctx, upstreamPullKey(repo.ID, number))
		if err != nil {
			return err
		}
		defer until()
		p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
		if err != nil || p.State != "open" {
			return err
		}
		x, err := publication(p)
		if err != nil || x == nil || !x.Auto || x.URL == nil {
			return err
		}
		view, err := a.currentView(ctx, repo, p)
		if err != nil || view.Landing.Next != "owner_merge_host" || view.HeadSHA != input.Head || view.Landing.NotifiedAt != nil {
			return err
		}
		lang, err := a.Layout.ownerLanguage()
		if err != nil {
			return err
		}
		message := base.T(base.Language(lang.Language), "integrations.branvil.api.merge_ready", "number", strconv.FormatUint(number, 10), "repo", repo.Path, "title", p.Title) + "\n" + view.URL + "\n" + *x.URL
		sent, err := a.SendWebhook(ctx, message)
		if err != nil {
			*notify = false
		}
		if err != nil || !sent {
			return err
		}
		at := now()
		v := view.Landing.landingState
		v.NotifiedAt = &at
		if err = a.Store.Write(func(w *store.Writer) error { return w.Put(store.Landing, itemKey(repo.ID, number), v) }); err != nil {
			return err
		}
		a.Events.Publish("pull", repo.Path, strconv.FormatUint(number, 10))
		return nil
	})
}

func stablePublication(p *publishedPull) []byte {
	data, _ := base.EncodeJSON(p, jsonv2.Deterministic(true))
	return data
}

func (a *App) upstreamRegistrationDue(started string) (string, error) {
	return read(a.Store, func(r *store.Reader) (string, error) {
		repos, err := store.PrefixAll[Repo](r, store.Repos, nil)
		if err != nil {
			return "", err
		}
		next := ""
		for _, repo := range repos {
			if repo.Archived || repo.Upstream == nil {
				continue
			}
			pulls, err := openPullsOfRepo(r, &repo)
			if err != nil {
				return "", err
			}
			for _, p := range pulls {
				x, err := publication(&p)
				if err != nil {
					return "", err
				}
				if x != nil && x.ChecksRegisteredBy != nil && *x.ChecksRegisteredBy > started && (next == "" || *x.ChecksRegisteredBy < next) {
					next = *x.ChecksRegisteredBy
				}
			}
		}
		return next, nil
	})
}

func upstreamPullKey(repo string, number uint64) string {
	return repo + "/" + strconv.FormatUint(number, 10)
}
