package branvil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"guildbotics/go/internal/base"
)

type HostCheck struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Conclusion  *string `json:"conclusion"`
	URL         *string `json:"url"`
	Summary     *string `json:"summary"`
	StartedAt   *string `json:"started_at"`
	CompletedAt *string `json:"completed_at"`
}

func (c HostCheck) succeeded() bool {
	return c.Status == "completed" && c.Conclusion != nil && (*c.Conclusion == "success" || *c.Conclusion == "neutral" || *c.Conclusion == "skipped")
}

type githubCheckRun struct {
	ID          uint64
	Name        string
	Status      string
	Conclusion  *string
	URL         *string `json:"html_url"`
	StartedAt   *string `json:"started_at"`
	CompletedAt *string `json:"completed_at"`
	Output      struct{ Title *string }
	Suite       struct{ ID uint64 } `json:"check_suite"`
}

func (r githubCheckRun) check() HostCheck {
	status := r.Status
	if status == "" {
		status = "queued"
	}
	return HostCheck{strconv.FormatUint(r.ID, 10), r.Name, status, r.Conclusion, r.URL, r.Output.Title, r.StartedAt, r.CompletedAt}
}

type githubWorkflow struct {
	ID           uint64
	Name, Status string
	Conclusion   *string
	URL          *string `json:"html_url"`
	SuiteID      uint64  `json:"check_suite_id"`
}
type githubSuite struct {
	Status string
	Count  uint64 `json:"latest_check_runs_count"`
}

func githubPages[T any](ctx context.Context, g *githubHost, who upstreamUser, path, key string) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var body map[string]json.RawMessage
		if err := g.get(ctx, who, fmt.Sprintf("%sper_page=100&page=%d", path, page), &body); err != nil {
			return nil, err
		}
		var items []T
		if err := githubDecode(body[key], &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < 100 {
			return all, nil
		}
	}
}

func (a *App) readGitHubChecks(ctx context.Context, who upstreamUser, x *publishedPull) {
	if x.Pushed == nil {
		return
	}
	g := a.upstream.github
	head := *x.Pushed
	repoPath := "/repos/" + x.Repository
	at := repoPath + "/commits/" + githubEscape(head, false)
	failure := func(err error) {
		why := err.Error()
		if x.Error == nil {
			x.Error = &why
		}
		x.ChecksSettled = false
		x.MergeableHead = nil
	}
	workflows, err := githubPages[githubWorkflow](ctx, g, who, repoPath+"/actions/runs?head_sha="+githubEscape(head, false)+"&", "workflow_runs")
	if err != nil {
		if e, ok := errors.AsType[*githubError](err); ok && e.accessDenied() {
			err = fmt.Errorf("%w %s", err, base.T("en", "integrations.branvil.api.github_actions_access"))
		}
		failure(err)
		return
	}
	suites, err := githubPages[githubSuite](ctx, g, who, at+"/check-suites?", "check_suites")
	if err != nil {
		failure(err)
		return
	}
	runs, err := githubPages[githubCheckRun](ctx, g, who, at+"/check-runs?", "check_runs")
	if err != nil {
		failure(err)
		return
	}
	history, err := githubPages[githubCheckRun](ctx, g, who, at+"/check-runs?filter=all&", "check_runs")
	if err != nil {
		failure(err)
	}
	present := map[uint64]bool{}
	checks := []HostCheck{}
	for _, run := range runs {
		if run.ID == 0 || run.Name == "" {
			continue
		}
		checks = append(checks, run.check())
		present[run.Suite.ID] = true
	}
	settled := true
	for _, wf := range workflows {
		settled = settled && wf.Status == "completed"
		if present[wf.SuiteID] || wf.Status != "completed" {
			continue
		}
		summary := "The workflow run has no job"
		name := wf.Name
		if name == "" {
			name = "workflow"
		}
		c := HostCheck{ID: fmt.Sprintf("run-%d", wf.ID), Name: name, Status: wf.Status, Conclusion: wf.Conclusion, URL: wf.URL, Summary: &summary}
		if !c.succeeded() {
			checks = append(checks, c)
		}
	}
	for _, suite := range suites {
		settled = settled && (suite.Status == "completed" || suite.Count == 0)
	}
	if x.ChecksRegisteredBy != nil {
		if *x.ChecksRegisteredBy <= now() {
			x.ChecksRegisteredBy = nil
		}
	}
	x.Checks, x.ChecksSettled = checks, settled && err == nil
	for _, run := range history {
		if run.ID > 0 && run.Name != "" {
			x.rememberCheck(head, run.check())
		}
	}
	for _, check := range checks {
		x.rememberCheck(head, check)
	}
	for previous, checks := range x.CheckHistory {
		if previous == head {
			continue
		}
		for _, check := range checks {
			if check.Status != "completed" {
				a.rememberGitHubHistory(ctx, who, x, previous)
				break
			}
		}
	}
}

func (p *publishedPull) rememberCheck(head string, check HostCheck) {
	if p.CheckHistory[head] == nil {
		p.CheckHistory[head] = make(map[string]HostCheck)
	}
	p.CheckHistory[head][check.ID] = check
}

func (a *App) rememberGitHubHistory(ctx context.Context, who upstreamUser, x *publishedPull, head string) {
	path := "/repos/" + x.Repository + "/commits/" + githubEscape(head, false) + "/check-runs?filter=all&"
	runs, err := githubPages[githubCheckRun](ctx, a.upstream.github, who, path, "check_runs")
	if err != nil {
		return
	}
	for _, run := range runs {
		if run.ID > 0 && run.Name != "" {
			x.rememberCheck(head, run.check())
		}
	}
}
