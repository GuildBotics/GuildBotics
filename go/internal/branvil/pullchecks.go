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
	return view, nil
}
