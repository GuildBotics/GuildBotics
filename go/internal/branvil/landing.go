package branvil

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

type landingState struct {
	Repo         string   `json:"repo"`
	Number       uint64   `json:"number"`
	Head         string   `json:"head_sha"`
	Base         string   `json:"base_sha"`
	Conflicts    []string `json:"conflicts"`
	RequiredJobs []string `json:"required_jobs"`
	Told         []string `json:"told"`
	NotifiedAt   *string  `json:"notified_at"`
	Error        *string  `json:"error"`
}

type landingRecord struct {
	landingState
	ErrorUpstream *string `json:"error_upstream,omitempty"`
}

type landingView struct {
	landingState
	Blockers      []landingReason `json:"blockers"`
	Met           []landingReason `json:"met"`
	Next          string          `json:"next"`
	HostURL       *string         `json:"host_url"`
	NextDetail    *string         `json:"next_detail"`
	errorUpstream *string
	tree          string
	checks        HeadChecks
}

type landingReason struct {
	Count    *uint64  `json:"count,omitzero"`
	Required *uint64  `json:"required,omitzero"`
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Jobs     []string `json:"jobs"`
	Files    []string `json:"files"`
}

func (v *landingView) condition(met bool, code, message string) *landingReason {
	reason := landingReason{Code: code, Message: message, Jobs: []string{}, Files: []string{}}
	if met {
		v.Met = append(v.Met, reason)
		return &v.Met[len(v.Met)-1]
	}
	v.Blockers = append(v.Blockers, reason)
	return &v.Blockers[len(v.Blockers)-1]
}

func (a *App) evaluateLanding(ctx context.Context, repo *Repo, p *Pull, tips map[string]string, approvals uint64, unanswered bool) (*landingView, error) {
	head, baseSHA := tips[p.Head], tips[p.Base]
	v := &landingView{Blockers: []landingReason{}, Met: []landingReason{}, Next: "conditions"}
	v.landingState = landingState{Repo: repo.ID, Number: p.Number, Head: head, Base: baseSHA,
		Conflicts: []string{}, RequiredJobs: []string{}, Told: []string{}}
	var saved landingRecord
	found, err := read(a.Store, func(r *store.Reader) (bool, error) {
		return r.Get(store.Landing, itemKey(repo.ID, p.Number), &saved)
	})
	if err != nil {
		return nil, err
	}
	if found && saved.Head == head {
		v.Told, v.NotifiedAt = saved.Told, saved.NotifiedAt
		if saved.Base == baseSHA && (saved.ErrorUpstream == nil ||
			repo.Upstream != nil && p.Base == repo.DefaultBranch && *saved.ErrorUpstream == repo.Upstream.Repository) {
			v.Error, v.errorUpstream = saved.Error, saved.ErrorUpstream
		}
	}
	switch {
	case p.Draft:
		v.condition(false, "draft", "The pull request is a draft.")
	default:
		v.condition(true, "draft", "The pull request is ready for review.")
	}
	dir := a.Layout.RepoDir(repo.Path)
	if head == "" || baseSHA == "" {
		v.condition(false, "checking", "The current head or base does not exist.")
	} else {
		tree, conflicts, err := a.git.mergeTree(ctx, dir, baseSHA, head, false)
		if err != nil {
			return nil, err
		}
		if tree == "" && len(conflicts) == 0 {
			// Unrelated histories may still have useful conflict paths
			// to display. The strict result still disallows landing.
			_, conflicts, err = a.git.mergeTree(ctx, dir, baseSHA, head, true)
			if err != nil {
				return nil, err
			}
		}
		v.tree, v.Conflicts = tree, conflicts
		switch {
		case len(conflicts) > 0 || tree == "":
			v.condition(false, "conflict", "The head conflicts with the base.").Files = conflicts
		default:
			oldTree, err := a.git.runOK(ctx, dir, "rev-parse", baseSHA+"^{tree}")
			if err != nil {
				return nil, err
			}
			if tree == oldTree {
				v.condition(false, "already_in_base", "The head adds nothing to the base.")
			} else {
				v.condition(true, "conflict", "The head merges into the base cleanly.")
			}
		}
	}
	v.checks, err = a.landingChecks(ctx, repo, head, baseSHA)
	if err != nil {
		return nil, err
	}
	if v.checks == HeadChecksRunning {
		v.condition(false, "head_checks", "Required head checks have not succeeded.")
	} else {
		v.condition(true, "head_checks", "Required head checks succeeded.")
	}
	reason := v.condition(approvals >= repo.RequiredApprovals, "approvals",
		fmt.Sprintf("Approvals of %s: %d / %d required.", head, approvals, repo.RequiredApprovals))
	reason.Count, reason.Required = &approvals, &repo.RequiredApprovals
	if unanswered {
		v.condition(false, "unanswered", "A statement awaits the author's answer.")
	} else {
		v.condition(true, "unanswered", "No statement awaits the author's answer.")
	}
	if repo.Upstream != nil && p.Base == repo.DefaultBranch {
		return v, a.upstreamLanding(repo, p, v)
	}
	v.Next, v.NextDetail = nextLanding(repo, p, v, nil, followingView{})
	return v, nil
}

// mergeTree returns Git's merge result and its conflict paths. When the
// branches have unrelated histories, Git reports a conflict without a tree.
func (g *Git) mergeTree(ctx context.Context, dir, baseSHA, head string, inspectUnrelated bool) (string, []string, error) {
	args := []string{"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z"}
	if inspectUnrelated {
		args = append(args, "--allow-unrelated-histories")
	}
	result, err := g.run(ctx, dir, append(args, baseSHA, head)...)
	if err != nil {
		return "", nil, err
	}
	fields := bytes.Split(result.Stdout, []byte{0})
	conflicts := []string{}
	if !result.Truncated {
		switch result.Status {
		case 0:
			return strings.TrimSpace(string(fields[0])), conflicts, nil
		case 1:
			for _, field := range fields[1:] {
				if len(field) == 0 {
					break
				}
				conflicts = append(conflicts, base.UTF8Lossy(field))
			}
			slices.Sort(conflicts)
			return "", slices.Compact(conflicts), nil
		case 128:
			if strings.Contains(result.Stderr, "refusing to merge unrelated histories") {
				return "", conflicts, nil
			}
		}
	}
	return "", nil, errInternal(fmt.Sprintf("git merge-tree failed: %s", result.Stderr))
}

func (a *App) landingChecks(ctx context.Context, repo *Repo, head, base string) (HeadChecks, error) {
	if head == "" {
		return HeadChecksRunning, nil
	}
	// A configured pipeline must be evaluated by the CI implementation
	// before the service can admit a merge.
	for _, sha := range []string{base, head} {
		if sha == "" {
			continue
		}
		files, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "ls-tree", sha, "--", ".guildbotics-ci.toml")
		if err != nil {
			return "", err
		}
		if files != "" {
			return HeadChecksRunning, nil
		}
	}
	return HeadChecksPassed, nil
}
