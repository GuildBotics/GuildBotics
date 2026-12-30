package branvil

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

type repairTicketView struct {
	Number   uint64  `json:"number"`
	Assignee *string `json:"assignee"`
	URL      string  `json:"url"`
}

func (a *App) repairView(repo *Repo, ticket *Ticket) *repairTicketView {
	if ticket == nil {
		return nil
	}
	out := &repairTicketView{Number: ticket.Number, URL: itemURL(a.BaseURL, repo.Path, "tickets", strconv.FormatUint(ticket.Number, 10))}
	if ticket.Assignee != nil {
		out.Assignee = &ticket.Assignee.Name
	}
	return out
}

type verificationRetry struct {
	Number uint64 `json:"number"`
	Max    uint64 `json:"max"`
}

type verificationCurrent struct {
	SHA        string            `json:"sha"`
	Base       *string           `json:"base"`
	State      string            `json:"state"`
	StartedAt  string            `json:"started_at"`
	FinishedAt *string           `json:"finished_at"`
	FailedJobs []failedJob       `json:"failed_jobs"`
	Retry      verificationRetry `json:"retry"`
}

type verificationRecovery struct {
	Name string `json:"name"`
	RunnerRecovery
}

type latestVerifiedView struct {
	SHA        string `json:"sha"`
	VerifiedAt string `json:"verified_at"`
}

type mainState struct {
	Repair           *repairTicketView      `json:"repair"`
	Branch           string                 `json:"branch"`
	Tip              *string                `json:"tip"`
	State            string                 `json:"state"`
	Ahead            *uint64                `json:"ahead"`
	LatestVerified   *latestVerifiedView    `json:"latest_verified"`
	Current          *verificationCurrent   `json:"current"`
	RunnerRecoveries []verificationRecovery `json:"runner_recoveries"`
	FailingSince     *string                `json:"failing_since"`
}

func (a *App) mainVerification(ctx context.Context, c *caller, path string) (*mainState, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	out := &mainState{Branch: repo.DefaultBranch, State: "empty", RunnerRecoveries: []verificationRecovery{}}
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		dir := a.Layout.RepoDir(repo.Path)
		tips, err := a.git.branchTips(ctx, dir)
		if err != nil {
			return err
		}
		v, err := read(a.Store, func(r *store.Reader) (*verification, error) {
			ticket, err := openRepair(r, repo.ID, "")
			if err != nil {
				return nil, err
			}
			out.Repair = a.repairView(repo, ticket)
			v, err := verificationOf(r, repo.ID, "")
			if err != nil || v == nil {
				return v, err
			}
			out.Current = &verificationCurrent{v.SHA, v.Base, v.State, v.StartedAt, v.FinishedAt, v.FailedJobs, verificationRetry{Max: MaxAutoRetries}}
			out.FailingSince = v.FailingSince
			shas := []string{v.SHA}
			if v.LastVerified != nil {
				out.LatestVerified = &latestVerifiedView{v.LastVerified.SHA, v.LastVerified.At}
				if v.LastVerified.SHA != v.SHA {
					shas = append(shas, v.LastVerified.SHA)
				}
			}
			for _, sha := range shas {
				all, err := AttemptsOf(r, repo.ID, sha)
				if err != nil {
					return nil, err
				}
				if sha == v.SHA {
					for _, attempt := range all {
						if attempt.Purpose == PurposeCheck && attempt.AutoRetry != nil {
							out.Current.Retry.Number = max(out.Current.Retry.Number, attempt.AutoRetry.Number)
						}
					}
				}
				run, err := GetRun(r, repo.ID, sha)
				if err != nil {
					return nil, err
				}
				if run == nil {
					continue
				}
				current, err := CurrentAttempts(r, repo.ID, sha, run.Pipeline.JobList())
				if err != nil {
					return nil, err
				}
				for _, attempt := range current {
					if recovery := attempt.RunnerRecovery(all); recovery != nil {
						out.RunnerRecoveries = append(out.RunnerRecoveries, verificationRecovery{attempt.Job.Name, *recovery})
					}
				}
			}
			return v, nil
		})
		if err != nil {
			return err
		}
		tip := tips[repo.DefaultBranch]
		if tip == "" {
			return nil
		}
		out.Tip = &tip
		rangeSpec := tip
		if out.LatestVerified != nil {
			rangeSpec = out.LatestVerified.SHA + ".." + tip
		}
		text, err := a.git.runOK(ctx, dir, "rev-list", "--first-parent", "--count", rangeSpec, "--")
		if err != nil {
			return err
		}
		ahead, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return err
		}
		out.Ahead = &ahead
		switch {
		case v != nil && v.State == "running":
			out.State = "verifying"
		case v != nil && v.State == "failed":
			out.State = "failing"
		case ahead == 0:
			out.State = "verified"
		default:
			out.State = "pending"
		}
		return nil
	})
	return out, err
}

type verificationSource struct {
	SHA  string `json:"sha"`
	Mark string `json:"mark"`
}

type commitVerification struct {
	Mark      *string             `json:"mark"`
	CoveredBy *verificationSource `json:"covered_by,omitzero"`
}

type verificationCommit struct {
	verificationCommitInfo
	commitVerification
}

func (h *verificationHistory) at(r *store.Reader, repo *Repo, sha string, nearest **verificationSource) (commitVerification, error) {
	mark, err := h.mark(r, repo, sha)
	switch {
	case err != nil:
		return commitVerification{}, err
	case mark != "":
		*nearest = &verificationSource{sha, mark}
		return commitVerification{Mark: &mark}, nil
	case *nearest != nil:
		return commitVerification{CoveredBy: *nearest}, nil
	default:
		return commitVerification{Mark: ptr("waiting")}, nil
	}
}

func (h *verificationHistory) nearest(r *store.Reader, repo *Repo, candidates []string) (*verificationSource, error) {
	for _, candidate := range candidates {
		mark, err := h.mark(r, repo, candidate)
		if err != nil {
			return nil, err
		}
		if mark != "" {
			return &verificationSource{candidate, mark}, nil
		}
	}
	return nil, nil
}

func (a *App) verificationCommits(ctx context.Context, c *caller, path string, page *pageReq, scope string) (Page[verificationCommit], error) {
	out := Page[verificationCommit]{Items: []verificationCommit{}}
	repo, err := a.visible(c, path)
	if err != nil {
		return out, err
	}
	after := string(page.after)
	if page.after != nil && !oid(after) {
		return out, errInvalidCursor()
	}
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		h, err := a.verificationHistory(ctx, repo)
		if err != nil || h.tip == "" {
			return err
		}
		dir := a.Layout.RepoDir(repo.Path)
		start := h.tip
		var candidates []string
		count := page.limit + 1
		if scope != "" {
			m, err := a.releaseMain(ctx, repo)
			if err != nil {
				return err
			}
			var commits []string
			if scope == "unreleased" {
				commits = m.unreleased()
			} else {
				tags := m.tags()
				i := slices.Index(m.history, scope)
				if i < 0 || len(tags[scope]) == 0 {
					return errInvalid("Expected a release commit SHA.")
				}
				commits = beforeRelease(m.history[i+1:], tags)
				candidates = []string{scope}
			}
			if after != "" {
				i := slices.Index(commits, after)
				if i < 0 {
					return errInvalidCursor()
				}
				newer := slices.Clone(commits[:i+1])
				slices.Reverse(newer)
				candidates = append(newer, candidates...)
				commits = commits[i+1:]
			}
			if len(commits) == 0 {
				return nil
			}
			start = commits[0]
			count = min(count, len(commits))
		} else if after != "" {
			info, err := a.git.commitInfo(ctx, dir, after)
			if err != nil || info == nil || len(info.Parents) == 0 {
				return err
			}
			start = info.Parents[0]
			newer, ok, err := h.newer(ctx, a, repo, after)
			if err != nil {
				return err
			}
			if ok {
				candidates = append([]string{after}, newer...)
			}
		}
		text, err := a.git.runOK(ctx, dir, "log", fmt.Sprintf("--max-count=%d", count),
			"--first-parent", "--format=%H%x00%s%x00%an%x00%ae%x00%aI", start, "--")
		if err != nil {
			return err
		}
		authors, err := a.commitAuthors()
		if err != nil {
			return err
		}
		return a.Store.Read(func(r *store.Reader) error {
			nearest, err := h.nearest(r, repo, candidates)
			if err != nil {
				return err
			}
			for i, line := range lines(text) {
				if i == page.limit {
					out.NextCursor = page.cursor([]byte(out.Items[i-1].SHA))
					break
				}
				info, err := parseVerificationCommit(line, authors)
				if err != nil {
					return err
				}
				v, err := h.at(r, repo, info.SHA, &nearest)
				if err != nil {
					return err
				}
				out.Items = append(out.Items, verificationCommit{info, v})
			}
			return nil
		})
	})
	return out, err
}

func (a *App) verificationForCommit(ctx context.Context, repo *Repo, sha string) (*commitVerification, error) {
	h, err := a.verificationHistory(ctx, repo)
	if err != nil {
		return nil, err
	}
	newer, onMain, err := h.newer(ctx, a, repo, sha)
	if err != nil || !onMain {
		return nil, err
	}
	return h.verificationAt(a, repo, sha, newer)
}

func (h *verificationHistory) verificationAt(a *App, repo *Repo, sha string, newer []string) (*commitVerification, error) {
	return read(a.Store, func(r *store.Reader) (*commitVerification, error) {
		nearest, err := h.nearest(r, repo, newer)
		if err != nil {
			return nil, err
		}
		verification, err := h.at(r, repo, sha, &nearest)
		return &verification, err
	})
}
