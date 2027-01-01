package branvil

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// Pull requests: creation, listing, changes, closing and reopening, and the
// patrol. Landing runs against the current Git tips and the pull state.

// patchLimit is where patches are cut (`patch_complete: false`).
const patchLimit = 256 << 10

// LinkView is a ticket link as the API shows it.
type LinkView struct {
	URL    string `json:"url"`
	Closes bool   `json:"closes"`
}

// PullView is a pull request as the API shows it.
type PullView struct {
	Repair bool `json:"repair"`
	// MergeOrder is on lists requested with sort=readiness; compared
	// lexicographically.
	MergeOrder *[3]uint64 `json:"merge_order,omitzero"`
	// PostMergeStatus is on the merged pull requests a post_merge=active
	// list adds: pending or failing.
	PostMergeStatus *string `json:"post_merge_status,omitzero"`
	URL             string  `json:"url"`
	Repository      string  `json:"repository"`
	Number          uint64  `json:"number"`
	Label           string  `json:"label"`
	Title           string  `json:"title"`
	Body            string  `json:"body"`
	// PublicText is nil until a public title and description have been saved.
	PublicText     *PublicPullText `json:"public_text"`
	State          string          `json:"state"`
	Merged         bool            `json:"merged"`
	Draft          bool            `json:"draft"`
	Author         string          `json:"author"`
	Head           string          `json:"head"`
	HeadRepository string          `json:"head_repository"`
	HeadSHA        string          `json:"head_sha"`
	Base           string          `json:"base"`
	BaseSHA        string          `json:"base_sha"`
	Reviewers      []string        `json:"reviewers"`
	ReviewStates   []ReviewState   `json:"review_states"`
	// Approvals are the members whose review state approves.
	Approvals uint64 `json:"approvals"`
	// Interactive is whether an open pull request links a ticket worked
	// interactively: its author's patrol leaves it to that session.
	Interactive bool `json:"-"`
	// Unanswered are the statements that wait on the author's answer.
	Unanswered   []Unanswered   `json:"unanswered"`
	Tickets      []LinkView     `json:"tickets"`
	Labels       []string       `json:"labels"`
	DiffError    string         `json:"diff_error,omitzero"`
	ChangedFiles uint64         `json:"changed_files"`
	ReadyAt      *string        `json:"ready_at"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
	ClosedAt     *string        `json:"closed_at"`
	MergedAt     *string        `json:"merged_at"`
	MergeSHA     *string        `json:"merge_sha"`
	Upstream     *PublishedView `json:"upstream"`
	Revision     uint64         `json:"revision"`
	Landing      *landingView   `json:"landing"`
}

// ReviewState is where a member stands in a pull request's review: what its
// reviewer badge shows, and whether it counts as an approval.
type ReviewState struct {
	Member string `json:"member"`
	// Requested is asked to review and not answered since.
	Requested bool `json:"requested"`
	// Verdict is that of the member's last approve or request_changes, or
	// `comment` while they only commented; nil before any review.
	Verdict *string `json:"verdict"`
	// Outdated is that review being on a commit other than the current head.
	Outdated bool `json:"outdated"`
}

// approves is an approval of the current head, not asked again since.
func (s *ReviewState) approves() bool {
	return !s.Requested && !s.Outdated && s.Verdict != nil && *s.Verdict == "approve"
}

func sameName(name string) func(string) bool {
	return func(x string) bool { return fold(x) == fold(name) }
}

// reviewStates is every member's review state, the one place it is decided:
// the members who reviewed, in the order of their first review, then those
// asked who have not reviewed. reviews are in the order they were submitted
// (a thread reply is not a review). A comment says neither yes nor no, so it
// keeps an earlier verdict. The author is not a reviewer: their own reviews
// (only comments can be submitted) count for nothing.
func reviewStates(p *Pull, reviews []Review, head string) []ReviewState {
	var states []ReviewState
	stateOf := func(name string) *ReviewState {
		i := slices.IndexFunc(states, func(s ReviewState) bool { return fold(s.Member) == fold(name) })
		if i < 0 {
			states = append(states, ReviewState{Member: name})
			i = len(states) - 1
		}
		return &states[i]
	}
	for _, x := range reviews {
		if fold(x.Author) == fold(p.Author) {
			continue
		}
		s := stateOf(x.Author)
		if x.Verdict == "comment" && s.Verdict != nil && *s.Verdict != "comment" {
			continue
		}
		verdict := x.Verdict
		s.Verdict, s.Outdated = &verdict, x.Commit != head
	}
	for _, name := range p.Reviewers {
		stateOf(name).Requested = true
	}
	return states
}

func approvals(states []ReviewState) uint64 {
	var n uint64
	for i := range states {
		if states[i].approves() {
			n++
		}
	}
	return n
}

// tips is branch name → tip of every branch of repo.
func (a *App) tips(ctx context.Context, repo *Repo) (map[string]string, error) {
	return a.git.branchTips(ctx, a.Layout.RepoDir(repo.Path))
}

// headOf is the commit a pull request's head is at: its branch's tip until it
// is merged, then what was merged (its branch may be gone); "" for none.
func headOf(p *Pull, tips map[string]string) string {
	if !p.Merged {
		return tips[p.Head]
	}
	return deref(p.MergedHead)
}

// baseOf is where a pull request's changes start: its base branch's tip until
// it is merged, then the base the merge was made on; "" for none.
func baseOf(p *Pull, tips map[string]string) string {
	if p.Merged {
		return deref(p.MergedBase)
	}
	return tips[p.Base]
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

const noMergeBase = "no_merge_base"

func errNoMergeBase() *AppError {
	return newError(http.StatusUnprocessableEntity, noMergeBase, base.T("en", "integrations.branvil.api.no_merge_base"))
}

// diffRange compares the head to its common ancestor with the base: the
// base's tip until the merge, then the base it merged into, so a merged
// pull request does not show it undoing what the base had gained.
func (a *App) diffRange(ctx context.Context, repo *Repo, p *Pull, tips map[string]string) (string, error) {
	base, head := baseOf(p, tips), headOf(p, tips)
	if base == "" || head == "" {
		return "", nil
	}
	ancestor, err := a.git.mergeBase(ctx, a.Layout.RepoDir(repo.Path), base, head)
	if err != nil {
		return "", err
	}
	if ancestor == "" {
		return "", errNoMergeBase()
	}
	return ancestor + ".." + head, nil
}

func (a *App) pullView(ctx context.Context, repo *Repo, p *Pull, tips map[string]string) (*PullView, error) {
	var changed uint64
	rng, err := a.diffRange(ctx, repo, p, tips)
	if err != nil && appError(err).Code != noMergeBase {
		return nil, err
	}
	var diffError string
	if err != nil {
		diffError = noMergeBase
	}
	if rng != "" {
		paths, err := a.git.changedPaths(ctx, a.Layout.RepoDir(repo.Path), rng)
		if err != nil {
			return nil, err
		}
		changed = uint64(len(paths))
	}
	head := headOf(p, tips)
	url := a.pullURL(repo.Path, p.Number)
	v := &PullView{
		URL: url, Repository: repo.Path, Number: p.Number, Label: fmt.Sprintf("!%d", p.Number), Title: p.Title,
		Body: p.Body, PublicText: p.PublicText, State: p.State, Merged: p.Merged, Draft: p.Draft, Author: p.Author,
		Head: p.Head, HeadRepository: repo.Path, HeadSHA: head, Base: p.Base, BaseSHA: tips[p.Base],
		Reviewers: p.Reviewers, Tickets: make([]LinkView, len(p.Tickets)), Labels: p.Labels, ChangedFiles: changed, DiffError: diffError,
		ReadyAt: p.ReadyAt, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, ClosedAt: p.ClosedAt,
		MergedAt: p.MergedAt, MergeSHA: p.MergeSHA, Revision: p.Revision,
	}
	for i, l := range p.Tickets {
		v.Tickets[i] = LinkView{l.URL, l.Closes}
	}
	upstream, err := publication(p)
	if err != nil {
		return nil, err
	}
	if upstream != nil {
		v.Upstream = upstream.view()
	}
	err = a.Store.Read(func(r *store.Reader) error {
		repair, err := repairIsPull(r, p)
		if err != nil {
			return err
		}
		v.Repair = repair
		reviews, err := reviewsOf(r, p)
		if err != nil {
			return err
		}
		v.ReviewStates = reviewStates(p, reviews, head)
		v.Approvals = approvals(v.ReviewStates)
		// Only an open pull request can still wait on its author.
		if p.State == "open" {
			if v.Interactive, err = interactive(r, p); err != nil {
				return err
			}
			v.Unanswered, err = unanswered(r, p, url)
		}
		return err
	})
	if err == nil && p.State == "open" {
		v.Landing, err = a.evaluateLanding(ctx, repo, p, tips, v.Approvals, len(v.Unanswered) != 0)
	}
	return v, err
}

func loadPull(r *store.Reader, repo *Repo, number uint64) (*Pull, error) {
	var p Pull
	found, err := r.Get(store.Pulls, itemKey(repo.ID, number), &p)
	if err != nil || !found {
		return nil, cmpErr(err, errNotFound("Pull request !%d was not found in %s.", number, repo.Path))
	}
	return &p, nil
}

// openPull is the open pull request of repo from head to base, nil for none.
func openPull(r *store.Reader, repo *Repo, head, base string) (*Pull, error) {
	raw, err := r.GetRaw(store.IxOpenPulls, openPullKey(repo.ID, head, base))
	if err != nil || raw == nil {
		return nil, err
	}
	number, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return nil, errInternal(err)
	}
	return loadPull(r, repo, number)
}

func writePull(w *store.Writer, old, p *Pull) error {
	var oldIndex []ixEntry
	if old != nil {
		oldIndex = pullIndex(old)
	}
	return putIndexed(w, store.Pulls, itemKey(p.Repo, p.Number), oldIndex, p, pullIndex(p))
}

// clonePull is a copy of p that shares nothing it may change.
func clonePull(p *Pull) *Pull {
	c := *p
	c.Reviewers = slices.Clone(p.Reviewers)
	c.Tickets = slices.Clone(p.Tickets)
	c.Labels = slices.Clone(p.Labels)
	c.ReviewedBy = slices.Clone(p.ReviewedBy)
	return &c
}

func pullTarget(p *Pull) Target { return Target{"pull", p.Repo, p.Number} }

// visiblePull is a repository the caller can read and one of its pull
// requests.
func (a *App) visiblePull(c *caller, repoPath string, number uint64) (*Repo, *Pull, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, nil, err
	}
	p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
	return repo, p, err
}

// changeablePull is loadPull for a change, in its write transaction: refused
// when the repository is archived (writable).
func changeablePull(w *store.Writer, repo *Repo, number uint64) (*Pull, error) {
	if _, err := writableByID(&w.Reader, repo.ID); err != nil {
		return nil, err
	}
	return loadPull(&w.Reader, repo, number)
}

// LinkInput is a ticket a pull request links.
type LinkInput struct {
	URL    string `json:"url"`
	Closes bool   `json:"closes,omitzero"`
}

// resolveLinks validates ticket links for a pull request of repo (in a
// transaction).
func resolveLinks(r *store.Reader, baseURL string, repo *Repo, links []LinkInput) ([]TicketLink, error) {
	var out []TicketLink
	for _, l := range links {
		if len(l.URL) > 2048 {
			return nil, errInvalid("A ticket URL is longer than 2048 bytes.")
		}
		link := TicketLink{URL: l.URL}
		ticketRepo, t, ours, err := resolveTicketURL(r, baseURL, l.URL)
		switch {
		case err != nil:
			return nil, err
		case l.Closes && (!ours || ticketRepo.ID != repo.ID):
			return nil, errClosesForeign(repo.Path, l.URL)
		case ours:
			link = TicketLink{URL: ticketURL(baseURL, ticketRepo, t.Number), Closes: l.Closes, Local: &ItemID{ticketRepo.ID, t.Number}}
		}
		if !slices.ContainsFunc(out, func(o TicketLink) bool { return o.URL == link.URL }) {
			out = append(out, link)
		}
	}
	return out, nil
}

// NewPull is a pull request to open.
type NewPull struct {
	Head              string          `json:"head"`
	Base              string          `json:"base,omitzero"`
	Title             string          `json:"title"`
	Body              string          `json:"body,omitzero"`
	PublicText        *PublicPullText `json:"public_text"`
	Draft             bool            `json:"draft,omitzero"`
	Tickets           []LinkInput     `json:"tickets,omitzero"`
	requirePublicText bool
}

// PullCreated is an opened pull request, or the open one of the same head and
// base (created false).
type PullCreated struct {
	Created bool     `json:"created"`
	Pull    PullView `json:"pull"`
}

func (a *App) createPull(ctx context.Context, c *caller, repoPath string, input NewPull) (*PullCreated, error) {
	actor := &c.member.Kind
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if err := checkTitle(input.Title); err != nil {
		return nil, err
	}
	if err := checkText("body", input.Body, maxText); err != nil {
		return nil, err
	}
	if input.PublicText != nil {
		if err := checkPublicText(input.PublicText); err != nil {
			return nil, err
		}
	}
	base := input.Base
	if base == "" {
		base = repo.DefaultBranch
	}
	for _, b := range []string{input.Head, base} {
		if !validBranch(b) {
			return nil, errInvalid("%s is not a valid branch name.", b)
		}
	}
	if input.Head == base {
		return nil, errInvalid("head and base must be different branches.")
	}
	var tips map[string]string
	var p *Pull
	created := false
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) (err error) {
		tips, err = a.tips(ctx, repo)
		if err != nil {
			return err
		}
		for _, b := range []string{input.Head, base} {
			if _, ok := tips[b]; !ok {
				return errNotFound("Branch %s was not found in %s.", b, repo.Path)
			}
		}
		ancestor, err := a.git.mergeBase(ctx, a.Layout.RepoDir(repo.Path), tips[base], tips[input.Head])
		if err != nil {
			return err
		}
		if ancestor == "" {
			return errNoMergeBase()
		}
		p, err = write(a.Store, func(w *store.Writer) (*Pull, error) {
			r := &w.Reader
			// The open (head, base) lookup and the insert share one write
			// transaction, and the store has one writer: concurrent creates of
			// the same head and base produce one pull request.
			current, err := writableByID(r, repo.ID)
			if err != nil {
				return nil, err
			}
			if p, err := openPull(r, repo, input.Head, base); err != nil || p != nil {
				return p, err
			}
			if input.requirePublicText && input.PublicText == nil && current.Upstream != nil {
				return nil, errPublicTextMissing()
			}
			links, err := resolveLinks(r, a.BaseURL, repo, input.Tickets)
			if err != nil {
				return nil, err
			}
			number, err := w.Next("pull:" + repo.ID)
			if err != nil {
				return nil, err
			}
			// Those the author asks to review every pull request it opens.
			author, err := memberByName(r, c.name())
			if err != nil {
				return nil, err
			}
			at := now()
			p := &Pull{
				Repo: repo.ID, Number: number, Title: input.Title, Body: input.Body, PublicText: input.PublicText,
				State: "open", Draft: input.Draft, Author: c.name(), Head: input.Head, Base: base,
				Reviewers: author.Reviewers, Tickets: links, CreatedAt: at, UpdatedAt: at, Revision: 1,
			}
			if !input.Draft {
				p.ReadyAt = &at
			}
			created = true
			return p, writePull(w, nil, p)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if created {
		a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(p.Number, 10), actor)
		a.onPullOpened(ctx, repo, p.Head)
	}
	view, err := a.pullView(ctx, repo, p, tips)
	if err != nil {
		return nil, err
	}
	return &PullCreated{created, *view}, nil
}

// PullQuery filters a repository's pull requests.
type PullQuery struct {
	Sort, State, Head, Base, PostMerge *string
}

func (a *App) listPulls(ctx context.Context, c *caller, repoPath string, q PullQuery, page *pageReq) (Page[PullView], error) {
	// post_merge=active adds, first, the merged pull requests whose checks on
	// the receiving branch are pending or failing.
	if q.PostMerge != nil && *q.PostMerge != "active" {
		return Page[PullView]{}, errInvalid("unknown variant `%s`, expected `active`", *q.PostMerge)
	}
	if q.Sort != nil && *q.Sort != "updated" && *q.Sort != "readiness" {
		return Page[PullView]{}, errInvalid("unknown variant `%s`, expected `updated` or `readiness`", *q.Sort)
	}
	readiness := q.Sort != nil && *q.Sort == "readiness"
	if q.State == nil {
		open := "open"
		q.State = &open
	}
	if err := checkStateFilter(q.State); err != nil {
		return Page[PullView]{}, err
	}
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return Page[PullView]{}, err
	}
	active := *q.State == "open" && q.PostMerge != nil
	var tips map[string]string
	var activeMain map[string]commitVerification
	if active && (q.Base == nil || *q.Base == repo.DefaultBranch) {
		h, err := a.verificationHistory(ctx, repo)
		if err != nil {
			return Page[PullView]{}, err
		}
		tips = branchTipsOf(h.refs)
		activeMain, err = h.activeVerifications(ctx, a, repo)
		if err != nil {
			return Page[PullView]{}, err
		}
	} else if active || readiness {
		if tips, err = a.tips(ctx, repo); err != nil {
			return Page[PullView]{}, err
		}
	}
	pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) {
		if *q.State != "open" {
			return store.PrefixAll[Pull](r, store.Pulls, idKey(repo.ID))
		}
		open, err := openPullsOfRepo(r, repo)
		if err != nil || !active {
			return open, err
		}
		for sha := range activeMain {
			merged, err := a.mergedPulls(r, repo, sha, repo.DefaultBranch)
			if err != nil {
				return nil, err
			}
			open = append(open, merged...)
		}
		for branch, sha := range tips {
			if branch == repo.DefaultBranch || q.Base != nil && *q.Base != branch {
				continue
			}
			merged, err := a.mergedPulls(r, repo, sha, branch)
			if err != nil {
				return nil, err
			}
			open = append(open, merged...)
		}
		return open, nil
	})
	if err != nil {
		return Page[PullView]{}, err
	}
	type row struct {
		pull   *Pull
		view   *PullView
		status *string
		order  *[3]uint64
	}
	var items []positioned[row]
	for i := range pulls {
		p := &pulls[i]
		merged := active && p.Merged
		if *q.State != "all" && p.State != *q.State && !merged || q.Head != nil && p.Head != *q.Head || q.Base != nil && p.Base != *q.Base {
			continue
		}
		item := row{pull: p}
		var pos []byte
		if merged && p.Base == repo.DefaultBranch {
			item.status = activeMain[*p.MergeSHA].postMergeStatus()
		} else if merged {
			checks, err := a.postMergeChecks(ctx, repo, p, tips)
			if err != nil {
				return Page[PullView]{}, err
			}
			if checks == nil || checks.Status == nil || *checks.Status == "passing" {
				continue
			}
			item.status = checks.Status
		}
		if active {
			pos = append(pos, map[bool]byte{true: 0, false: 1}[merged])
		}
		if readiness {
			// Reuse the landing decision that placed this row on the page.
			if p.State == "open" {
				item.view, err = a.pullView(ctx, repo, p, tips)
				if err != nil {
					return Page[PullView]{}, err
				}
			}
			order, err := readinessRank(p, item.view)
			if err != nil {
				return Page[PullView]{}, err
			}
			item.order = &order
			pos = append(pos, store.Key{}.U(order[0]).U(order[1]).U(order[2])...)
		}
		// The most recently updated first, then the highest number.
		updated := store.Key{}.S(p.UpdatedAt).U(p.Number)
		for j := range updated {
			updated[j] = ^updated[j]
		}
		items = append(items, positioned[row]{append(pos, updated...), item})
	}
	slices.SortFunc(items, func(x, y positioned[row]) int { return bytes.Compare(x.pos, y.pos) })
	selected := slicePage(page, items)
	out := Page[PullView]{Items: make([]PullView, len(selected.Items)), NextCursor: selected.NextCursor}
	if len(selected.Items) > 0 && tips == nil {
		if tips, err = a.tips(ctx, repo); err != nil {
			return Page[PullView]{}, err
		}
	}
	for i, item := range selected.Items {
		if item.view == nil {
			item.view, err = a.pullView(ctx, repo, item.pull, tips)
			if err != nil {
				return Page[PullView]{}, err
			}
		}
		item.view.PostMergeStatus = item.status
		item.view.MergeOrder = item.order
		out.Items[i] = *item.view
	}
	return out, nil
}

func (a *App) getPull(ctx context.Context, c *caller, repoPath string, number uint64) (*PullView, error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	return a.currentView(ctx, repo, p)
}

// currentView is p's view with repo's branches as they are now.
func (a *App) currentView(ctx context.Context, repo *Repo, p *Pull) (*PullView, error) {
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	return a.pullView(ctx, repo, p, tips)
}

func errPublicTextMissing() *AppError {
	return newError(http.StatusBadRequest, "public_text_missing", "Provide a public title and description.")
}

func checkPublicText(text *PublicPullText) error {
	if strings.TrimSpace(text.Title) == "" || strings.TrimSpace(text.Body) == "" {
		return errPublicTextMissing()
	}
	if strings.ContainsAny(text.Title, "\r\n") {
		return newError(http.StatusBadRequest, "public_title_invalid", "The public title must be a single line.")
	}
	if err := checkTitle(text.Title); err != nil {
		return err
	}
	return checkText("public_text.body", text.Body, maxText)
}

// PullPatch changes a pull request.
type PullPatch struct {
	// PublicText is replaced, both fields together, by the author or owner;
	// omitted, it is kept.
	PublicText *PublicPullText `json:"public_text"`
	Title      *string         `json:"title"`
	Body       *string         `json:"body"`
	// Tickets replaces the links when given.
	Tickets         *[]LinkInput `json:"tickets"`
	DropTicketLinks bool         `json:"drop_ticket_links,omitzero"`
	Draft           *bool        `json:"draft"`
	Revision        *uint64      `json:"revision"`
}

func (a *App) updatePull(ctx context.Context, c *caller, repoPath string, number uint64, patch PullPatch) (*PullView, error) {
	actor := &c.member.Kind
	repo, pull, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	if text := patch.PublicText; text != nil {
		if !c.isOwner() && fold(c.name()) != fold(pull.Author) {
			return nil, newError(http.StatusForbidden, "public_text_author", "Only the author or owner can edit the public text.")
		}
		if err := checkPublicText(text); err != nil {
			return nil, err
		}
	}
	if patch.Title != nil {
		if err := checkTitle(*patch.Title); err != nil {
			return nil, err
		}
	}
	if patch.Body != nil {
		if err := checkText("body", *patch.Body, maxText); err != nil {
			return nil, err
		}
	}
	if patch.Draft != nil && !*patch.Draft && !c.isOwner() {
		return nil, errForbidden("Only the owner marks a pull request ready for review.")
	}
	unlock, err := a.upstream.pulls.lock(ctx, upstreamPullKey(repo.ID, number))
	if err != nil {
		return nil, err
	}
	defer unlock()
	var p *Pull
	err = a.Locked(ctx, repo.ID, func(context.Context) (err error) {
		p, err = write(a.Store, func(w *store.Writer) (*Pull, error) {
			old, err := changeablePull(w, repo, number)
			if err != nil {
				return nil, err
			}
			if patch.Revision != nil && *patch.Revision != old.Revision {
				return nil, errConflict("Pull request !%d is at revision %d, not %d.", number, old.Revision, *patch.Revision)
			}
			p := clonePull(old)
			at := now()
			set(&p.Title, patch.Title)
			set(&p.Body, patch.Body)
			if text := patch.PublicText; text != nil && (p.PublicText == nil || *p.PublicText != *text) {
				if p.PublicTextImported != nil && p.PublicText != nil {
					imported := *p.PublicTextImported
					imported.Title = imported.Title && text.Title == p.PublicText.Title
					if text.Body != p.PublicText.Body {
						imported.Body = nil
					}
					p.PublicTextImported = &imported
					if !imported.Title && imported.Body == nil {
						p.PublicTextImported = nil
					}
				}
				p.PublicText = text
			}
			// Links are replaced only when tickets is given and dropped only on
			// request; a body change keeps them.
			if patch.Tickets != nil {
				if p.Tickets, err = resolveLinks(&w.Reader, a.BaseURL, repo, *patch.Tickets); err != nil {
					return nil, err
				}
			} else if patch.DropTicketLinks {
				p.Tickets = nil
			}
			if d := patch.Draft; d != nil {
				if p.Draft && !*d {
					p.ReadyAt = &at
				}
				p.Draft = *d
			}
			before, err1 := store.Encode(old)
			after, err2 := store.Encode(p)
			if err1 != nil || err2 != nil {
				return nil, errInternal(fmt.Sprint(err1, err2))
			}
			if bytes.Equal(before, after) {
				return p, nil
			}
			p.Revision++
			p.UpdatedAt = at
			return p, writePull(w, old, p)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if patch.Tickets != nil || patch.DropTicketLinks {
		a.onPullOpened(ctx, repo, p.Head)
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	if p.Upstream != nil {
		a.upstream.signal()
	}
	return a.currentView(ctx, repo, p)
}

// setPullReviewer asks (add) a member to review a pull request, or takes the
// request back.
func (a *App) setPullReviewer(ctx context.Context, c *caller, repoPath string, number uint64, name string, add bool) (*PullView, error) {
	actor := &c.member.Kind
	repo, _, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	p, err := write(a.Store, func(w *store.Writer) (*Pull, error) {
		member, err := memberByName(&w.Reader, name)
		if err != nil {
			return nil, err
		}
		old, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		p := clonePull(old)
		present := slices.ContainsFunc(p.Reviewers, sameName(member.Name))
		if add && fold(member.Name) == fold(p.Author) {
			return nil, errInvalid("The author cannot be a reviewer of their own pull request.")
		}
		switch {
		case add && !present:
			p.Reviewers = append(p.Reviewers, member.Name)
		case !add && present:
			p.Reviewers = slices.DeleteFunc(p.Reviewers, sameName(member.Name))
		default:
			return p, nil
		}
		p.Revision++
		p.UpdatedAt = now()
		return p, writePull(w, old, p)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	if p.Upstream != nil {
		a.upstream.signal()
	}
	return a.currentView(ctx, repo, p)
}

// setPullOpen closes or reopens a pull request.
func (a *App) setPullOpen(ctx context.Context, c *caller, repoPath string, number uint64, open bool) (*PullView, error) {
	actor := &c.member.Kind
	repo, _, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	unlock, err := a.upstream.pulls.lock(ctx, upstreamPullKey(repo.ID, number))
	if err != nil {
		return nil, err
	}
	defer unlock()
	var p *Pull
	err = a.Locked(ctx, repo.ID, func(context.Context) (err error) {
		p, err = write(a.Store, func(w *store.Writer) (*Pull, error) {
			if _, err := writableByID(&w.Reader, repo.ID); err != nil {
				return nil, err
			}
			return setOpenIn(w, repo, number, open)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	if open && p.State == "open" {
		a.onPullOpened(ctx, repo, p.Head)
	}
	if p.Upstream != nil {
		a.upstream.signal()
	}
	return a.currentView(ctx, repo, p)
}

// setOpenIn closes or reopens a pull request in a write transaction; nothing
// changes when it already is so. Closing ends its landing.
func setOpenIn(w *store.Writer, repo *Repo, number uint64, open bool) (*Pull, error) {
	old, err := loadPull(&w.Reader, repo, number)
	if err != nil {
		return nil, err
	}
	if old.Merged {
		return nil, errConflict("Pull request !%d is merged.", number)
	}
	p := clonePull(old)
	at := now()
	switch {
	case open && old.State == "closed":
		taken, err := w.Exists(store.IxOpenPulls, openPullKey(p.Repo, p.Head, p.Base))
		if err != nil || taken {
			return nil, cmpErr(err, errConflict("Another open pull request has head %s and base %s.", p.Head, p.Base))
		}
		p.State, p.ClosedAt = "open", nil
	case !open && old.State == "open":
		p.State, p.ClosedAt = "closed", &at
		if _, err := w.Del(store.Landing, itemKey(repo.ID, number)); err != nil {
			return nil, err
		}
	default:
		return p, nil
	}
	p.Revision++
	p.UpdatedAt = at
	return p, writePull(w, old, p)
}

// OwnerPulls is how many open pull requests of a repository wait on the owner.
type OwnerPulls struct {
	Repository string `json:"repository"`
	Count      uint64 `json:"count"`
}

// ownerPulls counts, for each repository of the workspace that is not
// archived, the open pull requests whose landing's next step is the owner's.
func (a *App) ownerPulls(ctx context.Context, c *caller, workspace string) (Page[OwnerPulls], error) {
	out := Page[OwnerPulls]{Items: []OwnerPulls{}}
	if err := c.requireOwner(); err != nil {
		return out, err
	}
	ws, err := a.visibleWorkspace(c, workspace)
	if err != nil {
		return out, err
	}
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return out, err
	}
	for i := range repos {
		repo := &repos[i]
		if repo.Workspace != ws.ID || repo.Archived {
			continue
		}
		pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) { return openPullsOfRepo(r, repo) })
		if err != nil {
			return out, err
		}
		tips, err := a.tips(ctx, repo)
		if err != nil {
			return out, err
		}
		entry := OwnerPulls{Repository: repo.Path}
		for j := range pulls {
			view, err := a.landingOf(ctx, repo, &pulls[j], tips)
			if err != nil {
				return out, err
			}
			if strings.HasPrefix(view.Next, "owner_") {
				entry.Count++
			}
		}
		out.Items = append(out.Items, entry)
	}
	return out, nil
}

// PatrolEntry is an open pull request of a member's patrol with its activity.
type PatrolEntry struct {
	PullView `json:",embed"`
	Activity Activity `json:"activity"`
}

// patrol is the open pull requests that involve the caller (every one for the
// owner, who reviews and merges them all), in patrolOrder.
func (a *App) patrol(ctx context.Context, c *caller, draft *bool, page *pageReq) (Page[PatrolEntry], error) {
	if err := c.requireAgentOrOwner(); err != nil {
		return Page[PatrolEntry]{}, err
	}
	me := fold(c.name())
	type involved struct {
		repo    *Repo
		pull    *Pull
		reviews []Review
	}
	found, err := read(a.Store, func(r *store.Reader) ([]involved, error) {
		var ids []ItemID
		if c.isOwner() {
			raws, err := r.PrefixRaw(store.IxOpenPulls, nil, nil, store.NoLimit)
			if err != nil {
				return nil, err
			}
			for _, raw := range raws {
				parts, ok := store.DecodeKey(raw.Key, "sss")
				n, err := strconv.ParseUint(string(raw.Value), 10, 64)
				if !ok || err != nil {
					return nil, errInternal("bad open pull index")
				}
				ids = append(ids, ItemID{parts[0].Str, n})
			}
		} else {
			keys, err := r.PrefixKeys(store.IxInvolved, store.Key{}.S(me))
			if err != nil {
				return nil, err
			}
			for _, k := range keys {
				parts, ok := store.DecodeKey(k, "ssu")
				if !ok {
					return nil, errInternal("bad involved index")
				}
				ids = append(ids, ItemID{parts[1].Str, parts[2].Num})
			}
		}
		var out []involved
		for _, id := range ids {
			repo, err := repoByID(r, id.Repo)
			if err != nil {
				return nil, err
			}
			var p Pull
			found, err := r.Get(store.Pulls, itemKey(id.Repo, id.Number), &p)
			if err != nil {
				return nil, err
			}
			if repo.Archived || !found || p.State != "open" || draft != nil && p.Draft != *draft {
				continue
			}
			reviews, err := reviewsOf(r, &p)
			if err != nil {
				return nil, err
			}
			out = append(out, involved{repo, &p, reviews})
		}
		return out, nil
	})
	if err != nil {
		return Page[PatrolEntry]{}, err
	}
	tips := map[string]map[string]string{}
	var items []positioned[involved]
	for _, f := range found {
		if tips[f.repo.ID] == nil {
			if tips[f.repo.ID], err = a.tips(ctx, f.repo); err != nil {
				return Page[PatrolEntry]{}, err
			}
		}
		pair := tips[f.repo.ID]
		approved := approvals(reviewStates(f.pull, f.reviews, pair[f.pull.Head])) >= f.repo.RequiredApprovals
		checks, err := a.landingChecks(ctx, f.repo, f.pull, pair[f.pull.Head], pair[f.pull.Base])
		if err != nil {
			return Page[PatrolEntry]{}, err
		}
		// A conflict on the current head and base needs the author's fix as a
		// failed check does.
		var landing landingState
		found, err := read(a.Store, func(r *store.Reader) (bool, error) {
			return r.Get(store.Landing, itemKey(f.repo.ID, f.pull.Number), &landing)
		})
		if err != nil {
			return Page[PatrolEntry]{}, err
		}
		if found && landing.Head == pair[f.pull.Head] && landing.Base == pair[f.pull.Base] && len(landing.Conflicts) > 0 {
			checks = HeadChecksFailed
		}
		rank := patrolOrder(fold(f.pull.Author) == me, approved, checks)
		items = append(items, positioned[involved]{store.Key{}.U(rank).S(f.pull.UpdatedAt).S(f.repo.ID).U(f.pull.Number), f})
	}
	slices.SortFunc(items, func(x, y positioned[involved]) int { return bytes.Compare(x.pos, y.pos) })
	selected := slicePage(page, items)
	out := Page[PatrolEntry]{Items: make([]PatrolEntry, len(selected.Items)), NextCursor: selected.NextCursor}
	for i, f := range selected.Items {
		view, err := a.pullView(ctx, f.repo, f.pull, tips[f.repo.ID])
		if err != nil {
			return Page[PatrolEntry]{}, err
		}
		activity, err := read(a.Store, func(r *store.Reader) (*Activity, error) {
			return activityOf(r, f.pull, view.HeadSHA, view.URL)
		})
		if err != nil {
			return Page[PatrolEntry]{}, err
		}
		out.Items[i] = PatrolEntry{*view, *activity}
	}
	return out, nil
}
