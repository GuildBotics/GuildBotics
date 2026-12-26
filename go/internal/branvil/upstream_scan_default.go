package branvil

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

const (
	// scanOverdue is when the daily analysis should have started again; a
	// scheduled workflow may start late.
	scanOverdue = 25 * time.Hour
	// maxScanAttempts is how often one run of the workflow is tried.
	maxScanAttempts = 4
	// scanRequested is how long GitHub may take to show a run it was asked for.
	scanRequested = 10 * time.Minute
	// maxScanPages is how far back analyses and runs of the default branch are
	// read.
	maxScanPages = 3
	// maxScanTested is how many commits are searched for one that CI ran on.
	maxScanTested = 100

	scanConfigReported = "reported"
	scanConfigRunning  = "running"
	scanConfigFailed   = "failed"
	scanConfigCanceled = "cancelled"
	scanConfigMissing  = "missing_result"
	scanConfigNotRun   = "not_run"
)

const scanActionsAccess = "Starting and retrying an analysis needs Repository permissions → Actions: Read and write for the account of [[upstream.code_scanning]], reading it Actions: Read-only and Code scanning alerts: Read-only for the reader's account."

// scanRequest is a run or retry asked for, until GitHub shows it.
type scanRequest struct {
	at           time.Time
	run, attempt uint64
}

type scanWorkflowRun struct {
	ID         uint64  `json:"id"`
	URL        string  `json:"url"`
	Head       string  `json:"head_sha"`
	Event      string  `json:"event"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	Attempt    uint64  `json:"attempt"`
	CreatedAt  string  `json:"created_at"`
	// shared is that another run analyzed the same commit.
	shared bool
}

// scanConfiguration is what became of one category in the newest run.
type scanConfiguration struct {
	Category string `json:"category"`
	State    string `json:"state"`
	// Assigned is false when the job ended without ever getting a runner.
	Assigned   *bool   `json:"runner_assigned"`
	JobURL     *string `json:"job_url"`
	AnalysisID *uint64 `json:"analysis_id"`
	Results    *uint64 `json:"results"`
	Error      *string `json:"error"`
	job        uint64
	succeeded  bool
	analysis   *mainAnalysis
}

// ScanStatus is the newest analysis of the default branch. Its results are
// those of Run's commit alone, never those of an earlier run.
type ScanStatus struct {
	Tip string           `json:"tip_sha"`
	Run *scanWorkflowRun `json:"run"`
	// Overdue is that the daily run did not start.
	Overdue bool `json:"overdue"`
	// Complete is that every configuration reported its results. Without it,
	// no open alert does not mean that there is none.
	Complete       bool                `json:"complete"`
	Configurations []scanConfiguration `json:"configurations"`
	RetriesLeft    uint64              `json:"retries_left"`
	// OpenAlerts counts the open alerts of the default branch by severity.
	OpenAlerts map[string]int `json:"open_alerts"`
	// Action is what was asked of GitHub: started, retried, running, exhausted
	// or none; empty when the analysis was only read.
	Action string `json:"action,omitzero"`
}

type scanDismissal struct {
	By      string `json:"by"`
	At      string `json:"at"`
	Reason  string `json:"reason"`
	Comment string `json:"comment"`
	// Verified is that GuildBotics dismissed it and watches its grounds.
	Verified bool `json:"verified"`
}

type scanPull struct {
	URL    string `json:"url"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Author string `json:"author"`
}

// ScanListed is an alert of the default branch and the work on it so far.
type ScanListed struct {
	codeScanningAlert
	State     string         `json:"state"`
	UpdatedAt string         `json:"updated_at"`
	Dismissal *scanDismissal `json:"dismissal"`
	// Reopened is what of an earlier dismissal's grounds changed.
	Reopened []string `json:"reopened"`
	Problem  *string  `json:"problem"`
	// Pulls are the pull requests whose body links the alert.
	Pulls []scanPull `json:"pulls"`
}

// mainAnalysis is an analysis as the list of the default branch shows it.
type mainAnalysis struct {
	githubAnalysis
	CreatedAt string `json:"created_at"`
	Results   uint64 `json:"results_count"`
}

func (s *scanRun) mainRef() string { return "refs/heads/" + s.repo.DefaultBranch }

// mainAnalyses are the recent analyses of the default branch, newest first.
func (s *scanRun) mainAnalyses(ctx context.Context) ([]mainAnalysis, error) {
	var all []mainAnalysis
	for page := 1; page <= maxScanPages; page++ {
		var items []mainAnalysis
		if err := s.upstream.github.get(ctx, s.reader, fmt.Sprintf("%s/code-scanning/analyses?tool_name=%s&ref=%s&per_page=100&page=%d",
			s.root(), codeQL, githubEscape(s.mainRef(), false), page), &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < 100 {
			break
		}
	}
	slices.SortFunc(all, func(x, y mainAnalysis) int { return cmp.Compare(y.ID, x.ID) })
	return all, nil
}

// analyzed is the newest commit of the default branch that one run analyzed as a
// whole, with the analyses of that run, or "" when there is none recent enough.
// With a commit, only runs of that one count. The tip itself usually has none:
// the default branch is analyzed once a day.
func (s *scanRun) analyzed(ctx context.Context, commit string) (string, []githubAnalysis, error) {
	runs, err := s.mainRuns(ctx)
	if err != nil {
		return "", nil, err
	}
	all, err := s.mainAnalyses(ctx)
	if err != nil {
		return "", nil, err
	}
	for i := range runs {
		run := &runs[i]
		if deref(run.Conclusion) != "success" || commit != "" && run.Head != commit || elapsed(run.CreatedAt, scanStale) {
			continue
		}
		delivered, err := s.delivered(ctx, run, all)
		if err != nil {
			return "", nil, err
		}
		if !reported(delivered) {
			continue
		}
		if known, err := s.git.commitExists(ctx, s.Layout.RepoDir(s.repo.Path), run.Head); err != nil || !known {
			return "", nil, err
		}
		var analyses []githubAnalysis
		for _, c := range delivered {
			analyses = append(analyses, c.analysis.githubAnalysis)
		}
		return run.Head, analyses, nil
	}
	return "", nil, nil
}

// mainRuns are the recent runs of the workflow that analyzed the default
// branch, newest first. The runs of pushes that the workflow skipped analyzed
// nothing.
func (s *scanRun) mainRuns(ctx context.Context) ([]scanWorkflowRun, error) {
	var runs []scanWorkflowRun
	for page := 1; page <= maxScanPages; page++ {
		var answer struct {
			Runs *[]struct {
				ID         uint64
				URL        string `json:"html_url"`
				Head       string `json:"head_sha"`
				Event      string
				Status     string
				Conclusion *string
				Attempt    uint64 `json:"run_attempt"`
				CreatedAt  string `json:"created_at"`
			} `json:"workflow_runs"`
		}
		if err := s.upstream.github.get(ctx, s.reader, fmt.Sprintf("%s/actions/workflows/%s/runs?branch=%s&per_page=100&page=%d",
			s.root(), githubEscape(s.setting.Workflow, false), githubEscape(s.repo.DefaultBranch, false), page), &answer); err != nil {
			return nil, err
		}
		if answer.Runs == nil {
			return nil, &githubError{0, "GitHub sent no list of workflow runs."}
		}
		for _, x := range *answer.Runs {
			run := scanWorkflowRun{x.ID, x.URL, x.Head, x.Event, x.Status, x.Conclusion, x.Attempt, x.CreatedAt, false}
			// A fork's pull request may come from a branch of the same name.
			if slices.Contains([]string{"schedule", "workflow_dispatch", "push"}, run.Event) && deref(run.Conclusion) != "skipped" {
				runs = append(runs, run)
			}
		}
		if len(*answer.Runs) < 100 {
			break
		}
	}
	slices.SortFunc(runs, func(x, y scanWorkflowRun) int { return cmp.Compare(y.ID, x.ID) })
	count := map[string]int{}
	for i := range runs {
		count[runs[i].Head]++
	}
	for i := range runs {
		runs[i].shared = count[runs[i].Head] > 1
	}
	return runs, nil
}

// asked is whether a run or retry was asked for that GitHub does not show yet.
func (s *scanRun) asked(run *scanWorkflowRun) bool {
	s.upstream.mu.Lock()
	defer s.upstream.mu.Unlock()
	last, found := s.upstream.scans[s.repo.ID]
	return found && time.Since(last.at) < scanRequested && (run == nil && last.run == 0 || run != nil && run.ID == last.run && run.Attempt == last.attempt)
}

// ask sends a request to analyze and remembers it.
func (s *scanRun) ask(ctx context.Context, run *scanWorkflowRun, path string, input any) error {
	who, err := s.upstreamUser(ctx, s.setting.Account)
	if err != nil {
		return err
	}
	resp, err := s.upstream.github.request(ctx, http.MethodPost, who, s.root()+"/actions/"+path, "", input)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return githubFailure(resp, who.token)
	}
	last := scanRequest{at: time.Now()}
	if run != nil {
		last.run, last.attempt = run.ID, run.Attempt
	}
	s.upstream.mu.Lock()
	defer s.upstream.mu.Unlock()
	s.upstream.scans[s.repo.ID] = last
	return nil
}

func (s *scanRun) dispatch(ctx context.Context, run *scanWorkflowRun, branch string, maxPaths int) error {
	return s.ask(ctx, run, "workflows/"+githubEscape(s.setting.Workflow, false)+"/dispatches",
		map[string]any{"ref": branch, "inputs": map[string]string{"max_paths": fmt.Sprint(maxPaths)}})
}

func (s *scanRun) status(ctx context.Context) (*ScanStatus, error) {
	out := &ScanStatus{Tip: s.main, Configurations: []scanConfiguration{}, OpenAlerts: map[string]int{}}
	runs, err := s.mainRuns(ctx)
	if err != nil {
		return nil, err
	}
	if len(runs) > 0 {
		out.Run = &runs[0]
		if out.Run.Attempt < maxScanAttempts {
			out.RetriesLeft = maxScanAttempts - out.Run.Attempt
		}
		all, err := s.mainAnalyses(ctx)
		if err != nil {
			return nil, err
		}
		if out.Configurations, err = s.delivered(ctx, out.Run, all); err != nil {
			return nil, err
		}
	} else {
		for _, category := range s.setting.Categories {
			out.Configurations = append(out.Configurations, scanConfiguration{Category: category, State: scanConfigNotRun})
		}
	}
	out.Overdue = s.setting.Daily && (out.Run == nil || elapsed(out.Run.CreatedAt, scanOverdue))
	out.Complete = reported(out.Configurations)
	alerts, err := s.upstream.github.scanAlerts(ctx, s.reader, s.repo.Upstream.Repository, scanOpen, "ref="+githubEscape(s.mainRef(), false))
	if err != nil {
		return nil, err
	}
	for i := range alerts {
		out.OpenAlerts[alerts[i].view(nil, "").level()]++
	}
	return out, nil
}

func reported(configurations []scanConfiguration) bool {
	return !slices.ContainsFunc(configurations, func(c scanConfiguration) bool { return c.State != scanConfigReported })
}

// delivered is what became of every category in run. It alone decides which
// result belongs to a run: GitHub names neither the run nor the attempt of an
// analysis, so it is the one that arrived for the run's commit since the job
// started that ran last for the category, and, when other runs analyzed the
// commit too, before that job ended. A job that a retry left out keeps the
// result of its own attempt. The workflow runs one analysis of the default
// branch at a time. A category that is not configured counts when the run has it.
func (s *scanRun) delivered(ctx context.Context, run *scanWorkflowRun, analyses []mainAnalysis) ([]scanConfiguration, error) {
	type job struct {
		ID         uint64
		Name       string
		URL        *string `json:"html_url"`
		Status     string
		Conclusion *string
		Attempt    uint64 `json:"run_attempt"`
		StartedAt  string `json:"started_at"`
		EndedAt    string `json:"completed_at"`
		Runner     string `json:"runner_name"`
	}
	jobs, err := githubPages[job](ctx, s.upstream.github, s.reader, fmt.Sprintf("%s/actions/runs/%d/jobs?filter=all&", s.root(), run.ID), "jobs")
	if err != nil {
		return nil, err
	}
	categories := slices.Clone(s.setting.Categories)
	for _, x := range analyses {
		if x.Commit == run.Head {
			categories = appendNew(categories, x.Category)
		}
	}
	out := []scanConfiguration{}
	for i, category := range categories {
		c := scanConfiguration{Category: category, State: scanConfigNotRun}
		// The job is named "... (go/macos-hub)" for "/language:go/macos-hub".
		_, name, _ := strings.Cut(category, ":")
		var latest *job
		for j := range jobs {
			if strings.HasSuffix(jobs[j].Name, "("+name+")") && (latest == nil || jobs[j].Attempt > latest.Attempt) {
				latest = &jobs[j]
			}
		}
		switch {
		case latest == nil && i >= len(s.setting.Categories):
			continue
		case latest == nil:
			if run.Status != "completed" {
				c.State = scanConfigRunning
			}
			out = append(out, c)
			continue
		case latest.Status != "completed":
			c.State, c.job, c.JobURL = scanConfigRunning, latest.ID, latest.URL
			out = append(out, c)
			continue
		}
		c.job, c.JobURL, c.Assigned = latest.ID, latest.URL, ptr(latest.Runner != "")
		// A job can fail after it uploaded its results, which then lack something.
		c.succeeded = deref(latest.Conclusion) == "success"
		started, err := base.ParseRFC3339(latest.StartedAt)
		if err != nil && c.succeeded {
			return nil, &githubError{0, "GitHub sent a workflow job GuildBotics cannot read."}
		}
		if k := slices.IndexFunc(analyses, func(x mainAnalysis) bool {
			at, unread := base.ParseRFC3339(x.CreatedAt)
			ended, endless := base.ParseRFC3339(latest.EndedAt)
			return x.Category == category && x.Commit == run.Head && err == nil && unread == nil && !at.Before(started) &&
				(!run.shared || endless == nil && !at.After(ended))
		}); k >= 0 {
			c.analysis = &analyses[k]
		}
		switch {
		case c.analysis != nil && c.analysis.Error != "":
			c.State, c.Error = scanConfigFailed, ptr(redactUpstream(c.analysis.Error, s.reader.token))
		case c.analysis != nil && c.succeeded:
			c.State, c.AnalysisID, c.Results = scanConfigReported, &c.analysis.ID, &c.analysis.Results
		case c.succeeded:
			c.State = scanConfigMissing
		case deref(latest.Conclusion) == "skipped":
		case deref(latest.Conclusion) == "cancelled":
			c.State = scanConfigCanceled
		default:
			c.State = scanConfigFailed
		}
		out = append(out, c)
	}
	return out, nil
}

// analyze starts the analysis of the default branch when it is due or does not
// have commit yet, and retries only what the newest run did not deliver.
func (s *scanRun) analyze(ctx context.Context, commit string) (*ScanStatus, error) {
	out, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	due := out.Run == nil || out.Overdue
	if commit != "" {
		dir := s.Layout.RepoDir(s.repo.Path)
		landed, err := s.git.commitExists(ctx, dir, commit)
		if err == nil && landed {
			landed, err = s.git.ancestor(ctx, dir, commit, s.main)
		}
		if err != nil {
			return nil, err
		}
		if !landed {
			return nil, errInvalid("%s is not a commit of %s.", commit, s.repo.DefaultBranch)
		}
		if out.Run != nil {
			known, err := s.git.commitExists(ctx, dir, out.Run.Head)
			if err == nil && known {
				known, err = s.git.ancestor(ctx, dir, commit, out.Run.Head)
			}
			if err != nil {
				return nil, err
			}
			due = due || !known
		}
	}
	switch {
	case s.asked(out.Run), out.Run != nil && out.Run.Status != "completed":
		out.Action = "running"
		return out, nil
	case due:
		out.Action = "started"
		return out, s.dispatch(ctx, out.Run, s.repo.DefaultBranch, maxScanFlows)
	case out.Complete:
		out.Action = "none"
		return out, nil
	case out.RetriesLeft == 0:
		out.Action = "exhausted"
		return out, nil
	}
	// GitHub reruns the failed jobs together, but one that succeeded without a
	// usable result only alone, and one that is not there only with the run.
	rerun := fmt.Sprintf("runs/%d/rerun", out.Run.ID)
	for _, c := range out.Configurations {
		if c.State == scanConfigReported || c.job == 0 {
			continue
		}
		if !c.succeeded {
			rerun = fmt.Sprintf("runs/%d/rerun-failed-jobs", out.Run.ID)
			break
		}
		rerun = fmt.Sprintf("jobs/%d/rerun", c.job)
	}
	out.Action = "retried"
	return out, s.ask(ctx, out.Run, rerun, nil)
}

// listed are the alerts of the default branch in state, the most severe first.
func (s *scanRun) listed(ctx context.Context, state string) ([]ScanListed, error) {
	alerts, err := s.upstream.github.scanAlerts(ctx, s.reader, s.repo.Upstream.Repository, state, "ref="+githubEscape(s.mainRef(), false))
	if err != nil {
		return nil, err
	}
	order := map[uint64]int{}
	for i := range alerts {
		rank, security, err := alerts[i].rank()
		if err != nil {
			return nil, err
		}
		if security {
			rank += 10
		}
		order[alerts[i].Number] = rank
	}
	slices.SortFunc(alerts, func(x, y githubScanAlert) int {
		return cmp.Or(order[y.Number]-order[x.Number], cmp.Compare(x.Number, y.Number))
	})
	records, err := s.scansOf(s.repo)
	if err != nil {
		return nil, err
	}
	out := make([]ScanListed, 0, len(alerts))
	for i := range alerts {
		alert := &alerts[i]
		item := ScanListed{codeScanningAlert: alert.view([]string{}, s.reader.token), State: alert.State, UpdatedAt: alert.UpdatedAt,
			Reopened: []string{}, Pulls: s.linking(alert.URL)}
		var rec *scanRecord
		if j := slices.IndexFunc(records, func(r *scanRecord) bool { return r.Alert.Number == alert.Number }); j >= 0 {
			rec = records[j]
			item.Awaits, item.Problem, item.Reopened = rec.awaits(), rec.Problem, rec.Changed
			if alert.State == scanOpen && rec.State == scanDismissed && rec.Intent == nil {
				// Someone opened it again.
				item.Awaits = scanAwaitsPeople
			}
		}
		if alert.State == scanDismissed {
			item.Dismissal = &scanDismissal{alert.DismissedBy.Login, alert.DismissedAt, alert.DismissedReason,
				redactUpstream(alert.DismissedComment, s.reader.token), rec != nil && rec.State == scanDismissed && rec.ours(alert)}
		}
		out = append(out, item)
	}
	return out, nil
}

// linking are the pull requests whose body has the alert's URL.
func (s *scanRun) linking(url string) []scanPull {
	out := []scanPull{}
	for _, p := range s.pulls {
		for rest := p.Body; url != ""; {
			_, after, found := strings.Cut(rest, url)
			if !found {
				break
			}
			if after == "" || after[0] < '0' || after[0] > '9' {
				out = append(out, scanPull{fmt.Sprintf("%s%s/pulls/%d", s.BaseURL, repositoryPage(s.repo.Path), p.Number), p.State, p.Merged, p.Author})
				break
			}
			rest = after
		}
	}
	slices.SortFunc(out, func(x, y scanPull) int { return strings.Compare(x.URL, y.URL) })
	return out
}

// advanceDefault takes an alert that is judged on the default branch one step
// further, on the newest commit that was analyzed completely.
func (s *scanRun) advanceDefault(ctx context.Context, rec *scanRecord) error {
	alert, err := s.alert(ctx, rec.Alert.Number)
	if err != nil {
		return err
	}
	switch {
	case rec.State == scanDismissed && alert.State != scanOpen:
		return s.follow(ctx, rec)
	case alert.State == "fixed":
		return s.drop(rec)
	case rec.State == scanDismissed || alert.State != scanOpen:
		// GuildBotics did not change it: someone decided.
		rec.State = scanExternal
		return s.release(rec)
	}
	if rec.AskedAt != nil && rec.Pull != 0 {
		// The owner was asked on a pull request, before the mode changed.
		rec.answered()
	}
	if rec.AskedAt != nil {
		answered, err := s.ownerAnswered(rec.venue(s.repo), *rec.AskedAt)
		if err != nil || !answered {
			return err
		}
		rec.answered()
		if err = s.saveScan(s.repo, rec); err != nil {
			return err
		}
	}
	head, _, err := s.analyzed(ctx, "")
	if err != nil || head == "" {
		return err
	}
	if rec.Pull != 0 || rec.Head != head {
		if rec.Pull == 0 && rec.Evidence != nil {
			// Its own run is tried again: an earlier analysis does not replace it.
			if earlier, err := s.git.ancestor(ctx, s.Layout.RepoDir(s.repo.Path), head, rec.Head); err != nil || earlier {
				return err
			}
		}
		if err = s.move(ctx, rec, head); err != nil {
			return err
		}
	}
	if rec.Evidence == nil && rec.Problem == nil {
		if ready, err := s.examine(ctx, rec, 0); err != nil || !ready {
			return err
		}
		if err = s.saveScan(s.repo, rec); err != nil {
			return err
		}
	}
	if rec.Evidence != nil && !rec.Evidence.Reported {
		return s.drop(rec)
	}
	if len(rec.Bases) > 0 {
		if done, err := s.restore(ctx, rec); err != nil || done {
			return err
		}
	}
	if rec.Problem != nil {
		return nil
	}
	return s.settle(ctx, rec, nil)
}

// move goes on to a newer analysis. Judgements given meanwhile stay when it
// has nothing that they are not about.
func (s *scanRun) move(ctx context.Context, rec *scanRecord, head string) error {
	var b *scanBasis
	var err error
	if n := len(rec.Judgements); n > 0 && rec.Evidence != nil && rec.Judgements[n-1].Opinion.Verdict == scanFalsePositive {
		if b, err = s.basis(ctx, rec); err != nil {
			return err
		}
	}
	old := *rec
	rec.attach(0, head)
	rec.Landed, rec.Rounds, rec.Again = true, old.Rounds, old.Again
	if b != nil {
		if ready, err := s.examine(ctx, rec, 0); err != nil || !ready {
			return err
		}
		if rec.Evidence != nil && rec.Evidence.Reported && len(b.outdated(rec.Evidence)) == 0 {
			changed, err := b.broken(ctx, s.scanSource(s.repo, rec.Evidence.Tree))
			if err != nil {
				return err
			}
			if len(changed) == 0 {
				// The reviewer has been called since then, not since this analysis.
				rec.Judgements, rec.Requested, rec.Since = old.Judgements, old.Requested, old.Since
			}
		}
	}
	return s.saveScan(s.repo, rec)
}

func (r *scanRecord) venue(repo *Repo) Target {
	return Target{Kind: "ticket", Repo: repo.ID, Number: r.Ticket}
}

func (r *scanRecord) answered() {
	r.AskedAt, r.Rounds, r.Judgements, r.Requested = nil, 0, []scanJudgement{}, ""
}

// tested are the attempts in which the cited tests passed on head. CI does not
// run on every commit of the default branch, so there the newest commit since
// head that it ran on counts; supported compares the code itself.
func (s *scanRun) tested(ctx context.Context, head string, judgements []scanJudgement) ([]string, error) {
	if !s.setting.Daily {
		return s.testedAt(ctx, head, judgements)
	}
	out, err := s.git.runOK(ctx, s.Layout.RepoDir(s.repo.Path), "rev-list", "--first-parent", fmt.Sprintf("--max-count=%d", maxScanTested), s.main, "^"+head)
	if err != nil {
		return nil, err
	}
	var failed, pending error
	for _, commit := range append(strings.Fields(out), head) {
		run, err := read(s.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, s.repo.ID, commit) })
		if err != nil {
			return nil, err
		}
		if run == nil {
			continue
		}
		jobs, err := s.testedAt(ctx, commit, judgements)
		switch err.(type) {
		case nil:
			if failed != nil {
				// They passed before: the default branch has to be repaired first.
				return nil, &scanDelay{failed.Error()}
			}
			return jobs, nil
		case *scanDelay:
			pending = err
		case *scanProblem:
			failed = cmp.Or(failed, err)
		default:
			return nil, err
		}
	}
	return nil, cmp.Or(failed, pending, error(&scanDelay{"CI has not run on the analyzed commit or a later one."}))
}

// callReviewer asks another member for a judgement on the ticket, again after
// a day without one, and the owner in the end.
func (s *scanRun) callReviewer(rec *scanRecord) error {
	if rec.Requested != "" {
		if !elapsed(rec.Since, scanRecheck) {
			return nil
		}
		if rec.Rounds++; rec.Rounds >= maxScanRounds {
			return s.askOwner(rec, nil, "No reviewer judged the alert.")
		}
	}
	able, err := s.reviewers(rec.Judgements[0].By)
	if err != nil {
		return err
	}
	name := ""
	if len(able) > 0 {
		name = able[0]
	}
	t, err := read(s.Store, func(r *store.Reader) (*Ticket, error) { return s.openScanTicket(r, rec) })
	if err != nil {
		return err
	}
	if t != nil && t.Assignee != nil && slices.ContainsFunc(able, sameName(t.Assignee.Name)) {
		name = t.Assignee.Name
	}
	if len(rec.Judgements) == 2 {
		name = rec.Judgements[1].By
	}
	if name == "" {
		return s.askOwner(rec, nil, "No other active member can review the judgement.")
	}
	rec.Requested, rec.Since = name, now()
	return s.tell(rec, nil, "integrations.branvil.api.code_scanning_review", true, "reviewer", name, "repo", s.repo.Path)
}

// openScanTicket is the open ticket on which members are called about rec: one
// for all alerts of the default branch. A question to the owner has a ticket
// that no other alert is on, so that a comment there answers that question alone.
// An alert stays on its ticket while it can, so that none is left without alerts.
func (s *scanRun) openScanTicket(r *store.Reader, rec *scanRecord) (*Ticket, error) {
	entries, err := store.PrefixAll[landingRecord](r, store.Landing, store.Key{}.S("code_scanning").S(s.repo.ID))
	if err != nil {
		return nil, err
	}
	for _, scan := range append([]*scanRecord{rec}, scansIn(entries)...) {
		number := scan.Ticket
		if number == 0 || scan.Repository != s.repo.Upstream.Repository || slices.ContainsFunc(entries, func(x landingRecord) bool {
			return x.Scan.Ticket == number && x.Scan.Alert.Number != rec.Alert.Number && (rec.AskedAt != nil || x.Scan.AskedAt != nil)
		}) {
			continue
		}
		t, err := getRecord[Ticket](r, store.Tickets, itemKey(s.repo.ID, number))
		if err != nil || t != nil && t.State == "open" {
			return t, err
		}
	}
	return nil, nil
}

func scansIn(entries []landingRecord) (out []*scanRecord) {
	for _, entry := range entries {
		out = append(out, entry.Scan)
	}
	return out
}

// release takes the alert off the ticket, and closes the ticket when no other
// alert is on it.
func (s *scanRun) release(rec *scanRecord) error {
	number := rec.Ticket
	rec.Ticket = 0
	if err := s.saveScan(s.repo, rec); err != nil {
		return err
	}
	return s.closeScanTicket(number)
}

func (s *scanRun) closeScanTicket(number uint64) error {
	if number == 0 {
		return nil
	}
	language, err := s.language()
	if err != nil {
		return err
	}
	closed, err := write(s.Store, func(w *store.Writer) (bool, error) {
		entries, err := store.PrefixAll[landingRecord](&w.Reader, store.Landing, store.Key{}.S("code_scanning").S(s.repo.ID))
		if err != nil || slices.ContainsFunc(entries, func(x landingRecord) bool { return x.Scan.Ticket == number }) {
			return false, err
		}
		old, err := getRecord[Ticket](&w.Reader, store.Tickets, itemKey(s.repo.ID, number))
		if err != nil || old == nil || old.State != "open" {
			return false, err
		}
		next, at := *old, now()
		if _, err = setState(&w.Reader, &next, "closed", nil, at); err != nil {
			return false, err
		}
		next.Revision++
		next.UpdatedAt = at
		if _, err = insertComment(w, ticketTarget(old), "branvil", base.T(language, "integrations.branvil.api.code_scanning_settled"), nil); err != nil {
			return false, err
		}
		return true, writeTicket(w, old, &next)
	})
	if err == nil && closed {
		s.publishRepairChanges(s.repo, number)
	}
	return err
}

// onDefaultBranch runs op between the polls of the repository.
func (a *App) onDefaultBranch(ctx context.Context, repo *Repo, op func(context.Context, *scanRun) error) error {
	unlock, err := a.upstream.polls.lock(ctx, repo.ID)
	if err != nil {
		return err
	}
	defer unlock()
	return a.withUpstreamSetting(ctx, repo.ID, func(ctx context.Context, repo *Repo) error {
		setting := a.scanSetting(repo)
		if setting == nil || repo.Archived {
			return agentDiagnostic(base.ServiceFailure, "code_scanning_off")
		}
		s, err := a.startScanRun(ctx, repo, setting)
		if err == nil {
			err = op(ctx, s)
		}
		return upstreamReadError(err, codeScanningAccess)
	})
}

func (a *App) scanStatus(ctx context.Context, repo *Repo) (out *ScanStatus, err error) {
	err = a.onDefaultBranch(ctx, repo, func(ctx context.Context, s *scanRun) error {
		out, err = s.status(ctx)
		return err
	})
	return out, err
}

func (a *App) scanList(ctx context.Context, repo *Repo, state string) (out []ScanListed, err error) {
	err = a.onDefaultBranch(ctx, repo, func(ctx context.Context, s *scanRun) error {
		out, err = s.listed(ctx, state)
		return err
	})
	return out, err
}

// defaultScan is the record of an open alert of the default branch, or a new
// one with the evidence of the newest analysis. It is kept once somebody judges
// the alert.
func (s *scanRun) defaultScan(ctx context.Context, number uint64) (*scanRecord, error) {
	if !s.setting.Daily {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_off")
	}
	rec, err := s.scanOf(s.repo, number)
	if err != nil || rec != nil {
		return rec, err
	}
	alert, err := s.alert(ctx, number)
	if err != nil {
		return nil, err
	}
	head, _, err := s.analyzed(ctx, "")
	if err != nil {
		return nil, err
	}
	rec = &scanRecord{Repository: s.repo.Upstream.Repository, Alert: alert.view([]string{}, s.reader.token), State: scanOpen,
		Landed: true, Bases: []scanBasis{}, Changed: []string{}, Gone: map[string]string{}}
	rec.attach(0, head)
	if alert.State == scanOpen && head != "" {
		_, err = s.examine(ctx, rec, 0)
	}
	if alert.State != scanOpen || rec.Evidence != nil && !rec.Evidence.Reported {
		return nil, agentDiagnostic(base.ServiceFailure, "code_scanning_absent", "alert", fmt.Sprint(number))
	}
	return rec, err
}

func (a *App) defaultAlertView(ctx context.Context, c *caller, repo *Repo, number uint64) (view *ScanAlertView, err error) {
	err = a.onDefaultBranch(ctx, repo, func(ctx context.Context, s *scanRun) error {
		rec, err := s.defaultScan(ctx, number)
		if err != nil {
			return err
		}
		author := ""
		if len(rec.Judgements) > 0 {
			author = rec.Judgements[0].By
		}
		view = rec.shown(c, author)
		return nil
	})
	return view, err
}

func (a *App) judgeDefaultAlert(ctx context.Context, c *caller, repo *Repo, number uint64, head string, o ScanOpinion) (judged *ScanJudged, err error) {
	err = a.onDefaultBranch(ctx, repo, func(ctx context.Context, s *scanRun) error {
		rec, err := s.defaultScan(ctx, number)
		if err != nil {
			return err
		}
		if rec.State != scanOpen {
			return agentDiagnostic(base.ServiceFailure, "code_scanning_absent", "alert", fmt.Sprint(number))
		}
		if rec.Pull != 0 || rec.Head != head {
			return agentDiagnostic(base.ServiceFailure, "code_scanning_moved")
		}
		author := c.name()
		if len(rec.Judgements) > 0 {
			author = rec.Judgements[0].By
		}
		judged, err = s.record(ctx, c, rec, rec.venue(s.repo), author, o)
		return err
	})
	return judged, err
}

// AnalyzeDefaultBranch starts or completes the CodeQL analysis of the default
// branch, which has to include commit when one is given.
func (a *Agent) AnalyzeDefaultBranch(ctx context.Context, repo, commit string) (*ScanStatus, error) {
	if commit != "" && !oid(commit) {
		return nil, base.ErrServiceInvalidParameters
	}
	return agentRepoWrite(ctx, a, repo, "code_scanning_analyze", func(c *caller, repo *Repo) (out *ScanStatus, err error) {
		err = a.app.onDefaultBranch(ctx, repo, func(ctx context.Context, s *scanRun) error {
			out, err = s.analyze(ctx, commit)
			return upstreamReadError(err, scanActionsAccess)
		})
		return out, err
	})
}

// JudgeDefaultAlert records the caller's judgement of a CodeQL alert of the
// default branch.
func (a *Agent) JudgeDefaultAlert(ctx context.Context, repo string, alert uint64, head, body string) (*ScanJudged, error) {
	return agentRepoWrite(ctx, a, repo, "code_scanning_judge", func(c *caller, repo *Repo) (*ScanJudged, error) {
		var o ScanOpinion
		if err := decodeBody([]byte(body), &o); err != nil {
			return nil, err
		}
		return a.app.judgeDefaultAlert(ctx, c, repo, alert, head, o)
	})
}

func agentRepoWrite[T any](ctx context.Context, a *Agent, path, operation string, fn func(*caller, *Repo) (T, error)) (T, error) {
	var zero T
	if err := a.CheckPush(path); err != nil {
		return zero, err
	}
	return agentCall(ctx, a, operation, func(c *caller) (T, error) {
		repo, err := a.app.visible(c, path)
		if err != nil {
			return zero, err
		}
		return fn(c, repo)
	})
}

// readDefaultScans answers the reads of the default branch's code scanning.
func (a *Agent) readDefaultScans(ctx context.Context, c *caller, resource Resource, path string, q readConditions, cursor string) (ReadPage, error) {
	if err := a.CheckPush(path); err != nil {
		return ReadPage{}, err
	}
	repo, err := a.app.visible(c, path)
	if err != nil {
		return ReadPage{}, err
	}
	switch resource {
	case CodeScanningStatus:
		v, err := a.app.scanStatus(ctx, repo)
		if err != nil {
			return ReadPage{}, err
		}
		return agentDetail(v, nil)
	case CodeScanningAlert:
		number, _ := strconv.ParseUint(q.id, 10, 64)
		v, err := a.app.defaultAlertView(ctx, c, repo, number)
		if err != nil {
			return ReadPage{}, err
		}
		return agentDetail(v, nil)
	}
	items, err := a.app.scanList(ctx, repo, q.state)
	if err != nil {
		return ReadPage{}, err
	}
	return readOffset(items, q.limit, cursor)
}

// readOffset is the page of items that starts where cursor says.
func readOffset[T any](items []T, limit int, cursor string) (ReadPage, error) {
	var offset uint64
	if cursor != "" {
		var err error
		if offset, err = strconv.ParseUint(cursor, 10, 64); err != nil {
			return ReadPage{}, base.ErrServiceInvalidContinuation
		}
	}
	start := int(min(offset, uint64(len(items))))
	end := min(start+limit, len(items))
	result := Page[T]{Items: items[start:end]}
	if end < len(items) {
		result.NextCursor = ptr(strconv.Itoa(end))
	}
	return readPageOf(result, nil)
}
