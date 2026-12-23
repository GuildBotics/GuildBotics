package branvil

import (
	"cmp"
	"encoding/json/v2"
	"log/slog"
	"slices"
	"sync"
	"time"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

type spacePoint struct {
	ID      string  `json:"id"`
	At      string  `json:"at"`
	Runner  *string `json:"runner"`
	Peak    uint64  `json:"peak"`
	Limit   uint64  `json:"limit"`
	Percent float64 `json:"percent"`
	Level   string  `json:"level"`
}

type spaceRow struct {
	Job              string      `json:"job"`
	Area             string      `json:"area"`
	Latest           *spacePoint `json:"latest"`
	Previous         *spacePoint `json:"previous"`
	State            string      `json:"state"`
	Alert            *spacePoint `json:"alert"`
	caution, warning *spacePoint
	below85, below90 int
}

func hold(active **spacePoint, below *int, p *spacePoint, threshold float64) {
	if p.Percent >= threshold {
		if *active == nil {
			*active = p
		}
		*below = 0
	} else {
		*below++
		if *below >= 3 {
			*active = nil
		}
	}
}

func (r *spaceRow) add(p *spacePoint) {
	p.Percent = 100 * float64(p.Peak) / float64(p.Limit)
	p.Level = "normal"
	if p.Percent >= 90 {
		p.Level = "warning"
	} else if p.Percent >= 85 {
		p.Level = "caution"
	}
	r.Previous, r.Latest = r.Latest, p
	hold(&r.caution, &r.below85, p, 85)
	hold(&r.warning, &r.below90, p, 90)
	r.Alert = cmp.Or(r.warning, r.caution)
	r.State = "normal"
	if r.warning != nil {
		r.State = "warning"
	} else if r.caution != nil {
		r.State = "caution"
	}
}

// Keep only fields used by the dashboard, including for live completions.
type spaceAttempt struct {
	Repo string `json:"repo"`
	ID   string `json:"id"`
	Job  struct {
		Name string `json:"name"`
	} `json:"job"`
	Runner     *string        `json:"runner"`
	Started    *string        `json:"started_at"`
	Finished   *string        `json:"finished_at"`
	Reused     *string        `json:"reused_from"`
	Conclusion string         `json:"conclusion"`
	Spaces     *ci.Workspaces `json:"spaces"`
	Seq        uint64         `json:"seq"`
	Allocation struct {
		Memory uint64 `json:"vm_memory_mib"`
	} `json:"allocation"`
	Resources struct {
		Peak *uint64 `json:"guest_peak_memory_mib"`
	} `json:"resources"`
}

func (x *spaceAttempt) executed() bool {
	return x.Started != nil && x.Finished != nil && x.Runner != nil && x.Reused == nil && slices.Contains([]string{"success", "failure", "timed_out", "startup_failure"}, x.Conclusion)
}

// A cancelled run can still have measured spaces in its attempt drawer.
func (x *spaceAttempt) keep() bool {
	return x.Finished != nil && (x.Spaces != nil || x.executed())
}

func byFinish(x, y *spaceAttempt) int {
	return cmp.Or(cmp.Compare(*x.Finished, *y.Finished), cmp.Compare(x.Seq, y.Seq))
}

func windowStart() time.Time { return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -29) }

// Range copies the bytes. Release the read transaction before decoding each
// page so a database remap or a runner write never waits for the full scan.
func scanAttempts(db *store.Store, closing <-chan struct{}, visit func(*spaceAttempt)) error {
	const batch = 256
	var start store.Bound
	for {
		select {
		case <-closing:
			return nil
		default:
		}
		rows, err := read(db, func(r *store.Reader) ([]store.Raw, error) {
			return r.Range(store.CIAttempts, start, store.Bound{}, batch, false)
		})
		if err != nil {
			return err
		}
		for _, row := range rows {
			var x spaceAttempt
			if err := json.Unmarshal(row.Value, &x); err != nil {
				return err
			}
			if x.keep() {
				visit(&x)
			}
		}
		if len(rows) < batch {
			return nil
		}
		start = store.Excluded(rows[len(rows)-1].Key)
	}
}

type jobKey struct{ repo, name string }

// A job may take longer than the dashboard window to accumulate 20 successes.
type recentSuccesses map[jobKey][]*spaceAttempt

func (history recentSuccesses) add(x *spaceAttempt) {
	const limit = 20
	if x.Conclusion != "success" || !x.executed() {
		return
	}
	key := jobKey{x.Repo, x.Job.Name}
	xs := history[key]
	i, found := slices.BinarySearchFunc(xs, x, byFinish)
	if found || (len(xs) == limit && i == 0) {
		return
	}
	xs = slices.Insert(xs, i, x)
	if len(xs) > limit {
		xs = slices.Delete(xs, 0, 1)
	}
	history[key] = xs
}

type spaceIndex struct {
	mu     sync.Mutex
	ready  chan struct{}
	err    error
	recent recentSuccesses
	repos  map[string][]*spaceAttempt
}

func (idx *spaceIndex) prepare(db *store.Store, closing <-chan struct{}) {
	defer close(idx.ready)
	cutoff := formatTime(windowStart())
	repos := map[string][]*spaceAttempt{}
	recent := recentSuccesses{}
	idx.err = scanAttempts(db, closing, func(x *spaceAttempt) {
		recent.add(x)
		if *x.Finished >= cutoff {
			repos[x.Repo] = append(repos[x.Repo], x)
		}
	})
	if idx.err != nil {
		slog.Warn("CI: job duration estimates unavailable", "error", idx.err)
	}
	for _, xs := range repos {
		slices.SortFunc(xs, byFinish)
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	pending := idx.repos
	idx.repos = repos
	idx.recent = recent
	for _, xs := range pending {
		for _, x := range xs {
			// The finish may already be in the scan. insert deduplicates
			// by the immutable finish time and attempt sequence.
			idx.insert(x)
		}
	}
}

func (idx *spaceIndex) insert(x *spaceAttempt) {
	idx.recent.add(x)
	xs := idx.repos[x.Repo]
	i, found := slices.BinarySearchFunc(xs, x, byFinish)
	if !found {
		idx.repos[x.Repo] = slices.Insert(xs, i, x)
	}
}

func (idx *spaceIndex) record(a *Attempt) {
	x := &spaceAttempt{Repo: a.Repo, ID: a.ID, Runner: a.Runner, Started: a.StartedAt, Finished: a.FinishedAt, Reused: a.ReusedFrom, Spaces: a.Spaces, Seq: a.Seq}
	x.Job.Name = a.Job.Name
	if a.Conclusion != nil {
		x.Conclusion = *a.Conclusion
	}
	if !x.keep() {
		return
	}
	if a.Allocation != nil {
		x.Allocation.Memory = a.Allocation.VMMemoryMiB
	}
	if a.Resources != nil {
		x.Resources.Peak = a.Resources.GuestPeakMemoryMiB
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.insert(x)
}

func (idx *spaceIndex) snapshot(repo, since string) ([]*spaceAttempt, error) {
	<-idx.ready
	idx.mu.Lock()
	defer idx.mu.Unlock()
	xs := idx.repos[repo]
	i, _ := slices.BinarySearchFunc(xs, since, func(x *spaceAttempt, date string) int { return cmp.Compare(*x.Finished, date) })
	clear(xs[:i])
	idx.repos[repo] = xs[i:]
	return slices.Clone(xs[i:]), idx.err
}

func (a *App) spaceHistory(c *caller, path string, target *string) (any, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	since := windowStart()
	xs, err := a.spaceHistoryIndex.snapshot(repo.ID, formatTime(since))
	if err != nil {
		return nil, err
	}
	if target == nil {
		return summarizeJobs(xs, since), nil
	}
	return a.attemptSpaces(repo.ID, *target, xs)
}

// Attempt details can need a predecessor outside the dashboard window.
func (a *App) attemptSpaces(repo, id string, xs []*spaceAttempt) ([]spaceRow, error) {
	target, err := read(a.Store, func(r *store.Reader) (*Attempt, error) { return GetAttempt(r, id) })
	if err != nil {
		return nil, err
	}
	if target == nil || target.Repo != repo || target.Spaces == nil || target.FinishedAt == nil {
		return []spaceRow{}, nil
	}
	rows := map[string]*spaceRow{}
	collect := func(x *spaceAttempt) {
		if x.Repo == repo && x.Job.Name == target.Job.Name && (*x.Finished < *target.FinishedAt || *x.Finished == *target.FinishedAt && x.Seq <= target.Seq) {
			addSpaces(rows, x, nil)
		}
	}
	for _, x := range xs {
		collect(x)
	}
	needsHistory := len(rows) == 0
	for _, r := range rows {
		if r.Latest.ID == id && r.Previous == nil {
			needsHistory = true
		}
	}
	if needsHistory || *target.FinishedAt < formatTime(windowStart()) {
		var history []*spaceAttempt
		err = scanAttempts(a.Store, a.closing, func(x *spaceAttempt) {
			if x.Repo == repo && x.Job.Name == target.Job.Name && x.Spaces != nil && *x.Finished <= *target.FinishedAt {
				history = append(history, x)
			}
		})
		if err != nil {
			return nil, err
		}
		slices.SortFunc(history, byFinish)
		clear(rows)
		for _, x := range history {
			collect(x)
		}
	}
	out := []spaceRow{}
	for _, r := range rows {
		if r.Latest.ID == id {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b spaceRow) int { return cmp.Compare(a.Area, b.Area) })
	return out, nil
}
