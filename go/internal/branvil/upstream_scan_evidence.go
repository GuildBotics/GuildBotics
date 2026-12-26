package branvil

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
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
)

// scanDispatch is an analysis asked for with a higher limit of data flows.
type scanDispatch struct {
	MaxPaths int `json:"max_paths"`
}

// scanFlow is a whole data flow: the entry it starts at, and its steps from
// source to sink as indexes into the evidence's. Its ID names the code of the
// steps, not their line numbers.
type scanFlow struct {
	ID    string `json:"id"`
	Entry string `json:"entry"`
	Steps []int  `json:"steps"`
}

// scanEvidence is what the complete analyses of one commit and the code of
// that commit say about an alert.
type scanEvidence struct {
	Head string `json:"head_sha"`
	// Updated is the alert's last change when the evidence was gathered.
	Updated string `json:"updated"`
	// Reported is false when no analysis of the commit reports the alert.
	Reported bool        `json:"reported"`
	Rule     string      `json:"rule"`
	Sink     scanPlace   `json:"sink"`
	Line     uint64      `json:"line"`
	Code     string      `json:"code"`
	Entries  []ScanEntry `json:"entries"`
	// Steps are the distinct steps of the data flows.
	Steps    []codeScanningStep `json:"steps"`
	Flows    []scanFlow         `json:"flows"`
	Analyses []githubAnalysis   `json:"analyses"`
	// Configuration identifies how the code was analyzed: the workflows, and
	// the settings and versions of every analysis.
	Configuration []string `json:"configuration"`
	// Tree is the analyzed code: the commit's, or its merge into the base.
	Tree string `json:"tree"`
}

// scanProblem is why an alert cannot be judged automatically. Trying again
// without a change does not help, so people have to look at it.
type scanProblem struct{ why string }

func (e *scanProblem) Error() string { return e.why }

var errNoScanFlow = &scanProblem{"The analysis reports the alert without a data flow, or with an empty one."}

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
	workflows, err := s.workflows(ctx, rec.Head, pull != 0)
	if err != nil {
		return nil, err
	}
	if rec.Dispatch != nil {
		// A workflow is dispatched on a branch, not on a pull request's merge.
		ref = "refs/heads/" + branch
	}
	var analyses []githubAnalysis
	if s.setting.Daily {
		if _, analyses, err = s.analyzed(ctx, rec.Head); err != nil {
			return nil, unready(err)
		}
		if analyses == nil {
			return nil, &scanDelay{fmt.Sprintf("No run analyzed %s as a whole.", rec.Head)}
		}
	} else if analyses, err = s.analyses(ctx, ref, rec.Head); err != nil {
		return nil, err
	}
	alert, err := s.alert(ctx, rec.Alert.Number)
	if err != nil {
		return nil, unready(err)
	}
	out := &scanEvidence{Head: rec.Head, Updated: alert.UpdatedAt, Rule: alert.definition(), Entries: []ScanEntry{},
		Steps: []codeScanningStep{}, Flows: []scanFlow{}, Analyses: analyses, Configuration: []string{workflows}}
	var results []sarifResult
	// reached is the lowest limit that an analysis of the alert reached.
	reached := 0
	for _, analysis := range analyses {
		var report githubSARIF
		if err := s.upstream.github.sarif(ctx, s.reader, fmt.Sprintf("%s/code-scanning/analyses/%d", s.root(), analysis.ID), &report); err != nil {
			return nil, unready(err)
		}
		if len(report.Runs) == 0 {
			return nil, &scanProblem{fmt.Sprintf("The report of analysis %d has no runs.", analysis.ID)}
		}
		version := deref(analysis.Tool.Version)
		if version == "" {
			return nil, &scanProblem{fmt.Sprintf("Analysis %d does not tell the version of CodeQL.", analysis.ID)}
		}
		for _, run := range report.Runs {
			if run.Results == nil {
				return nil, &scanProblem{fmt.Sprintf("A run of analysis %d has no results, not even an empty list.", analysis.ID)}
			}
			// Only the run itself tells which limit it applied: another run of
			// the workflow may have ended first.
			limit, err := strconv.Atoi(run.Properties.MaxPaths)
			if err != nil || limit < 1 {
				return nil, &scanProblem{fmt.Sprintf("Analysis %d does not tell how many data flows per alert it reports at most (maxPaths).", analysis.ID)}
			}
			if rec.Dispatch != nil && limit < rec.Dispatch.MaxPaths {
				return nil, &scanDelay{fmt.Sprintf("The newest analysis of %s reports %d data flows per alert at most, not the %d asked for.", analysis.Category, limit, rec.Dispatch.MaxPaths)}
			}
			for _, pack := range run.Tool.Extensions {
				version += " " + pack.Name + "@" + pack.Version
			}
			for _, result := range run.Results {
				if result.Properties.Alert != alert.Number {
					continue
				}
				if result.RuleID != "" && result.RuleID != alert.Rule.ID {
					return nil, &scanProblem{fmt.Sprintf("Analysis %d reports the alert for the rule %s.", analysis.ID, result.RuleID)}
				}
				results = append(results, result)
				if len(result.CodeFlows) >= limit && (reached == 0 || limit < reached) {
					reached = limit
				}
			}
		}
		out.Configuration = append(out.Configuration, fmt.Sprintf("%s: CodeQL %s, settings %.12s", analysis.Category, version, scanHash(analysis.Key+"\x00"+analysis.Environment)))
	}
	slices.Sort(out.Configuration)
	if len(results) == 0 {
		return out, nil
	}
	out.Reported = true
	if reached > 0 {
		return nil, s.raiseLimit(ctx, rec, branch, reached)
	}
	if out.Tree, err = s.analyzedTree(ctx, analyses, rec.Head); err != nil {
		return nil, err
	}
	return out, s.enter(ctx, out, results)
}

// workflows identifies the .github of head, which defines its analysis. A pull
// request that changes it is refused: its results do not compare with the
// configured ones.
func (s *scanRun) workflows(ctx context.Context, head string, compare bool) (string, error) {
	tree := func(commit string) (string, error) {
		out, err := s.git.run(ctx, s.Layout.RepoDir(s.repo.Path), "rev-parse", "--verify", "--quiet", commit+":.github")
		if err != nil {
			return "", err
		}
		if !out.ok() {
			return "", &scanProblem{"The analyzed commit has no .github directory."}
		}
		return strings.TrimSpace(out.text()), nil
	}
	have, err := tree(head)
	if err != nil {
		return "", err
	}
	if compare {
		if want, err := tree(s.main); err != nil {
			return "", err
		} else if have != want {
			return "", &scanProblem{fmt.Sprintf("The head's .github differs from %s's, so its analysis is not the configured one.", s.repo.DefaultBranch)}
		}
	}
	return ".github " + have[:12], nil
}

// analyses are the newest of each configuration for head on ref.
func (s *scanRun) analyses(ctx context.Context, ref, head string) ([]githubAnalysis, error) {
	g := s.upstream.github
	all, err := githubPages[githubAnalysis](ctx, g, s.reader, s.root()+"/code-scanning/analyses?tool_name="+codeQL+"&ref="+githubEscape(ref, false)+"&", "")
	if err != nil {
		return nil, unready(err)
	}
	slices.SortFunc(all, func(x, y githubAnalysis) int { return cmp.Compare(y.ID, x.ID) })
	current := map[string]bool{}
	found := []githubAnalysis{}
	for _, analysis := range all {
		if slices.ContainsFunc(found, func(x githubAnalysis) bool { return x.Category == analysis.Category }) {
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
	if s.setting.Daily {
		// The daily analysis has the highest limit; someone started this one.
		return &scanDelay{fmt.Sprintf("The alert reached the analysis' %d data flows; the next daily analysis reports more.", limit)}
	}
	next := scanDispatch{MaxPaths: min(limit*scanFlowStep, maxScanFlows)}
	if err := s.dispatch(ctx, nil, branch, next.MaxPaths); err != nil {
		return unready(err)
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
	at := func(kind string, step codeScanningStep) (ScanEntry, error) {
		file, err := src.file(ctx, step.Path)
		if err != nil {
			return ScanEntry{}, err
		}
		if file == nil || step.Line == 0 || step.Line > uint64(len(file.lines)) {
			return ScanEntry{}, &scanProblem{fmt.Sprintf("The analysis names %s:%d, which the analyzed commit lacks.", step.Path, step.Line)}
		}
		return newScanEntry(kind, step.Path, file, step.Line), nil
	}
	index, steps, flows := map[string]int{}, map[codeScanningStep]int{}, map[string]bool{}
	// codes identify the code of the steps.
	var codes []string
	for _, result := range results {
		if len(result.Locations) == 0 {
			return &scanProblem{"The analysis reports the alert without a location."}
		}
		sink, err := at("", result.Locations[0].step(s.reader.token))
		if err != nil {
			return err
		}
		if out.Line != 0 && sink.Place != out.Sink {
			return &scanProblem{"The analyses report the alert in different functions."}
		}
		out.Sink, out.Line, out.Code = sink.Place, sink.Line, sink.Text
		// Every rule with criteria finds its alerts by data flows. Without them
		// the ways in are unknown, not absent.
		if len(result.CodeFlows) == 0 {
			return errNoScanFlow
		}
		for _, flow := range result.CodeFlows {
			if len(flow.ThreadFlows) == 0 {
				return errNoScanFlow
			}
			for _, thread := range flow.ThreadFlows {
				if len(thread.Locations) == 0 {
					return errNoScanFlow
				}
				entry, err := at(scanSourceEntry, thread.Locations[0].Location.step(s.reader.token))
				if err != nil {
					return err
				}
				i, seen := index[entry.ID]
				if !seen {
					if i = len(out.Entries); i == maxScanEntries {
						return errTooManyScanEntries
					}
					index[entry.ID] = i
					out.Entries = append(out.Entries, entry)
				}
				out.Entries[i].Flows++
				path, code := scanFlow{Entry: entry.ID}, ""
				for _, location := range thread.Locations {
					step := location.Location.step(s.reader.token)
					n, seen := steps[step]
					if !seen {
						n = len(out.Steps)
						steps[step], out.Steps = n, append(out.Steps, step)
						// A step outside the repository, as in a library, has no
						// code here: its line stands for it.
						text := fmt.Sprintf("%s:%d", step.Path, step.Line)
						if file, err := src.file(ctx, step.Path); err != nil {
							return err
						} else if file != nil {
							text = scanPlace{step.Path, file.symbolAt(step.Line)}.String() + ":" + file.identify(step.Line)
						}
						codes = append(codes, text)
					}
					path.Steps = append(path.Steps, n)
					code += codes[n] + "\x00"
				}
				if path.ID = scanHash(code)[:12]; !flows[path.ID] {
					flows[path.ID], out.Flows = true, append(out.Flows, path)
				}
			}
		}
	}
	references, err := src.references(ctx, out.Sink)
	if err != nil {
		return err
	}
	out.Entries = append(out.Entries, references...)
	if size, err := agentJSONSize(out); err != nil {
		return err
	} else if size > MaxAgentPageBytes/2 {
		return &scanProblem{"The data flows are too long to be shown to the members as a whole."}
	}
	return nil
}

// elapsed is whether more than d has passed since at.
func elapsed(at string, d time.Duration) bool {
	t, err := base.ParseRFC3339(at)
	return err != nil || time.Since(t) > d
}
