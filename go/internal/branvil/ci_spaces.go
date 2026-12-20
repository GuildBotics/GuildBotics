package branvil

import (
	"cmp"
	"encoding/json/v2"
	"maps"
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
	Job              string                 `json:"job"`
	Area             string                 `json:"area"`
	Latest           *spacePoint            `json:"latest"`
	Previous         *spacePoint            `json:"previous"`
	Daily            map[string]*spacePoint `json:"daily"`
	State            string                 `json:"state"`
	Alert            *spacePoint            `json:"alert"`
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

func (r *spaceRow) add(p *spacePoint, since string) {
	p.Percent = 100 * float64(p.Peak) / float64(p.Limit)
	p.Level = "normal"
	if p.Percent >= 90 {
		p.Level = "warning"
	} else if p.Percent >= 85 {
		p.Level = "caution"
	}
	r.Previous, r.Latest = r.Latest, p
	day := p.At[:10]
	if day >= since && (r.Daily[day] == nil || r.Daily[day].Percent < p.Percent) {
		r.Daily[day] = p
	}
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

// Read just the attempt columns used by the history. An attempt without
// a measurement neither clears an alert nor replaces a measured peak.
type spaceAttempt struct {
	Repo string `json:"repo"`
	ID   string `json:"id"`
	Job  struct {
		Name string `json:"name"`
	} `json:"job"`
	Runner   *string        `json:"runner"`
	Finished *string        `json:"finished_at"`
	Spaces   *ci.Workspaces `json:"spaces"`
	Seq      uint64         `json:"seq"`
}

func (a *App) spaceHistory(c *caller, path string, target *string) ([]spaceRow, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	history, err := a.spaceHistoryIndex.snapshot(a.Store, repo.ID)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(history, func(x, y spaceAttempt) int {
		return cmp.Or(cmp.Compare(*x.Finished, *y.Finished), cmp.Compare(x.Seq, y.Seq))
	})
	since := time.Now().UTC().AddDate(0, 0, -29).Format(time.DateOnly)
	rows := map[[2]string]*spaceRow{}
	for _, x := range history {
		for area, u := range map[string]*ci.SpaceUsage{"/tmp": x.Spaces.Tmp, "/work": x.Spaces.Work, "RAM": x.Spaces.RAM} {
			if u == nil || u.Limit == 0 {
				continue
			}
			key := [2]string{x.Job.Name, area}
			if rows[key] == nil {
				rows[key] = &spaceRow{Job: x.Job.Name, Area: area, Daily: map[string]*spacePoint{}}
			}
			rows[key].add(&spacePoint{x.ID, *x.Finished, x.Runner, u.Peak, u.Limit, 0, ""}, since)
		}
		if target != nil && x.ID == *target {
			break
		}
	}
	out := []spaceRow{}
	for _, row := range rows {
		if target == nil || row.Latest.ID == *target {
			out = append(out, *row)
		}
	}
	slices.SortFunc(out, func(x, y spaceRow) int { return cmp.Or(cmp.Compare(x.Job, y.Job), cmp.Compare(x.Area, y.Area)) })
	return out, nil
}

// Completed measurements are immutable. Load a compact projection once and
// add committed results before publishing their check events. The attempt ID
// deduplicates a finish racing the initial read.
type spaceIndex struct {
	mu    sync.Mutex
	repos map[string]map[string]spaceAttempt
}

func (idx *spaceIndex) add(x spaceAttempt) {
	if x.Spaces == nil || x.Finished == nil {
		return
	}
	if idx.repos[x.Repo] == nil {
		idx.repos[x.Repo] = map[string]spaceAttempt{}
	}
	idx.repos[x.Repo][x.ID] = x
}

func (idx *spaceIndex) record(a *Attempt) {
	if a.Spaces == nil {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.repos != nil {
		x := spaceAttempt{Repo: a.Repo, ID: a.ID, Runner: a.Runner, Finished: a.FinishedAt, Spaces: a.Spaces, Seq: a.Seq}
		x.Job.Name = a.Job.Name
		idx.add(x)
	}
}

func (idx *spaceIndex) snapshot(db *store.Store, repo string) ([]spaceAttempt, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.repos == nil {
		idx.repos = map[string]map[string]spaceAttempt{}
		err := db.Read(func(r *store.Reader) error {
			return r.CheckRows(store.CIAttempts, func(_, raw []byte) error {
				var x spaceAttempt
				if err := json.Unmarshal(raw, &x); err != nil {
					return err
				}
				idx.add(x)
				return nil
			})
		})
		if err != nil {
			idx.repos = nil
			return nil, err
		}
	}
	return slices.Collect(maps.Values(idx.repos[repo])), nil
}
