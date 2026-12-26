package branvil

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

const (
	scanOpen      = "open"
	scanDismissed = "dismissed"
	// scanExternal alerts were decided on by someone else. GuildBotics never
	// changes them again.
	scanExternal = "external"

	scanAwaitsAnalysis = "analysis"
	scanAwaitsAuthor   = "author"
	scanAwaitsReviewer = "reviewer"
	scanAwaitsOwner    = "owner"
	scanAwaitsHost     = "host"
	scanAwaitsFix      = "fix"
	scanAwaitsPeople   = "people"
	scanAwaitsNothing  = "nothing"

	// maxScanRounds is how often members try to agree before the owner is
	// asked, once.
	maxScanRounds = 3
	maxScanBases  = 5
	// scanRecheck is how often the default branch's analysis is compared with
	// the grounds, and scanStale how long they last without a comparison.
	scanRecheck = 24 * time.Hour
	scanStale   = 14 * 24 * time.Hour
)

// scanRecord is what GuildBotics knows of one alert of the upstream. An alert
// that was dismissed keeps its record, so that its grounds stay under watch
// although GitHub no longer lists it as open.
type scanRecord struct {
	Revision uint64 `json:"revision"`
	// Repository is the upstream's name; the number means nothing elsewhere.
	Repository string            `json:"repository"`
	Alert      codeScanningAlert `json:"alert"`
	State      string            `json:"state"`
	// Pull is where the alert is judged; 0 is the default branch.
	Pull uint64 `json:"pull"`
	// Head is the commit being judged or compared, analyzed since Since.
	Head     string        `json:"head_sha"`
	Since    string        `json:"since"`
	Dispatch *scanDispatch `json:"dispatch"`
	Evidence *scanEvidence `json:"evidence"`
	Problem  *string       `json:"problem"`
	// Judgements are the author's, the reviewer's blind one and the reviewer's
	// final one, all of Head.
	Judgements []scanJudgement `json:"judgements"`
	Rounds     int             `json:"rounds"`
	Requested  string          `json:"requested"`
	AskedAt    *string         `json:"asked_at"`
	// Intent is a change GitHub may or may not have received.
	Intent *scanIntent `json:"intent"`
	// Bases are the grounds under which the alert was dismissed.
	Bases       []scanBasis `json:"bases"`
	DismissedBy string      `json:"dismissed_by"`
	DismissedAt string      `json:"dismissed_at"`
	// Landed is that the default branch has the judged code.
	Landed bool `json:"landed"`
	// Changed is what of the grounds changed before the alert was reopened.
	Changed []string `json:"changed"`
	// Distrusted is that the default branch itself lost the grounds, so that
	// no pull request without the alert shows that they hold.
	Distrusted bool `json:"distrusted"`
	// Again is why the same head has to be judged anew, until the author has
	// been told.
	Again string `json:"again"`
	// Gone are heads, by pull request, whose analysis no longer reports it.
	Gone map[string]string `json:"gone"`
	// CheckedTip and CheckedAt are the last comparisons on the default branch:
	// of the code and of the analysis.
	CheckedTip string `json:"checked_tip"`
	CheckedAt  string `json:"checked_at"`
	Ticket     uint64 `json:"ticket"`
}

type scanIntent struct {
	State   string `json:"state"`
	Comment string `json:"comment"`
	// Updated is the alert's last change before this one.
	Updated string     `json:"updated"`
	Basis   *scanBasis `json:"basis"`
}

// awaits is who or what the alert waits for.
func (r *scanRecord) awaits() string {
	n := len(r.Judgements)
	switch {
	case r.State == scanExternal || r.Problem != nil && r.AskedAt == nil:
		return scanAwaitsPeople
	case r.Intent != nil:
		return scanAwaitsHost
	case r.State == scanDismissed || r.Evidence != nil && !r.Evidence.Reported:
		return scanAwaitsNothing
	case r.AskedAt != nil:
		return scanAwaitsOwner
	case r.Evidence == nil:
		return scanAwaitsAnalysis
	case n == 3:
		return scanAwaitsHost
	case n == 0:
		return scanAwaitsAuthor
	case r.Judgements[n-1].Opinion.OwnerDecision:
		return scanAwaitsHost
	case r.Judgements[n-1].Opinion.Verdict != scanFalsePositive:
		if n == 1 && r.Judgements[0].Opinion.Verdict == scanDefect {
			return scanAwaitsFix
		}
		return scanAwaitsHost
	}
	return scanAwaitsReviewer
}

// attach starts over on another commit.
func (r *scanRecord) attach(pull uint64, head string) {
	if r.Pull != pull {
		r.Rounds = 0
	}
	r.Pull, r.Head, r.Since = pull, head, now()
	r.Dispatch, r.Evidence, r.Problem, r.AskedAt = nil, nil, nil, nil
	r.Judgements, r.Requested, r.Again = []scanJudgement{}, "", ""
}

func scanKey(repo string, alert uint64) store.Key {
	return store.Key{}.S("code_scanning").S(repo).U(alert)
}

func (a *App) scanOf(repo *Repo, alert uint64) (*scanRecord, error) {
	entry, err := read(a.Store, func(r *store.Reader) (*landingRecord, error) {
		return getRecord[landingRecord](r, store.Landing, scanKey(repo.ID, alert))
	})
	if err != nil || entry == nil || repo.Upstream == nil || entry.Scan.Repository != repo.Upstream.Repository {
		return nil, err
	}
	return entry.Scan, nil
}

func (a *App) scansOf(repo *Repo) ([]*scanRecord, error) {
	entries, err := read(a.Store, func(r *store.Reader) ([]landingRecord, error) {
		return store.PrefixAll[landingRecord](r, store.Landing, store.Key{}.S("code_scanning").S(repo.ID))
	})
	var out []*scanRecord
	for _, entry := range entries {
		if repo.Upstream != nil && entry.Scan.Repository == repo.Upstream.Repository {
			out = append(out, entry.Scan)
		}
	}
	return out, err
}

var errScanMoved = errConflict("The code scanning alert changed meanwhile. Read it again.")

func putScan(w *store.Writer, repo *Repo, rec *scanRecord) error {
	key := scanKey(repo.ID, rec.Alert.Number)
	saved, err := getRecord[landingRecord](&w.Reader, store.Landing, key)
	if err != nil {
		return err
	}
	if saved != nil && saved.Scan.Repository == rec.Repository && saved.Scan.Revision != rec.Revision || saved == nil && rec.Revision != 0 {
		return errScanMoved
	}
	next := *rec
	next.Revision++
	return w.Put(store.Landing, key, landingRecord{Scan: &next,
		landingState: landingState{Repo: repo.ID, Conflicts: []string{}, RequiredJobs: []string{}, Told: []string{}}})
}

// saveScan writes rec unless someone else did since it was read.
func (a *App) saveScan(repo *Repo, rec *scanRecord) error {
	err := a.Store.Write(func(w *store.Writer) error { return putScan(w, repo, rec) })
	if err == nil {
		rec.Revision++
		if rec.Pull != 0 {
			a.Events.Publish("pull", repo.Path, strconv.FormatUint(rec.Pull, 10))
		}
	}
	return err
}

func (s *scanRun) drop(rec *scanRecord) error {
	err := s.Store.Write(func(w *store.Writer) error {
		_, err := w.Del(store.Landing, scanKey(s.repo.ID, rec.Alert.Number))
		return err
	})
	if err != nil {
		return err
	}
	if len(rec.Bases) > 0 && !s.setting.Daily {
		// Members work on this alert's own ticket.
		return nil
	}
	return s.closeScanTicket(rec.Ticket)
}

func (a *App) startScanRun(ctx context.Context, repo *Repo, setting *CodeScanningConfig) (*scanRun, error) {
	reader, err := a.upstreamUser(ctx, repo.Upstream.Reader.Member)
	if err != nil {
		return nil, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) { return store.PrefixAll[Pull](r, store.Pulls, idKey(repo.ID)) })
	if err != nil {
		return nil, err
	}
	s := &scanRun{App: a, repo: repo, setting: setting, reader: reader, main: tips[repo.DefaultBranch], tips: tips, pulls: map[uint64]*Pull{}}
	for i := range pulls {
		s.pulls[pulls[i].Number] = &pulls[i]
	}
	return s, nil
}

// published is the publication of an open pull request whose current head is
// on GitHub.
func (s *scanRun) published(number uint64) (*Pull, *publishedPull, error) {
	p := s.pulls[number]
	if p == nil || p.State != "open" {
		return nil, nil, nil
	}
	x, err := publication(p)
	if err != nil || x == nil || !x.matches(s.repo.Upstream) || x.Number == nil || x.State != "open" {
		return nil, nil, err
	}
	return p, x, nil
}

// advanceScans takes every alert of the repository one step further. The
// caller holds the repository's poll lock.
func (a *App) advanceScans(ctx context.Context, id string) error {
	each := func(op func(context.Context, *scanRun) error) error {
		return a.withUpstreamSetting(ctx, id, func(ctx context.Context, repo *Repo) error {
			setting := a.scanSetting(repo)
			if setting == nil || repo.Archived {
				return nil
			}
			s, err := a.startScanRun(ctx, repo, setting)
			if err != nil {
				return err
			}
			return op(ctx, s)
		})
	}
	var alerts []uint64
	err := each(func(ctx context.Context, s *scanRun) error {
		if err := s.discover(ctx); err != nil {
			return err
		}
		records, err := a.scansOf(s.repo)
		for _, rec := range records {
			alerts = append(alerts, rec.Alert.Number)
		}
		return err
	})
	for _, alert := range alerts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := each(func(ctx context.Context, s *scanRun) error {
			rec, err := a.scanOf(s.repo, alert)
			if err != nil || rec == nil {
				return err
			}
			return s.advance(ctx, rec)
		}); err != nil && !errors.Is(err, errScanMoved) {
			slog.Warn("code scanning alert", "alert", alert, "error", err)
		}
	}
	return err
}

// discover starts a record of every alert that blocks a published head. An
// alert of the default branch gets one when a member judges it.
func (s *scanRun) discover(ctx context.Context) error {
	if s.setting.Daily {
		return nil
	}
	for number := range s.pulls {
		p, x, err := s.published(number)
		if err != nil {
			return err
		}
		if p == nil || x.CodeScanning == nil || x.CodeScanning.Head != s.tips[p.Head] {
			continue
		}
		views := map[uint64]codeScanningAlert{}
		numbers := slices.Clone(x.CodeScanning.Numbers)
		for _, alert := range x.CodeScanning.described() {
			views[alert.Number] = *alert
			numbers = appendNew(numbers, alert.Number)
		}
		for _, alert := range numbers {
			view, described := views[alert]
			if slices.Contains(view.BlockedBy, scanReevaluation) {
				continue
			}
			rec, err := s.scanOf(s.repo, alert)
			if err != nil {
				return err
			}
			if rec != nil && rec.State == scanDismissed && rec.Intent == nil {
				host, err := s.alert(ctx, alert)
				if err != nil {
					return err
				}
				if host.State != scanOpen {
					continue
				}
				// GuildBotics did not reopen it: someone decided otherwise.
				rec.State = scanExternal
				if err = s.saveScan(s.repo, rec); err != nil {
					return err
				}
				continue
			}
			if rec != nil && rec.Pull == number {
				continue
			}
			if rec == nil {
				if !described {
					host, err := s.alert(ctx, alert)
					if err != nil {
						return err
					}
					view = host.view([]string{}, s.reader.token)
				}
				rec = &scanRecord{Repository: s.repo.Upstream.Repository, Alert: view, State: scanOpen, Judgements: []scanJudgement{},
					Bases: []scanBasis{}, Changed: []string{}, Gone: map[string]string{}}
			} else if other, _, err := s.published(rec.Pull); err != nil {
				return err
			} else if rec.State != scanOpen || other != nil && (rec.Evidence == nil || rec.Evidence.Reported) {
				continue
			}
			rec.attach(number, x.CodeScanning.Head)
			if err = s.saveScan(s.repo, rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *scanRun) advance(ctx context.Context, rec *scanRecord) error {
	if rec.Intent != nil {
		if err := s.conclude(ctx, rec, false); err != nil || rec.Intent == nil || rec.Intent.State != scanOpen {
			return err
		}
		return s.change(ctx, rec, rec.Intent, func(err error) error { return err })
	}
	switch {
	case rec.State == scanExternal:
		if s.setting.Daily && rec.Ticket != 0 {
			return s.release(rec)
		}
		return nil
	case s.setting.Daily:
		return s.advanceDefault(ctx, rec)
	case rec.State == scanDismissed:
		return s.follow(ctx, rec)
	}
	p, x, err := s.published(rec.Pull)
	if err != nil {
		return err
	}
	pull, head := rec.Pull, rec.Head
	if p == nil && rec.Pull != 0 {
		s.land(rec)
		rec.attach(0, s.main)
	}
	if rec.Pull == 0 && (!rec.Landed || len(rec.Bases) == 0) {
		return s.drop(rec)
	}
	if rec.Pull == 0 && rec.Ticket != 0 {
		for number := range s.pulls {
			if p, x, err = s.published(number); err != nil {
				return err
			}
			if p != nil && repairLinked(p, &Ticket{Repo: s.repo.ID, Number: rec.Ticket}) {
				rec.attach(number, deref(x.Pushed))
				break
			}
			p = nil
		}
	}
	if p != nil {
		if x.Stopped != nil || deref(x.Pushed) == "" || s.tips[p.Head] != *x.Pushed {
			return nil
		}
		if rec.Head != *x.Pushed {
			rec.attach(p.Number, *x.Pushed)
		}
	} else if rec.Head != s.main && (rec.Evidence != nil || rec.Problem != nil || elapsed(rec.Since, scanWait)) {
		rec.attach(0, s.main)
	}
	if rec.Pull != pull || rec.Head != head {
		if err = s.saveScan(s.repo, rec); err != nil {
			return err
		}
	}
	if p != nil {
		if len(rec.Bases) == 0 {
			// GitHub's verdict on this head decides whether the alert counts.
			scan := x.CodeScanning
			if scan == nil || scan.Head != rec.Head || scan.State == scanPending {
				return nil
			}
			if !scan.lists(rec.Alert.Number) {
				if scan.State == scanUnknown {
					return nil
				}
				return s.drop(rec)
			}
		}
	}
	if rec.Evidence == nil && rec.Problem == nil {
		// Whether earlier judgements still count depends on the head's tests, so
		// nobody is asked before they ended.
		for i := range rec.Bases {
			_, err := s.testedAt(ctx, rec.Head, rec.Bases[i].Judgements)
			if delay := (*scanDelay)(nil); errors.As(err, &delay) && !elapsed(rec.Since, scanWait) {
				return nil
			}
		}
		if ready, err := s.examine(ctx, rec, rec.Pull); err != nil || !ready {
			return err
		}
		if rec.Evidence != nil && !rec.Evidence.Reported && len(rec.Bases) == 0 {
			rec.Problem = ptr("No complete analysis of the head reports the alert.")
		}
		if err = s.saveScan(s.repo, rec); err != nil {
			return err
		}
	}
	if len(rec.Bases) > 0 {
		if done, err := s.restore(ctx, rec); err != nil || done {
			return err
		}
		if p == nil {
			return s.ticket(rec)
		}
	}
	if p != nil && rec.Again != "" && (rec.Problem != nil || rec.Evidence.Reported) {
		why := strings.TrimSpace(rec.Again + "\n\n" + deref(rec.Problem))
		rec.Again = ""
		return s.tell(rec, p, "integrations.branvil.api.code_scanning_disputed", false, "why", repairText(why))
	}
	if p == nil || rec.Problem != nil || !rec.Evidence.Reported {
		return nil
	}
	return s.settle(ctx, rec, p)
}

// examine gathers the evidence of rec.Head, or the reason why it cannot be
// had. It is not ready while the evidence may still come.
func (s *scanRun) examine(ctx context.Context, rec *scanRecord, pull uint64) (bool, error) {
	var err error
	if scanCriteria(rec.Alert.Rule) == nil {
		err = &scanProblem{fmt.Sprintf("There are no criteria for the rule %s.", rec.Alert.Rule)}
	} else {
		dispatch := rec.Dispatch
		rec.Evidence, err = s.gather(ctx, rec, pull)
		if rec.Dispatch != dispatch {
			return false, s.saveScan(s.repo, rec)
		}
	}
	if err == nil {
		return true, nil
	}
	rec.Evidence = nil
	why := err.Error()
	switch err.(type) {
	case *scanProblem:
	case *scanDelay:
		if !elapsed(rec.Since, scanWait) {
			return false, nil
		}
	default:
		if !elapsed(rec.Since, scanWait) {
			return false, err
		}
		why = upstreamErrorMessage(err)
	}
	rec.Problem = &why
	return true, nil
}

// broken lists what changed of the grounds in the code of tree. The alert
// stays dismissed while any of its accepted grounds hold as a whole.
func (s *scanRun) broken(ctx context.Context, rec *scanRecord, tree string) (changed []string, err error) {
	src := s.scanSource(s.repo, tree)
	for i := range rec.Bases {
		if changed, err = rec.Bases[i].broken(ctx, src); err != nil || len(changed) == 0 {
			return nil, err
		}
	}
	return changed, nil
}

// restore dismisses a reopened alert again when the grounds hold after all:
// the change was taken back, or no longer has the alert. Earlier judgements
// need the same support as new ones; without it the alert is judged again.
func (s *scanRun) restore(ctx context.Context, rec *scanRecord) (bool, error) {
	if rec.Evidence == nil {
		return false, nil
	}
	if !rec.Evidence.Reported {
		if rec.Pull == 0 {
			// GitHub closes the alert itself.
			return true, s.drop(rec)
		}
		key := strconv.FormatUint(rec.Pull, 10)
		if rec.Gone[key] != rec.Head {
			rec.Gone[key] = rec.Head
			if err := s.saveScan(s.repo, rec); err != nil {
				return true, err
			}
		}
		b := &rec.Bases[len(rec.Bases)-1]
		if rec.Distrusted || len(b.outdated(rec.Evidence)) > 0 {
			// The alert is settled where this lands, not before.
			return true, nil
		}
		// The head does not have the alert: the default branch does.
		jobs, err := s.supported(ctx, s.main, b)
		if err != nil {
			if _, ok := errors.AsType[*scanProblem](err); ok {
				return true, nil
			}
			if _, ok := errors.AsType[*scanDelay](err); ok {
				return true, nil
			}
			return true, err
		}
		b.Jobs = jobs
		return true, s.dismiss(ctx, rec, b)
	}
	if rec.Pull == 0 && rec.Head != s.main && !s.setting.Daily {
		// The next pass compares the newer tip.
		return true, nil
	}
	if len(rec.Judgements) > 0 || rec.Rounds > 0 || rec.AskedAt != nil {
		// The members judge it anew: earlier judgements no longer decide.
		return false, nil
	}
	src := s.scanSource(s.repo, rec.Evidence.Tree)
	var unsupported []string
	for i := range rec.Bases {
		b := &rec.Bases[i]
		if len(b.outdated(rec.Evidence)) > 0 {
			continue
		}
		if changed, err := b.broken(ctx, src); err != nil {
			return true, err
		} else if len(changed) > 0 {
			continue
		}
		jobs, err := s.supported(ctx, rec.Head, b)
		switch e := err.(type) {
		case nil:
			b.Jobs = jobs
			return true, s.dismiss(ctx, rec, b)
		case *scanDelay:
			if !elapsed(rec.Since, scanWait) {
				return true, nil
			}
			unsupported = appendNew(unsupported, e.why)
		case *scanProblem:
			unsupported = appendNew(unsupported, e.why)
		default:
			return true, err
		}
	}
	if len(unsupported) == 0 {
		return false, nil
	}
	// The code has the grounds again: only this keeps the alert open. It is
	// told once for each head.
	if unsupported = append(unsupported, "head "+rec.Head); slices.Equal(rec.Changed, unsupported) {
		return false, nil
	}
	rec.Changed = unsupported
	if p := s.pulls[rec.Pull]; p != nil {
		return true, s.tell(rec, p, "integrations.branvil.api.code_scanning_disputed", false, "why", scanList(unsupported))
	}
	return false, s.saveScan(s.repo, rec)
}

// settle acts on the judgements given so far.
func (s *scanRun) settle(ctx context.Context, rec *scanRecord, p *Pull) error {
	n := len(rec.Judgements)
	if n == 0 || rec.AskedAt != nil {
		return nil
	}
	last := rec.Judgements[n-1]
	switch {
	case last.Opinion.OwnerDecision:
		return s.askOwner(rec, p, last.Opinion.Reason)
	case last.Opinion.Verdict == scanDefect && n == 1:
		// The author's next head has the fix.
		return nil
	case last.Opinion.Verdict != scanFalsePositive:
		return s.dispute(rec, p, fmt.Sprintf("%s (%s): %s", last.By, last.Opinion.Verdict, last.Opinion.Reason))
	}
	if n < 3 {
		if _, err := s.tested(ctx, rec.Head, rec.Judgements); err != nil {
			return s.doubt(rec, p, err)
		}
		if p == nil {
			return s.callReviewer(rec)
		}
		return s.requestReviewer(rec, p)
	}
	b, err := s.basis(ctx, rec)
	if err != nil {
		return err
	}
	b.At = now()
	if b.Jobs, err = s.supported(ctx, rec.Head, b); err != nil {
		return s.doubt(rec, p, err)
	}
	return s.dismiss(ctx, rec, b)
}

// doubt waits for evidence that is still coming, and disputes the judgement
// when it does not support it.
func (s *scanRun) doubt(rec *scanRecord, p *Pull, err error) error {
	switch e := err.(type) {
	case *scanDelay:
		return nil
	case *scanProblem:
		return s.dispute(rec, p, e.why)
	}
	return err
}

func (s *scanRun) language() (string, error) {
	lang, err := s.Layout.ownerLanguage()
	return base.Language(lang.Language), err
}

// tell comments on the pull request, or without one on the ticket of the
// default branch's alerts, and records it at once. A comment with meta calls
// only whom it mentions; any other calls the author.
func (s *scanRun) tell(rec *scanRecord, p *Pull, key string, asks bool, pairs ...string) error {
	language, err := s.language()
	if err != nil {
		return err
	}
	pairs = append(pairs, "alert", rec.Alert.row(), "head", rec.Head, "number", fmt.Sprint(rec.Alert.Number))
	body := base.T(language, key, pairs...)
	meta := scanNotice()
	if !asks {
		meta = nil
	}
	err = s.Store.Write(func(w *store.Writer) error {
		target := Target{}
		if p == nil {
			t, err := s.openScanTicket(&w.Reader, rec)
			if err != nil {
				return err
			}
			if t != nil {
				rec.Ticket = t.Number
			} else if err = s.newScanTicket(w, rec, rec.Requested, "integrations.branvil.api.code_scanning_judge_ticket_title", "integrations.branvil.api.code_scanning_judge_ticket_body"); err != nil {
				return err
			}
			target = rec.venue(s.repo)
		} else {
			target = pullTarget(p)
		}
		if err := putScan(w, s.repo, rec); err != nil {
			return err
		}
		c, err := insertComment(w, target, "branvil", body, meta)
		if err != nil {
			return err
		}
		if p == nil {
			return nil
		}
		return touchPull(w, s.repo, p.Number, "", false, c.CreatedAt)
	})
	if err == nil && p == nil {
		rec.Revision++
		s.publishRepairChanges(s.repo, rec.Ticket)
	} else if err == nil {
		rec.Revision++
		s.Events.Publish("pull", s.repo.Path, strconv.FormatUint(p.Number, 10))
	}
	return err
}

// dispute gives the alert back to the author, and to the owner when members
// did not agree after several rounds.
func (s *scanRun) dispute(rec *scanRecord, p *Pull, why string) error {
	if rec.Rounds++; rec.Rounds >= maxScanRounds {
		return s.askOwner(rec, p, why)
	}
	rec.Judgements, rec.Requested = []scanJudgement{}, ""
	if p == nil {
		// The next daily run reads it.
		rec.Again = why
		return s.saveScan(s.repo, rec)
	}
	return s.tell(rec, p, "integrations.branvil.api.code_scanning_disputed", false, "why", repairText(why))
}

// askOwner asks the owner once. The judgements stay, as material.
func (s *scanRun) askOwner(rec *scanRecord, p *Pull, why string) error {
	owner, err := s.OwnerName()
	if err != nil {
		return err
	}
	rec.AskedAt = ptr(now())
	var material []string
	for _, judgement := range rec.Judgements {
		material = append(material, fmt.Sprintf("- %s: %s — %s", repairText(judgement.By), judgement.Opinion.Verdict, repairText(judgement.Opinion.Reason)))
	}
	return s.tell(rec, p, "integrations.branvil.api.code_scanning_owner", true, "owner", owner, "why", repairText(why), "judgements", strings.Join(material, "\n"))
}

// requestReviewer asks a member other than the author for a judgement, by the
// review request that calls members to a pull request.
func (s *scanRun) requestReviewer(rec *scanRecord, p *Pull) error {
	asked := func(name string) bool { return slices.ContainsFunc(p.Reviewers, sameName(name)) }
	if rec.Requested != "" {
		if asked(rec.Requested) {
			return nil
		}
		// The review ended without the judgement.
		if rec.Rounds++; rec.Rounds >= maxScanRounds {
			return s.askOwner(rec, p, "No reviewer judged the alert.")
		}
	}
	able, err := s.reviewers(p.Author)
	if err != nil {
		return err
	}
	reviewed := func(name string) bool { return slices.ContainsFunc(p.ReviewedBy, sameName(name)) }
	var name string
	for _, prefer := range []func(string) bool{asked, reviewed, func(string) bool { return true }} {
		if i := slices.IndexFunc(able, prefer); i >= 0 && name == "" {
			name = able[i]
		}
	}
	if len(rec.Judgements) == 2 {
		name = rec.Judgements[1].By
	}
	if name == "" {
		return s.askOwner(rec, p, "No other active member can review the judgement.")
	}
	rec.Requested = name
	err = s.Store.Write(func(w *store.Writer) error {
		old, err := changeablePull(w, s.repo, p.Number)
		if err != nil {
			return err
		}
		if err = putScan(w, s.repo, rec); err != nil || slices.ContainsFunc(old.Reviewers, sameName(name)) {
			return err
		}
		next := clonePull(old)
		next.Reviewers = append(next.Reviewers, name)
		next.Revision++
		next.UpdatedAt = now()
		return writePull(w, old, next)
	})
	if err == nil {
		rec.Revision++
		s.Events.Publish("pull", s.repo.Path, strconv.FormatUint(p.Number, 10))
	}
	return err
}

// reviewers are the active members other than author, by name.
func (s *scanRun) reviewers(author string) ([]string, error) {
	var active []string
	if s.Config.ActiveAgents != nil {
		roster, err := s.Config.ActiveAgents()
		if err != nil {
			return nil, errUnavailable("Cannot read the active members.")
		}
		var names [][2]string
		for id, name := range roster {
			names, active = append(names, [2]string{id, name}), append(active, id)
		}
		if err = s.EnsureAgents(names); err != nil {
			return nil, err
		}
	}
	members, err := read(s.Store, func(r *store.Reader) ([]Member, error) { return store.PrefixAll[Member](r, store.Members, nil) })
	if err != nil {
		return nil, err
	}
	var able []string
	for _, m := range members {
		if m.Kind == MemberAgent && fold(m.Name) != fold(author) && (s.Config.ActiveAgents == nil || slices.ContainsFunc(active, sameName(m.Name))) {
			able = append(able, m.Name)
		}
	}
	slices.Sort(able)
	return able, nil
}

// ours is whether the alert is still as GuildBotics dismissed it.
func (r *scanRecord) ours(alert *githubScanAlert) bool {
	return alert.State == scanDismissed && alert.DismissedAt == r.DismissedAt && alert.DismissedBy.Login == r.DismissedBy
}

// dismiss closes the alert on GitHub as a false positive, on the grounds b.
func (s *scanRun) dismiss(ctx context.Context, rec *scanRecord, b *scanBasis) error {
	fail := func(err error) error {
		err = unready(err)
		var problem *scanProblem
		p := s.pulls[rec.Pull]
		asks := (p != nil || s.setting.Daily) && rec.AskedAt == nil
		if errors.As(err, &problem) && asks {
			return s.askOwner(rec, p, problem.why)
		}
		var delay *scanDelay
		if errors.As(err, &delay) {
			since := rec.Since
			if n := len(rec.Judgements); n > 0 {
				since = rec.Judgements[n-1].At
			}
			if asks && elapsed(since, scanWait) {
				return s.askOwner(rec, p, delay.why)
			}
			return nil
		}
		return err
	}
	if rec.AskedAt != nil {
		return nil
	}
	// The same head may have been analyzed again since it was judged.
	dispatch := rec.Dispatch
	fresh, err := s.gather(ctx, rec, rec.Pull)
	if raised := rec.Dispatch; raised != dispatch {
		return s.restart(rec, raised, err.Error())
	}
	if err != nil {
		return fail(err)
	}
	alert, err := s.alert(ctx, rec.Alert.Number)
	if err != nil {
		return fail(err)
	}
	if alert.State == "fixed" {
		return nil
	}
	if alert.State != scanOpen {
		rec.State = scanExternal
		return s.saveScan(s.repo, rec)
	}
	if alert.UpdatedAt != rec.Evidence.Updated {
		// Someone may have dismissed it and opened it again meanwhile. Only
		// the owner can tell the members to go on.
		if p := s.pulls[rec.Pull]; (p != nil || s.setting.Daily) && fresh.Reported {
			rec.Evidence = fresh
			return s.askOwner(rec, p, "The alert was changed on GitHub while it was judged.")
		}
		rec.State = scanExternal
		return s.saveScan(s.repo, rec)
	}
	changed := b.outdated(fresh)
	if rule := alert.definition(); rule != fresh.Rule {
		changed = append(changed, rule)
	}
	if fresh.Reported != rec.Evidence.Reported || len(changed) > 0 {
		return s.restart(rec, rec.Dispatch, "The analysis of the head changed since it was judged:\n"+scanList(changed))
	}
	if _, x, err := s.published(rec.Pull); err != nil {
		return err
	} else if x != nil {
		var host githubPull
		if err = s.upstream.github.get(ctx, s.reader, fmt.Sprintf("%s/pulls/%d", s.root(), *x.Number), &host); err != nil {
			return fail(err)
		}
		if host.state() != "open" || host.Head.SHA != rec.Head {
			return nil
		}
	}
	if err = s.elsewhere(ctx, rec, b); err != nil {
		return fail(err)
	}
	return s.change(ctx, rec, &scanIntent{State: scanDismissed, Updated: alert.UpdatedAt, Basis: b,
		Comment: fmt.Sprintf("GuildBotics verified this as a false positive at %.12s (record %d-%d).", b.Head, rec.Alert.Number, rec.Revision)}, fail)
}

// restart discards the evidence and the judgements of the same head. The author
// is told once the new evidence is there.
func (s *scanRun) restart(rec *scanRecord, dispatch *scanDispatch, why string) error {
	rec.attach(rec.Pull, rec.Head)
	rec.Dispatch, rec.Again = dispatch, why
	return s.saveScan(s.repo, rec)
}

// elsewhere checks the other branches and pull requests that have the alert:
// GitHub dismisses it for all of them.
func (s *scanRun) elsewhere(ctx context.Context, rec *scanRecord, b *scanBasis) error {
	instances, err := githubPages[struct{ Ref, State string }](ctx, s.upstream.github, s.reader, fmt.Sprintf("%s/code-scanning/alerts/%d/instances?", s.root(), rec.Alert.Number), "")
	if err != nil {
		return err
	}
	accepted := &scanRecord{Bases: append(slices.Clone(rec.Bases), *b)}
	seen := map[string]bool{}
	for _, at := range instances {
		if at.State == "fixed" || seen[at.Ref] {
			continue
		}
		seen[at.Ref] = true
		tree, err := s.treeOf(ctx, rec, at.Ref)
		if err != nil {
			return err
		}
		if tree == "" {
			continue
		}
		changed, err := s.broken(ctx, accepted, tree)
		if err != nil {
			return err
		}
		if len(changed) > 0 {
			return &scanProblem{fmt.Sprintf("%s has the alert too, but not on these grounds: %s", at.Ref, strings.Join(changed, ", "))}
		}
	}
	return nil
}

// treeOf is the code of a ref that has the alert, "" when the ref does not
// matter: it is the judged one, closed, or deleted.
func (s *scanRun) treeOf(ctx context.Context, rec *scanRecord, ref string) (string, error) {
	unknown := &scanProblem{ref + " has the alert too, but its code is not known here."}
	judged := s.pulls[rec.Pull]
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		if judged != nil && judged.Head == branch {
			return "", nil
		}
		theirs, err := s.upstream.github.branchTip(ctx, s.reader, s.repo.Upstream.Repository, branch)
		if err == nil && theirs != "" && theirs != s.tips[branch] {
			err = unknown
			if s.setting.Daily && branch == s.repo.DefaultBranch {
				// It moved since this pass began.
				err = errScanMoved
			}
		}
		return theirs, err
	}
	raw, _, _ := strings.Cut(strings.TrimPrefix(ref, "refs/pull/"), "/")
	number := githubNumber(raw)
	if number == 0 {
		return "", unknown
	}
	for _, p := range s.pulls {
		x, err := publication(p)
		if err != nil {
			return "", err
		}
		if x == nil || !x.matches(s.repo.Upstream) || x.Number == nil || *x.Number != number {
			continue
		}
		if p.Number == rec.Pull || p.State != "open" || rec.Gone[strconv.FormatUint(p.Number, 10)] == s.tips[p.Head] {
			return "", nil
		}
		tree, _, err := s.git.mergeTree(ctx, s.Layout.RepoDir(s.repo.Path), s.main, s.tips[p.Head], false)
		return tree, err
	}
	var host githubPull
	if err := s.upstream.github.get(ctx, s.reader, fmt.Sprintf("%s/pulls/%d", s.root(), number), &host); err != nil {
		return "", err
	}
	if host.state() == "open" {
		return "", unknown
	}
	return "", nil
}

// change writes the intent before it asks GitHub, so that a lost answer is
// resolved from what GitHub shows, and checks the result afterwards.
func (s *scanRun) change(ctx context.Context, rec *scanRecord, intent *scanIntent, fail func(error) error) error {
	who, err := s.upstreamUser(ctx, s.setting.Account)
	if err != nil {
		return fail(err)
	}
	rec.Intent = intent
	if err = s.saveScan(s.repo, rec); err != nil {
		return err
	}
	input := map[string]string{"state": intent.State}
	if intent.State == scanDismissed {
		input["dismissed_reason"], input["dismissed_comment"] = "false positive", intent.Comment
	}
	var answer githubScanAlert
	err = s.upstream.github.send(ctx, http.MethodPatch, who, fmt.Sprintf("%s/code-scanning/alerts/%d", s.root(), rec.Alert.Number), input, &answer)
	if e, ok := err.(*githubError); ok && e.status >= 400 && e.status < 500 {
		// GitHub refused it; nothing changed. An alert that must not stay
		// dismissed is asked for again on the next pass.
		if intent.State == scanDismissed {
			rec.Intent = nil
			if saved := s.saveScan(s.repo, rec); saved != nil {
				return saved
			}
		}
		return fail(err)
	}
	if err == nil && answer.State != intent.State {
		err = &githubError{0, "GitHub did not change the alert."}
	}
	if done := s.conclude(ctx, rec, err == nil); done != nil {
		return done
	}
	return err
}

// overtaken lists what changed while GitHub dismissed the alert, for which it
// has no conditional update: the rule, the head, or where else the alert is.
// The head is the one to judge now.
func (s *scanRun) overtaken(ctx context.Context, rec *scanRecord, alert *githubScanAlert, b *scanBasis) (head string, changed []string, err error) {
	head = rec.Head
	if rule := alert.definition(); rule != b.Rule {
		changed = append(changed, rule)
	}
	if _, x, err := s.published(rec.Pull); err != nil {
		return "", nil, err
	} else if x != nil {
		var host githubPull
		if err = s.upstream.github.get(ctx, s.reader, fmt.Sprintf("%s/pulls/%d", s.root(), *x.Number), &host); err != nil {
			return "", nil, err
		}
		if host.state() == "open" && host.Head.SHA != head {
			head = host.Head.SHA
			changed = append(changed, "head "+head)
		}
	}
	if err = s.elsewhere(ctx, rec, b); err != nil {
		var problem *scanProblem
		if !errors.As(unready(err), &problem) {
			return "", nil, err
		}
		changed = append(changed, problem.why)
	}
	return head, changed, nil
}

// conclude compares the intended change with what GitHub shows. Whatever
// GuildBotics did not do itself is someone else's decision, and stays. The
// intent stays until the change is known to have been made or overruled.
func (s *scanRun) conclude(ctx context.Context, rec *scanRecord, accepted bool) error {
	alert, err := s.alert(ctx, rec.Alert.Number)
	if err != nil {
		return err
	}
	intent, resolved := rec.Intent, uint64(0)
	switch {
	case accepted && alert.State != intent.State && alert.UpdatedAt == intent.Updated:
		// GitHub took the change but still shows the state before it.
		return nil
	case intent.State == scanOpen && alert.State == scanOpen:
		rec.State, rec.CheckedAt = scanOpen, ""
	case intent.State == scanOpen && rec.ours(alert):
		// It is asked for again on the next pass.
		return nil
	case intent.State == scanDismissed && alert.State == scanDismissed && alert.DismissedComment == intent.Comment && alert.DismissedReason == "false positive":
		head, changed, err := s.overtaken(ctx, rec, alert, intent.Basis)
		if err != nil {
			return err
		}
		rec.State, rec.DismissedBy, rec.DismissedAt = scanDismissed, alert.DismissedBy.Login, alert.DismissedAt
		if !slices.ContainsFunc(rec.Bases, func(b scanBasis) bool { return b.At == intent.Basis.At }) {
			rec.Bases = append(rec.Bases, *intent.Basis)
			rec.Bases = rec.Bases[max(0, len(rec.Bases)-maxScanBases):]
		}
		if len(changed) > 0 {
			rec.attach(rec.Pull, head)
			rec.Changed = changed
			return s.change(ctx, rec, &scanIntent{State: scanOpen, Updated: alert.UpdatedAt}, func(err error) error { return err })
		}
		ticket := rec.Ticket
		if rec.Pull == 0 && !s.setting.Daily {
			resolved = ticket
		}
		rec.attach(rec.Pull, "")
		rec.Distrusted = false
		rec.Rounds, rec.Changed, rec.CheckedTip, rec.CheckedAt, rec.Ticket = 0, []string{}, "", now(), 0
		if s.setting.Daily {
			rec.Intent = nil
			rec.Ticket = ticket
			return s.release(rec)
		}
	case intent.State == scanDismissed && alert.State == scanOpen && alert.UpdatedAt == intent.Updated:
		// GitHub never applied it; it is decided again from the start.
	default:
		rec.State = scanExternal
	}
	rec.Intent = nil
	if err = s.saveScan(s.repo, rec); err != nil || resolved == 0 {
		return err
	}
	language, err := s.language()
	if err != nil {
		return err
	}
	return s.Store.Write(func(w *store.Writer) error {
		_, err := insertComment(w, Target{Kind: "ticket", Repo: s.repo.ID, Number: resolved}, "branvil",
			base.T(language, "integrations.branvil.api.code_scanning_restored", "alert", rec.Alert.row()), nil)
		return err
	})
}

// reopen opens a dismissed alert again, to be judged on pull (0: the default
// branch), because its grounds changed.
func (s *scanRun) reopen(ctx context.Context, rec *scanRecord, pull uint64, head string, changed []string) error {
	alert, err := s.alert(ctx, rec.Alert.Number)
	if err != nil {
		return err
	}
	if alert.State == "fixed" {
		return nil
	}
	if !rec.ours(alert) {
		rec.State = scanExternal
		return s.saveScan(s.repo, rec)
	}
	rec.attach(pull, head)
	rec.Changed = changed
	return s.change(ctx, rec, &scanIntent{State: scanOpen, Updated: alert.UpdatedAt}, func(err error) error { return err })
}

// follow keeps the grounds of a dismissed alert under watch on the default
// branch. Pull requests are watched as they are polled (recheckScans).
func (s *scanRun) follow(ctx context.Context, rec *scanRecord) error {
	if open := s.land(rec); !rec.Landed {
		if open {
			return nil
		}
		// The judged code never landed. The same code may come back in
		// another pull request, which has to be judged by itself.
		return s.distrust(ctx, rec, "The pull request was closed.")
	}
	if rec.CheckedTip != s.main {
		changed, err := s.broken(ctx, rec, s.main)
		if err != nil {
			return err
		}
		if len(changed) > 0 {
			return s.distrust(ctx, rec, changed...)
		}
		rec.CheckedTip = s.main
		if err = s.saveScan(s.repo, rec); err != nil {
			return err
		}
	}
	if elapsed(rec.CheckedAt, scanStale) {
		return s.distrust(ctx, rec, "The analysis of the default branch could not be compared for 14 days.")
	}
	if rec.Head == "" {
		if !elapsed(rec.CheckedAt, scanRecheck) {
			return nil
		}
		head := s.main
		if s.setting.Daily {
			var err error
			if head, _, err = s.analyzed(ctx, ""); err != nil || head == "" {
				return err
			}
		}
		rec.attach(rec.Pull, head)
		if err := s.saveScan(s.repo, rec); err != nil {
			return err
		}
	}
	if ready, err := s.examine(ctx, rec, 0); err != nil || !ready {
		return err
	}
	evidence, problem := rec.Evidence, rec.Problem
	rec.attach(rec.Pull, "")
	if problem != nil || !evidence.Reported {
		// Nothing was compared: neither is a sign that the grounds hold.
		slog.Warn("code scanning recheck", "alert", rec.Alert.Number, "problem", deref(problem))
		return s.saveScan(s.repo, rec)
	}
	var changed []string
	for i := range rec.Bases {
		if changed = rec.Bases[i].outdated(evidence); len(changed) == 0 {
			rec.CheckedAt = now()
			return s.saveScan(s.repo, rec)
		}
	}
	return s.distrust(ctx, rec, changed...)
}

// land notes that the default branch has the judged code. It returns whether
// a pull request that was judged is still open.
func (s *scanRun) land(rec *scanRecord) (open bool) {
	numbers := []uint64{rec.Pull}
	for _, b := range rec.Bases {
		numbers = append(numbers, b.Pull)
	}
	for _, number := range numbers {
		if p := s.pulls[number]; p != nil {
			rec.Landed = rec.Landed || p.Merged
			open = open || p.State == "open"
		}
	}
	return open
}

// distrust reopens an alert whose grounds the default branch no longer has.
// When GitHub refuses it, a member has to know all the same.
func (s *scanRun) distrust(ctx context.Context, rec *scanRecord, changed ...string) error {
	rec.Distrusted = true
	err := s.reopen(ctx, rec, 0, s.main, changed)
	var problem *scanProblem
	if err == nil || !errors.As(unready(err), &problem) || !rec.Landed {
		return err
	}
	rec.Problem = &problem.why
	return s.ticket(rec)
}

// ticket hands a reopened alert of the default branch to a member, whose
// linked pull request then judges it.
func (s *scanRun) ticket(rec *scanRecord) error {
	if rec.Ticket != 0 {
		return nil
	}
	if s.setting.Daily {
		return s.askOwner(rec, nil, deref(rec.Problem))
	}
	err := s.Store.Write(func(w *store.Writer) error {
		if err := s.newScanTicket(w, rec, "", "integrations.branvil.api.code_scanning_ticket_title", "integrations.branvil.api.code_scanning_ticket_body"); err != nil {
			return err
		}
		return putScan(w, s.repo, rec)
	})
	if err == nil {
		rec.Revision++
		s.publishRepairChanges(s.repo, rec.Ticket)
	}
	return err
}

// newScanTicket opens a ticket about rec with the texts of title and body, for assignee
// or else the member who answers for the repository.
func (s *scanRun) newScanTicket(w *store.Writer, rec *scanRecord, assignee, title, body string) error {
	language, err := s.language()
	if err != nil {
		return err
	}
	var active []string
	if s.Config.ActiveAgents != nil {
		roster, err := s.Config.ActiveAgents()
		if err != nil {
			return errUnavailable("Cannot read the active members.")
		}
		active = []string{}
		for id := range roster {
			active = append(active, id)
		}
	}
	text := func(key string) string {
		return base.T(language, key, "alert", rec.Alert.row(), "number", fmt.Sprint(rec.Alert.Number),
			"head", rec.Head, "changed", scanList(rec.Changed), "problem", deref(rec.Problem), "repo", s.repo.Path)
	}
	if assignee == "" {
		responder, err := s.responderFor(&w.Reader, s.repo, active)
		if err != nil {
			return err
		}
		if assignee = responder.Member; assignee == "" {
			return errUnavailable("No active agent is available for the alert.")
		}
	}
	if rec.Ticket, err = w.Next("ticket:" + s.repo.ID); err != nil {
		return err
	}
	rank, err := rankIn(&w.Reader, s.repo.Workspace, ItemID{s.repo.ID, rec.Ticket}, "ready", nil, nil)
	if err != nil {
		return err
	}
	at := now()
	return writeTicket(w, nil, &Ticket{Repo: s.repo.ID, Workspace: s.repo.Workspace, Number: rec.Ticket, Title: text(title), Body: text(body),
		Mentions: []string{}, Author: "branvil", State: "open", Assignee: &Assignee{assignee, at}, Lane: "ready", Rank: rank,
		Labels: []string{}, BlockedBy: []ItemID{}, CreatedAt: at, UpdatedAt: at, Revision: 1})
}

// recheckScans compares the grounds of the dismissed alerts with the code the
// published head would land, and keeps it from landing on changed grounds. It
// belongs to the reading of the head, before its result is stored.
func (a *App) recheckScans(ctx context.Context, repo *Repo, p *Pull, x *publishedPull) error {
	setting := a.scanSetting(repo)
	if scan := x.CodeScanning; scan != nil {
		scan.withdraw()
	}
	if setting == nil || setting.Daily || x.State != "open" || x.Pushed == nil || !x.matches(repo.Upstream) {
		return nil
	}
	records, err := a.scansOf(repo)
	if err != nil || !slices.ContainsFunc(records, func(rec *scanRecord) bool { return len(rec.Bases) > 0 || rec.Intent != nil }) {
		return err
	}
	// Until the comparison is done, the head must not land.
	mergeable := x.MergeableHead
	x.MergeableHead = nil
	s, err := a.startScanRun(ctx, repo, setting)
	if err != nil {
		return err
	}
	head := *x.Pushed
	tree, _, err := s.git.mergeTree(ctx, s.Layout.RepoDir(repo.Path), s.main, head, false)
	if err != nil || tree == "" {
		return err
	}
	clear := true
	for _, rec := range records {
		if rec.Intent != nil && rec.Pull == p.Number {
			// Whether the alert is dismissed, and may stay so, is not known yet.
			clear = false
			if rec.Intent.State == scanOpen && x.CodeScanning != nil && x.CodeScanning.Head == head {
				x.CodeScanning.reevaluate(rec.Alert, rec.Changed)
			}
			continue
		}
		if len(rec.Bases) == 0 || rec.State == scanExternal || rec.Gone[strconv.FormatUint(p.Number, 10)] == head {
			continue
		}
		mine := rec.Pull == p.Number
		changed := rec.Changed
		if rec.State == scanDismissed || !mine {
			if changed, err = s.broken(ctx, rec, tree); err != nil {
				return err
			}
			if len(changed) == 0 {
				continue
			}
			if !mine {
				if theirs, err := s.inherited(ctx, rec, tree); err != nil {
					return err
				} else if theirs {
					continue
				}
			}
			if rec.State == scanDismissed {
				if err = s.reopen(ctx, rec, p.Number, head, changed); err != nil {
					slog.Warn("reopening a code scanning alert", "alert", rec.Alert.Number, "error", err)
				}
				if rec.State == scanExternal {
					continue
				}
			}
		}
		clear = false
		if x.CodeScanning != nil && x.CodeScanning.Head == head {
			x.CodeScanning.reevaluate(rec.Alert, changed)
		}
	}
	if clear {
		x.MergeableHead = mergeable
	}
	return nil
}

// inherited is whether changed grounds are not the doing of the head that
// would land as tree: the default branch changed them, or, before the judged
// code landed, the head does not have it.
func (s *scanRun) inherited(ctx context.Context, rec *scanRecord, tree string) (bool, error) {
	if rec.Landed {
		changed, err := s.broken(ctx, rec, s.main)
		return len(changed) > 0, err
	}
	sink := rec.Bases[len(rec.Bases)-1].Sink
	here, err := s.scanSource(s.repo, tree).fingerprint(ctx, sink)
	if err != nil {
		return false, err
	}
	before, err := s.scanSource(s.repo, s.main).fingerprint(ctx, sink)
	return here == "" || here == before, err
}

const scanReevaluation = "reevaluation"

// withdraw takes back what reevaluate added to a verdict that is kept.
func (s *codeScanning) withdraw() {
	ours := func(alert codeScanningAlert) bool { return slices.Contains(alert.BlockedBy, scanReevaluation) }
	for _, alert := range s.Alerts {
		if ours(alert) {
			s.Numbers = slices.DeleteFunc(s.Numbers, func(n uint64) bool { return n == alert.Number })
		}
	}
	s.Alerts = slices.DeleteFunc(s.Alerts, ours)
	if s.State == scanBlocking && len(s.Numbers) == 0 {
		s.State = scanNotBlocking
	}
}

// reevaluate makes an alert whose grounds the head changed block it, although
// GitHub does not count it as the head's.
func (s *codeScanning) reevaluate(alert codeScanningAlert, changed []string) {
	if s.State != scanBlocking && s.State != scanNotBlocking || slices.Contains(s.Numbers, alert.Number) {
		return
	}
	alert.BlockedBy, alert.Changed = []string{scanReevaluation}, changed
	s.State = scanBlocking
	s.Numbers = append(s.Numbers, alert.Number)
	// It is listed even beyond the usual number: it is how it is recognized.
	s.Alerts = append(s.Alerts, alert)
}

func (s *codeScanning) lists(alert uint64) bool {
	return slices.Contains(s.Numbers, alert) || slices.ContainsFunc(s.Undetermined, func(a codeScanningAlert) bool { return a.Number == alert })
}

// scanStates completes the alerts of a verdict with who they wait for. It is
// not ready while an alert's evidence is still being gathered.
func (a *App) scanStates(repo *Repo, pull uint64, scan *codeScanning) (ready bool, err error) {
	if setting := a.scanSetting(repo); setting == nil || setting.Daily {
		return true, nil
	}
	ready = true
	for _, alert := range scan.described() {
		rec, err := a.scanOf(repo, alert.Number)
		if err != nil {
			return false, err
		}
		alert.Awaits = scanAwaitsAnalysis
		if rec != nil && rec.Pull != 0 && rec.Pull != pull {
			// It is judged on the pull request that had it first.
			alert.Awaits = scanAwaitsHost
		} else if rec != nil && (rec.Head == scan.Head || rec.State == scanExternal) {
			alert.Awaits, alert.Unready = rec.awaits(), rec.Problem
		}
		ready = ready && alert.Awaits != scanAwaitsAnalysis
	}
	return ready, nil
}

func scanList(items []string) string {
	var out strings.Builder
	for _, item := range items {
		fmt.Fprintf(&out, "- `%s`\n", strings.ReplaceAll(repairText(item), "`", "'"))
	}
	return strings.TrimSpace(out.String())
}
