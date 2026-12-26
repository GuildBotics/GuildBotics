package branvil

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

const (
	scanFalsePositive = "false_positive"
	scanDefect        = "defect"
	scanUndecided     = "undecided"
	maxScanText       = 2000
	maxScanPlaces     = 30
)

// scanCheck is a question every judgement of a kind of rule has to answer.
type scanCheck struct {
	Name string `json:"name"`
	// Tested checks need a regression test through an entry of the program.
	Tested bool `json:"tested"`
	// Alone checks need a test that no other check cites: a test of the
	// allowed path does not show that the checked file is the one used.
	Alone bool `json:"alone,omitzero"`
}

// scanCriteria are the checks by what the rule is about. A rule without
// criteria is always left to people.
func scanCriteria(rule string) []scanCheck {
	others, failure := scanCheck{Name: "other_entries"}, scanCheck{Name: "failure", Tested: true}
	system := scanCheck{Name: "os"}
	switch rule[strings.LastIndexByte(rule, '/')+1:] {
	case "path-injection", "zipslip", "tarslip", "unsafe-unzip-symlink":
		return []scanCheck{{Name: "scope", Tested: true}, {Name: "links", Tested: true}, {Name: "identity", Tested: true, Alone: true}, others,
			{Name: "os", Tested: true}, failure}
	case "incorrect-integer-conversion", "allocation-size-overflow", "uncontrolled-allocation-size":
		return []scanCheck{{Name: "range", Tested: true}, others, system, failure}
	case "command-injection", "command-line-injection", "shell-command-constructed-from-input", "indirect-command-line-injection":
		return []scanCheck{{Name: "arguments", Tested: true}, others, system, failure}
	case "reflected-xss", "stored-xss", "xss", "xss-through-dom", "unvalidated-url-redirection", "url-redirection":
		return []scanCheck{{Name: "output", Tested: true}, others, failure}
	case "unvalidated-dynamic-method-call":
		return []scanCheck{{Name: "allowed", Tested: true}, others, failure}
	}
	return nil
}

// ScanOpinion is a member's judgement of one alert, as submitted.
type ScanOpinion struct {
	Verdict string `json:"verdict"`
	// OwnerDecision is that only the owner can decide: the specification,
	// accepting a risk, or an effect on existing users.
	OwnerDecision bool   `json:"owner_decision,omitzero"`
	Reason        string `json:"reason"`
	// Entries are the judgements by the entries' ids.
	Entries map[string]ScanEntryOpinion `json:"entries,omitzero"`
	// Protections are the declarations that keep the operation safe.
	Protections []scanPlace                 `json:"protections,omitzero"`
	Checks      map[string]ScanCheckOpinion `json:"checks,omitzero"`
	// Counterexamples are, by check, the condition under which the grounds
	// would fail and what came of trying it.
	Counterexamples map[string]ScanCounterexample `json:"counterexamples,omitzero"`
	// Controls are attempts in which a cited test failed without the
	// protection, where there are any.
	Controls []ScanControl `json:"controls,omitzero"`
}

// ScanEntryOpinion says why an entry is safe: it is guarded on the way, only
// passes constant values, has nothing to do with the operation, or forwards
// what its own callers pass, which then have to be judged too.
type ScanEntryOpinion struct {
	Disposition string `json:"disposition"`
	Reason      string `json:"reason"`
}

type ScanCheckOpinion struct {
	Reason string     `json:"reason"`
	Tests  []ScanTest `json:"tests,omitzero"`
}

// ScanTest is a test and the CI job that runs it.
type ScanTest struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Job  string `json:"job"`
}

type ScanCounterexample struct {
	Condition string `json:"condition"`
	Result    string `json:"result"`
}

type ScanControl struct {
	JobURL string `json:"job_url"`
	Test   string `json:"test"`
}

// scanJudgement is an accepted opinion. The first is the author's; the
// reviewer's first is given without having seen it, and the second after.
type scanJudgement struct {
	By      string      `json:"by"`
	At      string      `json:"at"`
	Opinion ScanOpinion `json:"opinion"`
	// Followed are the functions whose callers were judged.
	Followed []scanPlace `json:"followed"`
}

// checkOpinion accepts an opinion that answers everything the evidence asks.
// It returns the functions whose callers the opinion covers.
func (s *scanRun) checkOpinion(ctx context.Context, rec *scanRecord, o *ScanOpinion, final bool) ([]scanPlace, error) {
	incomplete := func(format string, args ...any) error {
		return agentDiagnostic(base.ServiceFailure, "code_scanning_incomplete", "what", fmt.Sprintf(format, args...))
	}
	said := func(text string) bool {
		return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= maxScanText
	}
	if !slices.Contains([]string{scanFalsePositive, scanDefect, scanUndecided}, o.Verdict) || !said(o.Reason) {
		return nil, incomplete("verdict (false_positive, defect, undecided), reason (1-%d characters)", maxScanText)
	}
	if o.Verdict != scanFalsePositive || o.OwnerDecision {
		return nil, nil
	}
	src := s.scanSource(s.repo, rec.Evidence.Tree)
	followed, err := s.coverEntries(ctx, src, rec.Evidence, o)
	if err != nil {
		return nil, err
	}
	if len(o.Protections) == 0 || len(o.Protections) > maxScanPlaces {
		return nil, incomplete("protections (1-%d)", maxScanPlaces)
	}
	for _, place := range o.Protections {
		if code, err := src.fingerprint(ctx, place); err != nil {
			return nil, err
		} else if code == "" {
			return nil, incomplete("protections: no %s in the analyzed code", place)
		}
	}
	cited := map[string][]string{}
	criteria := scanCriteria(rec.Alert.Rule)
	for _, check := range criteria {
		answer := o.Checks[check.Name]
		if !said(answer.Reason) {
			return nil, incomplete("checks.%s.reason", check.Name)
		}
		if check.Tested && len(answer.Tests) == 0 || len(answer.Tests) > maxScanPlaces {
			return nil, incomplete("checks.%s.tests", check.Name)
		}
		for _, test := range answer.Tests {
			file, err := src.file(ctx, test.Path)
			if err != nil {
				return nil, err
			}
			if !test.in(file) || test.Job == "" {
				return nil, incomplete("checks.%s.tests: no test %s in %s", check.Name, test.Name, test.Path)
			}
			cited[test.id()] = append(cited[test.id()], check.Name)
		}
		if final {
			if tried := o.Counterexamples[check.Name]; !said(tried.Condition) || !said(tried.Result) {
				return nil, incomplete("counterexamples.%s", check.Name)
			}
		}
	}
	for _, check := range criteria {
		if check.Alone && !slices.ContainsFunc(o.Checks[check.Name].Tests, func(t ScanTest) bool { return len(cited[t.id()]) == 1 }) {
			return nil, incomplete("checks.%s.tests: a test that no other check cites", check.Name)
		}
	}
	for _, control := range o.Controls {
		_, id, _ := parseItemURL(s.BaseURL, control.JobURL, "jobs")
		x, err := read(s.Store, func(r *store.Reader) (*Attempt, error) { return GetAttempt(r, id) })
		if err != nil {
			return nil, err
		}
		if x == nil || x.Repo != s.repo.ID || !x.concluded("failure") || x.FailedTests == nil ||
			!slices.ContainsFunc(*x.FailedTests, func(name string) bool { return strings.Contains(name, control.Test) }) {
			return nil, incomplete("controls: %s does not show %s failing", control.JobURL, control.Test)
		}
	}
	return followed, nil
}

func (t ScanTest) id() string { return t.Path + "#" + t.Name }

// in is whether the file declares the test.
func (t ScanTest) in(file *scanFile) bool {
	if file == nil || strings.TrimSpace(t.Name) == "" {
		return false
	}
	if !strings.HasSuffix(t.Path, ".go") {
		return strings.Contains(strings.ToLower(t.Path), "test") && strings.Contains(file.text, t.Name)
	}
	_, declared := file.symbol(t.Name)
	return declared && strings.HasSuffix(t.Path, "_test.go") && strings.HasPrefix(t.Name, "Test")
}

// coverEntries requires a judgement of every way in, including the callers of
// a function that only forwards its input.
func (s *scanRun) coverEntries(ctx context.Context, src *scanSource, evidence *scanEvidence, o *ScanOpinion) ([]scanPlace, error) {
	followed := []scanPlace{evidence.Sink}
	queue := slices.Clone(evidence.Entries)
	seen := map[string]bool{}
	var missing []string
	for len(queue) > 0 {
		entry := queue[0]
		queue = queue[1:]
		if seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		if len(seen) > maxScanEntries {
			return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_incomplete", "what", "entries: "+errTooManyScanEntries.Error())
		}
		opinion := o.Entries[entry.ID]
		if strings.TrimSpace(opinion.Reason) == "" || !slices.Contains([]string{"guarded", "constant", "unrelated", "forwards"}, opinion.Disposition) {
			missing = append(missing, fmt.Sprintf("%s (line %d: %s)", entry.ID, entry.Line, entry.Text))
			continue
		}
		if entry.Kind == scanSourceEntry && opinion.Disposition == "unrelated" {
			missing = append(missing, fmt.Sprintf("%s: a data flow starts there", entry.ID))
			continue
		}
		if opinion.Disposition != "forwards" || slices.Contains(followed, entry.Place) {
			continue
		}
		callers, err := src.references(ctx, entry.Place)
		if problem := (*scanProblem)(nil); errors.As(err, &problem) {
			return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_incomplete", "what", problem.why)
		}
		if err != nil {
			return nil, err
		}
		followed = append(followed, entry.Place)
		queue = append(queue, callers...)
	}
	if len(missing) > 0 {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_incomplete", "what", "entries (guarded, constant, unrelated, forwards):\n"+strings.Join(missing, "\n"))
	}
	return followed, nil
}

// basis is what the agreed judgements rest on, in the analyzed code.
func (s *scanRun) basis(ctx context.Context, rec *scanRecord) (*scanBasis, error) {
	b := &scanBasis{Flows: []string{}, Configuration: rec.Evidence.Configuration, Rule: rec.Evidence.Rule, Sink: rec.Evidence.Sink, Watched: map[string]string{}, Places: []scanPlace{}, Followed: []scanPlace{},
		Head: rec.Head, Pull: rec.Pull, Analyses: rec.Evidence.Analyses, Judgements: rec.Judgements, Jobs: []string{}}
	for _, flow := range rec.Evidence.Flows {
		b.Flows = append(b.Flows, flow.ID)
	}
	places := map[scanPlace]bool{rec.Evidence.Sink: true}
	followed, entries := map[scanPlace]bool{}, map[string]bool{}
	src := s.scanSource(s.repo, rec.Evidence.Tree)
	for _, judgement := range rec.Judgements {
		o := judgement.Opinion
		for _, place := range o.Protections {
			places[place] = true
		}
		for _, check := range o.Checks {
			for _, test := range check.Tests {
				place := scanPlace{Path: test.Path}
				if strings.HasSuffix(test.Path, ".go") {
					place.Symbol = test.Name
				}
				places[place] = true
			}
		}
		known := slices.Clone(rec.Evidence.Entries)
		for _, place := range judgement.Followed {
			followed[place] = true
			callers, err := src.references(ctx, place)
			if err != nil {
				return nil, err
			}
			known = append(known, callers...)
		}
		for _, entry := range known {
			entries[entry.ID] = true
			if o.Entries[entry.ID].Disposition != "unrelated" {
				places[entry.Place] = true
			}
		}
	}
	order := func(x, y scanPlace) int { return strings.Compare(x.String(), y.String()) }
	b.Places = slices.SortedFunc(maps.Keys(places), order)
	b.Followed = slices.SortedFunc(maps.Keys(followed), order)
	b.Entries = slices.Sorted(maps.Keys(entries))
	for _, place := range b.Places {
		code, err := src.fingerprint(ctx, place)
		if err != nil {
			return nil, err
		}
		b.Watched[place.String()] = code
	}
	return b, nil
}

// of are the results of the test in a report. pkg is the test's Go package. A
// report names a Go test by its package, a Python test by its module and class,
// and others by their file; the results of its subtests and parameters count.
func (t ScanTest) of(report []cifile.Case, pkg string) (found []cifile.Case) {
	module := strings.ReplaceAll(strings.TrimSuffix(t.Path, path.Ext(t.Path)), "/", ".")
	for _, c := range report {
		here, name := c.Class == t.Path || strings.HasSuffix(t.Path, "/"+c.Class) && c.Class != "", c.Name
		switch path.Ext(t.Path) {
		case ".go":
			here = pkg != "" && c.Class == pkg
			name, _, _ = strings.Cut(name, "/")
		case ".py":
			here = c.Class == module || strings.HasPrefix(c.Class, module+".")
			name, _, _ = strings.Cut(name, "[")
		default:
			// Vitest joins the names of the suites around a test.
			if i := strings.LastIndex(name, " > "); i >= 0 {
				name = name[i+len(" > "):]
			}
		}
		if here && name == t.Name {
			found = append(found, c)
		}
	}
	return found
}

// passed is whether the report of the attempt shows that the cited tests ran
// and passed. That the job succeeded does not say that it ran them.
func (s *scanRun) passed(ctx context.Context, src *scanSource, x *Attempt, tests map[ScanTest]bool) error {
	result, err := read(s.Store, func(r *store.Reader) (*Attempt, error) { return ResultAttempt(r, x) })
	if err != nil {
		return err
	}
	report, ok := s.testCases(result)
	if !ok {
		return &scanProblem{fmt.Sprintf("The job %s has no JUnit report (junit of an artifact) that shows which tests it ran.", x.Job.Name)}
	}
	for test := range tests {
		pkg := ""
		if strings.HasSuffix(test.Path, ".go") {
			if pkg, err = src.goPackage(ctx, path.Dir(test.Path)); err != nil {
				return err
			}
		}
		results := test.of(report, pkg)
		if len(results) == 0 {
			return &scanProblem{fmt.Sprintf("The job %s did not run %s on the head.", x.Job.Name, test.id())}
		}
		if slices.ContainsFunc(results, func(c cifile.Case) bool { return c.Failed || c.Skipped }) {
			return &scanProblem{fmt.Sprintf("The job %s skipped or failed %s on the head, at least in part.", x.Job.Name, test.id())}
		}
	}
	return nil
}

// supported checks what a dismissal needs besides the judgements, whether they
// are new or were accepted before: the cited tests passed on head, and the code
// it would land has the grounds. It returns the attempts that ran the tests.
func (s *scanRun) supported(ctx context.Context, head string, b *scanBasis) ([]string, error) {
	jobs, err := s.tested(ctx, head, b.Judgements)
	if err != nil {
		return nil, err
	}
	// The base may have moved since the analysis.
	tree, conflicts, err := s.git.mergeTree(ctx, s.Layout.RepoDir(s.repo.Path), s.main, head, false)
	if err != nil {
		return nil, err
	}
	if tree == "" {
		return nil, &scanProblem{"The head conflicts with the base: " + strings.Join(conflicts, ", ")}
	}
	changed, err := b.broken(ctx, s.scanSource(s.repo, tree))
	if err == nil && len(changed) > 0 {
		how := "merge it into the head"
		if s.setting.Daily {
			how = "it has to be analyzed again"
		}
		err = &scanProblem{"The base changed what was judged; " + how + ": " + strings.Join(changed, ", ")}
	}
	return jobs, err
}

// testedAt are the attempts in which the tests that judgements cite passed on
// head. A job that did not run there proves nothing.
func (s *scanRun) testedAt(ctx context.Context, head string, judgements []scanJudgement) (jobs []string, err error) {
	names := map[string]map[ScanTest]bool{}
	for _, judgement := range judgements {
		for _, check := range judgement.Opinion.Checks {
			for _, test := range check.Tests {
				if names[test.Job] == nil {
					names[test.Job] = map[ScanTest]bool{}
				}
				names[test.Job][test] = true
			}
		}
	}
	var defined []ci.JobDef
	attempts, err := read(s.Store, func(r *store.Reader) ([]Attempt, error) {
		run, err := GetRun(r, s.repo.ID, head)
		if err != nil || run == nil {
			return nil, err
		}
		defined = slices.DeleteFunc(run.Pipeline.JobList(), func(j ci.JobDef) bool { return names[j.Name] == nil })
		return CurrentAttempts(r, s.repo.ID, head, defined)
	})
	if err != nil {
		return nil, err
	}
	src := s.scanSource(s.repo, head)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		i := slices.IndexFunc(attempts, func(x Attempt) bool { return x.Job.Name == name })
		switch {
		case i < 0 && slices.ContainsFunc(defined, func(j ci.JobDef) bool { return j.Name == name }):
			return nil, &scanDelay{fmt.Sprintf("The job %s waits for room in the queue.", name)}
		case i < 0:
			return nil, &scanProblem{fmt.Sprintf("The job %s has no result on the head.", name)}
		case attempts[i].PathSkip != nil:
			return nil, &scanProblem{fmt.Sprintf("The job %s was skipped on the head.", name)}
		case attempts[i].concluded("success"):
			if err = s.passed(ctx, src, &attempts[i], names[name]); err != nil {
				return nil, err
			}
			jobs = append(jobs, attempts[i].ID)
		case attempts[i].Status != "completed":
			return nil, &scanDelay{fmt.Sprintf("The job %s has not ended.", name)}
		default:
			return nil, &scanProblem{fmt.Sprintf("The job %s did not succeed on the head.", name)}
		}
	}
	return jobs, nil
}

// ScanAlertView is an alert as the caller may see it: a reviewer who has not
// judged it yet is told that the author has, not what the author said.
type ScanAlertView struct {
	Alert   codeScanningAlert `json:"alert"`
	State   string            `json:"state"`
	Head    string            `json:"head_sha"`
	Awaits  string            `json:"awaits"`
	Problem *string           `json:"problem"`
	// Again is why an earlier judgement of the default branch did not settle it.
	Again      string          `json:"again,omitzero"`
	Rounds     int             `json:"rounds"`
	Evidence   *scanEvidence   `json:"evidence"`
	Checks     []scanCheck     `json:"checks"`
	Judgements []scanJudgement `json:"judgements"`
	Hidden     int             `json:"hidden_judgements"`
	// Accepted are the grounds of earlier dismissals.
	Accepted []scanBasis `json:"accepted"`
}

func (a *App) scanAlertView(c *caller, path string, number, alert uint64) (*ScanAlertView, error) {
	repo, p, err := a.visiblePull(c, path, number)
	if err != nil {
		return nil, err
	}
	rec, err := a.scanOf(repo, alert)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Pull != p.Number {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_untracked", "alert", fmt.Sprint(alert))
	}
	return rec.shown(c, p.Author), nil
}

// shown is the alert as c may see it. author gave, or will give, the first
// judgement.
func (rec *scanRecord) shown(c *caller, author string) *ScanAlertView {
	v := &ScanAlertView{Alert: rec.Alert, State: rec.State, Head: rec.Head, Awaits: rec.awaits(), Problem: rec.Problem, Again: rec.Again, Rounds: rec.Rounds,
		Evidence: rec.Evidence, Checks: scanCriteria(rec.Alert.Rule), Judgements: rec.Judgements, Accepted: rec.Bases}
	mine := func(j scanJudgement) bool { return fold(j.By) == fold(c.name()) }
	if !c.isOwner() && fold(author) != fold(c.name()) && len(rec.Judgements) > 0 && !slices.ContainsFunc(rec.Judgements, mine) {
		v.Judgements, v.Hidden = []scanJudgement{}, len(rec.Judgements)
	}
	return v
}

// ScanJudged is what follows an accepted judgement.
type ScanJudged struct {
	Alert  uint64 `json:"alert"`
	Awaits string `json:"awaits"`
}

func (a *App) judgeScanAlert(ctx context.Context, c *caller, path string, number, alert uint64, head string, o ScanOpinion) (*ScanJudged, error) {
	repo, p, err := a.visiblePull(c, path, number)
	if err != nil {
		return nil, err
	}
	if a.scanSetting(repo) == nil {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_off")
	}
	rec, err := a.scanOf(repo, alert)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Pull != p.Number || rec.State != scanOpen {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_untracked", "alert", fmt.Sprint(alert))
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	if p.State != "open" || rec.Head != head || tips[p.Head] != head {
		return nil, agentDiagnostic(base.ServiceFailure, "head_moved")
	}
	return (&scanRun{App: a, repo: repo}).record(ctx, c, rec, pullTarget(p), p.Author, o)
}

// record accepts the judgement when it is the caller's turn: author gives the
// first one. The owner answers on venue.
func (s *scanRun) record(ctx context.Context, c *caller, rec *scanRecord, venue Target, author string, o ScanOpinion) (*ScanJudged, error) {
	awaits := rec.awaits()
	if awaits == scanAwaitsOwner {
		// The owner is asked once; the answer lets the members go on.
		answered, err := s.ownerAnswered(venue, *rec.AskedAt)
		if err != nil {
			return nil, err
		}
		if answered {
			rec.answered()
			awaits = rec.awaits()
		}
	}
	isAuthor := fold(author) == fold(c.name())
	reviewer := len(rec.Judgements) < 2 || fold(rec.Judgements[1].By) == fold(c.name())
	if awaits != scanAwaitsAuthor && awaits != scanAwaitsReviewer || isAuthor != (awaits == scanAwaitsAuthor) || !reviewer {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_turn", "awaits", awaits)
	}
	followed, err := s.checkOpinion(ctx, rec, &o, len(rec.Judgements) == 2)
	if err != nil {
		return nil, err
	}
	rec.Judgements = append(rec.Judgements, scanJudgement{By: c.name(), At: now(), Opinion: o, Followed: append([]scanPlace{}, followed...)})
	rec.Again = ""
	if err = s.saveScan(s.repo, rec); err != nil {
		return nil, err
	}
	s.upstream.signal()
	return &ScanJudged{Alert: rec.Alert.Number, Awaits: rec.awaits()}, nil
}

func (a *App) ownerAnswered(venue Target, since string) (bool, error) {
	return read(a.Store, func(r *store.Reader) (bool, error) {
		comments, err := commentsOf(r, venue)
		if err != nil {
			return false, err
		}
		for _, comment := range comments {
			if comment.CreatedAt <= since {
				continue
			}
			var member Member
			found, err := r.Get(store.Members, memberKey(comment.Author), &member)
			if err != nil || found && member.Kind == MemberOwner {
				return err == nil, err
			}
		}
		return false, nil
	})
}

// JudgeScanAlert records the caller's judgement of a CodeQL alert.
func (a *Agent) JudgeScanAlert(ctx context.Context, url string, alert uint64, head, body string) (Written[*ScanJudged], error) {
	return agentPullRemark(ctx, a, url, "pulls_alert_judge", func(c *caller, repo string, n uint64) (*ScanJudged, error) {
		var o ScanOpinion
		if err := decodeBody([]byte(body), &o); err != nil {
			return nil, err
		}
		return a.app.judgeScanAlert(ctx, c, repo, n, alert, head, o)
	})
}

// scanNotice marks a comment that calls nobody but whom it mentions.
func scanNotice() *jsontext.Value {
	return ptr(jsontext.Value(`{"kind":"code_scanning"}`))
}
