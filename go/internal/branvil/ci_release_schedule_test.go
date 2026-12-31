package branvil

import (
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/branvil/store"
)

func TestReleaseSectionDefaultsAndValidation(t *testing.T) {
	t.Parallel()
	job := "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n"
	for _, text := range []string{job, "[release]\nschedule=['noon']\ntime_zone='Mars/Base'\n" + job, "[release]\n" + job} {
		p, why := parsePipeline(text)
		if why != "" || p.release.prefix != "release/" || p.release.zone != time.UTC || len(p.release.schedule) != 0 {
			t.Fatalf("default rule: %v %s", p, why)
		}
	}
	p, why := legacyRelease("[release]\ntag_prefix='v-'\nschedule=['12:00','*:05','12:00','00:00','23:59']\ntime_zone='Asia/Tokyo'\n" + job)
	if why != "" || p.release.zone.String() != "Asia/Tokyo" ||
		!slices.Equal(p.release.schedule, []string{"12:00", "*:05", "00:00", "23:59"}) {
		t.Fatalf("configured rule: %v %s", p, why)
	}
	for _, c := range [][2]string{
		{"tag_prefix='release'", "tag_prefix"}, {"tag_prefix='rel..ease/'", "tag_prefix"},
		{"tag_prefix='/x/'", "tag_prefix"}, {"tag_prefix='a b/'", "tag_prefix"},
		{"tag_prefix='x.lock/'", "tag_prefix"}, {"tag_prefix=''", "tag_prefix"},
		{"schedule=['24:00']", "'24:00'"}, {"schedule=['12:60']", "'12:60'"},
		{"schedule=['9:00']", "'9:00'"}, {"schedule=['*:5']", "'*:5'"}, {"schedule=['noon']", "'noon'"},
		{"schedule=[" + strings.Repeat("'*:00',", 25) + "]", "at most 24"},
		{"time_zone='Mars/Base'", "time_zone"}, {"time_zone='asia/tokyo'", "time_zone"},
		{"time_zone='Factory'", "time_zone"}, {"every='day'", "every"},
	} {
		parse := legacyRelease
		if strings.HasPrefix(c[0], "tag_prefix") || c[1] == "every" {
			parse = parsePipeline
		}
		if _, why := parse("[release]\n" + c[0] + "\n" + job); !strings.Contains(why, c[1]) {
			t.Errorf("%s: %s, want %q", c[0], why, c[1])
		}
	}
}

func TestReleaseTagCharacters(t *testing.T) {
	t.Parallel()
	job := "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n"
	for _, name := range []string{"release/", "v-", "r.", "team/release/"} {
		if _, why := parsePipeline("[release]\ntag_prefix='" + name + "'\n" + job); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
	for _, name := range []string{"release", "-x/", "a//", ".x/", "a/.b/", "x.lock/", "a~/", strings.Repeat("a", 32) + "/"} {
		if _, why := parsePipeline("[release]\ntag_prefix='" + name + "'\n" + job); why == "" {
			t.Errorf("accepted %s", name)
		}
	}
	for _, name := range []string{"release/2026-11-26-1", "release/x_y.z"} {
		if !validTagText(name) {
			t.Errorf("rejected %s", name)
		}
	}
	for _, name := range []string{"release/a b", "release/a..b", "release/.x", "release/-x", "release/a:b"} {
		if validTagText(name) {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestReleaseSlotsFollowTheRuleZoneDayAndHour(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		slot, zone, at, prev, next string
	}{
		{"12:00", "Asia/Tokyo", "2026-11-26T02:59:00Z", "2026-11-25T03:00:00Z", "2026-11-26T03:00:00Z"},
		{"12:00", "Asia/Tokyo", "2026-11-26T03:00:00Z", "2026-11-26T03:00:00Z", "2026-11-27T03:00:00Z"},
		{"*:30", "Asia/Kolkata", "2026-11-26T03:10:00Z", "2026-11-26T03:00:00Z", "2026-11-26T04:00:00Z"},
		{"02:30", "America/New_York", "2026-03-08T12:00:00Z", "2026-03-07T07:30:00Z", "2026-03-09T06:30:00Z"},
		{"01:30", "America/New_York", "2026-11-01T06:00:00Z", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
	} {
		zone := must[*time.Location](t)(loadReleaseZone(c.zone))
		at := must[time.Time](t)(time.Parse(time.RFC3339, c.at))
		prev, next := releaseSlots(releaseRule{"release/", []string{c.slot}, zone}, at)
		if prev.Format(time.RFC3339) != c.prev || next.Format(time.RFC3339) != c.next {
			t.Errorf("%s in %s at %s: %v %v", c.slot, c.zone, at, prev, next)
		}
	}
	if prev, next := releaseSlots(defaultReleaseRule(), time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)); !prev.IsZero() || !next.IsZero() {
		t.Errorf("manual schedule has slots: %v %v", prev, next)
	}
}

func TestReleaseScheduleWaitsForNextSlotAndReleasesPointsBeforeNewest(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	repo.ReleasePlan = &ReleasePlan{[]string{"12:00"}, "Asia/Tokyo"}
	storedBare(t, a, repo, true)
	work := newWorkTree(t, a, "main")
	pipeline := "[release]\ntag_prefix='release/'\nschedule=['12:00']\ntime_zone='Asia/Tokyo'\n" +
		"[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n"
	work.write(PipelinePath, pipeline)
	first := work.commit("first point")
	work.write("file", "next")
	second := work.commit("second point")
	work.write("file", "latest")
	newest := work.commit("latest")
	work.push(repo, newest+":refs/heads/main")
	ctx := t.Context()
	dir := a.Layout.RepoDir(repo.Path)
	mark := func(sha string) {
		t.Helper()
		must[string](t)(a.git.runOK(ctx, dir, "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
	}
	mark(first)
	mark(newest)
	if err := a.Store.Write(func(w *store.Writer) error {
		for _, point := range []string{first, second} {
			if err := w.Put(store.CIReleasePoints, RunKey(repo.ID, point), []releaseNote{
				{Job: "test", AttemptID: "att", Message: "release point"},
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	advance := func(day, hour, minute int, expected map[string]string) {
		t.Helper()
		at := time.Date(2026, 11, day, hour, minute, 0, 0, time.UTC)
		if err := a.advanceRelease(ctx, repo, at); err != nil {
			t.Fatal(err)
		}
		m := must[*releaseMain](t)(a.releaseMain(ctx, repo))
		if !maps.Equal(m.state.Released, expected) {
			t.Fatalf("%s: release records %v, want %v", at, m.state.Released, expected)
		}
		for name, sha := range expected {
			if m.refs["refs/tags/"+name] != sha {
				t.Fatalf("release record %s has no matching tag", name)
			}
		}
	}
	advance(25, 3, 1, nil)
	advance(26, 2, 59, nil)
	advance(26, 3, 0, map[string]string{"release/2026-11-26-1": first})
	mark(second)
	advance(26, 3, 1, map[string]string{
		"release/2026-11-26-1": first, "release/2026-11-26-2": second, "release/2026-11-26-3": newest,
	})
	advance(26, 3, 2, map[string]string{
		"release/2026-11-26-1": first, "release/2026-11-26-2": second, "release/2026-11-26-3": newest,
	})
}

func TestNarrowingSearchBoundariesAndUnusableProbes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		outcomes [][]string
		state    string
		probe    int
	}{
		{[][]string{{"failure", "failure"}, {"failure"}}, "outside", 0},
		{[][]string{{"failure", "success"}, {"failure"}}, "inconsistent", 0},
		{[][]string{{"success"}, {"failure", "success"}, {"failure"}}, "inconsistent", 0},
		{[][]string{{"success"}, {"failure"}, {"success"}}, "inconsistent", 0},
		{[][]string{{"not_run"}, {"failure", "timed_out"}}, "found", 0},
		{[][]string{{"success"}, {}, {"failure"}}, "", 1},
		{[][]string{{"success", "success"}, {"failure"}}, "", 1},
		{[][]string{{"success", "success"}, {"failure", "failure"}}, "found", 0},
		{[][]string{{"success"}, {"success", "success"}}, "not_reproduced", 0},
		{[][]string{{"success"}, {"startup_failure", "cancelled"}}, "undetermined", 0},
	}
	for _, c := range cases {
		n := narrowing{Commits: []string{"c0", "c1", "c2"}}
		for _, outcomes := range c.outcomes {
			results := []narrowResult{}
			for _, outcome := range outcomes {
				results = append(results, narrowResult{Outcome: outcome, Probe: true})
			}
			n.Results = append(n.Results, results)
		}
		got := decideNarrowing(&n)
		if got.conclusion != c.state || got.probe != c.probe {
			t.Errorf("%v: %+v, want %q at %d", c.outcomes, got, c.state, c.probe)
		}
		if c.state == "found" && (got.boundary == nil || *got.boundary != [2]string{"c0", "c1"}) {
			t.Errorf("%v: boundary %v", c.outcomes, got.boundary)
		}
	}
}

func TestReleaseScheduleMigrationAndEditWaitForNextSlot(t *testing.T) {
	t.Parallel()
	for _, previous := range []string{"", "*:30 America/New_York", "*:15 America/New_York"} {
		t.Run("previous="+previous, func(t *testing.T) { testScheduleMigration(t, previous) })
	}
}

func testScheduleMigration(t *testing.T, previous string) {
	a, repo := ciServiceApp(t)
	if err := a.Layout.Create(); err != nil {
		t.Fatal(err)
	}
	db := a.Layout.DB()
	a.Store = must[*store.Store](t)(store.Open(db, 1))
	storedBare(t, a, repo, false)
	ctx := t.Context()
	work := newWorkTree(t, a, "main")
	dir := a.Layout.RepoDir(repo.Path)
	job := "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n"
	commit := func(header string) string {
		work.write(PipelinePath, header+job)
		sha := work.commit("pipeline")
		work.push(repo, sha+":refs/heads/main")
		must[string](t)(a.git.runOK(ctx, dir, "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
		return sha
	}
	first := commit("[release]\nschedule=['*:30']\ntime_zone='America/New_York'\n")
	if previous != "" {
		if err := a.putRelease(repo, &releaseState{Schedule: &previous, LastSlot: ptr("1999-12-31T22:30:00.000Z")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.Meta, store.Key{}.S("schema_version"), uint64(59)) }); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Close(); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(40 * time.Minute)
		if !must[bool](t)(upgradeSchedules(db, a.git, io.Discard)) {
			t.Fatal("not upgraded")
		}
		a.Store = must[*store.Store](t)(store.Open(db, 1))
		defer a.Store.Close()
		repo = must[*Repo](t)(read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, repo.ID) }))
		patrol := func(want map[string]string) {
			t.Helper()
			if err := a.advanceRelease(ctx, repo, time.Now()); err != nil {
				t.Fatal(err)
			}
			m := must[*releaseMain](t)(a.releaseMain(ctx, repo))
			if !maps.Equal(m.state.Released, want) {
				t.Fatalf("%v: %v, want %v", time.Now(), m.state.Released, want)
			}
			for tag, sha := range want {
				if m.refs["refs/tags/"+tag] != sha {
					t.Fatalf("%s did not tag %s", tag, sha)
				}
			}
		}
		tags := map[string]string{"release/1999-12-31-1": first}
		if previous == "*:30 America/New_York" {
			state := must[*releaseMain](t)(a.releaseMain(ctx, repo)).state
			if deref(state.LastSlot) != "1999-12-31T22:30:00.000Z" {
				t.Fatalf("migration advanced last slot: %s", deref(state.LastSlot))
			}
			patrol(tags)
			patrol(tags)
		} else {
			patrol(nil)
		}
		time.Sleep(50 * time.Minute)
		patrol(tags)
		second := commit("")
		repo = must[*Repo](t)(a.updateRecord(repo.ID, RepoPatch{Revision: repo.Revision, ReleasePlan: &ReleasePlan{[]string{"01:25", "01:35"}, "UTC"}}))
		patrol(tags)
		time.Sleep(5 * time.Minute)
		tags["release/2000-01-01-1"] = second
		patrol(tags)
		patrol(tags)
		repo = must[*Repo](t)(a.updateRecord(repo.ID, RepoPatch{Revision: repo.Revision, ReleasePlan: &ReleasePlan{}}))
		commit("[release]\nschedule=['*:00']\n")
		time.Sleep(2 * time.Hour)
		patrol(tags)
	})
}

func TestReleaseScheduleAfterReenabling(t *testing.T) {
	for _, first := range []string{"before next slot", "at next slot"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			a, owner, repo, _ := pullFixture(t)
			work := newWorkTree(t, a, "main")
			work.write(PipelinePath, "[release]\nschedule=['*:00']\ntime_zone='UTC'\n[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n")
			sha := work.commit("hourly")
			work.push(repo, sha+":refs/heads/main")
			ctx := t.Context()
			must[string](t)(a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
			synctest.Test(t, func(t *testing.T) {
				patrol := func(want int) {
					t.Helper()
					if err := a.advanceRelease(ctx, repo, time.Now()); err != nil {
						t.Fatal(err)
					}
					view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
					if len(view.Releases) != want || (want == 1 && view.Releases[0].SHA != sha) {
						t.Fatalf("%s: releases %v, want %d", time.Now(), view.Releases, want)
					}
				}
				setSchedule := func(times ...string) {
					t.Helper()
					repo = must[*Repo](t)(a.updateRecord(repo.ID, RepoPatch{Revision: repo.Revision, ReleasePlan: &ReleasePlan{times, "UTC"}}))
				}
				patrol(0)
				setSchedule("*:00")
				setSchedule()
				// No patrol observes the two missed slots.
				time.Sleep(150 * time.Minute)
				setSchedule("*:00")
				if first == "before next slot" {
					patrol(0)
				}
				time.Sleep(30 * time.Minute)
				patrol(1)
			})
		})
	}
}

func TestAReservedReleaseFollowsAnOlderPointBeforeNewerCommits(t *testing.T) {
	t.Parallel()
	for _, trigger := range []string{"schedule", "by hand without a schedule", "by hand before a failure", "same batch", "later batch"} {
		t.Run(trigger, func(t *testing.T) {
			t.Parallel()
			a, owner, repo, _ := pullFixture(t)
			if trigger == "schedule" {
				repo = must[*Repo](t)(a.updateRecord(repo.ID, RepoPatch{Revision: repo.Revision, ReleasePlan: &ReleasePlan{[]string{"12:00"}, "UTC"}}))
			}
			work := newWorkTree(t, a, "main")
			work.write(PipelinePath, "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n")
			point := work.commit("point")
			work.write("file", "waiting")
			waiting := work.commit("waiting")
			work.write("file", "reserved")
			reserved := work.commit("reserved")
			work.write("file", "newest")
			newest := work.commit("newest")
			work.push(repo, newest+":refs/heads/main")
			ctx := t.Context()
			must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{SHA: waiting, Reserve: ptr(true), IncludeLater: true}))
			for _, sha := range []string{point, reserved, newest} {
				must[string](t)(a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
			}
			want := func(input *releaseInput, released ...string) {
				t.Helper()
				view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, input))
				var got []string
				for _, release := range view.Releases {
					got = append(got, release.SHA)
				}
				if !slices.Equal(got, released) || (len(view.Reserved) == 0) != slices.Contains(released, reserved) {
					t.Fatalf("released %v, reserved %v, want %v", got, view.Reserved, released)
				}
			}
			advance := func(at time.Time) {
				t.Helper()
				if err := a.advanceRelease(ctx, repo, at); err != nil {
					t.Fatal(err)
				}
			}
			noon := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
			// A manual request can win the repository lock before the sweep.
			switch trigger {
			case "same batch":
				want(&releaseInput{SHA: reserved, Name: ptr("chosen")}, reserved)
				advance(noon)
				want(nil, reserved)
				return
			case "later batch":
				want(&releaseInput{SHA: newest}, newest, reserved)
				return
			}
			if err := a.Store.Write(func(w *store.Writer) error {
				return w.Put(store.CIReleasePoints, RunKey(repo.ID, point), []releaseNote{{Job: "test", Message: "point"}})
			}); err != nil {
				t.Fatal(err)
			}
			// Both reservations point to the same batch. Neither can skip the point.
			view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, &releaseInput{SHA: reserved, Reserve: ptr(true)}))
			if len(view.Reserved) != 2 || view.Reserved[1].TargetSHA != reserved || len(view.Releases) != 0 {
				t.Fatalf("held reservations: %v", view.Reserved)
			}
			if trigger == "schedule" {
				for range 2 {
					advance(noon)
					want(nil, newest, reserved, point)
				}
				return
			}
			if trigger == "by hand before a failure" {
				// Git refuses the next name, whose tag would be the parent of this one.
				view := must[*releaseView](t)(a.releases(ctx, owner, repo.Path, nil, nil))
				name := strings.TrimPrefix(view.NextName, view.TagPrefix) + "/x"
				want(&releaseInput{SHA: point, Name: &name}, point)
				return
			}
			want(&releaseInput{SHA: point}, reserved, point)
			advance(noon)
			want(nil, reserved, point)
		})
	}
}

func TestReleaseScheduleResumesAfterRecordingATagThatCouldNotBeWritten(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	repo.ReleasePlan = &ReleasePlan{[]string{"12:00"}, "Asia/Tokyo"}
	storedBare(t, a, repo, false)
	work := newWorkTree(t, a, "main")
	pipeline := "[release]\nschedule=['12:00']\ntime_zone='Asia/Tokyo'\n" +
		"[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n"
	work.write(PipelinePath, pipeline)
	first := work.commit("first")
	work.write("file", "second")
	second := work.commit("second")
	work.push(repo, second+":refs/heads/main")
	ctx := t.Context()
	dir := a.Layout.RepoDir(repo.Path)
	for _, sha := range []string{first, second} {
		must[string](t)(a.git.runOK(ctx, dir, "update-ref", "refs/branvil/verified/"+sha, sha, zeroSHA))
	}
	if err := a.Store.Write(func(w *store.Writer) error {
		return w.Put(store.CIReleasePoints, RunKey(repo.ID, first), []releaseNote{{Job: "test", Message: "point"}})
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 26, 3, 0, 0, 0, time.UTC)
	if err := a.advanceRelease(ctx, repo, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	one, two := "release/2026-11-26-1", "release/2026-11-26-2"
	lock := filepath.Join(dir, "refs", "tags", two+".lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.advanceRelease(ctx, repo, at); err == nil {
		t.Fatal("the held tag lock did not interrupt the release")
	}
	m := must[*releaseMain](t)(a.releaseMain(ctx, repo))
	if m.refs["refs/tags/"+one] != first || m.state.Released[two] != second ||
		m.refs["refs/tags/"+two] != "" || len(m.tags()[second]) != 0 ||
		deref(m.state.LastSlot) != "2026-11-25T03:00:00.000Z" {
		t.Fatalf("partially completed slot: %v, refs %v", m.state, m.refs)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := a.advanceRelease(ctx, repo, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	m = must[*releaseMain](t)(a.releaseMain(ctx, repo))
	if len(m.tags()) != 2 || m.refs["refs/tags/"+two] != second || deref(m.state.LastSlot) != "2026-11-26T03:00:00.000Z" {
		t.Fatalf("slot was not resumed: %v, refs %v", m.state, m.refs)
	}
}
