package relocation

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"

	_ "github.com/mattn/go-sqlite3"
)

// microsandbox stores absolute extent names and keys its snapshot
// index by path. SDK Reindex adds a second row and retains the original.
type RuntimeMove struct {
	files        map[string]string
	databases    []*sql.DB
	transactions []*sql.Tx
}

func (p *RuntimeMove) Close() {
	for _, tx := range p.transactions {
		_ = tx.Rollback()
	}
	for _, db := range p.databases {
		db.Close()
	}
}

func (p *RuntimeMove) Apply() error {
	for path, text := range p.files {
		if err := base.AtomicWrite(path, []byte(text)); err != nil {
			return err
		}
	}
	for _, tx := range p.transactions {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (p *RuntimeMove) Prepare(home, old string, moves map[string]string, worker bool, invalid error) error {
	home, err := base.HostDirectory(home, true)
	if err != nil {
		return err
	}
	if err := p.disks(home, invalid); err != nil {
		return err
	}
	return p.Snapshots(home, old, moves, worker, invalid)
}

func (p *RuntimeMove) disks(home string, invalid error) error {
	dir, err := base.HostDirectory(filepath.Join(home, "cache", "vmdk"), true)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if strings.ContainsAny(home, "\r\n\"") {
		return invalid
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".vmdk" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, ok, err := base.ReadHostFileIfPresent(path)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%s: %w", path, invalid)
		}
		lines := strings.Split(string(raw), "\n")
		extents := 0
		for i, line := range lines {
			if !strings.HasPrefix(line, "RW ") {
				continue
			}
			prefix, tail, found := strings.Cut(line, ` FLAT "`)
			extent, end, closed := strings.Cut(tail, `"`)
			folder := filepath.Base(filepath.Dir(extent))
			if !found || !closed || !filepath.IsAbs(extent) || filepath.Ext(extent) != ".erofs" || (folder != "layers" && folder != "fsmeta") || filepath.Base(filepath.Dir(filepath.Dir(extent))) != "cache" {
				return fmt.Errorf("%s: %w", path, invalid)
			}
			extents++
			next := filepath.Join(home, "cache", folder, filepath.Base(extent))
			if _, err := base.HostDirectory(filepath.Dir(next), false); err != nil {
				return err
			}
			info, err := os.Lstat(next)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s: %w", path, invalid)
			}
			lines[i] = prefix + ` FLAT "` + next + `"` + end
		}
		if extents == 0 {
			return fmt.Errorf("%s: %w", path, invalid)
		}
		if text := strings.Join(lines, "\n"); text != string(raw) {
			if p.files == nil {
				p.files = map[string]string{}
			}
			p.files[path] = text
		}
	}
	return nil
}

func (p *RuntimeMove) Snapshots(home, old string, moves map[string]string, worker bool, invalid error) error {
	parent, err := base.HostDirectory(filepath.Join(home, "db"), true)
	if err != nil {
		return err
	}
	path := filepath.Join(parent, "msb.db")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: %w", path, invalid)
	}
	// A drive letter without the slash would be the URI's authority.
	u := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/"), RawQuery: "mode=rw&_txlock=immediate"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	p.databases = append(p.databases, db)
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	p.transactions = append(p.transactions, tx)
	translate := func(path string) string {
		if _, ok := below(path, home); ok || !filepath.IsAbs(path) {
			return path
		}
		for a, b := range moves {
			if _, ok := below(path, environment.SnapshotsDir(b)); ok {
				return path
			}
			if rel, ok := below(path, environment.SnapshotsDir(a)); ok {
				return filepath.Join(environment.SnapshotsDir(b), rel)
			}
		}
		if rel, ok := below(path, old); ok {
			return filepath.Join(home, rel)
		}
		if worker {
			suffix := environment.SnapshotsDir("") + string(filepath.Separator)
			if _, tail, ok := strings.Cut(path, string(filepath.Separator)+suffix); ok && filepath.IsLocal(tail) {
				return filepath.Join(home, suffix, tail)
			}
		}
		return path
	}
	// The runtime indexes the name on disk, which Windows also opens in another
	// case, and there in its long spelling.
	indexed := func(path string) (string, error) {
		plain, long := strings.CutPrefix(path, `\\?\`)
		next := translate(plain)
		if next == plain {
			return path, nil
		}
		if _, err := base.HostDirectory(next, false); err != nil {
			return "", err
		}
		next, err := filepath.EvalSymlinks(next)
		if long {
			next = `\\?\` + next
		}
		return next, err
	}
	if err := moveSnapshots(tx, indexed, invalid); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func moveSnapshots(tx *sql.Tx, translate func(string) (string, error), invalid error) error {
	rows, err := tx.Query("SELECT artifact_path, group_path, digest FROM snapshot_index")
	if err != nil {
		return err
	}
	defer rows.Close()
	type record struct {
		path   string
		next   string
		group  sql.NullString
		digest string
	}
	var edits []record
	indexed := map[string]string{}
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.path, &r.group, &r.digest); err != nil {
			return err
		}
		indexed[r.path] = r.digest
		if r.next, err = translate(r.path); err != nil {
			return err
		}
		if r.next != r.path {
			if r.group.Valid {
				if r.group.String, err = translate(r.group.String); err != nil {
					return err
				}
			}
			edits = append(edits, r)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range edits {
		if digest, ok := indexed[r.next]; ok {
			if digest != r.digest {
				return invalid
			}
			_, err = tx.Exec("DELETE FROM snapshot_index WHERE artifact_path=?", r.path)
		} else {
			indexed[r.next] = r.digest
			_, err = tx.Exec("UPDATE snapshot_index SET artifact_path=?, group_path=? WHERE artifact_path=?", r.next, r.group, r.path)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// below is path relative to root, if it is root or below it. Windows spells
// one name in more than one case, so no prefix is cut off as text.
func below(path, root string) (string, bool) {
	if !filepath.IsAbs(path) || !filepath.IsAbs(root) {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && filepath.IsLocal(rel)
}
