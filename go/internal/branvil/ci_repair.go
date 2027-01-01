package branvil

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

type repairEvidence struct {
	text  string
	jobs  []string
	pulls []Pull
	base  string
}

type repairPending struct {
	Repo     string      `json:"repo"`
	Branch   *string     `json:"branch"`
	SHA      string      `json:"sha"`
	Failures []failedJob `json:"failures"`
}

func (p *repairPending) key() []byte {
	key := RunKey(p.Repo, p.SHA)
	if p.Branch != nil {
		key = store.Key(key).S(*p.Branch)
	}
	return key
}

func openRepairs(r *store.Reader, repo, branch string) ([]Ticket, error) {
	keys, err := r.PrefixKeys(store.IxOpenRepairs, idKey(repo))
	if err != nil {
		return nil, err
	}
	var result []Ticket
	for _, key := range keys {
		t, err := getRecord[Ticket](r, store.Tickets, key)
		if err != nil {
			return nil, err
		}
		if t == nil || t.Repair == nil {
			return nil, errInternal("repair index ticket is missing")
		}
		if deref(t.Repair.Branch) == branch {
			result = append(result, *t)
		}
	}
	return result, nil
}

func openRepair(r *store.Reader, repo, branch string) (*Ticket, error) {
	tickets, err := openRepairs(r, repo, branch)
	if len(tickets) == 0 {
		return nil, err
	}
	return &tickets[0], err
}

func repairIsPull(r *store.Reader, p *Pull) (bool, error) {
	if p.State != "open" || len(p.Tickets) == 0 {
		return false, nil
	}
	repo, err := repoByID(r, p.Repo)
	if err != nil {
		return false, err
	}
	branch := p.Base
	if branch == repo.DefaultBranch {
		branch = ""
	}
	ticket, err := openRepair(r, repo.ID, branch)
	return err == nil && ticket != nil && repairLinked(p, ticket), err
}

func repairLinked(p *Pull, ticket *Ticket) bool {
	for _, link := range p.Tickets {
		if link.Local != nil && *link.Local == (ItemID{ticket.Repo, ticket.Number}) {
			return true
		}
	}
	return false
}

func repairIsRun(r *store.Reader, run *Run) (bool, error) {
	for _, branch := range run.Branches {
		numbers, err := openPullsOf(r, run.Repo, branch)
		if err != nil {
			return false, err
		}
		for _, number := range numbers {
			p, err := getRecord[Pull](r, store.Pulls, itemKey(run.Repo, number))
			if err != nil {
				return false, err
			}
			if p == nil {
				return false, errInternal("open pull index points to a missing pull request")
			}
			ok, err := repairIsPull(r, p)
			if err != nil || ok {
				return ok, err
			}
		}
	}
	return false, nil
}

func repairFailingJobs(r *store.Reader, repo string) ([]string, error) {
	v, err := verificationOf(r, repo, "")
	if v == nil || v.FailingSince == nil {
		return nil, err
	}
	var jobs []string
	for _, failure := range v.FailedJobs {
		jobs = append(jobs, failure.Name)
	}
	t, err := openRepair(r, repo, "")
	if t != nil {
		jobs = appendNew(jobs, t.Repair.Jobs...)
	}
	return jobs, err
}

func heldRepair(r *store.Reader, repo *Repo, p *Pull) (*Ticket, error) {
	if !repo.HoldWhileFailing || p.Base != repo.DefaultBranch {
		return nil, nil
	}
	v, err := verificationOf(r, repo.ID, "")
	if err != nil || v == nil || v.FailingSince == nil {
		return nil, err
	}
	repair, err := repairIsPull(r, p)
	if err != nil || repair {
		return nil, err
	}
	return openRepair(r, repo.ID, "")
}

func landingHeld(r *store.Reader, repo *Repo, p *Pull) (bool, error) {
	t, err := heldRepair(r, repo, p)
	return t != nil, err
}

func clearRepairs(w *store.Writer, repo, branch string) error {
	pending, err := store.PrefixAll[repairPending](&w.Reader, store.RepairPending, idKey(repo))
	if err != nil {
		return err
	}
	for _, p := range pending {
		if deref(p.Branch) == branch {
			if _, err := w.Del(store.RepairPending, p.key()); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordRepair(w *store.Writer, repo, branch string, v *verification) error {
	p := repairPending{Repo: repo, SHA: v.SHA, Failures: v.FailedJobs}
	if branch != "" {
		if err := clearRepairs(w, repo, branch); err != nil {
			return err
		}
		p.Branch = &branch
	}
	return w.Put(store.RepairPending, p.key(), p)
}

func closeRepairs(w *store.Writer, repo *Repo, branch, sha string) ([]ItemID, error) {
	if err := clearRepairs(w, repo.ID, branch); err != nil {
		return nil, err
	}
	tickets, err := openRepairs(&w.Reader, repo.ID, branch)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		branch = repo.DefaultBranch
	}
	var closed []ItemID
	for _, old := range tickets {
		t := old
		at := now()
		if _, err := setState(&w.Reader, &t, "closed", nil, at); err != nil {
			return nil, err
		}
		t.Revision++
		t.UpdatedAt = at
		pulls, err := linkedPulls(&w.Reader, "", &t, false)
		if err != nil {
			return nil, err
		}
		explanation := "No pull request linked here was merged before it passed: the failure may be intermittent."
		var merged []string
		for _, p := range pulls {
			if p.Merged {
				merged = append(merged, p.Label)
			}
		}
		if len(merged) > 0 {
			explanation = "Merged pull requests linked here: " + strings.Join(merged, ", ") + "."
		}
		body := fmt.Sprintf("Verification of %s passed at %.7s. Closing.\n\n%s", repairText(branch), sha, explanation)
		if _, err := insertComment(w, Target{Kind: "ticket", Repo: repo.ID, Number: t.Number}, "branvil", body, nil); err != nil {
			return nil, err
		}
		if err := writeTicket(w, &old, &t); err != nil {
			return nil, err
		}
		closed = append(closed, idOf(&t))
	}
	return closed, nil
}

func (a *App) publishRepairChanges(repo *Repo, tickets ...ItemID) {
	for _, id := range tickets {
		a.Events.Publish("ticket", repo.Path, strconv.FormatUint(id.Number, 10))
	}
	if len(tickets) > 0 {
		a.Events.Publish("board", workspaceOf(repo.Path), "")
	}
}

func repairText(s string) string {
	return strings.NewReplacer("@", "&#64;", "|", "&#124;", "\r", " ", "\n", " ").Replace(s)
}

func (a *App) repairEvidence(ctx context.Context, repo *Repo, p *repairPending, old *Ticket) (repairEvidence, error) {
	branch := deref(p.Branch)
	if branch == "" {
		branch = repo.DefaultBranch
	}
	root := a.BaseURL + repositoryPage(repo.Path)
	commitLink := func(sha string) string { return fmt.Sprintf("[%.7s](%s/commits/%s)", sha, root, sha) }
	var body, details strings.Builder
	var jobs []string
	if old == nil {
		fmt.Fprintf(&body, "GuildBotics created this repair ticket because verification of %s failed at %s. Restore passing verification of %s, regardless of whose change caused the failure. GuildBotics will close this ticket when verification of %s passes.\n\n## Failed jobs\n", repairText(branch), commitLink(p.SHA), repairText(branch), repairText(branch))
	} else {
		fmt.Fprintf(&body, "Verification of %s failed again at %.7s.\n\n", repairText(branch), p.SHA)
	}
	var included []uint64
	changed := false
	dir := a.Layout.RepoDir(repo.Path)
	if old != nil {
		pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) { return pullsLinking(r, idOf(old)) })
		if err != nil {
			return repairEvidence{}, err
		}
		for i := range pulls {
			pull := &pulls[i]
			if pull.Repo != repo.ID || !pull.Merged || pull.MergeSHA == nil {
				continue
			}
			inside, err := a.git.ancestor(ctx, dir, *pull.MergeSHA, p.SHA)
			if err != nil {
				return repairEvidence{}, err
			}
			prior, err := a.git.ancestor(ctx, dir, *pull.MergeSHA, old.Repair.Reported)
			if err != nil {
				return repairEvidence{}, err
			}
			if inside && !prior {
				included = append(included, pull.Number)
			}
		}
	}
	for _, f := range p.Failures {
		jobs = append(jobs, f.Name)
		link := root + "/commits/" + p.SHA
		if f.AttemptID != nil {
			link = root + "/jobs/" + *f.AttemptID
		}
		job := repairText(f.Name)
		if old != nil {
			prior := body.Len()
			if !slices.Contains(old.Repair.Jobs, f.Name) {
				fmt.Fprintf(&body, "- New failing job: %s — %s\n", job, link)
			}
			for _, number := range included {
				fmt.Fprintf(&body, "- Still failing after !%d (linked here) was merged: %s — %s\n", number, job, link)
			}
			if old.Repair.Reported == p.SHA {
				reason := "Still failing after its failed jobs were retried"
				if p.Branch != nil {
					reason = "Still failing at this commit"
				}
				fmt.Fprintf(&body, "- %s: %s — %s\n", reason, job, link)
			}
			if body.Len() == prior {
				continue
			}
			changed = true
			if f.AttemptID == nil {
				continue
			}
		}
		if err := a.writeFailedRepairJob(ctx, &details, repo, job, link, f); err != nil {
			return repairEvidence{}, err
		}
	}
	body.WriteString(details.String())
	if old != nil {
		if !changed {
			return repairEvidence{jobs: jobs}, nil
		}
		return repairEvidence{text: body.String(), jobs: jobs}, nil
	}
	v, err := read(a.Store, func(r *store.Reader) (*verification, error) { return verificationOf(r, repo.ID, deref(p.Branch)) })
	if err != nil {
		return repairEvidence{}, err
	}
	shas := []string{p.SHA}
	baseLabel := "no verified commit"
	body.WriteString("\n## Range\n\n")
	if v != nil && v.LastVerified != nil {
		base := v.LastVerified.SHA
		ancestor, err := a.git.ancestor(ctx, dir, base, p.SHA)
		if err != nil {
			return repairEvidence{}, err
		}
		if ancestor {
			text, err := a.git.runOK(ctx, dir, "rev-list", "--first-parent", "--reverse", base+".."+p.SHA, "--")
			if err != nil {
				return repairEvidence{}, err
			}
			shas = strings.Fields(text)
			baseLabel = fmt.Sprintf("%.7s", base)
			fmt.Fprintf(&body, "Last verified: %s.\n\n", commitLink(base))
		}
	}
	if baseLabel == "no verified commit" {
		fmt.Fprintf(&body, "%s has not passed verification yet.\n\n", repairText(branch))
	}
	body.WriteString("| Commit | Pull request | Author |")
	for _, job := range jobs {
		fmt.Fprintf(&body, " %s |", repairText(job))
	}
	body.WriteString("\n| --- | --- | --- |" + strings.Repeat(" --- |", len(jobs)) + "\n")
	missing := make([]bool, len(jobs))
	for i := range missing {
		missing[i] = true
	}
	var matched []Pull
	for position, sha := range shas {
		pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) {
			return a.mergedPulls(r, repo, sha, deref(p.Branch))
		})
		if err != nil {
			return repairEvidence{}, err
		}
		where, author := "Not from a pull request of this server", ""
		var attempts []Attempt
		if len(pulls) > 0 {
			pull := &pulls[0]
			matched = append(matched, *pull)
			where, author = fmt.Sprintf("[!%d: %s](%s/pulls/%d)", pull.Number, repairText(pull.Title), root, pull.Number), pull.Author
			attempts, err = read(a.Store, func(r *store.Reader) ([]Attempt, error) {
				run, err := GetRun(r, repo.ID, deref(pull.MergedHead))
				if err != nil || run == nil {
					return nil, err
				}
				return CurrentAttempts(r, repo.ID, run.SHA, run.Pipeline.JobList())
			})
			if err != nil {
				return repairEvidence{}, err
			}
		} else if position < 100 {
			info, err := a.git.commitInfo(ctx, dir, sha)
			if err != nil {
				return repairEvidence{}, err
			}
			if info != nil {
				author = info.Author
			}
		}
		if position < 100 {
			fmt.Fprintf(&body, "| %s | %s | %s |", commitLink(sha), where, repairText(author))
		}
		for i, name := range jobs {
			result := "No record"
			for _, attempt := range attempts {
				if attempt.Job.Name != name {
					continue
				}
				if attempt.PathSkip != nil {
					if attempt.PathSkip.Reason == SkipPaths {
						result = "Skipped by paths"
						break
					}
					result = "Post-merge only"
				} else {
					if attempt.concluded("success") && attempt.ReusedFrom != nil {
						source, err := read(a.Store, func(r *store.Reader) (Source, error) { return sourceOf(r, &attempt) })
						if err != nil {
							return repairEvidence{}, err
						}
						if source.Basis != nil && *source.Basis == ci.BasisPaths {
							result = fmt.Sprintf("reused %.7s (same contents of paths)", source.Attempt.SHA)
							break
						}
					}
					result = "No conclusion"
					if attempt.Conclusion != nil {
						result = *attempt.Conclusion
					}
				}
				missing[i] = false
				break
			}
			if position < 100 {
				fmt.Fprintf(&body, " %s |", repairText(result))
			}
		}
		if position < 100 {
			body.WriteByte('\n')
		}
	}
	var unrun []string
	for i, name := range jobs {
		if len(matched) > 0 && missing[i] {
			unrun = append(unrun, repairText(name))
		}
	}
	if len(unrun) > 0 {
		fmt.Fprintf(&body, "\nNo pull request's head in the range ran %s: they skipped it because no file matching its paths changed, reused a result with the same contents of its paths, or have no record. If the failure comes from a file outside the job's paths, add that file to the job's paths in .guildbotics-ci.toml as part of the repair.\n", strings.Join(unrun, ", "))
	}
	if len(shas) > 100 {
		fmt.Fprintf(&body, "\n%d more commits.\n", len(shas)-100)
	}
	return repairEvidence{body.String(), jobs, matched, baseLabel}, nil
}

func (a *App) sweepRepairs(ctx context.Context, repo *Repo) error {
	pending, err := read(a.Store, func(r *store.Reader) ([]repairPending, error) {
		return store.PrefixAll[repairPending](r, store.RepairPending, idKey(repo.ID))
	})
	if err != nil {
		return err
	}
	for _, p := range pending {
		if err := a.sweepRepair(ctx, repo, &p); err != nil {
			slog.Warn("CI repair", "repository", repo.Path, "commit", p.SHA, "error", err)
		}
	}
	return nil
}

func (a *App) sweepRepair(ctx context.Context, repo *Repo, p *repairPending) error {
	old, err := read(a.Store, func(r *store.Reader) (*Ticket, error) { return openRepair(r, repo.ID, deref(p.Branch)) })
	if err != nil {
		return err
	}
	evidence, err := a.repairEvidence(ctx, repo, p, old)
	if err != nil {
		return err
	}
	var active []string
	if old == nil && a.Config.ActiveAgents != nil {
		roster, err := a.Config.ActiveAgents()
		if err != nil {
			return errUnavailable("Cannot read the active repair roster.")
		}
		names := make([][2]string, 0, len(roster))
		active = make([]string, 0, len(roster))
		for id, name := range roster {
			names = append(names, [2]string{id, name})
			active = append(active, id)
		}
		if err := a.EnsureAgents(names); err != nil {
			return err
		}
	}
	body, jobs := evidence.text, evidence.jobs
	number, err := write(a.Store, func(w *store.Writer) (uint64, error) {
		r := &w.Reader
		currentRepo, err := repoByID(r, repo.ID)
		if err != nil || currentRepo.Archived {
			return 0, err
		}
		current, err := getRecord[repairPending](r, store.RepairPending, p.key())
		if err != nil || current == nil || !sameJSON(current, p) {
			return 0, err
		}
		t, err := openRepair(r, repo.ID, deref(p.Branch))
		if err != nil || !sameJSON(t, old) {
			return 0, err
		}
		at := now()
		switch {
		case t == nil:
			name, reason, err := a.repairAssignee(r, currentRepo, active, evidence.pulls)
			if err != nil {
				return 0, err
			}
			body += fmt.Sprintf("\n## Assignee\n\n%s: %s\n", repairText(name), reason)
			if p.Branch == nil {
				body += "\nHints from running the failed jobs on the commits in between are added as comments. They do not change the assignee.\n"
			}
			n, err := w.Next("ticket:" + repo.ID)
			if err != nil {
				return 0, err
			}
			rank, err := rankIn(r, repo.Workspace, ItemID{repo.ID, n}, "ready", nil, nil)
			if err != nil {
				return 0, err
			}
			branch := repo.DefaultBranch
			scope := "Main"
			if p.Branch != nil {
				branch, scope = *p.Branch, "Collection branch"
			}
			var pulls []string
			for _, pull := range evidence.pulls {
				pulls = append(pulls, fmt.Sprintf("!%d", pull.Number))
			}
			notice := fmt.Sprintf("%s verification failed: %s %s %.7s (%s)\nRange: %s..%.7s, %d pull request(s): %s\nRepair ticket: %s, assigned to %s",
				scope, repo.Path, branch, p.SHA, strings.Join(jobs, ", "), evidence.base, p.SHA,
				len(pulls), strings.Join(pulls, " "), ticketURL(a.BaseURL, repo, n), name)
			t = &Ticket{Repo: repo.ID, Workspace: repo.Workspace, Number: n, Title: fmt.Sprintf(
				"Repair %s: verification failed (%s)", branch, strings.Join(jobs, ", ")), Body: body,
				Mentions: []string{}, Author: "branvil", State: "open", Assignee: &Assignee{name, at},
				Lane: "ready", Rank: rank, Labels: []string{}, BlockedBy: []ItemID{}, CreatedAt: at, UpdatedAt: at, Revision: 1,
				Repair: &Repair{Branch: clonePtr(p.Branch), Notice: &notice, Jobs: jobs, Reported: p.SHA}}
			if err := writeTicket(w, nil, t); err != nil {
				return 0, err
			}
			if err := a.attachExistingHints(w, repo, t); err != nil {
				return 0, err
			}
		case body != "":
			t.Repair.Reported = p.SHA
			t.Repair.Jobs = appendNew(t.Repair.Jobs, jobs...)
			t.Revision++
			t.UpdatedAt = at
			if t.Lane == "new" {
				t.Lane = "ready"
				t.Rank, err = rankIn(r, t.Workspace, idOf(t), "ready", nil, nil)
				if err != nil {
					return 0, err
				}
			}
			if _, err := insertComment(w, Target{Kind: "ticket", Repo: repo.ID, Number: t.Number}, "branvil", body, nil); err != nil {
				return 0, err
			}
			if err := writeTicket(w, old, t); err != nil {
				return 0, err
			}
		default:
			_, err := w.Del(store.RepairPending, p.key())
			return 0, err
		}
		_, err = w.Del(store.RepairPending, p.key())
		return t.Number, err
	})
	if err == nil && number != 0 {
		a.publishRepairChanges(repo, ItemID{repo.ID, number})
		a.Events.Publish("verification", repo.Path, "")
	}
	return err
}

func (a *App) sweepRepairNotices(ctx context.Context) error {
	keys, err := read(a.Store, func(r *store.Reader) ([][]byte, error) { return r.PrefixKeys(store.IxRepairUnnotified, nil) })
	if err != nil {
		return err
	}
	for _, key := range keys {
		t, err := read(a.Store, func(r *store.Reader) (*Ticket, error) { return getRecord[Ticket](r, store.Tickets, key) })
		if err != nil {
			return err
		}
		if t == nil || t.Repair == nil || t.Repair.Notice == nil {
			continue
		}
		sent, err := a.SendWebhook(ctx, *t.Repair.Notice)
		if err != nil || !sent {
			return err
		}
		if err := a.Store.Write(func(w *store.Writer) error {
			current, err := getRecord[Ticket](&w.Reader, store.Tickets, key)
			if err != nil || current == nil || current.Repair == nil || !sameJSON(current.Repair.Notice, t.Repair.Notice) {
				return err
			}
			old := *current
			repair := *current.Repair
			repair.Notice = nil
			current.Repair = &repair
			return writeTicket(w, &old, current)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) repairAssignee(r *store.Reader, repo *Repo, active []string, pulls []Pull) (string, string, error) {
	why := "no commit after the last verified commit is from a pull request of this server"
	if len(pulls) > 0 {
		first := pulls[0]
		member, err := getRecord[Member](r, store.Members, idKey(fold(first.Author)))
		if err != nil {
			return "", "", err
		}
		if member != nil && member.Kind == MemberAgent && (active == nil || slices.ContainsFunc(active, func(id string) bool {
			return fold(id) == fold(member.Name)
		})) {
			return member.Name, fmt.Sprintf("the author of the first pull request after the last verified commit (!%d).", first.Number), nil
		}
		why = fmt.Sprintf("the first pull request after the last verified commit (!%d) is not by an active agent", first.Number)
	}
	responder, err := a.responderFor(r, repo, active)
	if err != nil {
		return "", "", err
	}
	if responder.Member == "" {
		return "", "", errUnavailable("No active agent is available for repair work.")
	}
	reason := "the repository's default responder, because " + why + "."
	if !responder.Chosen {
		origin := "is its first active agent by person_id"
		if responder.fromMerge {
			origin = "authored its most recently merged pull request by a member"
		}
		reason += " No default responder is chosen for this repository; " + repairText(responder.Member) + " " + origin + "."
	}
	return responder.Member, reason, nil
}

func (a *App) writeFailedRepairJob(ctx context.Context, body *strings.Builder, repo *Repo, name, link string, failure failedJob) error {
	detail := failure.Details
	if failure.AttemptID == nil {
		if detail == nil {
			detail = ptr("failure")
		}
		fmt.Fprintf(body, "\n### %s\n\n[Commit](%s): %s\n", name, link, repairText(*detail))
		return nil
	}
	id := *failure.AttemptID
	evidence, err := a.JobEvidence(ctx, repo.ID, id)
	if err != nil {
		return err
	}
	if detail == nil && evidence != nil {
		detail = evidence.Conclusion
	}
	if detail == nil {
		detail = ptr("failure")
	}
	fmt.Fprintf(body, "\n### %s\n\n[Job](%s): %s\n", name, link, repairText(*detail))
	if evidence != nil {
		if err := writeRepairEvidence(body, evidence); err != nil {
			return err
		}
	}
	log, _, err := a.LogTail(id, 8192)
	if err != nil {
		return err
	}
	if log != "" {
		longest := 2
		for _, run := range strings.FieldsFunc(log, func(r rune) bool { return r != '`' }) {
			longest = max(longest, len(run))
		}
		fence := strings.Repeat("`", longest+1)
		fmt.Fprintf(body, "\n%s\n%s\n%s\n", fence, strings.ReplaceAll(log, "@", "&#64;"), fence)
	}
	return nil
}

func writeRepairEvidence(body *strings.Builder, evidence *JobEvidence) error {
	runner, err := json.Marshal(map[string]any{
		"sha": evidence.SHA, "attempt": evidence.Attempt, "runner": evidence.Runner, "allocation": evidence.Allocation,
		"runner_claim": evidence.RunnerClaim, "retry_decision": evidence.RetryDecision,
		"runner_deferral_count": evidence.RunnerDeferralCount, "runner_deferrals": evidence.RunnerDeferrals,
		"resources": evidence.Resources, "peak_memory_mib": evidence.PeakMemoryMiB,
	}, json.Deterministic(true))
	if err != nil {
		return err
	}
	fmt.Fprintf(body, "\nRunner and resources\n\n```json\n%s\n```\n", strings.ReplaceAll(string(runner), "@", `\u0040`))
	fmt.Fprintf(body, "\nOther attempts of this job at the same commit (%d/%d)\n", len(evidence.OtherAttempts), evidence.OtherAttemptCount)
	for _, a := range evidence.OtherAttempts {
		outcome, runner, reuse := a.Status, "no runner", ""
		if a.Conclusion != nil {
			outcome = *a.Conclusion
		}
		if a.Runner != nil {
			runner = *a.Runner
		}
		if a.ReusedFrom != nil {
			reuse = " (reused result)"
		}
		fmt.Fprintf(body, "- [#%d](%s): %s, %s%s\n", a.Attempt, a.URL, repairText(outcome), repairText(runner), reuse)
	}
	if evidence.FailedTestCount == nil {
		body.WriteString("\nNo readable JUnit report recorded for this attempt.\n")
		return nil
	}
	fmt.Fprintf(body, "\nTest failure history (%d/%d names from JUnit)\n", len(evidence.TestFailures), *evidence.FailedTestCount)
	for _, history := range evidence.TestFailures {
		name := strings.NewReplacer("[", "&#91;", "]", "&#93;", "<", "&lt;", "\\", "&#92;").Replace(repairText(history.Name))
		fmt.Fprintf(body, "- [%s](%s) (%d/%d retained failures)\n", name, history.URL, len(history.Failures), history.FailureCount)
		for _, f := range history.Failures {
			fmt.Fprintf(body, "  - %s at %.7s on %s (%s)\n", repairText(f.Job), f.SHA, repairText(f.Runner), repairText(f.FinishedAt))
		}
	}
	return nil
}
