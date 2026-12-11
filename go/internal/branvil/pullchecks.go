package branvil

import (
	"context"
	"encoding/json/jsontext"
	"strconv"
)

type pullChecks struct {
	Head            string           `json:"head_sha"`
	Base            string           `json:"base_sha"`
	Behind          *uint64          `json:"behind_by"`
	Conflicts       *[]string        `json:"conflicts"`
	Checks          []jsontext.Value `json:"checks"`
	Required        *HeadChecks      `json:"required_checks"`
	RequiredNames   []string         `json:"required_names"`
	ChecksExpected  bool             `json:"checks_expected"`
	BaseChecks      uint64           `json:"base_checks"`
	BaseFailure     *jsontext.Value  `json:"base_failure"`
	MergeChecks     *jsontext.Value  `json:"merge_checks"`
	PostMergeChecks *jsontext.Value  `json:"post_merge_checks"`
}

func (a *App) getPullChecks(ctx context.Context, c *caller, path string, number uint64) (*pullChecks, error) {
	repo, pull, err := a.visiblePull(c, path, number)
	if err != nil {
		return nil, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	view := &pullChecks{Head: headOf(pull, tips), Base: tips[pull.Base], MergeChecks: pull.MergeChecks,
		Checks: []jsontext.Value{}, RequiredNames: []string{}}
	if view.Head == "" || view.Base == "" {
		return view, nil
	}
	dir := a.Layout.RepoDir(repo.Path)
	count, err := a.git.runOK(ctx, dir, "rev-list", "--count", view.Head+".."+view.Base, "--")
	if err != nil {
		return nil, err
	}
	behind, err := strconv.ParseUint(count, 10, 64)
	if err != nil {
		return nil, err
	}
	view.Behind = &behind
	if pull.State == "open" {
		_, files, err := a.git.mergeTree(ctx, dir, view.Base, view.Head, true)
		if err != nil {
			return nil, err
		}
		view.Conflicts = &files
		checks, err := a.landingChecks(ctx, repo, view.Head, view.Base)
		if err != nil {
			return nil, err
		}
		view.Required = &checks
		view.ChecksExpected = checks == HeadChecksRunning
	}
	if !pull.Merged {
		x, err := publication(pull)
		if err != nil {
			return nil, err
		}
		if x != nil && deref(x.Pushed) == view.Head {
			view.Checks = append(view.Checks, x.displayChecks(pull.State == "open")...)
		}
	}
	return view, nil
}

// displayChecks includes only the jobs of the pushed head. The publication
// view has the complete history, including previous heads and reruns.
func (x *publishedPull) displayChecks(open bool) []jsontext.Value {
	type checkView struct {
		Name          string   `json:"name"`
		Status        string   `json:"status"`
		Conclusion    *string  `json:"conclusion"`
		AttemptID     string   `json:"attempt_id,omitempty"`
		Runner        *string  `json:"runner"`
		DetailsURL    *string  `json:"details_url,omitempty"`
		Details       *string  `json:"details,omitempty"`
		ArtifactNames []string `json:"artifact_names"`
	}
	var checks []jsontext.Value
	for _, c := range x.Checks {
		checks = append(checks, jsontext.Value(mustJSON(checkView{Name: x.Provider + "/" + c.Name, Status: c.Status, Conclusion: c.Conclusion,
			AttemptID: x.Provider + "-" + c.ID, DetailsURL: c.URL, Details: c.Summary, ArtifactNames: []string{}})))
	}
	if open && (x.ChecksRegisteredBy != nil || !x.ChecksSettled) {
		details := "GitHub may still add checks of this commit"
		checks = append(checks, jsontext.Value(mustJSON(checkView{Name: x.Provider, Status: "queued", Details: &details, ArtifactNames: []string{}})))
	}
	return checks
}
