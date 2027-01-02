package branvil

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
)

// The upgrade from the Rust build: its store, `branvil.redb`, becomes this
// build's `branvil.db`. The Rust store stays the one in use until the last
// step, which replaces `branvil.redb` with redbMoved: the Rust build refuses
// that file, and this build refuses a data directory whose `branvil.redb` is
// still a redb file.

// redbMoved replaces the Rust build's store once its data is in
// `branvil.db`. It is not empty, since the Rust build would make a new
// store of an empty file.
const redbMoved = "This Branvil store was moved to branvil.db by `guildbotics server hub-data upgrade`.\n" +
	"The Rust build of GuildBotics cannot read it; the database as it was is the branvil-schema-58-*.redb next to it.\n"

// Redb is the Rust build's store, or redbMoved once it is upgraded.
func (l Layout) Redb() string { return l.path("branvil.redb") }

// unconverted refuses a data directory whose store is still the Rust
// build's, or whose store was moved and is missing.
func unconverted(l Layout) error {
	isRedb, err := store.IsRedb(l.Redb())
	if err != nil {
		return err
	}
	if isRedb {
		return fmt.Errorf("%s has schema version %d; this build reads version %d. Take a backup with the previous build (`guildbotics server hub-data backup`), stop the server, and run `guildbotics server hub-data upgrade`",
			l.Redb(), store.RedbSchemaVersion, store.SchemaVersion)
	}
	return movedStoreMissing(l)
}

// movedStoreMissing refuses a data directory whose `branvil.redb` says the
// store was moved while `branvil.db` is not there, rather than start an
// empty store.
func movedStoreMissing(l Layout) error {
	if _, err := os.Stat(l.Redb()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	_, err := os.Stat(l.DB())
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s says its store was moved, but %s is missing; the store as the Rust build left it is the branvil-schema-%d-*.redb next to it",
			l.Redb(), l.DB(), store.RedbSchemaVersion)
	}
	return err
}

// Upgrade moves the Rust build's store of dataDir into this build's, and
// leaves the configuration this build reads. It writes what it did to out.
func Upgrade(dataDir, gitPath string, out io.Writer) error {
	layout := Layout(dataDir)
	git := newGit(layout, gitPath, 1, time.Minute)
	isRedb, err := store.IsRedb(layout.Redb())
	if err != nil {
		return err
	}
	if !isRedb {
		if err := movedStoreMissing(layout); err != nil {
			return err
		}
		if _, err := os.Stat(layout.DB()); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(out, "%s has no data yet\n", dataDir)
				return nil
			}
			return err
		}
		// A configuration a stopped upgrade left as it was is finished here.
		config, err := upgradedConfig(layout)
		if err == nil {
			err = config.write()
		}
		if err != nil {
			return err
		}
		changed, err := upgradeSchedules(layout.DB(), git, out)
		if err != nil {
			return err
		}
		if changed {
			fmt.Fprintf(out, "upgraded %s from schema version 59 to %d\n%s\n", layout.DB(), store.SchemaVersion, checkStep(layout))
			return nil
		}
		fmt.Fprintf(out, "%s already has schema version %d\n", layout.DB(), store.SchemaVersion)
		return nil
	}
	report, config, err := upgradeRedb(layout, git, out)
	if err != nil {
		return fmt.Errorf("upgrading %s failed, and the server still reads it with the Rust build: %w", layout.Redb(), err)
	}
	if err := config.write(); err != nil {
		return fmt.Errorf("the store moved to %s, but writing %s failed: %w; run the upgrade again to finish it",
			layout.DB(), config.path, err)
	}
	fmt.Fprint(out, report)
	return nil
}

// upgradeRedb moves the store and reports what it did. Until it replaces
// `branvil.redb`, the Rust store and its configuration stay the ones in use;
// the caller writes the returned configuration once the store has moved.
func upgradeRedb(layout Layout, git *Git, out io.Writer) (string, configEdit, error) {
	config, err := upgradedConfig(layout)
	if err != nil {
		return "", config, err
	}
	partial := layout.DB() + ".partial"
	if err := os.Remove(partial); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", config, err
	}
	dropped, err := store.FromRedb(layout.Redb(), partial)
	if err != nil {
		return "", config, err
	}
	// During restore, schedules must wait for the repository bundles.
	if git != nil {
		if _, err := upgradeSchedules(partial, git, out); err != nil {
			return "", config, err
		}
	}
	if err := os.Rename(partial, layout.DB()); err != nil {
		return "", config, err
	}
	kept := layout.path(fmt.Sprintf("branvil-schema-%d-%s.redb", store.RedbSchemaVersion,
		time.Now().UTC().Format("20060102T150405.000Z")))
	// The copy is the same file under a name of its own.
	if err := os.Link(layout.Redb(), kept); err != nil {
		return "", config, err
	}
	if err := base.AtomicWriteMode(layout.Redb(), []byte(redbMoved), 0o600); err != nil {
		return "", config, err
	}
	summary := "copied every table, entry by entry, from the Rust build's store"
	if len(dropped) > 0 {
		summary += fmt.Sprintf(", except the tables no build reads any more: %s", strings.Join(dropped, ", "))
	}
	return fmt.Sprintf("upgraded %s from schema version %d to %d: %s\nthe database as it was: %s\n%s\n",
		layout.DB(), store.RedbSchemaVersion, store.SchemaVersion, summary, kept, checkStep(layout)), config, nil
}

// configEdit is the configuration file without the setting only the Rust
// store had, as this build reads it.
type configEdit struct {
	path         string
	text, edited []byte
}

// upgradedConfig reads the configuration and refuses one this build could
// not start with once the setting is gone.
func upgradedConfig(layout Layout) (configEdit, error) {
	c := configEdit{path: layout.ConfigFile()}
	text, ok, err := base.ReadIfPresent(c.path)
	if err != nil || !ok {
		return c, err
	}
	c.text = text
	if c.edited, err = cifile.RemoveSetting(text, []string{"storage"}, "cache_size_mib"); err != nil {
		return c, fmt.Errorf("%s: %w", c.path, err)
	}
	if _, err := ParseConfigText(c.edited); err != nil {
		return c, fmt.Errorf("%s: %w", c.path, err)
	}
	return c, nil
}

func (c configEdit) write() error {
	if bytes.Equal(c.edited, c.text) {
		return nil
	}
	return base.AtomicWriteMode(c.path, c.edited, 0o600)
}

// checkStep is the next step for an upgraded database: the server refuses
// it until `guildbotics server hub-data check` passes.
func checkStep(layout Layout) string {
	return fmt.Sprintf("`guildbotics server hub-data check` has to pass before the server opens %s", layout.DB())
}

// Only import schedules that could run under the previous pipeline schema.
func legacyRelease(text string) (*parsedPipeline, string) {
	return parsePipelineWithRelease(text, func(table tomlTable) (releaseRule, string) {
		prefix, why := parseReleaseRule(table)
		if why != "" {
			return prefix, why
		}
		zone := table.string("time_zone")
		if zone != nil && *zone == "" {
			return prefix, "[release] time_zone cannot be empty."
		}
		plan := ReleasePlan{Schedule: table.strings("schedule"), TimeZone: deref(zone)}
		rule, why := plan.rule()
		rule.prefix = prefix.prefix
		return rule, why
	})
}

func upgradeSchedules(path string, g *Git, out io.Writer) (bool, error) {
	ctx := context.Background()
	return store.Upgrade(path, 59, store.SchemaVersion, func(w *store.Writer) error {
		if err := moveRepairNotices(w); err != nil {
			return err
		}
		repos, err := store.PrefixAll[Repo](&w.Reader, store.Repos, nil)
		if err != nil {
			return err
		}
		for _, repo := range repos {
			dir := g.layout.RepoDir(repo.Path)
			tips, err := g.branchTips(ctx, dir)
			if err != nil {
				return fmt.Errorf("%s: %w", repo.Path, err)
			}
			tip := tips[repo.DefaultBranch]
			if tip == "" {
				continue
			}
			file, err := readPipelineWith(ctx, g, dir, tip, legacyRelease)
			if err != nil {
				return err
			}
			if file.invalid != nil {
				fmt.Fprintf(out, "%s: invalid %s, no automatic release schedule imported\n", repo.Path, PipelinePath)
				continue
			}
			if file.absent {
				continue
			}
			rule := file.parsed.release
			if len(rule.schedule) == 0 && rule.zone == time.UTC {
				continue
			}
			repo.ReleasePlan = &ReleasePlan{rule.schedule, rule.zone.String()}
			if err := w.Put(store.Repos, idKey(repo.ID), &repo); err != nil {
				return err
			}
			state, err := releasesOf(&w.Reader, repo.ID)
			if err != nil {
				return err
			}
			// A matching cursor may still have a release due after downtime.
			if !state.Paused && len(rule.schedule) > 0 && deref(state.Schedule) != rule.scheduleKey() {
				state.reset(rule, time.Now())
				if err := w.Put(store.CIReleases, idKey(repo.ID), state); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// UpgradeNotices moves the store of dataDir from version 61, which kept the
// notice of a repair on its ticket until the webhook had it, to 62. It edits
// only the copy that stage makes.
func UpgradeNotices(dataDir string, stage func(string) (string, error)) error {
	db := Layout(dataDir).DB()
	if _, err := os.Stat(db); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	// The previous step has converted only the copy of a version 60 store.
	if version, err := store.Version(db); err != nil || version != 60 && version != 61 {
		return err
	}
	staged, err := stage(db)
	if err != nil {
		return err
	}
	return convertNotices(staged)
}

func convertNotices(db string) error {
	_, err := store.Upgrade(db, 61, 62, moveRepairNotices)
	return err
}

// moveRepairNotices keeps the undelivered notices of repairs as notices, and
// leaves every other ticket as it is.
func moveRepairNotices(w *store.Writer) error {
	if err := w.Drop("ix_repair_unnotified"); err != nil {
		return err
	}
	rows, err := w.PrefixRaw(store.Tickets, nil, nil, store.NoLimit)
	if err != nil {
		return err
	}
	var waiting []*notice
	for _, row := range rows {
		var old struct {
			Workspace string `json:"workspace"`
			CreatedAt string `json:"created_at"`
			Repair    *struct {
				Notice *string `json:"notice,omitempty"`
			} `json:"repair,omitempty"`
		}
		var fields, repair map[string]jsontext.Value
		if err := errors.Join(store.Decode(row.Value, &old), store.Decode(row.Value, &fields)); err != nil {
			return fmt.Errorf("%s key %x: %w", store.Tickets, row.Key, err)
		}
		if old.Repair == nil || old.Repair.Notice == nil {
			continue
		}
		n := &notice{Kind: NoticeVerification, Workspace: old.Workspace, CreatedAt: old.CreatedAt, Unsent: true}
		n.Title, n.Body, _ = strings.Cut(*old.Repair.Notice, "\n")
		if _, ticket, found := strings.Cut(n.Body, "\nRepair ticket: "); found {
			n.URL, _, _ = strings.Cut(ticket, ", assigned to ")
		}
		waiting = append(waiting, n)
		if err := store.Decode(fields["repair"], &repair); err != nil {
			return fmt.Errorf("%s key %x: %w", store.Tickets, row.Key, err)
		}
		delete(repair, "notice")
		if fields["repair"], err = json.Marshal(repair, json.Deterministic(true)); err != nil {
			return err
		}
		if err := putFields(w, store.Tickets, row.Key, fields); err != nil {
			return err
		}
	}
	slices.SortStableFunc(waiting, func(a, b *notice) int { return strings.Compare(a.CreatedAt, b.CreatedAt) })
	for _, n := range waiting {
		if err := insertNotice(w, n); err != nil {
			return err
		}
	}
	return nil
}

// UpgradeCodeScanning moves the store of dataDir from version 60, the last
// that judged code scanning alerts itself, to 61, and removes the setting of
// it. It edits only the copies that stage makes.
func UpgradeCodeScanning(dataDir string, stage func(string) (string, error)) error {
	layout := Layout(dataDir)
	if _, err := os.Stat(layout.DB()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if version, err := store.Version(layout.DB()); err != nil || version != 60 {
		return err
	}
	db, err := stage(layout.DB())
	if err != nil {
		return err
	}
	config := layout.ConfigFile()
	if _, err := os.Lstat(config); err == nil {
		if config, err = stage(config); err != nil {
			return err
		}
	}
	return convertCodeScanning(db, config)
}

// convertCodeScanning keeps what was known of the alerts, and which heads
// their authors were told of, as the state of the command that an owner may
// register for the upstream repository. It takes them over when it first
// runs, and until then nothing acts on them.
func convertCodeScanning(db, config string) error {
	if text, ok, err := base.ReadIfPresent(config); err != nil {
		return err
	} else if ok {
		edited, err := cifile.RemoveSetting(text, []string{"upstream"}, "code_scanning")
		if err == nil {
			_, err = ParseConfigText(edited)
		}
		if err == nil {
			err = base.AtomicWriteMode(config, edited, 0o600)
		}
		if err != nil {
			return fmt.Errorf("config.toml: %w", err)
		}
	}
	_, err := store.Upgrade(db, 60, 61, func(w *store.Writer) error {
		repos, err := store.PrefixAll[Repo](&w.Reader, store.Repos, nil)
		if err != nil {
			return err
		}
		upstreams := map[string]string{}
		for _, repo := range repos {
			if repo.Upstream != nil {
				upstreams[repo.ID] = fold(repo.Upstream.Repository)
			}
		}
		type kept struct {
			Legacy []jsontext.Value  `json:"legacy"`
			Told   map[string]string `json:"told"`
		}
		states := map[string]*kept{}
		state := func(repository string) *kept {
			if states[repository] == nil {
				states[repository] = &kept{[]jsontext.Value{}, map[string]string{}}
			}
			return states[repository]
		}
		rows, err := w.PrefixRaw(store.Landing, nil, nil, store.NoLimit)
		if err != nil {
			return err
		}
		for _, row := range rows {
			var fields map[string]jsontext.Value
			var old struct {
				Repo   string `json:"repo"`
				Number uint64 `json:"number"`
				Told   string `json:"code_scanning_told,omitempty"`
				Scan   *struct {
					Repository string `json:"repository"`
				} `json:"code_scanning,omitempty"`
			}
			if err := errors.Join(store.Decode(row.Value, &fields), store.Decode(row.Value, &old)); err != nil {
				return fmt.Errorf("%s key %x: %w", store.Landing, row.Key, err)
			}
			if old.Scan != nil {
				known := state(fold(old.Scan.Repository))
				known.Legacy = append(known.Legacy, fields["code_scanning"])
				if _, err := w.Del(store.Landing, row.Key); err != nil {
					return err
				}
				continue
			}
			if old.Told == "" {
				continue
			}
			head, _, _ := strings.Cut(old.Told, ":")
			if upstream := upstreams[old.Repo]; upstream != "" {
				state(upstream).Told[strconv.FormatUint(old.Number, 10)] = head
			}
			delete(fields, "code_scanning_told")
			if err := putFields(w, store.Landing, row.Key, fields); err != nil {
				return err
			}
		}
		if rows, err = w.PrefixRaw(store.Pulls, nil, nil, store.NoLimit); err != nil {
			return err
		}
		for _, row := range rows {
			var fields, upstream map[string]jsontext.Value
			err := store.Decode(row.Value, &fields)
			if err == nil && fields["upstream"].Kind() != jsontext.KindNull {
				err = store.Decode(fields["upstream"], &upstream)
			}
			if err != nil {
				return fmt.Errorf("%s key %x: %w", store.Pulls, row.Key, err)
			}
			if _, found := upstream["code_scanning"]; !found {
				continue
			}
			delete(upstream, "code_scanning")
			if fields["upstream"], err = json.Marshal(upstream, json.Deterministic(true)); err != nil {
				return err
			}
			if err := putFields(w, store.Pulls, row.Key, fields); err != nil {
				return err
			}
		}
		for _, repository := range slices.Sorted(maps.Keys(states)) {
			value, err := json.Marshal(states[repository], json.Deterministic(true))
			if err != nil {
				return err
			}
			if err := w.Put(store.Registered, registeredKey(repository), registeredRecord{Revision: 1, Value: value}); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

func putFields(w *store.Writer, table store.Table, key []byte, fields map[string]jsontext.Value) error {
	raw, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return err
	}
	return w.PutRaw(table, key, raw)
}
