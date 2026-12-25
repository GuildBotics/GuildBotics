package branvil

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

const (
	// scanWait is how long an analysis may take to appear before the alert
	// is left to people.
	scanWait = 2 * time.Hour
	// scanFlowStep is what the limit of data flows is raised by when an
	// analysis reached it.
	scanFlowStep = 4
	// defaultScanFlows is how many data flows CodeQL reports per alert unless
	// it is told otherwise.
	defaultScanFlows = 4
)

// scanDispatch is an analysis asked for with a higher limit of data flows.
type scanDispatch struct {
	MaxPaths int `json:"max_paths"`
	// After is the newest analysis of the ref before it was asked for.
	After uint64 `json:"after"`
}

// scanEvidence is what the complete analyses of one commit and the code of
// that commit say about an alert.
type scanEvidence struct {
	Head string `json:"head_sha"`
	// Reported is false when no analysis of the commit reports the alert.
	Reported bool             `json:"reported"`
	Rule     string           `json:"rule"`
	Sink     scanPlace        `json:"sink"`
	Line     uint64           `json:"line"`
	Code     string           `json:"code"`
	MaxPaths int              `json:"max_paths"`
	Flows    int              `json:"flows"`
	Entries  []ScanEntry      `json:"entries"`
	Analyses []githubAnalysis `json:"analyses"`
	// Tree is the analyzed code: the commit's, or its merge into the base.
	Tree string `json:"tree"`
}

// scanProblem is why an alert cannot be judged automatically. Trying again
// without a change does not help, so people have to look at it.
type scanProblem struct{ why string }

func (e *scanProblem) Error() string { return e.why }

// scanDelay is what has not happened yet, such as an analysis still running.
type scanDelay struct{ why string }

func (e *scanDelay) Error() string { return e.why }

// unready turns a failure to read into a delay or a problem.
func unready(err error) error {
	if e, ok := err.(*githubError); ok {
		if e.status == 0 || e.status == 429 || e.status >= 500 {
			return &scanDelay{e.message}
		}
		return &scanProblem{e.message}
	}
	if e, ok := err.(*AppError); ok && e.Code == "no_account" {
		return &scanProblem{e.Message}
	}
	return err
}

// scanRun is one pass over the alerts of a repository.
type scanRun struct {
	*App
	repo    *Repo
	setting *CodeScanningConfig
	reader  upstreamUser
	// main is the tip of the default branch.
	main  string
	tips  map[string]string
	pulls map[uint64]*Pull
}

func (a *App) scanSetting(repo *Repo) *CodeScanningConfig {
	for i := range a.Config.Upstream.CodeScanning {
		if c := &a.Config.Upstream.CodeScanning[i]; repo.Upstream != nil && strings.EqualFold(c.Repository, repo.Upstream.Repository) {
			return c
		}
	}
	return nil
}

func (s *scanRun) root() string { return "/repos/" + s.repo.Upstream.Repository }

func (s *scanRun) alert(ctx context.Context, number uint64) (*githubScanAlert, error) {
	var alert githubScanAlert
	err := s.upstream.github.get(ctx, s.reader, fmt.Sprintf("%s/code-scanning/alerts/%d", s.root(), number), &alert)
	if err == nil && (alert.Number != number || alert.Rule.ID == "") {
		err = &githubError{0, "GitHub sent a code scanning alert GuildBotics cannot read."}
	}
	return &alert, err
}

// definition identifies what a rule looks for, so that a changed rule asks
// for a new judgement.
func (alert *githubScanAlert) definition() string {
	r := alert.Rule
	return r.ID + ":" + scanHash(strings.Join([]string{r.Description, r.Full, r.Severity, deref(r.SecuritySeverity)}, "\x00"))[:12]
}

// gather reads every analysis of rec.Head and every way into the alert's
// operation. Nothing is judged from results that are missing or may be cut.
func (s *scanRun) gather(ctx context.Context, rec *scanRecord, pull uint64) (*scanEvidence, error) {
	ref, branch := "refs/heads/"+s.repo.DefaultBranch, s.repo.DefaultBranch
	if pull != 0 {
		x, err := publication(s.pulls[pull])
		if err != nil {
			return nil, err
		}
		ref, branch = fmt.Sprintf("refs/pull/%d/merge", *x.Number), s.pulls[pull].Head
	}
	if err := s.sameAnalysis(ctx, rec.Head, pull != 0); err != nil {
		return nil, err
	}
	var after uint64
	limit := s.setting.MaxPaths
	if rec.Dispatch != nil {
		// A workflow is dispatched on a branch, not on a pull request's merge.
		ref, after, limit = "refs/heads/"+branch, rec.Dispatch.After, rec.Dispatch.MaxPaths
	}
	analyses, err := s.analyses(ctx, ref, rec.Head, after)
	if err != nil {
		return nil, err
	}
	alert, err := s.alert(ctx, rec.Alert.Number)
	if err != nil {
		return nil, unready(err)
	}
	out := &scanEvidence{Head: rec.Head, Rule: alert.definition(), MaxPaths: limit, Entries: []ScanEntry{}, Analyses: analyses}
	var results []sarifResult
	truncated := false
	for _, analysis := range analyses {
		var report githubSARIF
		if err := s.upstream.github.sarif(ctx, s.reader, fmt.Sprintf("%s/code-scanning/analyses/%d", s.root(), analysis.ID), &report); err != nil {
			return nil, unready(err)
		}
		if report.Runs == nil {
			return nil, &scanProblem{fmt.Sprintf("The report of analysis %d has no runs.", analysis.ID)}
		}
		most, reported := 0, 0
		for _, run := range report.Runs {
			for _, result := range run.Results {
				most = max(most, len(result.CodeFlows))
				if result.Properties.Alert != alert.Number {
					continue
				}
				if result.RuleID != "" && result.RuleID != alert.Rule.ID {
					return nil, &scanProblem{fmt.Sprintf("Analysis %d reports the alert for the rule %s.", analysis.ID, result.RuleID)}
				}
				results = append(results, result)
				out.Flows += len(result.CodeFlows)
				reported = max(reported, len(result.CodeFlows))
				truncated = truncated || len(result.CodeFlows) >= limit
			}
		}
		if reported == defaultScanFlows && most == reported && limit > reported {
			return nil, &scanProblem{fmt.Sprintf("Analysis %d shows no more than CodeQL's default of %d data flows, so it may not have applied the limit of %d.", analysis.ID, reported, limit)}
		}
	}
	if len(results) == 0 {
		return out, nil
	}
	out.Reported = true
	if truncated {
		return nil, s.raiseLimit(ctx, rec, branch, limit)
	}
	if out.Tree, err = s.analyzedTree(ctx, analyses, rec.Head); err != nil {
		return nil, err
	}
	return out, s.enter(ctx, out, results)
}

// sameAnalysis refuses a head that changes how it is analyzed, or whose
// workflow does not take the limit: its results do not compare with the
// configured ones.
func (s *scanRun) sameAnalysis(ctx context.Context, head string, compare bool) error {
	dir := s.Layout.RepoDir(s.repo.Path)
	if compare {
		out, err := s.git.run(ctx, dir, "diff", "--quiet", "--no-ext-diff", s.main, head, "--", ".github")
		if err != nil {
			return err
		}
		if out.Status > 1 {
			return errInternal("git diff: " + out.Stderr)
		}
		if !out.ok() {
			return &scanProblem{fmt.Sprintf("The head's .github differs from %s's, so its analysis is not the configured one.", s.repo.DefaultBranch)}
		}
	}
	workflow, err := s.scanSource(s.repo, head).file(ctx, path.Join(".github/workflows", s.setting.Workflow))
	if err != nil {
		return err
	}
	if workflow == nil || !strings.Contains(workflow.text, "--max-paths") {
		return &scanProblem{"The configured workflow does not set the number of data flows CodeQL reports."}
	}
	return nil
}

// analyses are the newest of each configuration for head on ref.
func (s *scanRun) analyses(ctx context.Context, ref, head string, after uint64) ([]githubAnalysis, error) {
	g := s.upstream.github
	all, err := githubPages[githubAnalysis](ctx, g, s.reader, s.root()+"/code-scanning/analyses?tool_name="+codeQL+"&ref="+githubEscape(ref, false)+"&", "")
	if err != nil {
		return nil, unready(err)
	}
	slices.SortFunc(all, func(x, y githubAnalysis) int { return cmp.Compare(y.ID, x.ID) })
	current := map[string]bool{}
	found := []githubAnalysis{}
	for _, analysis := range all {
		if analysis.ID <= after || slices.ContainsFunc(found, func(x githubAnalysis) bool { return x.Category == analysis.Category }) {
			continue
		}
		if _, read := current[analysis.Commit]; !read {
			if current[analysis.Commit], err = g.analyzes(ctx, s.reader, s.root(), analysis.Commit, head); err != nil {
				return nil, unready(err)
			}
		}
		if !current[analysis.Commit] {
			continue
		}
		if analysis.Error != "" {
			return nil, &scanProblem{fmt.Sprintf("The analysis %s failed: %s", analysis.Category, redactUpstream(analysis.Error, s.reader.token))}
		}
		found = append(found, analysis)
	}
	var missing []string
	for _, category := range s.setting.Categories {
		if !slices.ContainsFunc(found, func(x githubAnalysis) bool { return x.Category == category }) {
			missing = append(missing, category)
		}
	}
	if len(missing) > 0 {
		return nil, &scanDelay{fmt.Sprintf("No result of %s for %s on %s.", strings.Join(missing, ", "), head, ref)}
	}
	return found, nil
}

// raiseLimit asks for the analysis again: at the limit, data flows may be
// missing from it.
func (s *scanRun) raiseLimit(ctx context.Context, rec *scanRecord, branch string, limit int) error {
	if limit >= maxScanFlows {
		return &scanProblem{fmt.Sprintf("The alert has %d data flows or more, so some may be missing.", limit)}
	}
	who, err := s.upstreamUser(ctx, s.setting.Account)
	if err != nil {
		return unready(err)
	}
	g := s.upstream.github
	analyses, err := githubPages[githubAnalysis](ctx, g, s.reader, s.root()+"/code-scanning/analyses?tool_name="+codeQL+"&ref="+githubEscape("refs/heads/"+branch, false)+"&", "")
	if err != nil {
		return unready(err)
	}
	next := scanDispatch{MaxPaths: min(limit*scanFlowStep, maxScanFlows)}
	for _, analysis := range analyses {
		next.After = max(next.After, analysis.ID)
	}
	resp, err := g.request(ctx, http.MethodPost, who, s.root()+"/actions/workflows/"+githubEscape(s.setting.Workflow, false)+"/dispatches", "",
		map[string]any{"ref": branch, "inputs": map[string]string{"max_paths": fmt.Sprint(next.MaxPaths)}})
	if err != nil {
		return unready(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return unready(githubFailure(resp, who.token))
	}
	rec.Dispatch, rec.Since = &next, now()
	return &scanDelay{fmt.Sprintf("The alert reached %d data flows; an analysis with %d is running.", limit, next.MaxPaths)}
}

// analyzedTree is the code the analyses read. GitHub's test merge is made
// again from its parents, which this service has.
func (s *scanRun) analyzedTree(ctx context.Context, analyses []githubAnalysis, head string) (string, error) {
	commit := analyses[0].Commit
	if slices.ContainsFunc(analyses, func(x githubAnalysis) bool { return x.Commit != commit }) {
		return "", &scanDelay{"The analyses read different commits."}
	}
	if commit == head {
		return head, nil
	}
	var merge struct{ Parents []struct{ SHA string } }
	if err := s.upstream.github.get(ctx, s.reader, s.root()+"/git/commits/"+githubEscape(commit, false), &merge); err != nil {
		return "", unready(err)
	}
	dir := s.Layout.RepoDir(s.repo.Path)
	if len(merge.Parents) != 2 || !oid(merge.Parents[0].SHA) {
		return "", &scanProblem{"GitHub's test merge cannot be read."}
	}
	present, err := s.git.commitExists(ctx, dir, merge.Parents[0].SHA)
	if err != nil {
		return "", err
	}
	if !present {
		return "", &scanDelay{"The analyzed base is not here yet."}
	}
	tree, _, err := s.git.mergeTree(ctx, dir, merge.Parents[0].SHA, head, false)
	if err == nil && tree == "" {
		return "", &scanProblem{"The analyzed test merge conflicts here."}
	}
	return tree, err
}

// enter lists the ways into the operation: where the data flows start, and
// the references to the function of the operation, which data flows may omit.
func (s *scanRun) enter(ctx context.Context, out *scanEvidence, results []sarifResult) error {
	src := s.scanSource(s.repo, out.Tree)
	at := func(step codeScanningStep) (scanPlace, string, error) {
		file, err := src.file(ctx, step.Path)
		if err != nil {
			return scanPlace{}, "", err
		}
		if file == nil || step.Line == 0 || step.Line > uint64(len(file.lines)) {
			return scanPlace{}, "", &scanProblem{fmt.Sprintf("The analysis names %s:%d, which the analyzed commit lacks.", step.Path, step.Line)}
		}
		return scanPlace{step.Path, file.symbolAt(step.Line)}, file.line(step.Line), nil
	}
	index := map[string]int{}
	for _, result := range results {
		if len(result.Locations) == 0 {
			return &scanProblem{"The analysis reports the alert without a location."}
		}
		sink := result.Locations[0].step(s.reader.token)
		place, code, err := at(sink)
		if err != nil {
			return err
		}
		if out.Line != 0 && place != out.Sink {
			return &scanProblem{"The analyses report the alert in different functions."}
		}
		out.Sink, out.Line, out.Code = place, sink.Line, strings.TrimSpace(code)
		for _, flow := range result.CodeFlows {
			for _, thread := range flow.ThreadFlows {
				if len(thread.Locations) == 0 {
					return &scanProblem{"The analysis reports an empty data flow."}
				}
				source := thread.Locations[0].Location.step(s.reader.token)
				place, code, err := at(source)
				if err != nil {
					return err
				}
				entry := newScanEntry(scanSourceEntry, place, source.Line, code)
				i, seen := index[entry.ID]
				if !seen {
					if i = len(out.Entries); i == maxScanEntries {
						return errTooManyScanEntries
					}
					index[entry.ID] = i
					entry.Steps = flowPath(thread.Locations, s.reader.token).Steps
					out.Entries = append(out.Entries, entry)
				}
				out.Entries[i].Flows++
			}
		}
	}
	references, err := src.references(ctx, out.Sink)
	if err != nil {
		return err
	}
	out.Entries = append(out.Entries, references...)
	return nil
}

// elapsed is whether more than d has passed since at.
func elapsed(at string, d time.Duration) bool {
	t, err := base.ParseRFC3339(at)
	return err != nil || time.Since(t) > d
}
