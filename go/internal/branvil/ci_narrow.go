package branvil

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

type narrowResult struct {
	Attempt *string `json:"attempt"`
	Outcome string  `json:"outcome"`
	Probe   bool    `json:"probe"`
}

func (r narrowResult) passes() (bool, bool) {
	switch r.Outcome {
	case "success", "not_run":
		return true, true
	case "failure", "timed_out":
		return false, true
	default:
		return false, false
	}
}

type narrowPending struct {
	position int
	attempt  string
}

func (p narrowPending) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, [2]any{p.position, p.attempt})
}

func (p *narrowPending) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var pair [2]jsontext.Value
	if err := json.UnmarshalDecode(dec, &pair); err != nil {
		return err
	}
	if err := json.Unmarshal(pair[0], &p.position); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], &p.attempt)
}

type narrowing struct {
	Repo         string           `json:"repo"`
	Base         string           `json:"base"`
	Job          string           `json:"job"`
	FailedSHA    string           `json:"failed_sha"`
	Commits      []string         `json:"commits"`
	HistoryReady bool             `json:"history_ready"`
	Results      [][]narrowResult `json:"results"`
	Pending      *narrowPending   `json:"pending"`
	Conclusion   string           `json:"conclusion"`
	Boundary     *[2]string       `json:"boundary"`
	Reason       *string          `json:"reason"`
	StartedAt    string           `json:"started_at"`
	FinishedAt   *string          `json:"finished_at"`
}

func narrowingKey(repo, base, job string) []byte { return store.Key{}.S(repo).S(base).S(job) }

func (n *narrowing) key() []byte { return narrowingKey(n.Repo, n.Base, n.Job) }

func narrowingIndex(n *narrowing) []ixEntry {
	if n.Conclusion != "running" {
		return nil
	}
	key := n.key()
	return []ixEntry{{store.IxCINarrowing, key, key}}
}

func putNarrowing(w *store.Writer, n *narrowing) error {
	old, err := getRecord[narrowing](&w.Reader, store.CINarrowings, n.key())
	if err != nil {
		return err
	}
	var oldIndex []ixEntry
	if old != nil {
		oldIndex = narrowingIndex(old)
	}
	return putIndexed(w, store.CINarrowings, n.key(), oldIndex, n, narrowingIndex(n))
}

func runningNarrowings(r *store.Reader, repo string) ([]narrowing, error) {
	entries, err := r.PrefixRaw(store.IxCINarrowing, idKey(repo), nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	result := make([]narrowing, 0, len(entries))
	for _, entry := range entries {
		n, err := getRecord[narrowing](r, store.CINarrowings, entry.Value)
		if err != nil {
			return nil, err
		}
		if n == nil {
			return nil, errInternal("narrowing index record is missing")
		}
		result = append(result, *n)
	}
	return result, nil
}

func startNarrowings(w *store.Writer, repo string, v *verification, at string) error {
	if v.Base == nil {
		return nil
	}
	attempts, err := AttemptsOf(&w.Reader, repo, v.SHA)
	if err != nil {
		return err
	}
	for _, f := range v.FailedJobs {
		if f.AttemptID == nil {
			continue
		}
		old, err := getRecord[narrowing](&w.Reader, store.CINarrowings, narrowingKey(repo, *v.Base, f.Name))
		if err != nil {
			return err
		}
		if old != nil {
			continue
		}
		n := &narrowing{Repo: repo, Base: *v.Base, Job: f.Name, FailedSHA: v.SHA,
			Commits: []string{*v.Base, v.SHA}, Results: [][]narrowResult{{}, {}}, Conclusion: "running", StartedAt: at}
		for _, a := range attempts {
			if a.Purpose == PurposeCheck && a.Job.Name == f.Name && a.Status == "completed" && a.Conclusion != nil {
				n.Results[1] = append(n.Results[1], narrowResult{ptr(a.ID), *a.Conclusion, false})
			}
		}
		if err := putNarrowing(w, n); err != nil {
			return err
		}
	}
	return nil
}

func narrowChain(r *store.Reader, n *narrowing) ([]Attempt, error) {
	if n.Pending.position < 0 || n.Pending.position >= len(n.Commits) {
		return nil, errInternal("invalid narrowing probe position")
	}
	first, err := GetAttempt(r, n.Pending.attempt)
	if err != nil || first == nil {
		return nil, err
	}
	all, err := AttemptsOf(r, n.Repo, n.Commits[n.Pending.position])
	return slices.DeleteFunc(all, func(a Attempt) bool { return a.Purpose != PurposeProbe || a.Seq != first.Seq }), err
}

func abandonNarrowings(w *store.Writer, repo, at string) error {
	running, err := runningNarrowings(&w.Reader, repo)
	if err != nil {
		return err
	}
	for _, n := range running {
		if n.Pending != nil {
			chain, err := narrowChain(&w.Reader, &n)
			if err != nil {
				return err
			}
			for _, a := range chain {
				if _, err := Cancel(w, a.ID, "main verification passed", at); err != nil {
					return err
				}
			}
		}
		n.Conclusion, n.FinishedAt = "abandoned", &at
		if err := putNarrowing(w, &n); err != nil {
			return err
		}
	}
	return nil
}

type narrowNext struct {
	probe      int
	conclusion string
	boundary   *[2]string
	reason     *string
}

func decideNarrowing(n *narrowing) narrowNext {
	const confirmations = 2
	values := make([][]bool, len(n.Results))
	for i, results := range n.Results {
		if len(results) >= 2 && !slices.ContainsFunc(results[len(results)-2:], func(r narrowResult) bool {
			_, valid := r.passes()
			return valid || !r.Probe
		}) {
			return narrowNext{conclusion: "undetermined", reason: ptr("two consecutive attempts produced no pass/fail result")}
		}
		for _, r := range results {
			if pass, valid := r.passes(); valid {
				values[i] = append(values[i], pass)
			}
		}
	}
	if len(values[0]) == 0 {
		return narrowNext{probe: 0}
	}
	if !values[0][0] {
		if len(values[0]) < confirmations {
			return narrowNext{probe: 0}
		}
		if values[0][1] {
			return narrowNext{conclusion: "inconsistent"}
		}
		return narrowNext{conclusion: "outside"}
	}
	firstFail, lastPass := -1, 0
	for i, rs := range values {
		fail, pass := slices.Contains(rs, false), slices.Contains(rs, true)
		if pass && (fail || firstFail >= 0) {
			return narrowNext{conclusion: "inconsistent"}
		}
		if fail && firstFail < 0 {
			firstFail = i
		}
		if pass {
			lastPass = i
		}
	}
	if firstFail < 0 {
		end, successes := len(values)-1, 0
		for _, r := range n.Results[end] {
			if r.Probe && r.Outcome == "success" {
				successes++
			}
		}
		if successes >= confirmations {
			return narrowNext{conclusion: "not_reproduced"}
		}
		return narrowNext{probe: end}
	}
	if firstFail-lastPass > 1 {
		return narrowNext{probe: lastPass + (firstFail-lastPass)/2}
	}
	for _, i := range []int{lastPass, firstFail} {
		if len(values[i]) < confirmations && !slices.ContainsFunc(n.Results[i], func(r narrowResult) bool { return r.Outcome == "not_run" }) {
			return narrowNext{probe: i}
		}
	}
	return narrowNext{conclusion: "found", boundary: &[2]string{n.Commits[lastPass], n.Commits[firstFail]}}
}

func (a *App) advanceNarrowings(ctx context.Context, repo *Repo) error {
	if repo.Archived {
		return nil
	}
	running, err := read(a.Store, func(r *store.Reader) ([]narrowing, error) { return runningNarrowings(r, repo.ID) })
	if err != nil {
		return err
	}
	for i := range running {
		if err := a.advanceNarrowing(ctx, repo, &running[i]); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) advanceNarrowing(ctx context.Context, repo *Repo, n *narrowing) error {
	if !n.HistoryReady {
		text, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "rev-list", "--first-parent", "--reverse", n.Base+".."+n.FailedSHA, "--")
		if err != nil {
			return err
		}
		failures := n.Results[len(n.Results)-1]
		n.Commits = append([]string{n.Base}, strings.Fields(text)...)
		n.Results = make([][]narrowResult, len(n.Commits))
		for i := range n.Results {
			n.Results[i] = []narrowResult{}
		}
		n.Results[len(n.Results)-1] = failures
		n.HistoryReady = true
		if err := a.Store.Write(func(w *store.Writer) error { return putNarrowing(w, n) }); err != nil {
			return err
		}
	}
	if n.Pending != nil {
		chain, err := read(a.Store, func(r *store.Reader) ([]Attempt, error) { return narrowChain(r, n) })
		if err != nil {
			return err
		}
		pos := n.Pending.position
		n.Pending = nil
		for _, attempt := range chain {
			if attempt.Status != "completed" {
				n.Pending = &narrowPending{pos, attempt.ID}
				return a.Store.Write(func(w *store.Writer) error { return putNarrowing(w, n) })
			}
			if !slices.ContainsFunc(n.Results[pos], func(r narrowResult) bool { return deref(r.Attempt) == attempt.ID }) {
				outcome := "unknown"
				if attempt.Conclusion != nil {
					outcome = *attempt.Conclusion
				}
				n.Results[pos] = append(n.Results[pos], narrowResult{ptr(attempt.ID), outcome, true})
			}
		}
	}
	for {
		next, at := decideNarrowing(n), now()
		if next.conclusion != "" {
			n.Conclusion, n.Boundary, n.Reason, n.FinishedAt = next.conclusion, next.boundary, next.reason, &at
			number, err := write(a.Store, func(w *store.Writer) (uint64, error) {
				if err := putNarrowing(w, n); err != nil {
					return 0, err
				}
				t, err := openRepair(&w.Reader, repo.ID, "")
				if err != nil || t == nil {
					return 0, err
				}
				return a.attachNarrowingHint(w, repo, t, n)
			})
			if err == nil && number != 0 {
				a.publishRepairChanges(repo, number)
			}
			return err
		}
		sha := n.Commits[next.probe]
		pipeline, err := a.readPipeline(ctx, repo, sha)
		if err != nil {
			return err
		}
		jobs := pipeline.JobList()
		i := slices.IndexFunc(jobs, func(j ci.JobDef) bool { return j.Name == n.Job })
		if i < 0 {
			n.Results[next.probe] = append(n.Results[next.probe], narrowResult{Outcome: "not_run"})
			continue
		}
		queued, err := write(a.Store, func(w *store.Writer) (bool, error) {
			attempt, err := queueProbe(w, repo, sha, &jobs[i], int(a.ci.config.QueueMax), at)
			if err != nil {
				return false, err
			}
			if attempt != nil {
				n.Pending = &narrowPending{next.probe, attempt.ID}
			}
			return n.Pending != nil, putNarrowing(w, n)
		})
		if queued && err == nil {
			a.publishChecks([][2]string{{repo.Path, sha}})
		}
		return err
	}
}

// queueProbe admits a diagnostic attempt without creating a CI run.
func queueProbe(w *store.Writer, repo *Repo, sha string, job *ci.JobDef, limit int, at string) (*Attempt, error) {
	count, err := admissionCount(&w.Reader, ClassLanding, limit, nil)
	if err != nil || count >= limit {
		return nil, err
	}
	attempt, err := newJob(w, repo.ID, repo.Path, sha, "probe", job, repo.CINetwork, at)
	if err != nil {
		return nil, err
	}
	attempt.Purpose, attempt.AllowReuse = PurposeProbe, false
	return attempt, putAttempt(w, nil, attempt)
}

func (a *App) attachExistingHints(w *store.Writer, repo *Repo, ticket *Ticket) error {
	if ticket.Repair.Branch != nil {
		return nil
	}
	base, err := latestVerifiedSHA(&w.Reader, repo.ID)
	if err != nil || base == nil {
		return err
	}
	for _, job := range ticket.Repair.Jobs {
		n, err := getRecord[narrowing](&w.Reader, store.CINarrowings, narrowingKey(repo.ID, *base, job))
		if err != nil {
			return err
		}
		if n != nil {
			if _, err := a.attachNarrowingHint(w, repo, ticket, n); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) attachNarrowingHint(w *store.Writer, repo *Repo, t *Ticket, n *narrowing) (uint64, error) {
	job := repairText(n.Job)
	var body string
	switch n.Conclusion {
	case "found":
		if n.Boundary == nil {
			return 0, errInternal("narrowing conclusion has no boundary")
		}
		parent, sha := n.Boundary[0], n.Boundary[1]
		pulls, err := store.PrefixAll[Pull](&w.Reader, store.Pulls, idKey(repo.ID))
		if err != nil {
			return 0, err
		}
		origin := "not from a pull request of this server"
		for _, p := range pulls {
			if p.Merged && deref(p.MergeSHA) == sha {
				origin = fmt.Sprintf("[!%d](%s/pulls/%d) by %s", p.Number, repositoryPage(repo.Path), p.Number, repairText(p.Author))
				break
			}
		}
		body = fmt.Sprintf("Hint: %s passes at %.7s and fails at %.7s, the first commit where it fails (%s). It only helps to find the cause; the assignment stays.", job, parent, sha, origin)
	case "outside":
		body = fmt.Sprintf("Hint: %s also fails at %.7s, the last verified commit, which passed it before. The cause is outside the commits since: the environment, a dependency, the date or time, or an intermittent test.", job, n.Base)
	case "inconsistent":
		var results []string
		for i, sha := range n.Commits {
			for _, r := range n.Results[i] {
				label := fmt.Sprintf("%.7s: %s", sha, repairText(r.Outcome))
				if r.Attempt != nil {
					label += fmt.Sprintf(" [Job](%s/jobs/%s)", repositoryPage(repo.Path), *r.Attempt)
				}
				results = append(results, label)
			}
		}
		body = fmt.Sprintf("Hint: %s on the commits in between does not split into passing and failing at one commit (%s). It may be intermittent.", job, strings.Join(results, ", "))
	case "not_reproduced":
		body = fmt.Sprintf("Hint: Main verification marked %s as failed at %.7s. Narrowing observed no failing result for the job and stopped after two successful diagnostic runs at that commit.", job, n.FailedSHA)
	default:
		return 0, nil
	}
	target := Target{Kind: "ticket", Repo: repo.ID, Number: t.Number}
	comments, err := store.PrefixAll[Comment](&w.Reader, store.Comments, target.prefix())
	if err != nil {
		return 0, err
	}
	type hintKey struct {
		SHA string `json:"sha"`
		Job string `json:"job"`
	}
	meta := struct {
		Hint hintKey `json:"repair_hint"`
	}{hintKey{n.FailedSHA, n.Job}}
	for _, c := range comments {
		var old struct {
			Hint hintKey `json:"repair_hint"`
		}
		if c.Meta != nil && json.Unmarshal(*c.Meta, &old) == nil && old.Hint == meta.Hint {
			return 0, nil
		}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return 0, err
	}
	_, err = insertComment(w, target, "branvil", body, ptr(jsontext.Value(raw)))
	return t.Number, err
}
