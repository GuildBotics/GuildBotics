package branvil

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
)

const (
	codeQL = "CodeQL"
	// codeScanningApp owns the check that reports the results of an analysis,
	// as opposed to the workflow jobs that run the analysis.
	codeScanningApp = "github-advanced-security"

	scanBlocking    = "blocking"
	scanNotBlocking = "not_blocking"
	scanPending     = "pending"
	scanUnknown     = "unknown"

	maxScanAlerts    = 20
	maxScanPaths     = 3
	maxScanPathSteps = 30
)

const codeScanningAccess = "Check that the reader's account can read the repository's code scanning alerts: a GitHub App or a fine-grained token needs Repository permissions → Code scanning alerts: Read-only (an App's added permission must be approved on the installation), a classic token the security_events (or repo) scope."

// codeScanning is GitHub's verdict on the CodeQL results of one published
// head. Only blocking carries alerts; unknown is a verdict GuildBotics could
// not read, never the absence of findings.
type codeScanning struct {
	Head  string  `json:"head_sha"`
	State string  `json:"state"`
	Error *string `json:"error"`
	// CheckID is the host check that reports the results, if there is one. A
	// check that ended without results, such as a cancelled one, is not.
	CheckID string `json:"check_id,omitzero"`
	// Numbers are every blocking alert; Alerts describes the first of them.
	Numbers []uint64            `json:"alert_numbers"`
	Alerts  []codeScanningAlert `json:"alerts"`
	// Undetermined are alerts that may or may not be why a required check
	// failed: GitHub does not say which alerts fail it.
	Undetermined []codeScanningAlert `json:"undetermined,omitzero"`
}

type codeScanningAlert struct {
	Number           uint64  `json:"number"`
	URL              string  `json:"url"`
	Rule             string  `json:"rule_id"`
	Description      string  `json:"description"`
	Severity         string  `json:"severity"`
	SecuritySeverity *string `json:"security_severity"`
	Path             string  `json:"path"`
	StartLine        uint64  `json:"start_line"`
	EndLine          uint64  `json:"end_line"`
	Message          string  `json:"message"`
	Ref              string  `json:"ref"`
	Commit           string  `json:"commit_sha"`
	Category         string  `json:"category"`
	// BlockedBy is what makes the alert block: ruleset, required_check, or
	// reevaluation, when this pull request changed what its dismissal rests on.
	BlockedBy []string `json:"blocked_by"`
	// Changed is what the pull request changed of it.
	Changed []string `json:"changed,omitzero"`
	// Awaits is who the alert waits for where GuildBotics judges alerts, and
	// Unready why it leaves this one to people.
	Awaits  string  `json:"awaits,omitzero"`
	Unready *string `json:"unready,omitzero"`
	// Paths are the steps from a source to the alert, read on request. An
	// alert without a data flow has none; PathsError tells an unread path.
	Paths      *[]codeScanningPath `json:"paths,omitzero"`
	PathsError *string             `json:"paths_error,omitzero"`
}

type codeScanningPath struct {
	Steps     []codeScanningStep `json:"steps"`
	Truncated bool               `json:"truncated"`
}

type codeScanningStep struct {
	Path    string `json:"path"`
	Line    uint64 `json:"line"`
	Message string `json:"message"`
}

func (a codeScanningAlert) place() string { return fmt.Sprintf("%s:%d", a.Path, a.StartLine) }

func (a codeScanningAlert) row() string {
	return fmt.Sprintf("- [#%d](%s) `%s` (%s) `%s`", a.Number, a.URL, a.Rule, a.level(), a.place())
}

func (a codeScanningAlert) level() string {
	if a.SecuritySeverity != nil {
		return *a.SecuritySeverity
	}
	return a.Severity
}

type githubScanAlert struct {
	Number uint64
	URL    string `json:"html_url"`
	State  string
	Rule   struct {
		ID, Description, Severity string
		Full                      string  `json:"full_description"`
		SecuritySeverity          *string `json:"security_severity_level"`
	}
	DismissedBy      struct{ Login string } `json:"dismissed_by"`
	UpdatedAt        string                 `json:"updated_at"`
	DismissedAt      string                 `json:"dismissed_at"`
	DismissedReason  string                 `json:"dismissed_reason"`
	DismissedComment string                 `json:"dismissed_comment"`
	Instance         struct {
		Ref, Category string
		Commit        string `json:"commit_sha"`
		Message       struct{ Text string }
		Location      struct {
			Path      string
			StartLine uint64 `json:"start_line"`
			EndLine   uint64 `json:"end_line"`
		}
	} `json:"most_recent_instance"`
}

type githubScanThreshold struct {
	Tool     string
	Alerts   string `json:"alerts_threshold"`
	Security string `json:"security_alerts_threshold"`
}

type githubBranchRule struct {
	Type       string
	Parameters struct {
		Tools  *[]githubScanThreshold      `json:"code_scanning_tools"`
		Checks *[]struct{ Context string } `json:"required_status_checks"`
	}
}

// scanPolicy is what the default branch asks of CodeQL.
type scanPolicy struct {
	thresholds []githubScanThreshold
	required   bool
}

// readScanPolicy tells a branch that asks nothing of CodeQL from one whose
// rules GuildBotics cannot read, which is an error.
func (g *githubHost) readScanPolicy(ctx context.Context, who upstreamUser, root, branch string) (*scanPolicy, error) {
	rules, err := githubPages[githubBranchRule](ctx, g, who, root+"/rules/branches/"+branch+"?", "")
	if err != nil {
		return nil, err
	}
	var protected struct {
		Protected  *bool
		Protection struct {
			Required struct{ Contexts *[]string } `json:"required_status_checks"`
		}
	}
	if err = g.get(ctx, who, root+"/branches/"+branch, &protected); err != nil {
		return nil, err
	}
	unread := &githubError{0, "GitHub sent branch rules GuildBotics cannot read."}
	policy := &scanPolicy{}
	if contexts := protected.Protection.Required.Contexts; contexts != nil {
		policy.required = slices.Contains(*contexts, codeQL)
	} else if protected.Protected == nil || *protected.Protected {
		return nil, unread
	}
	for _, rule := range rules {
		switch rule.Type {
		case "":
			return nil, unread
		case "code_scanning":
			if rule.Parameters.Tools == nil {
				return nil, unread
			}
			for _, tool := range *rule.Parameters.Tools {
				switch tool.Tool {
				case "":
					return nil, unread
				case codeQL:
					policy.thresholds = append(policy.thresholds, tool)
				}
			}
		case "required_status_checks":
			if rule.Parameters.Checks == nil {
				return nil, unread
			}
			for _, check := range *rule.Parameters.Checks {
				if check.Context == "" {
					return nil, unread
				}
				policy.required = policy.required || check.Context == codeQL
			}
		}
	}
	return policy, nil
}

var errScanLevel = &githubError{0, "GitHub sent a code scanning threshold or severity GuildBotics cannot read."}

// rank orders the severity of an alert. Security alerts have their own scale,
// which does not compare with that of the others.
func (alert *githubScanAlert) rank() (rank int, security bool, err error) {
	level := alert.Rule.Severity
	levels := map[string]int{"error": 3, "warning": 2, "note": 1, "none": 0}
	if security = alert.Rule.SecuritySeverity != nil; security {
		level = *alert.Rule.SecuritySeverity
		levels = map[string]int{"critical": 4, "high": 3, "medium": 2, "low": 1}
	}
	rank, known := levels[level]
	if !known {
		return 0, security, errScanLevel
	}
	return rank, security, nil
}

// stops is whether the threshold blocks the alert. A level GuildBotics does
// not know is an error: it must not pass for a finding below the threshold.
func (t githubScanThreshold) stops(alert *githubScanAlert) (bool, error) {
	rank, security, err := alert.rank()
	if err != nil {
		return false, err
	}
	threshold := t.Alerts
	thresholds := map[string]int{"none": 4, "errors": 3, "errors_and_warnings": 2, "all": 0}
	if security {
		threshold = t.Security
		thresholds = map[string]int{"none": 5, "critical": 4, "high_or_higher": 3, "medium_or_higher": 2, "all": 0}
	}
	least, known := thresholds[threshold]
	if !known {
		return false, errScanLevel
	}
	return rank >= least, nil
}

// failsCheck returns the rank from which the alerts certainly failed the
// results check. The repository setting that decides it is not readable, but
// it is a minimum severity, so the most severe alerts are among the causes.
// Alerts on both scales leave open which scale failed the check.
func failsCheck(alerts []githubScanAlert) (least int, certain bool, err error) {
	var scale bool
	certain = len(alerts) > 0
	for i := range alerts {
		rank, security, err := alerts[i].rank()
		if err != nil {
			return 0, false, err
		}
		if i > 0 && security != scale {
			certain = false
		}
		scale, least = security, max(least, rank)
	}
	return least, certain, nil
}

// readCodeScanning judges whether CodeQL results stop the merge of the pushed
// head. check is the head's results check, nil when GitHub shows none.
func (a *App) readCodeScanning(ctx context.Context, who upstreamUser, repo *Repo, x *publishedPull, host *githubPull, check *githubCheckRun) {
	previous := x.CodeScanning
	x.CodeScanning = nil
	if x.State != "open" || x.Pushed == nil || host.Head.SHA != *x.Pushed || !x.matches(repo.Upstream) {
		return
	}
	scan := &codeScanning{Head: *x.Pushed, State: scanPending, Numbers: []uint64{}, Alerts: []codeScanningAlert{}}
	x.CodeScanning = scan
	keep := func() {
		if previous != nil && previous.Head == scan.Head {
			x.CodeScanning = previous
		}
	}
	if check != nil && (check.Status != "completed" || slices.Contains([]string{"success", "neutral", "failure"}, deref(check.Conclusion))) {
		scan.CheckID = strconv.FormatUint(check.ID, 10)
	}
	// Until the analysis of this head has ended, nothing about it is known,
	// however GitHub describes the merge meanwhile.
	if !x.ChecksSettled || check != nil && check.Status != "completed" || check == nil && x.ChecksRegisteredBy != nil {
		return
	}
	allowed := func(state string) bool { return slices.Contains([]string{"clean", "unstable", "has_hooks"}, state) }
	state := host.MergeableState
	var err error
	if allowed(state) && scan.CheckID != "" && (previous == nil || previous.Head != scan.Head || previous.State != scanNotBlocking) {
		// The merge state was read before the checks, so it may predate the
		// end of the analysis. Only one read after it can clear the findings.
		var again githubPull
		if err = a.upstream.github.get(ctx, who, fmt.Sprintf("/repos/%s/pulls/%d", x.Repository, *x.Number), &again); err == nil && again.Head.SHA != scan.Head {
			return
		}
		state = again.MergeableState
	}
	if err == nil {
		switch {
		case allowed(state):
			scan.State = scanNotBlocking
			return
		case state == "blocked", state == "behind":
			// An outdated head is named before the findings that also block it.
			err = a.judgeCodeScanning(ctx, who, repo, x, scan, check)
		default:
			// GitHub is still computing, or names another obstacle first.
			keep()
			return
		}
	}
	if err == nil {
		return
	}
	why := err.Error()
	if e, ok := err.(*githubError); ok && slices.Contains([]int{401, 403, 404}, e.status) {
		why += " " + codeScanningAccess
	} else if ok && (e.status == 429 || e.status >= 500) {
		// An outage says nothing about the findings; the next poll reads again.
		scan.State, scan.Error = scanPending, &why
		keep()
		if x.Error == nil {
			x.Error = &why
		}
		return
	}
	scan.State, scan.Error = scanUnknown, &why
	scan.Numbers, scan.Alerts = []uint64{}, []codeScanningAlert{}
	if x.Error == nil {
		x.Error = &why
	}
}

func (a *App) judgeCodeScanning(ctx context.Context, who upstreamUser, repo *Repo, x *publishedPull, scan *codeScanning, check *githubCheckRun) error {
	g := a.upstream.github
	root := "/repos/" + x.Repository
	policy, err := g.readScanPolicy(ctx, who, root, githubEscape(repo.DefaultBranch, false))
	if err != nil {
		return err
	}
	if len(policy.thresholds) == 0 && !policy.required {
		scan.State = scanNotBlocking
		return nil
	}
	if check == nil {
		return nil
	}
	if scan.CheckID == "" {
		return &githubError{0, fmt.Sprintf("The %s check ended as %s without a verdict.", codeQL, deref(check.Conclusion))}
	}
	failed := deref(check.Conclusion) == "failure"
	if len(policy.thresholds) == 0 && !failed {
		scan.State = scanNotBlocking
		return nil
	}
	alerts, err := g.scanAlerts(ctx, who, x.Repository, scanOpen, fmt.Sprintf("pr=%d", *x.Number))
	if err != nil {
		return err
	}
	// A finding the base already has is not the pull request's.
	existing, err := g.scanAlerts(ctx, who, x.Repository, scanOpen, "ref="+githubEscape("refs/heads/"+repo.DefaultBranch, false))
	if err != nil {
		return err
	}
	known := map[uint64]bool{}
	for _, alert := range existing {
		known[alert.Number] = true
	}
	var introduced []githubScanAlert
	var outdated []string
	current := map[string]bool{}
	for _, alert := range alerts {
		if alert.Number == 0 {
			return &githubError{0, "GitHub sent a code scanning alert GuildBotics cannot read."}
		}
		if known[alert.Number] {
			continue
		}
		at := alert.Instance
		if _, read := current[at.Commit]; !read {
			if current[at.Commit], err = g.analyzes(ctx, who, root, at.Commit, scan.Head); err != nil {
				return err
			}
		}
		if !current[at.Commit] || !strings.HasPrefix(at.Ref, fmt.Sprintf("refs/pull/%d/", *x.Number)) {
			outdated = append(outdated, fmt.Sprintf("#%d", alert.Number))
			continue
		}
		introduced = append(introduced, alert)
	}
	if failed && len(introduced)+len(outdated) == 0 {
		return &githubError{0, fmt.Sprintf("The %s check failed, but GitHub lists no alert this pull request introduces.", codeQL)}
	}
	least, certain, err := failsCheck(introduced)
	if err != nil {
		return err
	}
	var undetermined []codeScanningAlert
	for i := range introduced {
		alert := &introduced[i]
		var by []string
		for _, threshold := range policy.thresholds {
			stops, err := threshold.stops(alert)
			if err != nil {
				return err
			}
			if stops {
				by = []string{"ruleset"}
			}
		}
		if policy.required && failed {
			rank, _, err := alert.rank()
			if err != nil {
				return err
			}
			if certain && len(outdated) == 0 && rank == least {
				by = append(by, "required_check")
			} else if by == nil {
				if len(undetermined) < maxScanAlerts {
					undetermined = append(undetermined, alert.view([]string{}, who.token))
				}
				continue
			}
		}
		if by == nil {
			continue
		}
		scan.Numbers = append(scan.Numbers, alert.Number)
		if len(scan.Alerts) < maxScanAlerts {
			scan.Alerts = append(scan.Alerts, alert.view(by, who.token))
		}
	}
	slices.Sort(scan.Numbers)
	scan.Undetermined = undetermined
	switch {
	case len(scan.Numbers) > 0:
		scan.State = scanBlocking
	case len(scan.Undetermined) > 0, policy.required && failed:
		return &githubError{0, fmt.Sprintf("The required %s check failed, but GitHub does not say which alerts failed it.", codeQL)}
	case len(outdated) > 0:
		// They say nothing about this head; the next poll reads again.
		scan.Error = ptr(fmt.Sprintf("GitHub's alerts %s do not describe the current head yet.", strings.Join(outdated, ", ")))
	default:
		scan.State = scanNotBlocking
	}
	return nil
}

// analyzes is whether an analysis of commit is one of head: of head itself, or
// of GitHub's test merge, whose second parent is the head it merges. The test
// merge is not compared with the pull request's current one, which changes
// with the base without a new analysis.
func (g *githubHost) analyzes(ctx context.Context, who upstreamUser, root, commit, head string) (bool, error) {
	if commit == "" || commit == head {
		return commit != "", nil
	}
	var merge struct{ Parents []struct{ SHA string } }
	err := g.get(ctx, who, root+"/git/commits/"+githubEscape(commit, false), &merge)
	if e, ok := err.(*githubError); ok && e.status == 404 {
		return false, nil
	}
	return err == nil && len(merge.Parents) == 2 && merge.Parents[1].SHA == head, err
}

func (g *githubHost) scanAlerts(ctx context.Context, who upstreamUser, repository, state, scope string) ([]githubScanAlert, error) {
	return githubPages[githubScanAlert](ctx, g, who,
		"/repos/"+repository+"/code-scanning/alerts?tool_name="+codeQL+"&state="+state+"&sort=created&direction=asc&"+scope+"&", "")
}

func (alert *githubScanAlert) view(by []string, token string) codeScanningAlert {
	at := alert.Instance
	return codeScanningAlert{Number: alert.Number, URL: alert.URL, Rule: alert.Rule.ID, Description: redactUpstream(alert.Rule.Description, token),
		Severity: alert.Rule.Severity, SecuritySeverity: alert.Rule.SecuritySeverity, Path: at.Location.Path, StartLine: at.Location.StartLine,
		EndLine: at.Location.EndLine, Message: redactUpstream(at.Message.Text, token), Ref: at.Ref, Commit: at.Commit, Category: at.Category, BlockedBy: by}
}

// codeScanningOf is the verdict on head, nil when GitHub gave none for it.
func codeScanningOf(repo *Repo, p *Pull, head string) (*codeScanning, error) {
	x, err := publication(p)
	if err != nil || x == nil || !x.matches(repo.Upstream) || x.CodeScanning == nil || x.CodeScanning.Head != head {
		return nil, err
	}
	return x.CodeScanning, nil
}

// told identifies what the author is told of a verdict: the blocking or the
// undetermined alerts of a head, or "" when none block. ok is false while there
// is no verdict to tell, and for a head without results: it does not show that
// findings were resolved.
func (s *codeScanning) told() (key string, ok bool) {
	switch s.State {
	case scanNotBlocking:
		return "", s.CheckID != ""
	case scanBlocking:
		return s.Head + ":" + strings.Trim(fmt.Sprint(s.Numbers), "[]"), true
	}
	if len(s.Undetermined) == 0 {
		return "", false
	}
	key = s.Head + ":undetermined"
	for _, alert := range s.Undetermined {
		key += fmt.Sprintf(" %d", alert.Number)
	}
	return key, true
}

func (s *codeScanning) notice(language string) string {
	if s.State == scanNotBlocking {
		return base.T(language, "integrations.branvil.api.code_scanning_cleared", "head", s.Head)
	}
	key, alerts, count := "integrations.branvil.api.code_scanning_blocking", s.Alerts, len(s.Numbers)
	if s.State != scanBlocking {
		key, alerts, count = "integrations.branvil.api.code_scanning_undetermined", s.Undetermined, len(s.Undetermined)
	}
	var rows []string
	for _, alert := range alerts {
		rows = append(rows, alert.row())
		if len(alert.Changed) > 0 {
			rows = append(rows, base.T(language, "integrations.branvil.api.code_scanning_reopened", "changed", scanList(alert.Changed)))
		}
		switch {
		case alert.Unready != nil:
			rows = append(rows, base.T(language, "integrations.branvil.api.code_scanning_unready", "why", *alert.Unready))
		case alert.Awaits == scanAwaitsAuthor:
			rows = append(rows, base.T(language, "integrations.branvil.api.code_scanning_judge"))
		}
	}
	return base.T(language, key, "head", s.Head,
		"count", strconv.Itoa(count), "alerts", strings.Join(rows, "\n"))
}

type githubAnalysis struct {
	ID       uint64 `json:"id"`
	Category string `json:"category"`
	Commit   string `json:"commit_sha"`
	Error    string `json:"error,omitzero"`
	// Key and Environment tell the workflow, the job and its matrix values.
	Key         string `json:"analysis_key,omitzero"`
	Environment string `json:"environment,omitzero"`
	Tool        struct {
		Version *string `json:"version,omitzero"`
	} `json:"tool,omitzero"`
}

type githubSARIF struct {
	Runs []struct {
		Results []sarifResult
		// Properties has the limit that the workflow states with
		// --sarif-run-property=maxPaths=<n>.
		Properties struct {
			MaxPaths string `json:"maxPaths"`
		}
		Tool struct {
			Extensions []struct {
				Name    string
				Version string `json:"semanticVersion"`
			}
		}
	}
}

type sarifResult struct {
	RuleID     string `json:"ruleId"`
	Properties struct {
		Alert uint64 `json:"github/alertNumber"`
	}
	Locations []sarifPhysical
	CodeFlows []struct {
		ThreadFlows []struct {
			Locations []struct{ Location sarifPhysical }
		}
	}
}

type sarifPhysical struct {
	Physical struct {
		Artifact struct{ URI string }       `json:"artifactLocation"`
		Region   struct{ StartLine uint64 } `json:"region"`
	} `json:"physicalLocation"`
	Message struct{ Text string }
}

func (at *sarifPhysical) step(token string) codeScanningStep {
	file := at.Physical.Artifact.URI
	if decoded, err := url.PathUnescape(file); err == nil {
		file = decoded
	}
	return codeScanningStep{Path: file, Line: at.Physical.Region.StartLine, Message: redactUpstream(at.Message.Text, token)}
}

// flowPath shortens a data flow for reading. Its ends, the source and the
// sink, matter most.
func flowPath(locations []struct{ Location sarifPhysical }, token string) codeScanningPath {
	path := codeScanningPath{Steps: []codeScanningStep{}}
	for i := range locations {
		if n := len(locations); n > maxScanPathSteps && i >= maxScanPathSteps/2 && i < n-maxScanPathSteps/2 {
			path.Truncated = true
			continue
		}
		path.Steps = append(path.Steps, locations[i].Location.step(token))
	}
	return path
}

// described are the alerts of a verdict that carry details.
func (s *codeScanning) described() (alerts []*codeScanningAlert) {
	for _, list := range [][]codeScanningAlert{s.Alerts, s.Undetermined} {
		for i := range list {
			alerts = append(alerts, &list[i])
		}
	}
	return alerts
}

// readScanPaths completes the alerts of scan with their data flows. An alert
// whose flow could not be read says why.
func (a *App) readScanPaths(ctx context.Context, repo *Repo, number uint64, scan *codeScanning) error {
	who, err := a.upstreamUser(ctx, repo.Upstream.Reader.Member)
	reports := map[uint64]*githubSARIF{}
	budget := MaxAgentPageBytes / 4
	for _, alert := range scan.described() {
		var paths []codeScanningPath
		failure := err
		if failure == nil {
			paths, failure = a.upstream.github.scanPaths(ctx, who, repo.Upstream.Repository, number, alert, reports)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if failure == nil {
			size, err := agentJSONSize(paths)
			if err != nil {
				return err
			}
			if budget -= size; budget < 0 {
				failure = &githubError{0, "The path is too long to include."}
			}
		}
		if failure != nil {
			alert.PathsError = ptr(upstreamErrorMessage(failure))
			continue
		}
		alert.Paths = &paths
	}
	return nil
}

func (g *githubHost) scanPaths(ctx context.Context, who upstreamUser, repository string, number uint64, alert *codeScanningAlert, reports map[uint64]*githubSARIF) ([]codeScanningPath, error) {
	unread := &githubError{0, "GitHub has no analysis of this pull request that reports the alert."}
	if !strings.HasPrefix(alert.Ref, fmt.Sprintf("refs/pull/%d/", number)) {
		return nil, unread
	}
	root := "/repos/" + repository + "/code-scanning/analyses"
	analyses, err := githubPages[githubAnalysis](ctx, g, who, root+"?tool_name="+codeQL+"&ref="+githubEscape(alert.Ref, false)+"&", "")
	if err != nil {
		return nil, err
	}
	for _, analysis := range analyses {
		if analysis.Commit != alert.Commit || analysis.Category != alert.Category {
			continue
		}
		report := reports[analysis.ID]
		if report == nil {
			report = new(githubSARIF)
			if err := g.sarif(ctx, who, fmt.Sprintf("%s/%d", root, analysis.ID), report); err != nil {
				return nil, err
			}
			reports[analysis.ID] = report
		}
		for _, run := range report.Runs {
			for _, result := range run.Results {
				if result.Properties.Alert != alert.Number {
					continue
				}
				paths := []codeScanningPath{}
				for _, flow := range result.CodeFlows {
					for _, thread := range flow.ThreadFlows {
						if len(paths) == maxScanPaths {
							return paths, nil
						}
						paths = append(paths, flowPath(thread.Locations, who.token))
					}
				}
				return paths, nil
			}
		}
	}
	return nil, unread
}

func (g *githubHost) sarif(ctx context.Context, who upstreamUser, path string, out any) error {
	resp, err := g.requestAs(ctx, http.MethodGet, who, path, "", "application/sarif+json", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return githubFailure(resp, who.token)
	}
	body, err := githubBody(resp)
	if err != nil {
		return err
	}
	return githubDecode(body, out)
}
