package branvil

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

// The conversation of a pull request: comments, reviews, inline threads and
// reactions, what waits on its author, and its commits and files.

// ReviewView is a review as the API shows it.
type ReviewView struct {
	ID          string         `json:"id"`
	Author      string         `json:"author"`
	Verdict     string         `json:"verdict"`
	Body        string         `json:"body"`
	Commit      string         `json:"commit"`
	SubmittedAt string         `json:"submitted_at"`
	ReplyOnly   bool           `json:"reply_only"`
	Reactions   []ReactionView `json:"reactions"`
	URL         string         `json:"url"`
}

// ThreadCommentView is a comment of an inline thread as the API shows it.
type ThreadCommentView struct {
	ID string `json:"id"`
	// Author, Body, Meta (always null), CreatedAt, Reactions and URL are
	// those of a comment.
	Author    string          `json:"author"`
	Body      string          `json:"body"`
	Meta      *jsontext.Value `json:"meta"`
	CreatedAt string          `json:"created_at"`
	Reactions []ReactionView  `json:"reactions"`
	URL       string          `json:"url"`
	ReplyToID *string         `json:"reply_to_id"`
}

// ThreadView is an inline thread as the API shows it.
type ThreadView struct {
	ID        string              `json:"id"`
	Resolved  bool                `json:"resolved"`
	Outdated  bool                `json:"outdated"`
	Path      string              `json:"path"`
	Line      uint64              `json:"line"`
	Side      string              `json:"side"`
	StartLine *uint64             `json:"start_line"`
	StartSide *string             `json:"start_side"`
	Commit    string              `json:"commit"`
	Comments  []ThreadCommentView `json:"comments"`
}

// Activity is everything said on a pull request.
type Activity struct {
	Comments []CommentView `json:"comments"`
	Reviews  []ReviewView  `json:"reviews"`
	Threads  []ThreadView  `json:"threads"`
}

func reviewView(x *Review, pullURL string) ReviewView {
	return ReviewView{ID: x.ID, Author: x.Author, Verdict: x.Verdict, Body: x.Body, Commit: x.Commit,
		SubmittedAt: x.SubmittedAt, Reactions: reactionViews(x.Reactions), URL: pullURL + "#" + x.ID}
}

func inlineView(c *InlineComment, pullURL string) ThreadCommentView {
	return ThreadCommentView{ID: c.ID, Author: c.Author, Body: c.Body, CreatedAt: c.CreatedAt,
		Reactions: reactionViews(c.Reactions), URL: pullURL + "#" + c.ID, ReplyToID: c.ReplyToID}
}

func reviewsOf(r *store.Reader, p *Pull) ([]Review, error) {
	return store.PrefixAll[Review](r, store.Reviews, store.Key{}.S(p.Repo).U(p.Number))
}

func threadsOf(r *store.Reader, p *Pull, headSHA, pullURL string) ([]ThreadView, error) {
	threads, err := store.PrefixAll[Thread](r, store.Threads, store.Key{}.S(p.Repo).U(p.Number))
	if err != nil {
		return nil, err
	}
	out := make([]ThreadView, len(threads))
	for i, t := range threads {
		comments, err := store.PrefixAll[InlineComment](r, store.Inline, store.Key{}.S(p.Repo).U(p.Number).U(t.RootSeq))
		if err != nil {
			return nil, err
		}
		out[i] = ThreadView{ID: t.ID, Resolved: t.Resolved, Outdated: t.Commit != headSHA, Path: t.Path, Line: t.Line,
			Side: t.Side, StartLine: t.StartLine, StartSide: t.StartSide, Commit: t.Commit,
			Comments: make([]ThreadCommentView, len(comments))}
		for j := range comments {
			out[i].Comments[j] = inlineView(&comments[j], pullURL)
		}
	}
	return out, nil
}

func activityOf(r *store.Reader, p *Pull, headSHA, pullURL string) (*Activity, error) {
	a, err := conversationOf(r, p, pullURL)
	if err != nil {
		return nil, err
	}
	a.Threads, err = threadsOf(r, p, headSHA, pullURL)
	return a, err
}

func conversationOf(r *store.Reader, p *Pull, pullURL string) (*Activity, error) {
	comments, err := commentsOf(r, pullTarget(p))
	if err != nil {
		return nil, err
	}
	reviews, err := reviewsOf(r, p)
	if err != nil {
		return nil, err
	}
	a := &Activity{Comments: make([]CommentView, len(comments)), Reviews: make([]ReviewView, len(reviews))}
	for i := range comments {
		a.Comments[i] = commentView(&comments[i], pullURL)
	}
	for i := range reviews {
		a.Reviews[i] = reviewView(&reviews[i], pullURL)
	}
	return a, nil
}

// Unanswered is a statement on a pull request that waits on its author's
// answer.
type Unanswered struct {
	// Kind is `comment`, `review`, or `thread`.
	Kind string `json:"kind"`
	// ID is the entry the author answers: the comment, the review, or the
	// thread's last comment.
	ID     string `json:"id"`
	Author string `json:"author"`
	URL    string `json:"url"`
}

// unanswered are the statements on p its author has not answered, the one
// place it is decided; none while p awaits no answer from its author: the
// owner wrote it, or it links an interactive ticket of this Branvil (a person
// works on it with an agent at hand).
func unanswered(r *store.Reader, p *Pull, pullURL string) ([]Unanswered, error) {
	var author Member
	found, err := r.Get(store.Members, memberKey(p.Author), &author)
	if err != nil || found && author.Kind == MemberOwner {
		return nil, err
	}
	if worked, err := interactive(r, p); err != nil || worked {
		return nil, err
	}
	a, err := activityOf(r, p, "", pullURL)
	if err != nil {
		return nil, err
	}
	return unansweredIn(p.Author, a), nil
}

// interactive is whether a linked local ticket is being worked interactively.
func interactive(r *store.Reader, p *Pull) (bool, error) {
	for _, l := range p.Tickets {
		if l.Local == nil {
			continue
		}
		var t Ticket
		found, err := r.Get(store.Tickets, itemKey(l.Local.Repo, l.Local.Number), &t)
		if err != nil || found && t.Interactive {
			return err == nil, err
		}
		if !found {
			continue
		}
		if ancestor, err := interactiveAncestor(r, &t); err != nil || ancestor != nil {
			return err == nil, err
		}
	}
	return false, nil
}

// unansweredIn are the statements of a that wait on author: an unresolved
// thread whose last comment is someone else's, a review with a body (an
// approval may carry a suggestion), or a conversation comment without meta
// (one with it is a machine's notice). The author answers a thread by
// replying in it or reacting to its last comment, and a review or comment by
// reacting to it or by speaking after it: a comment without meta, a review, or
// an inline comment.
func unansweredIn(author string, a *Activity) []Unanswered {
	mine := sameName(author)
	reacted := func(reactions []ReactionView) bool {
		return slices.ContainsFunc(reactions, func(x ReactionView) bool { return mine(x.Author) })
	}
	spoken := ""
	said := func(by, at string) {
		if mine(by) && at > spoken {
			spoken = at
		}
	}
	for _, c := range a.Comments {
		if c.Meta == nil {
			said(c.Author, c.CreatedAt)
		}
	}
	for _, x := range a.Reviews {
		said(x.Author, x.SubmittedAt)
	}
	for _, t := range a.Threads {
		for _, c := range t.Comments {
			said(c.Author, c.CreatedAt)
		}
	}
	var out []Unanswered
	for _, t := range a.Threads {
		if len(t.Comments) == 0 || t.Resolved {
			continue
		}
		if c := t.Comments[len(t.Comments)-1]; !mine(c.Author) && !reacted(c.Reactions) {
			out = append(out, Unanswered{"thread", c.ID, c.Author, c.URL})
		}
	}
	for _, c := range a.Comments {
		if c.Meta == nil && !mine(c.Author) && c.CreatedAt > spoken && !reacted(c.Reactions) {
			out = append(out, Unanswered{"comment", c.ID, c.Author, c.URL})
		}
	}
	for _, x := range a.Reviews {
		if strings.TrimSpace(x.Body) != "" && !mine(x.Author) && x.SubmittedAt > spoken && !reacted(x.Reactions) {
			out = append(out, Unanswered{"review", x.ID, x.Author, x.URL})
		}
	}
	return out
}

func (a *App) pullActivity(ctx context.Context, c *caller, repoPath string, number uint64) (*Activity, error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	return read(a.Store, func(r *store.Reader) (*Activity, error) {
		return activityOf(r, p, headOf(p, tips), a.pullURL(repo.Path, number))
	})
}

// touchPull marks activity on a pull request inside a write transaction. by
// is the member it is by as far as the patrol cares: "" for no one the pull
// request then involves (a conversation comment, a resolution), else a
// reviewer joining the review, who gives it (gives: a verdict or a new inline
// comment, which answers the member's review request; a later request asks
// again) or only joins without a verdict (a thread reply).
func touchPull(w *store.Writer, repo *Repo, number uint64, by string, gives bool, at string) error {
	old, err := loadPull(&w.Reader, repo, number)
	if err != nil {
		return err
	}
	p := clonePull(old)
	p.UpdatedAt = at
	if by != "" && !slices.ContainsFunc(p.ReviewedBy, sameName(by)) {
		p.ReviewedBy = append(p.ReviewedBy, by)
	}
	if gives {
		p.Reviewers = slices.DeleteFunc(p.Reviewers, sameName(by))
	}
	return writePull(w, old, p)
}

func (a *App) listPullComments(c *caller, repoPath string, number uint64, page *pageReq) (Page[CommentView], error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return Page[CommentView]{}, err
	}
	url := a.pullURL(repo.Path, number)
	return read(a.Store, func(r *store.Reader) (Page[CommentView], error) {
		return scanPrefixes(page, r, store.Comments, [][]byte{pullTarget(p).prefix()}, func(_, v []byte) (*CommentView, error) {
			var cm Comment
			if err := store.Decode(v, &cm); err != nil {
				return nil, err
			}
			view := commentView(&cm, url)
			return &view, nil
		})
	})
}

func (a *App) addPullComment(c *caller, repoPath string, number uint64, input NewComment) (*CommentView, error) {
	actor := &c.member.Kind
	if err := checkComment(&input); err != nil {
		return nil, err
	}
	repo, _, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	cm, err := write(a.Store, func(w *store.Writer) (*Comment, error) {
		p, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		cm, err := insertComment(w, pullTarget(p), c.name(), input.Body, input.Meta)
		if err != nil {
			return nil, err
		}
		return cm, touchPull(w, repo, number, "", false, cm.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	view := commentView(cm, a.pullURL(repo.Path, number))
	return &view, nil
}

// requireHead refuses an entry on a commit that is not the pull request's
// current head.
func (a *App) requireHead(ctx context.Context, repo *Repo, p *Pull, commit string) error {
	if p.State != "open" {
		return errConflict("Pull request !%d is closed.", p.Number)
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return err
	}
	if head := tips[p.Head]; head == "" || head != commit {
		if head == "" {
			head = "gone"
		}
		return errConflictCode("head_moved", "The head of !%d is %s, not %s. Nothing was written.", p.Number, head, commit)
	}
	return nil
}

// NewReview is a review to submit.
type NewReview struct {
	Verdict string `json:"verdict"`
	Body    string `json:"body,omitzero"`
	Commit  string `json:"commit"`
	// Base is the base the reviewer saw: an owner's approval accepts the
	// required checks the head removes against that base, and none without
	// it.
	Base *string `json:"base"`
}

// ReviewSubmitted is a submitted review.
type ReviewSubmitted struct {
	ID          string `json:"id"`
	Verdict     string `json:"verdict"`
	Commit      string `json:"commit"`
	SubmittedAt string `json:"submitted_at"`
	URL         string `json:"url"`
}

func (a *App) reviewPull(ctx context.Context, c *caller, repoPath string, number uint64, input NewReview) (*ReviewSubmitted, error) {
	actor := &c.member.Kind
	if !slices.Contains([]string{"approve", "request_changes", "comment"}, input.Verdict) {
		return nil, errInvalid("verdict must be approve, request_changes, or comment.")
	}
	if err := checkText("body", input.Body, maxText); err != nil {
		return nil, err
	}
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	if input.Verdict != "comment" && fold(c.name()) == fold(p.Author) {
		return nil, errInvalid("The author cannot approve or request changes on their own pull request; only comment.")
	}
	// The head is read from Git just before the write: a review is recorded
	// only on the head the caller read; a later push does not change it.
	if err := a.requireHead(ctx, repo, p, input.Commit); err != nil {
		return nil, err
	}
	// A gone base shows as "": nothing to accept then.
	accepted := []string{}
	if base := deref(input.Base); base != "" && input.Verdict == "approve" && c.isOwner() {
		known := isSHA(base)
		if known {
			if known, err = a.git.commitExists(ctx, a.Layout.RepoDir(repo.Path), base); err != nil {
				return nil, err
			}
		}
		if !known {
			return nil, errInvalid("%s is not a commit of %s.", base, repo.Path)
		}
		required, err := a.PullRequiredOf(ctx, repo, input.Commit, base)
		if err != nil {
			return nil, err
		}
		accepted = append(accepted, required.Removed...)
	}
	x, err := write(a.Store, func(w *store.Writer) (*Review, error) {
		p, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		seq, err := w.Next("entry")
		if err != nil {
			return nil, err
		}
		x := &Review{ID: newID("rev"), Seq: seq, Author: c.name(), Verdict: input.Verdict, Body: input.Body,
			Commit: input.Commit, SubmittedAt: now(), AcceptedRemovals: accepted, Reactions: []Reaction{}}
		key := reviewKey(p.Repo, p.Number, seq)
		if err := putIndexed(w, store.Reviews, key, nil, x, entryIndex(x.ID, "review", pullTarget(p).owner(), key)); err != nil {
			return nil, err
		}
		return x, touchPull(w, repo, number, c.name(), true, x.SubmittedAt)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	return &ReviewSubmitted{ID: x.ID, Verdict: x.Verdict, Commit: x.Commit, SubmittedAt: x.SubmittedAt,
		URL: a.pullURL(repo.Path, number) + "#" + x.ID}, nil
}

func (a *App) listReviews(c *caller, repoPath string, number uint64, page *pageReq) (Page[ReviewView], error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return Page[ReviewView]{}, err
	}
	url := a.pullURL(repo.Path, number)
	return read(a.Store, func(r *store.Reader) (Page[ReviewView], error) {
		return scanPrefixes(page, r, store.Reviews, [][]byte{store.Key{}.S(p.Repo).U(p.Number)}, func(_, v []byte) (*ReviewView, error) {
			var x Review
			if err := store.Decode(v, &x); err != nil {
				return nil, err
			}
			view := reviewView(&x, url)
			return &view, nil
		})
	})
}

// NewInline is an inline comment that starts a thread.
type NewInline struct {
	Body      string  `json:"body"`
	Commit    string  `json:"commit"`
	Path      string  `json:"path"`
	Line      uint64  `json:"line"`
	Side      string  `json:"side"`
	StartLine *uint64 `json:"start_line"`
	StartSide *string `json:"start_side"`
}

func (a *App) inlineComment(ctx context.Context, c *caller, repoPath string, number uint64, input NewInline) (*ThreadCommentView, error) {
	actor := &c.member.Kind
	if err := checkCommentBody(input.Body); err != nil {
		return nil, err
	}
	sides := []string{"LEFT", "RIGHT"}
	if !slices.Contains(sides, input.Side) || input.StartSide != nil && !slices.Contains(sides, *input.StartSide) {
		return nil, errInvalid("side must be LEFT or RIGHT.")
	}
	if s := input.StartLine; input.Line == 0 || s != nil && (*s == 0 || *s > input.Line) {
		return nil, errInvalid("line must be at least 1 and start_line at most line.")
	}
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	if err := a.requireHead(ctx, repo, p, input.Commit); err != nil {
		return nil, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	rng, err := a.diffRange(ctx, repo, p, tips)
	if err != nil {
		return nil, err
	}
	if rng != "" {
		paths, err := a.git.changedPaths(ctx, a.Layout.RepoDir(repo.Path), rng)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(paths, input.Path) {
			return nil, errInvalid("%s is not changed by !%d.", input.Path, number)
		}
	}
	cm, err := write(a.Store, func(w *store.Writer) (*InlineComment, error) {
		p, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		seq, err := w.Next("entry")
		if err != nil {
			return nil, err
		}
		at := now()
		cm := &InlineComment{ID: newID("ilc"), Seq: seq, RootSeq: seq, Author: c.name(), Body: input.Body,
			CreatedAt: at, Reactions: []Reaction{}}
		t := &Thread{ID: cm.ID, RootSeq: seq, Path: input.Path, Line: input.Line, Side: input.Side,
			StartLine: input.StartLine, StartSide: input.StartSide, Commit: input.Commit}
		if err := w.Put(store.Threads, threadKey(p.Repo, p.Number, seq), t); err != nil {
			return nil, err
		}
		key := inlineKey(p.Repo, p.Number, seq, seq)
		if err := putIndexed(w, store.Inline, key, nil, cm, entryIndex(cm.ID, "inline", pullTarget(p).owner(), key)); err != nil {
			return nil, err
		}
		return cm, touchPull(w, repo, number, c.name(), true, at)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	view := inlineView(cm, a.pullURL(repo.Path, number))
	return &view, nil
}

func (a *App) listThreads(ctx context.Context, c *caller, repoPath string, number uint64, page *pageReq) (Page[ThreadView], error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return Page[ThreadView]{}, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return Page[ThreadView]{}, err
	}
	all, err := read(a.Store, func(r *store.Reader) ([]ThreadView, error) {
		return threadsOf(r, p, headOf(p, tips), a.pullURL(repo.Path, number))
	})
	if err != nil {
		return Page[ThreadView]{}, err
	}
	return slicePage(page, inOrder(all)), nil
}

// inOrder are items positioned in their order.
func inOrder[T any](items []T) []positioned[T] {
	out := make([]positioned[T], len(items))
	for i, item := range items {
		out[i] = positioned[T]{store.Key{}.U(uint64(i)), item}
	}
	return out
}

// threadOf is the thread a root comment id names, only within p.
func threadOf(r *store.Reader, p *Pull, id string) (*Thread, error) {
	notFound := errNotFound("Thread %s was not found on !%d.", id, p.Number)
	e, err := entry(r, id, pullTarget(p).owner())
	if err != nil || e == nil || e.Kind != "inline" {
		return nil, cmpErr(err, notFound)
	}
	key, err := entryKey(e)
	if err != nil {
		return nil, err
	}
	parts, ok := store.DecodeKey(key, "suuu")
	if !ok || parts[2].Num != parts[3].Num {
		return nil, notFound
	}
	var t Thread
	found, err := r.Get(store.Threads, threadKey(p.Repo, p.Number, parts[2].Num), &t)
	if err != nil || !found {
		return nil, cmpErr(err, notFound)
	}
	return &t, nil
}

// NewReply is a reply in a thread.
type NewReply struct {
	Body string `json:"body"`
}

func (a *App) replyThread(c *caller, repoPath string, number uint64, id string, input NewReply) (*ThreadCommentView, error) {
	actor := &c.member.Kind
	if err := checkCommentBody(input.Body); err != nil {
		return nil, err
	}
	repo, _, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	cm, err := write(a.Store, func(w *store.Writer) (*InlineComment, error) {
		p, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		t, err := threadOf(&w.Reader, p, id)
		if err != nil {
			return nil, err
		}
		seq, err := w.Next("entry")
		if err != nil {
			return nil, err
		}
		at := now()
		cm := &InlineComment{ID: newID("ilc"), Seq: seq, RootSeq: t.RootSeq, Author: c.name(), Body: input.Body,
			CreatedAt: at, Reactions: []Reaction{}, ReplyToID: &t.ID}
		key := inlineKey(p.Repo, p.Number, t.RootSeq, seq)
		if err := putIndexed(w, store.Inline, key, nil, cm, entryIndex(cm.ID, "inline", pullTarget(p).owner(), key)); err != nil {
			return nil, err
		}
		return cm, touchPull(w, repo, number, c.name(), false, at)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	view := inlineView(cm, a.pullURL(repo.Path, number))
	return &view, nil
}

// Resolution resolves or reopens a thread.
type Resolution struct {
	Resolved bool `json:"resolved"`
}

func (a *App) resolveThread(ctx context.Context, c *caller, repoPath string, number uint64, id string, input Resolution) (*ThreadView, error) {
	actor := &c.member.Kind
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	head := headOf(p, tips)
	view, err := write(a.Store, func(w *store.Writer) (*ThreadView, error) {
		p, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		t, err := threadOf(&w.Reader, p, id)
		if err != nil {
			return nil, err
		}
		if t.Resolved != input.Resolved {
			t.Resolved = input.Resolved
			if err := w.Put(store.Threads, threadKey(p.Repo, p.Number, t.RootSeq), t); err != nil {
				return nil, err
			}
			if err := touchPull(w, repo, number, "", false, now()); err != nil {
				return nil, err
			}
		}
		all, err := threadsOf(&w.Reader, p, head, a.pullURL(repo.Path, number))
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(all, func(x ThreadView) bool { return x.ID == t.ID }); i >= 0 {
			return &all[i], nil
		}
		return nil, errInternal("resolved thread vanished")
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	return view, nil
}

// reactPull gives (on) or takes back the caller's reaction to a conversation
// comment, a thread comment, or a review of the pull request.
func (a *App) reactPull(c *caller, repoPath string, number uint64, input NewReaction, on bool) (*ReactionAdded, error) {
	actor := &c.member.Kind
	if err := checkReaction(input.Reaction); err != nil {
		return nil, err
	}
	repo, _, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	added, err := write(a.Store, func(w *store.Writer) (*ReactionAdded, error) {
		p, err := changeablePull(w, repo, number)
		if err != nil {
			return nil, err
		}
		notFound := errNotFound("Entry %s was not found on !%d.", input.TargetID, number)
		e, err := entry(&w.Reader, input.TargetID, pullTarget(p).owner())
		if err != nil || e == nil {
			return nil, cmpErr(err, notFound)
		}
		key, err := entryKey(e)
		if err != nil {
			return nil, err
		}
		var given *Reaction
		react := func(table store.Table, record any, reactions *[]Reaction) error {
			found, err := w.Get(table, key, record)
			if err != nil || !found {
				return cmpErr(err, notFound)
			}
			given = setReaction(reactions, c.name(), input.Reaction, on)
			return w.Put(table, key, record)
		}
		switch e.Kind {
		case "comment":
			var cm Comment
			err = react(store.Comments, &cm, &cm.Reactions)
		case "review":
			var x Review
			err = react(store.Reviews, &x, &x.Reactions)
		case "inline":
			var cm InlineComment
			err = react(store.Inline, &cm, &cm.Reactions)
		default:
			err = notFound
		}
		if err != nil || given == nil {
			return nil, err
		}
		return &ReactionAdded{ID: given.ID, Reaction: given.Reaction}, nil
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("pull", repo.Path, strconv.FormatUint(number, 10), actor)
	return added, nil
}

// pullFiles is the files a pull request changes.
func (a *App) pullFiles(ctx context.Context, c *caller, repoPath string, number uint64, page *pageReq) (Page[FileChange], error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return Page[FileChange]{}, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return Page[FileChange]{}, err
	}
	var all []FileChange
	rng, err := a.diffRange(ctx, repo, p, tips)
	if err != nil {
		return Page[FileChange]{}, err
	}
	if rng != "" {
		if all, err = a.git.diffFiles(ctx, a.Layout.RepoDir(repo.Path), rng, patchLimit); err != nil {
			return Page[FileChange]{}, err
		}
	}
	return slicePage(page, inOrder(all)), nil
}

// pullCommits is the commits the head has and the base does not, oldest
// first. Their authors are not matched to members in this build
// (author_member null).
func (a *App) pullCommits(ctx context.Context, c *caller, repoPath string, number uint64, page *pageReq) (Page[CommitSummary], error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return Page[CommitSummary]{}, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return Page[CommitSummary]{}, err
	}
	var all []CommitSummary
	if base, head := baseOf(p, tips), headOf(p, tips); base != "" && head != "" {
		if all, err = a.git.commits(ctx, a.Layout.RepoDir(repo.Path), base+".."+head); err != nil {
			return Page[CommitSummary]{}, err
		}
	}
	if len(all) > 0 {
		authors, err := a.commitAuthors()
		if err != nil {
			return Page[CommitSummary]{}, err
		}
		for i := range all {
			all[i].AuthorMember = authors.member(all[i].authorEmail)
		}
	}
	return slicePage(page, inOrder(all)), nil
}
