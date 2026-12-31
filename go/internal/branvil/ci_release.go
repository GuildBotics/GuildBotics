package branvil

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

const defaultTagPrefix = "release/"

type releaseRule struct {
	prefix   string
	schedule []string
	zone     *time.Location
}

func (rule releaseRule) scheduleKey() string {
	return strings.Join(rule.schedule, ",") + " " + rule.zone.String()
}

func defaultReleaseRule() releaseRule {
	return releaseRule{defaultTagPrefix, []string{}, time.UTC}
}

func validTagText(name string) bool {
	if strings.Contains(name, "..") || strings.Contains(name, "//") {
		return false
	}
	for _, b := range []byte(name) {
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("-_./", rune(b))) {
			return false
		}
	}
	for i, part := range strings.Split(name, "/") {
		if i == 0 && part == "" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "-") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return name != ""
}

// releaseZoneData is the public-domain IANA data compiled in Go 1.27.5's
// lib/time/zoneinfo.zip. LoadLocationFromTZData keeps release schedules
// independent of the process environment and installed zoneinfo.
//
//go:embed release_zoneinfo.zip
var releaseZoneData []byte

var releaseZones = sync.OnceValues(func() (*zip.Reader, error) {
	return zip.NewReader(bytes.NewReader(releaseZoneData), int64(len(releaseZoneData)))
})

func loadReleaseZone(name string) (*time.Location, error) {
	if !base.ValidTimeZone(name) {
		return nil, fs.ErrNotExist
	}
	zones, err := releaseZones()
	if err != nil {
		return nil, err
	}
	data, err := fs.ReadFile(zones, name)
	if err != nil {
		return nil, err
	}
	return time.LoadLocationFromTZData(name, data)
}

func parseReleaseRule(table tomlTable) (releaseRule, string) {
	rule := defaultReleaseRule()
	prefix := table.string("tag_prefix")
	if *table.err != nil {
		return rule, ""
	}
	if prefix != nil {
		rule.prefix = *prefix
	}
	if len(rule.prefix) > 32 || !validTagText(rule.prefix) || !strings.ContainsRune("/-.", rune(rule.prefix[len(rule.prefix)-1])) {
		return rule, fmt.Sprintf("[release] tag_prefix '%s' is not a tag name prefix ([A-Za-z0-9_./-], at most 32, ending with '/', '-' or '.').", rule.prefix)
	}
	return rule, ""
}

type ReleasePlan struct {
	Schedule []string `json:"schedule"`
	TimeZone string   `json:"time_zone"`
}

func (plan *ReleasePlan) rule() (releaseRule, string) {
	rule := defaultReleaseRule()
	if plan == nil {
		return rule, ""
	}
	schedule := plan.Schedule
	if len(schedule) > 24 {
		return rule, "[release] schedule takes at most 24 times."
	}
	for _, slot := range schedule {
		hour, minute, ok := strings.Cut(slot, ":")
		valid := func(s string, max int) bool {
			return len(s) == 2 && s[0] >= '0' && s[0] <= '9' && s[1] >= '0' && s[1] <= '9' && int(s[0]-'0')*10+int(s[1]-'0') <= max
		}
		if !ok || !valid(minute, 59) || hour != "*" && !valid(hour, 23) {
			return rule, fmt.Sprintf("[release] schedule: '%s' is not a time (HH:MM every day, *:MM every hour).", slot)
		}
		if !slices.Contains(rule.schedule, slot) {
			rule.schedule = append(rule.schedule, slot)
		}
	}
	if zone := plan.TimeZone; zone != "" {
		loc, err := loadReleaseZone(zone)
		if err != nil {
			return rule, fmt.Sprintf("[release] time_zone '%s' is not an IANA time zone name.", zone)
		}
		rule.zone = loc
	}
	return rule, ""
}

// releaseSlots resolves ambiguous wall times to their first occurrence and
// omits wall times skipped by a clock change.
func releaseSlots(rule releaseRule, at time.Time) (time.Time, time.Time) {
	if len(rule.schedule) == 0 {
		return time.Time{}, time.Time{}
	}
	local := at.In(rule.zone)
	y, m, d := local.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	var prev, next time.Time
	for day := -1; day <= 1; day++ {
		date := today.AddDate(0, 0, day)
		y, m, d := date.Date()
		offsets := map[int]bool{}
		for _, sample := range []time.Time{date.Add(-24 * time.Hour), date, date.Add(24 * time.Hour), date.Add(48 * time.Hour)} {
			_, offset := sample.In(rule.zone).Zone()
			offsets[offset] = true
		}
		for _, slot := range rule.schedule {
			hour, minute, _ := strings.Cut(slot, ":")
			start, _ := strconv.Atoi(hour)
			end := start + 1
			if hour == "*" {
				end = 24
			}
			minuteOfHour, _ := strconv.Atoi(minute)
			for h := start; h < end; h++ {
				wall := time.Date(y, m, d, h, minuteOfHour, 0, 0, time.UTC)
				var first time.Time
				for offset := range offsets {
					candidate := wall.Add(-time.Duration(offset) * time.Second)
					converted := candidate.In(rule.zone)
					cy, cm, cd := converted.Date()
					if cy == y && cm == m && cd == d && converted.Hour() == h && converted.Minute() == minuteOfHour &&
						(first.IsZero() || candidate.Before(first)) {
						first = candidate
					}
				}
				switch {
				case first.IsZero():
				case !first.After(at) && (prev.IsZero() || first.After(prev)):
					prev = first
				case first.After(at) && (next.IsZero() || first.Before(next)):
					next = first
				}
			}
		}
	}
	return prev, next
}

type previewPublication struct {
	Status      string `json:"status"`
	Stage       string `json:"stage"`
	Reason      string `json:"reason,omitempty"`
	NextAt      string `json:"next_at,omitempty"`
	URL         string `json:"url,omitempty"`
	Destination string `json:"destination"`
}
type releaseState struct {
	// The frozen schema 59 upgrade reads Paused. Keep it false and outside the store.
	Paused       bool                           `json:"-"`
	Publications map[string]*previewPublication `json:"publications,omitempty"`
	LastSlot     *string                        `json:"last_slot"`
	Schedule     *string                        `json:"schedule"`
	Released     map[string]string              `json:"released"`
	// Reserved pins a commit. ReservedFrom waits for the first verified commit containing it.
	Reserved     []string `json:"reserved,omitempty"`
	ReservedFrom []string `json:"reserved_from,omitempty"`
}

func releasesOf(r *store.Reader, repo string) (*releaseState, error) {
	s, err := getRecord[releaseState](r, store.CIReleases, idKey(repo))
	if s == nil {
		s = &releaseState{}
	}
	if s.Released == nil {
		s.Released = map[string]string{}
	}
	return s, err
}

func (s *releaseState) reset(rule releaseRule, at time.Time) {
	s.Schedule, s.LastSlot = nil, nil
	if len(rule.schedule) > 0 {
		prev, _ := releaseSlots(rule, at)
		s.Schedule, s.LastSlot = ptr(rule.scheduleKey()), ptr(formatTime(prev))
	}
}

type releaseMain struct {
	tip     string
	history []string
	refs    map[string]string
	state   *releaseState
}

func (a *App) releaseRuleAt(ctx context.Context, repo *Repo, tip string) (releaseRule, *string, error) {
	rule, why := repo.ReleasePlan.rule()
	if repo.PublishPreviews {
		rule.prefix = "preview/"
	}
	if why != "" {
		return rule, nil, errInternal(why)
	}
	if tip == "" {
		return rule, nil, nil
	}
	file, err := readPipelineFile(ctx, a.git, a.Layout.RepoDir(repo.Path), tip)
	if err != nil || file.parsed == nil {
		return rule, file.invalid, err
	}
	if !repo.PublishPreviews {
		rule.prefix = file.parsed.release.prefix
	}
	return rule, nil, nil
}

func (a *App) releaseMain(ctx context.Context, repo *Repo) (*releaseMain, error) {
	dir := a.Layout.RepoDir(repo.Path)
	refs, err := a.git.allRefs(ctx, dir)
	if err != nil {
		return nil, err
	}
	m := &releaseMain{refs: refs, tip: refs["refs/heads/"+repo.DefaultBranch]}
	if m.tip != "" {
		text, err := a.git.runOK(ctx, dir, "rev-list", "--first-parent", m.tip, "--")
		if err != nil {
			return nil, err
		}
		m.history = strings.Fields(text)
	}
	m.state, err = read(a.Store, func(r *store.Reader) (*releaseState, error) { return releasesOf(r, repo.ID) })
	return m, err
}

func (m *releaseMain) tags() map[string][]string {
	tags := map[string][]string{}
	for _, tag := range slices.Backward(slices.Sorted(maps.Keys(m.state.Released))) {
		sha := m.state.Released[tag]
		if m.refs["refs/tags/"+tag] == sha {
			tags[sha] = append(tags[sha], tag)
		}
	}
	return tags
}

func (m *releaseMain) unreleased() []string {
	return beforeRelease(m.history, m.tags())
}

func beforeRelease(history []string, tags map[string][]string) []string {
	for i, sha := range history {
		if len(tags[sha]) > 0 {
			return history[:i]
		}
	}
	return history
}

func (m *releaseMain) verified(sha string) bool { return m.refs["refs/branvil/verified/"+sha] == sha }

func (m *releaseMain) nextName(rule releaseRule, at time.Time) string {
	stem := rule.prefix + at.In(rule.zone).Format("2006-01-02") + "-"
	var last uint64
	for ref := range m.refs {
		if rest, ok := strings.CutPrefix(ref, "refs/tags/"+stem); ok {
			if n, err := strconv.ParseUint(rest, 10, 64); err == nil {
				last = max(last, n)
			}
		}
	}
	if last < ^uint64(0) {
		last++
	}
	return stem + strconv.FormatUint(last, 10)
}

type releasePoint struct {
	SHA   string        `json:"sha"`
	Notes []releaseNote `json:"notes"`
}

func (a *App) releasePoints(repo *Repo, shas []string) ([]releasePoint, error) {
	return read(a.Store, func(r *store.Reader) ([]releasePoint, error) {
		points := []releasePoint{}
		for _, sha := range shas {
			notes, err := getRecord[[]releaseNote](r, store.CIReleasePoints, RunKey(repo.ID, sha))
			if err != nil {
				return nil, err
			}
			if notes != nil {
				points = append(points, releasePoint{sha, *notes})
			}
		}
		return points, nil
	})
}

func (a *App) putRelease(repo *Repo, state *releaseState) error {
	return a.Store.Write(func(w *store.Writer) error { return w.Put(store.CIReleases, idKey(repo.ID), state) })
}

func (a *App) releaseCommit(ctx context.Context, repo *Repo, m *releaseMain, name, sha string) error {
	ref := "refs/tags/" + name
	if m.refs[ref] != "" {
		return errConflictCode("release_tag_exists", "The tag %s exists.", name)
	}
	// A record written before its tag reserves the name after a crash.
	m.state.Released[name] = sha
	if repo.PublishPreviews {
		if !m.verified(sha) || repo.Upstream == nil {
			return errConflict("Missing verification or upstream.")
		}
		if m.state.Publications == nil {
			m.state.Publications = make(map[string]*previewPublication)
		}
		m.state.Publications[name] = &previewPublication{Status: "running", Stage: "tag", Destination: repo.Upstream.Repository}
	}
	if err := a.putRelease(repo, m.state); err != nil {
		return err
	}
	if _, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "-m", "release", ref, sha, zeroSHA); err != nil {
		return err
	}
	m.refs[ref] = sha
	a.Events.Publish("release", repo.Path, "")
	return nil
}

func (a *App) advanceRelease(ctx context.Context, repo *Repo, at time.Time) error {
	tips, err := a.git.branchTips(ctx, a.Layout.RepoDir(repo.Path))
	tip := tips[repo.DefaultBranch]
	if err != nil || tip == "" {
		return err
	}
	rule, problem, err := a.releaseRuleAt(ctx, repo, tip)
	if err != nil {
		return err
	}
	state, err := read(a.Store, func(r *store.Reader) (*releaseState, error) { return releasesOf(r, repo.ID) })
	if err != nil {
		return err
	}
	if problem == nil && state.reservationCount() > 0 {
		m, err := a.releaseMain(ctx, repo)
		if err != nil {
			return err
		}
		if _, err := a.releaseDue(ctx, repo, m, rule, at, false); err != nil {
			return err
		}
		state = m.state
	}
	if problem != nil || len(rule.schedule) == 0 {
		if state.Schedule == nil && state.LastSlot == nil {
			return nil
		}
		state.Schedule, state.LastSlot = nil, nil
		return a.putRelease(repo, state)
	}
	schedule := rule.scheduleKey()
	slot, _ := releaseSlots(rule, at)
	if deref(state.Schedule) != schedule {
		state.Schedule, state.LastSlot = &schedule, ptr(formatTime(slot))
		return a.putRelease(repo, state)
	}
	last, err := time.Parse(time.RFC3339Nano, deref(state.LastSlot))
	if err != nil || !last.Before(slot) {
		return nil
	}
	m, err := a.releaseMain(ctx, repo)
	if err != nil {
		return err
	}
	m.state = state
	if done, err := a.releaseDue(ctx, repo, m, rule, at, true); err != nil || !done {
		return err
	}
	state.LastSlot = ptr(formatTime(slot))
	return a.putRelease(repo, state)
}

func (s *releaseState) reservationCount() int {
	return len(s.Reserved) + len(s.ReservedFrom)
}

func (s *releaseState) removeReservations(drop func(string) bool) {
	s.Reserved = slices.DeleteFunc(s.Reserved, drop)
	s.ReservedFrom = slices.DeleteFunc(s.ReservedFrom, drop)
}

// Walk the first-parent history newest first. Each success supersedes the
// newer ones for reservations at or before it. Until then the view follows
// the current attempt, even if an earlier batch failed.
func (m *releaseMain) reservationTargets(unreleased []string, current *verification) map[string]string {
	targets := make(map[string]string, m.state.reservationCount())
	target := ""
	for _, sha := range unreleased {
		if m.verified(sha) || current != nil && current.SHA == sha {
			target = sha
		}
		if slices.Contains(m.state.ReservedFrom, sha) {
			targets[sha] = target
		} else if slices.Contains(m.state.Reserved, sha) {
			targets[sha] = sha
		}
	}
	return targets
}

// releaseDue releases, oldest first, the verified commits that are reserved
// and, for the schedule, the release points and the newest one. One pass keeps
// a newer release from overtaking a commit an older one makes releasable. It
// stops, and reports false, at a release point that is not due.
func (a *App) releaseDue(ctx context.Context, repo *Repo, m *releaseMain, rule releaseRule, at time.Time, scheduled bool) (bool, error) {
	unreleased := m.unreleased()
	points, err := a.releasePoints(repo, unreleased)
	if err != nil {
		return false, err
	}
	done, err := a.releaseRange(ctx, repo, m, rule, at, unreleased, points, scheduled)
	if err != nil {
		return false, err
	}
	// A reservation outlives a crash between the release record and its tag.
	count := m.state.reservationCount()
	remaining := m.unreleased()
	m.state.removeReservations(func(sha string) bool { return !slices.Contains(remaining, sha) })
	if count == m.state.reservationCount() {
		return done, nil
	}
	return done, a.putRelease(repo, m.state)
}

func (a *App) releaseRange(ctx context.Context, repo *Repo, m *releaseMain, rule releaseRule, at time.Time, unreleased []string, points []releasePoint, scheduled bool) (bool, error) {
	due := map[string]bool{}
	for _, target := range m.reservationTargets(unreleased, nil) {
		due[target] = true
	}
	newest := slices.IndexFunc(unreleased, m.verified)
	for i, sha := range slices.Backward(unreleased) {
		point := slices.ContainsFunc(points, func(p releasePoint) bool { return p.SHA == sha })
		if m.verified(sha) && (due[sha] || scheduled && (point || i == newest)) {
			if err := a.releaseCommit(ctx, repo, m, m.nextName(rule, at), sha); err != nil {
				return false, err
			}
		} else if point {
			return false, nil
		}
	}
	return true, nil
}

func (m *releaseMain) checkReservation(r *store.Reader, repo *Repo, input *releaseInput) error {
	unreleased := m.unreleased()
	i := slices.Index(unreleased, input.SHA)
	if i < 0 {
		return errReleaseNotNewer(repo, input.SHA)
	}
	if !input.IncludeLater {
		if slices.Contains(m.state.ReservedFrom, input.SHA) {
			return errVerificationChanged()
		}
		running, err := verifyRunning(r, repo.ID, input.SHA)
		if err != nil || running || m.verified(input.SHA) {
			return err
		}
		return errReleaseNotVerified(repo, input.SHA)
	}
	current, err := verificationOf(r, repo.ID, "")
	if err != nil {
		return err
	}
	h := verificationHistory{m.tip, m.refs, current}
	// Waiting means neither this commit nor a newer one has a verification.
	source, err := h.nearest(r, repo, unreleased[:i+1])
	if err != nil || source == nil {
		return err
	}
	return errVerificationChanged()
}

func (a *App) reserveRelease(repo *Repo, m *releaseMain, input *releaseInput) error {
	if *input.Reserve {
		if err := a.Store.Read(func(r *store.Reader) error {
			return m.checkReservation(r, repo, input)
		}); err != nil {
			return err
		}
	}
	m.state.removeReservations(func(sha string) bool { return sha == input.SHA })
	if *input.Reserve {
		if input.IncludeLater {
			m.state.ReservedFrom = append(m.state.ReservedFrom, input.SHA)
		} else {
			m.state.Reserved = append(m.state.Reserved, input.SHA)
		}
	}
	if err := a.putRelease(repo, m.state); err != nil {
		return err
	}
	a.Events.Publish("release", repo.Path, "")
	return nil
}

func errVerificationChanged() error {
	return errConflictCode("release_verification_changed", "Verification changed. Check the commit before reserving again.")
}

func errReleaseNotNewer(repo *Repo, sha string) error {
	return errConflictCode("release_not_newer", "%s is not a commit of %s newer than its latest release.", sha, repo.DefaultBranch)
}

func errReleaseNotVerified(repo *Repo, sha string) error {
	return errConflictCode("release_not_verified", "%s has not passed the verification of %s.", sha, repo.DefaultBranch)
}

func (a *App) releaseLatestAndNewer(repo *Repo) ([]string, error) {
	var shas []string
	err := a.Locked(context.Background(), repo.ID, func(ctx context.Context) error {
		m, err := a.releaseMain(ctx, repo)
		if err != nil {
			return err
		}
		unreleased := m.unreleased()
		if len(unreleased) < len(m.history) {
			shas = m.history[:len(unreleased)+1]
		} else {
			for _, sha := range unreleased {
				if m.verified(sha) {
					shas = []string{sha}
					break
				}
			}
		}
		return nil
	})
	return shas, err
}

type releaseInput struct {
	Promote string  `json:"promote,omitempty"`
	Confirm string  `json:"confirm,omitempty"`
	Retry   string  `json:"retry,omitempty"`
	SHA     string  `json:"sha,omitzero"`
	Name    *string `json:"name"`
	// Reserve true reserves the release of sha; false withdraws it.
	Reserve      *bool `json:"reserve"`
	IncludeLater bool  `json:"include_later,omitzero"`
}

type releaseSummary struct {
	HasOtherCommits bool                `json:"has_other_commits,omitzero"`
	Running         bool                `json:"running,omitzero"`
	Promotable      bool                `json:"promotable,omitzero"`
	Publication     *previewPublication `json:"publication,omitempty"`
	Name            string              `json:"name"`
	verificationCommitInfo
}

type releaseReservation struct {
	verificationSource
	IncludeLater bool   `json:"include_later,omitzero"`
	TargetSHA    string `json:"target_sha,omitzero"`
}

type releaseView struct {
	PendingStable   string         `json:"pending_stable,omitzero"`
	Promotion       *promotion     `json:"promotion,omitempty"`
	PublishPreviews bool           `json:"publish_previews,omitzero"`
	TagPrefix       string         `json:"tag_prefix"`
	Schedule        []string       `json:"schedule"`
	TimeZone        string         `json:"time_zone"`
	NextAt          *string        `json:"next_at"`
	Problem         *string        `json:"problem"`
	NextName        string         `json:"next_name"`
	Points          []releasePoint `json:"points"`
	// Reserved are the commits waiting for their reserved release, newest first.
	Reserved    []releaseReservation `json:"reserved"`
	Releases    []releaseSummary     `json:"releases"`
	SinceOnMain *bool                `json:"since_on_main"`
}

func (a *App) releases(ctx context.Context, c *caller, path string, since *string, input *releaseInput) (*releaseView, error) {
	if since != nil && !oid(*since) {
		return nil, errInvalid("since must be a full commit SHA.")
	}
	if input != nil {
		if err := c.requireOwner(); err != nil {
			return nil, err
		}
		if input.IncludeLater && (input.Reserve == nil || !*input.Reserve) {
			return nil, errInvalid("include_later requires a reservation.")
		}
		if input.Promote != "" || input.Confirm != "" {
			if input.Promote == "" || input.SHA != "" || input.Name != nil || input.Retry != "" || input.Reserve != nil {
				return nil, errInvalid("Specify a preview separately.")
			}
			return a.promote(ctx, c, path, input)
		}
		if input.Retry != "" {
			if input.SHA != "" || input.Name != nil || input.Reserve != nil {
				return nil, errInvalid("Specify retry separately from sha and name.")
			}
		} else if !oid(input.SHA) {
			return nil, errInvalid("sha must be a full commit SHA.")
		} else if input.Reserve != nil && input.Name != nil {
			return nil, errInvalid("A reserved release takes the next name.")
		}
	}
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	var view *releaseView
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		repo, err = read(a.Store, func(r *store.Reader) (*Repo, error) {
			if input != nil {
				return writableByID(r, repo.ID)
			}
			return repoByID(r, repo.ID)
		})
		if err != nil {
			return err
		}
		m, err := a.releaseMain(ctx, repo)
		if err != nil {
			return err
		}
		rule, problem, err := a.releaseRuleAt(ctx, repo, m.tip)
		if err != nil {
			return err
		}
		at := time.Now()
		_, next := releaseSlots(rule, at)
		if input != nil && input.Retry != "" {
			job := m.state.Publications[input.Retry]
			if !repo.PublishPreviews || job == nil || (job.Status != "stopped" && job.Status != "waiting") || repo.Upstream == nil || job.Destination != repo.Upstream.Repository {
				return errConflict("This release is not waiting for publication.")
			}
			job.Status, job.Stage, job.NextAt, job.Reason = "running", "tag", "", ""
			if err := a.putRelease(repo, m.state); err != nil {
				return err
			}
			a.Events.Publish("release", repo.Path, "")
		} else if input != nil {
			if input.Reserve != nil {
				err = a.reserveRelease(repo, m, input)
			} else {
				err = a.requestRelease(ctx, repo, m, rule, problem, input, at)
			}
			if err != nil {
				return err
			}
			// The reserved commit may have passed since the owner read the
			// page, and a released point may have held back a reserved one.
			// The request itself is done, and the patrol tries these again.
			if problem == nil {
				if _, err := a.releaseDue(ctx, repo, m, rule, at, false); err != nil {
					slog.Warn("reserved release", "repository", repo.Path, "error", err)
				}
			}
		}
		unreleased := m.unreleased()
		points, err := a.releasePoints(repo, unreleased)
		if err != nil {
			return err
		}
		view = &releaseView{PublishPreviews: repo.PublishPreviews, TagPrefix: rule.prefix, Schedule: rule.schedule, TimeZone: rule.zone.String(),
			Problem: problem, NextName: m.nextName(rule, at), Points: points, Reserved: []releaseReservation{}, Releases: []releaseSummary{}}
		if err := a.Store.Read(func(r *store.Reader) error {
			current, err := verificationOf(r, repo.ID, "")
			if err != nil {
				return err
			}
			h := verificationHistory{m.tip, m.refs, current}
			targets := m.reservationTargets(unreleased, current)
			for _, sha := range unreleased {
				target, ok := targets[sha]
				if !ok {
					continue
				}
				row := releaseReservation{verificationSource: verificationSource{sha, "waiting"}}
				if slices.Contains(m.state.ReservedFrom, sha) {
					row.IncludeLater, row.TargetSHA = true, target
				}
				if target != "" {
					row.Mark, err = h.mark(r, repo, target)
					if err != nil {
						return err
					}
				}
				view.Reserved = append(view.Reserved, row)
			}
			return nil
		}); err != nil {
			return err
		}
		if !next.IsZero() && problem == nil {
			view.NextAt = ptr(formatTime(next))
		}
		history := m.history
		if since != nil {
			index := slices.Index(history, *since)
			view.SinceOnMain = ptr(index >= 0)
			if index >= 0 {
				history = history[:index]
			}
		}
		tags := m.tags()
		var shas []string
		hasOthers := map[string]bool{}
		for i, sha := range history {
			if len(tags[sha]) > 0 {
				shas = append(shas, sha)
				hasOthers[sha] = i+1 < len(m.history) && len(tags[m.history[i+1]]) == 0
			}
		}
		if len(shas) == 0 {
			return nil
		}
		args := []string{"show", "-s", "--no-color", "--format=%H%x00%s%x00%an%x00%ae%x00%aI"}
		args = append(args, shas...)
		text, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), append(args, "--")...)
		if err != nil {
			return err
		}
		authors, err := a.commitAuthors()
		if err != nil {
			return err
		}
		bySHA := make(map[string]verificationCommitInfo, len(shas))
		for _, line := range lines(text) {
			info, err := parseVerificationCommit(line, authors)
			if err != nil {
				return err
			}
			bySHA[info.SHA] = info
		}
		_, running, _ := strings.Cut(base.BuildVersion(), "+")
		latest := m.latestStable(repo, "")
		if latest != "" && m.state.Publications[latest].Status != "published" {
			view.PendingStable = latest
		}
		for _, sha := range shas {
			info, ok := bySHA[sha]
			if !ok {
				return errInternal("Release commit is missing.")
			}
			for _, name := range tags[sha] {
				if since != nil && strings.HasPrefix(name, "stable/") && len(tags[sha]) > 1 {
					continue
				}
				row := releaseSummary{HasOtherCommits: hasOthers[sha], Publication: m.state.Publications[name], Name: name, verificationCommitInfo: info}
				if repo.PublishPreviews {
					row.Running = sha == running
					row.Promotable = m.eligible(repo, name, latest)
				}
				view.Releases = append(view.Releases, row)
			}
		}
		return nil
	})
	return view, err
}

func (a *App) requestRelease(ctx context.Context, repo *Repo, m *releaseMain, rule releaseRule, problem *string, input *releaseInput, at time.Time) error {
	if m.tip == "" {
		return errNotFound("The default branch does not exist.")
	}
	if problem != nil {
		return errConflictCode("release_pipeline_invalid", "The release rule is unknown: %s", *problem)
	}
	var name string
	if input.Name != nil {
		name = rule.prefix + *input.Name
		if len(*input.Name) == 0 || len(*input.Name) > 64 || !validTagText(name) || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") {
			return errInvalid("'%s' is not a release name ([A-Za-z0-9_./-], at most 64).", *input.Name)
		}
	}
	unreleased := m.unreleased()
	index := slices.Index(unreleased, input.SHA)
	if index < 0 {
		return errReleaseNotNewer(repo, input.SHA)
	}
	if !m.verified(input.SHA) {
		return errReleaseNotVerified(repo, input.SHA)
	}
	older := unreleased[index+1:]
	points, err := a.releasePoints(repo, older)
	if err != nil {
		return err
	}
	if len(points) > 0 {
		return errConflictCode("release_point_first", "%s is a release point: release it before %s.", points[len(points)-1].SHA, input.SHA)
	}
	// The owner may get the lock before the verification sweep. Honor
	// earlier batches first, leaving the requested SHA its manual name.
	if len(m.state.ReservedFrom) > 0 {
		if _, err := a.releaseRange(ctx, repo, m, rule, at, older, points, false); err != nil {
			return err
		}
	}
	if input.Name == nil {
		name = m.nextName(rule, at)
	}
	return a.releaseCommit(ctx, repo, m, name, input.SHA)
}
