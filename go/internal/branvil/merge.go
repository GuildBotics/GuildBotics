package branvil

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"guildbotics/go/internal/branvil/store"
)

// Merges are immutable. Index all pull numbers for each commit (including
// multiple fast-forwards) and the latest merge per author for repair duty.
// Load once at startup and add committed merges before publishing events.
type mergeIndex struct {
	mu      sync.RWMutex
	numbers map[[2]string][]uint64
	latest  map[[2]string]mergePosition
}

type mergePosition struct {
	at     string
	number uint64
}

func (p mergePosition) after(other mergePosition) bool {
	return p.at > other.at || p.at == other.at && p.number > other.number
}

func (m *mergeIndex) load(r *store.Reader) error {
	m.numbers = map[[2]string][]uint64{}
	m.latest = map[[2]string]mergePosition{}
	return r.CheckRows(store.Pulls, func(_, raw []byte) error {
		var p struct {
			Repo     string  `json:"repo"`
			Number   uint64  `json:"number"`
			Author   string  `json:"author"`
			Merged   bool    `json:"merged"`
			MergeSHA *string `json:"merge_sha"`
			MergedAt *string `json:"merged_at"`
		}
		if err := store.Decode(raw, &p); err != nil {
			return err
		}
		if p.Merged {
			m.add(p.Repo, p.Number, p.Author, p.MergeSHA, p.MergedAt)
		}
		return nil
	})
}

func (m *mergeIndex) record(p *Pull) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.add(p.Repo, p.Number, p.Author, p.MergeSHA, p.MergedAt)
}

func (m *mergeIndex) add(repo string, number uint64, author string, sha, at *string) {
	if sha != nil {
		key := [2]string{repo, *sha}
		numbers := m.numbers[key]
		if i, ok := slices.BinarySearch(numbers, number); !ok {
			m.numbers[key] = slices.Insert(numbers, i, number)
		}
	}
	if at != nil {
		key := [2]string{repo, fold(author)}
		pos := mergePosition{*at, number}
		if pos.after(m.latest[key]) {
			m.latest[key] = pos
		}
	}
}

func (a *App) mergedPulls(r *store.Reader, repo *Repo, sha, branch string) ([]Pull, error) {
	a.merges.mu.RLock()
	numbers := slices.Clone(a.merges.numbers[[2]string{repo.ID, sha}])
	a.merges.mu.RUnlock()
	var pulls []Pull
	for _, number := range numbers {
		p, err := loadPull(r, repo, number)
		if err != nil {
			return nil, err
		}
		if p.Merged && deref(p.MergeSHA) == sha && (branch == "" || branch == p.Base) {
			pulls = append(pulls, *p)
		}
	}
	return pulls, nil
}

type mergeInput struct {
	Head string `json:"expected_head"`
	Base string `json:"expected_base"`
}

// mergeRequest is a merge of the expected revisions by one method: "merge"
// (the default) fast-forwards the base, or makes a merge commit when the
// head does not contain it; "squash" puts one new commit on the base.
type mergeRequest struct {
	mergeInput `json:",inline"`
	Method     string `json:"method,omitzero"`
}

const (
	mergeMethodMerge  = "merge"
	mergeMethodSquash = "squash"
)

type mergeChecks struct {
	Source         string       `json:"source"`
	RequiredChecks string       `json:"required_checks"`
	Head           string       `json:"head_sha"`
	Base           string       `json:"base_sha"`
	Checks         []MergeCheck `json:"checks"`
}

type journalEntry struct {
	ID   string    `json:"id"`
	Repo string    `json:"repo"`
	Ref  string    `json:"refname"`
	Old  string    `json:"old"`
	New  string    `json:"new"`
	Op   journalOp `json:"op"`
	At   string    `json:"created_at"`
}

type journalOp struct {
	Kind   string       `json:"kind"`
	Number uint64       `json:"number"`
	Checks *mergeChecks `json:"checks,omitzero"`
}

func (a *App) mergePull(ctx context.Context, id string, number uint64, input mergeRequest, auto bool) (*PullView, error) {
	switch input.Method {
	case "", mergeMethodMerge, mergeMethodSquash:
	default:
		return nil, errInvalid("The merge method must be %s or %s.", mergeMethodMerge, mergeMethodSquash)
	}
	var merged *Pull
	var repo *Repo
	err := a.Locked(ctx, id, func(ctx context.Context) (err error) {
		repo, err = read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, id) })
		if err != nil {
			return err
		}
		merged, err = a.mergeLocked(ctx, repo, number, input, auto)
		if auto && err != nil {
			if saveErr := a.rememberLandingError(ctx, repo, number, input.mergeInput, nil, err); saveErr != nil {
				return saveErr
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	a.Events.Publish("pull", repo.Path, fmt.Sprint(number))
	for _, link := range merged.Tickets {
		if link.Closes && link.Local != nil {
			a.Events.Publish("ticket", repo.Path, fmt.Sprint(link.Local.Number))
		}
	}
	return a.currentView(ctx, repo, merged)
}

func (a *App) mergeLocked(ctx context.Context, repo *Repo, number uint64, input mergeRequest, auto bool) (*Pull, error) {
	if err := writable(repo); err != nil {
		return nil, err
	}
	if auto && !repo.AutoLand {
		return nil, errConflictCode("not_mergeable", "%s no longer lands its pull requests by itself.", repo.Path)
	}
	p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
	if err != nil {
		return nil, err
	}
	if p.State != "open" || p.Draft {
		return nil, errConflictCode("not_mergeable", "!%d must be open and ready for review.", number)
	}
	if repo.Upstream != nil && p.Base == repo.DefaultBranch {
		return nil, errConflictCode("not_mergeable", "%s merges on %s; publish !%d instead.", repo.Path, repo.Upstream.Provider, number)
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	head, base := tips[p.Head], tips[p.Base]
	if head != input.Head {
		return nil, errConflictCode("head_moved", "The head of !%d moved. Nothing was written.", number)
	}
	if base != input.Base {
		return nil, errConflictCode("base_moved", "The base of !%d moved. Nothing was written.", number)
	}
	view, err := a.landingOf(ctx, repo, p, tips)
	if err != nil {
		return nil, err
	}
	if len(view.Blockers) != 0 {
		var blockers []string
		for _, reason := range view.Blockers {
			blockers = append(blockers, reason.Code+": "+reason.Message)
		}
		return nil, errConflictCode("not_mergeable", "%s", strings.Join(blockers, "; "))
	}
	dir := a.Layout.RepoDir(repo.Path)
	var sha string
	if input.Method == mergeMethodSquash {
		sha, err = a.git.squashCommit(ctx, dir, base, head, view.tree, squashMessage(p))
	} else {
		sha, err = a.git.mergeCommit(ctx, dir, base, head, view.tree, fmt.Sprintf("Merge !%d: %s", number, p.Title))
	}
	if err != nil {
		return nil, err
	}
	hidden := fmt.Sprintf("refs/branvil/merged/%d", number)
	if _, err := a.git.runOK(ctx, dir, "update-ref", hidden, head); err != nil {
		return nil, err
	}
	snapshot := []MergeCheck{}
	for i := range view.requiredChecks {
		snapshot = append(snapshot, view.requiredChecks[i].MergeCheck())
	}
	entry := journalEntry{ID: newID("jnl"), Repo: repo.ID, Ref: "refs/heads/" + p.Base, Old: base, New: sha, At: now(),
		Op: journalOp{Kind: "merge", Number: number, Checks: &mergeChecks{
			Source: "merge", RequiredChecks: "passed", Head: head, Base: base, Checks: snapshot,
		}},
	}
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.Journal, idKey(entry.ID), entry) }); err != nil {
		return nil, err
	}
	a.failpoint("merge_before_update_ref")
	cmd := fmt.Sprintf("verify refs/heads/%s %s\nupdate %s %s %s\n", p.Head, head, entry.Ref, sha, base)
	out, err := a.git.runInput(ctx, dir, nil, strings.NewReader(cmd), "update-ref", "--stdin")
	if err != nil {
		return nil, err
	}
	if !out.ok() {
		tips, err = a.tips(ctx, repo)
		if err != nil {
			return nil, err
		}
		if tips[p.Base] == sha {
			return a.finishMerge(ctx, repo, entry)
		}
		if tips[p.Base] == base && tips[p.Head] == head {
			return nil, errInternal("Git could not commit the ref update")
		}
		if err := a.clearJournal(entry.ID); err != nil {
			return nil, err
		}
		if tips[p.Head] != head {
			return nil, errConflictCode("head_moved", "The head of !%d moved. Nothing was written.", number)
		}
		return nil, errConflictCode("base_moved", "The base of !%d moved. Nothing was written.", number)
	}
	a.failpoint("merge_after_update_ref")
	return a.finishMerge(ctx, repo, entry)
}

func (g *Git) mergeCommit(ctx context.Context, dir, base, head, tree, message string) (string, error) {
	fastForward, err := g.ancestor(ctx, dir, base, head)
	if err != nil || fastForward {
		return head, err
	}
	author := []string{"GIT_AUTHOR_NAME=GuildBotics", "GIT_AUTHOR_EMAIL=guildbotics@localhost"}
	return g.commitTree(ctx, dir, author, tree, message, base, head)
}

// squashCommit is one commit on base with tree, the result of merging head
// into it. Its author is the author of the first commit head adds, and the
// other authors of those commits are its co-authors.
func (g *Git) squashCommit(ctx context.Context, dir, base, head, tree, message string) (string, error) {
	log, err := g.runOK(ctx, dir, "log", "--reverse", "--format=%an%x00%ae", base+".."+head, "--")
	if err != nil {
		return "", err
	}
	var author, coAuthors []string
	seen := map[string]bool{}
	for line := range strings.Lines(log) {
		name, email, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		if seen[strings.ToLower(email)] {
			continue
		}
		seen[strings.ToLower(email)] = true
		if author == nil {
			author = []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email}
		} else {
			coAuthors = append(coAuthors, fmt.Sprintf("Co-authored-by: %s <%s>", name, email))
		}
	}
	if len(coAuthors) > 0 {
		message += "\n\n" + strings.Join(coAuthors, "\n")
	}
	return g.commitTree(ctx, dir, author, tree, message, base)
}

// commitTree writes a commit of tree on parents by author, committed by
// GuildBotics. The message goes on standard input, as a pull request body
// can be longer than Linux allows a single argument.
func (g *Git) commitTree(ctx context.Context, dir string, author []string, tree, message string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	env := append(author, "GIT_COMMITTER_NAME=GuildBotics", "GIT_COMMITTER_EMAIL=guildbotics@localhost")
	out, err := g.runInput(ctx, dir, env, strings.NewReader(message+"\n"), append(args, "-F", "-")...)
	if err != nil {
		return "", err
	}
	if !out.ok() {
		return "", errInternal(fmt.Sprintf("Git could not create the commit: %s", strings.TrimSpace(out.Stderr)))
	}
	return strings.TrimSpace(out.text()), nil
}

// squashMessage is the pull request's title and number, its body, and the
// tickets it closes or refers to.
func squashMessage(p *Pull) string {
	parts := []string{fmt.Sprintf("%s (!%d)", p.Title, p.Number)}
	if body := strings.TrimSpace(p.Body); body != "" {
		parts = append(parts, body)
	}
	var links []string
	for _, l := range p.Tickets {
		action := "Refs "
		if l.Closes && l.Local != nil {
			action = "Closes "
		}
		links = append(links, action+l.URL)
	}
	if len(links) > 0 {
		parts = append(parts, strings.Join(links, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func (a *App) clearJournal(id string) error {
	return a.Store.Write(func(w *store.Writer) error {
		_, err := w.Del(store.Journal, idKey(id))
		return err
	})
}

func (a *App) finishMerge(ctx context.Context, repo *Repo, entry journalEntry) (*Pull, error) {
	var ready []startable
	p, err := write(a.Store, func(w *store.Writer) (*Pull, error) {
		p, closed, err := applyMerge(w, repo, entry)
		if err == nil {
			ready, err = startableAfter(&w.Reader, a.BaseURL, closed...)
		}
		return p, err
	})
	if err != nil {
		return nil, err
	}
	a.notifyStartable(ready)
	a.merges.record(p)
	if err := a.retireMergedHead(ctx, repo, p); err != nil {
		return nil, err
	}
	if err := a.recordRefs(ctx, repo, nil); err != nil {
		return nil, err
	}
	return p, a.clearJournal(entry.ID)
}

func applyMerge(w *store.Writer, repo *Repo, entry journalEntry) (*Pull, []ItemID, error) {
	if entry.Op.Kind != "merge" {
		return nil, nil, errInternal("unknown ref journal operation")
	}
	old, err := loadPull(&w.Reader, repo, entry.Op.Number)
	if err != nil || old.Merged {
		return old, nil, err
	}
	head := entry.New
	if entry.Op.Checks != nil {
		head = entry.Op.Checks.Head
	}
	return markMergedPull(w, repo, old, old.Upstream, head, entry.Old, entry.New, entry.Op.Checks)
}

// markMergedPull records a merge and returns the tickets it closed.
func markMergedPull(w *store.Writer, repo *Repo, old *Pull, upstream *jsontext.Value, head, base, merged string, checks *mergeChecks) (*Pull, []ItemID, error) {
	p := clonePull(old)
	at := now()
	p.Upstream = upstream
	p.MergeChecks = nil
	if checks != nil {
		encoded := jsontext.Value(mustJSON(checks))
		p.MergeChecks = &encoded
	}
	p.State, p.Merged, p.UpdatedAt = "closed", true, at
	p.ClosedAt, p.MergedAt = &at, &at
	p.MergeSHA, p.MergedHead, p.MergedBase = &merged, &head, &base
	p.Revision++
	if _, err := w.Del(store.Landing, itemKey(repo.ID, p.Number)); err != nil {
		return nil, nil, err
	}
	if err := writePull(w, old, p); err != nil {
		return nil, nil, err
	}
	var left, closed []ItemID
	for _, link := range p.Tickets {
		if link.Closes && link.Local != nil {
			left = append(left, *link.Local)
		}
	}
	for len(left) > 0 {
		remaining := left[:0]
		for _, id := range left {
			settled, changed, err := closeByMerge(w, id, at)
			if err != nil {
				return nil, nil, err
			}
			if changed {
				closed = append(closed, id)
			}
			if !settled {
				remaining = append(remaining, id)
			}
		}
		if len(remaining) == len(left) {
			break
		}
		left = remaining
	}
	return p, closed, nil
}

// closeByMerge closes a ticket unless something keeps it open. settled is
// whether nothing is left to close, changed whether this closed it.
func closeByMerge(w *store.Writer, id ItemID, at string) (settled, changed bool, err error) {
	var old Ticket
	found, err := w.Get(store.Tickets, itemKey(id.Repo, id.Number), &old)
	if err != nil || !found {
		return !found, false, err
	}
	open, err := hasOpenChildren(&w.Reader, id)
	if err != nil || open || old.Repair != nil {
		return false, false, err
	}
	t := old
	if changed, err = setState(&w.Reader, &t, "closed", nil, at); err != nil {
		return false, false, err
	}
	t.UpdatedAt = at
	t.Revision++
	return true, changed, writeTicket(w, &old, &t)
}

func (a *App) retireMergedHead(ctx context.Context, repo *Repo, p *Pull) error {
	if repo.IsProtected(p.Head) || p.MergedHead == nil {
		return nil
	}
	open, err := read(a.Store, func(r *store.Reader) ([][]byte, error) {
		return r.PrefixKeys(store.IxOpenPulls, idKey(repo.ID))
	})
	if err != nil {
		return err
	}
	for _, key := range open {
		parts, ok := store.DecodeKey(key, "sss")
		if !ok {
			return errInternal("bad open pull key")
		}
		if parts[1].Str == p.Head || parts[2].Str == p.Head {
			return nil
		}
	}
	dir, ref := a.Layout.RepoDir(repo.Path), "refs/heads/"+p.Head
	out, err := a.git.run(ctx, dir, "update-ref", "-d", ref, *p.MergedHead)
	if err != nil || out.ok() {
		return err
	}
	refs, err := a.git.allRefs(ctx, dir)
	if err == nil && refs[ref] == *p.MergedHead {
		return errInternal("Git could not delete the merged branch")
	}
	return err
}

func (a *App) recoverJournal(ctx context.Context) error {
	pending, err := read(a.Store, func(r *store.Reader) ([]journalEntry, error) {
		return store.PrefixAll[journalEntry](r, store.Journal, nil)
	})
	if err != nil {
		return err
	}
	for _, entry := range pending {
		repo, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, entry.Repo) })
		if err != nil {
			return err
		}
		refs, err := a.git.allRefs(ctx, a.Layout.RepoDir(repo.Path))
		if err != nil {
			return err
		}
		action := "discarded pending merge"
		if refs[entry.Ref] == entry.New {
			action = "completed pending merge"
			_, err = a.finishMerge(ctx, repo, entry)
		} else {
			err = a.clearJournal(entry.ID)
		}
		if err != nil {
			return err
		}
		slog.Info(action, "repo", repo.Path, "pull", entry.Op.Number)
	}
	return nil
}
