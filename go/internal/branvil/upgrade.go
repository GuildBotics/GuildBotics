package branvil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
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
const redbMoved = "This Branvil store was moved to branvil.db (schema version 60) by `guildbotics server hub-data upgrade`.\n" +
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
func Upgrade(dataDir string, out io.Writer) error {
	layout := Layout(dataDir)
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
		changed, err := upgradeSchedules(layout.DB(), newGit(layout, "", 1, time.Minute), out)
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
	report, config, err := upgradeRedb(layout, false, out)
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
func upgradeRedb(layout Layout, restoring bool, out io.Writer) (string, configEdit, error) {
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
	if !restoring {
		if _, err := upgradeSchedules(partial, newGit(layout, "", 1, time.Minute), out); err != nil {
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
	return store.Upgrade59(path, func(w *store.Writer) error {
		if g.program == "" {
			program, err := exec.LookPath("git")
			if err != nil {
				return err
			}
			g.program = program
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
