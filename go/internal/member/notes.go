package member

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"guildbotics/go/internal/base"
)

type Note struct {
	ID              string         `json:"id"`
	Owner           string         `json:"owner"`
	Archived        bool           `json:"archived"`
	Revision        string         `json:"revision"`
	Meta            map[string]any `json:"meta"`
	RestoreConflict bool           `json:"restore_conflict,omitempty"`
	Body            string         `json:"body"`
}

func noteFile(dir *base.Dir, name string) ([]byte, error) {
	f, err := dir.OpenRegular(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, memoryFileLimit+1))
	if len(data) > memoryFileLimit {
		return nil, Refusal("cli.member.memory_too_large")
	}
	return data, err
}

func (m Memory) note(path, owner string, archived bool) (Note, error) {
	dir, err := base.OpenHostDirectory(path, false)
	if err != nil {
		return Note{}, err
	}
	defer dir.Close()
	raw, err := noteFile(dir, "meta.yml")
	if err != nil {
		return Note{}, err
	}
	v, err := m.DecodeMetadata(string(raw))
	meta, ok := v.(map[string]any)
	if err != nil || !ok || meta == nil {
		return Note{}, Refusal("cli.member.memory_metadata")
	}
	body, err := noteFile(dir, "body.md")
	if err != nil {
		return Note{}, err
	}
	digest := sha256.New()
	fmt.Fprintf(digest, "%s\x00%d\x00", path, len(raw))
	digest.Write(raw)
	digest.Write(body)
	return Note{ID: filepath.Base(path), Owner: owner, Archived: archived, Revision: fmt.Sprintf("%x", digest.Sum(nil)), Meta: meta, Body: string(body)}, nil
}

type NoteList struct {
	Notes    []Note         `json:"notes"`
	Warnings map[string]int `json:"warnings,omitempty"`
}

func noteFailure(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "missing"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	}
	if e, ok := errors.AsType[*Error](err); ok {
		switch e.Key {
		case "cli.member.memory_metadata":
			return "metadata"
		case "cli.member.memory_too_large":
			return "oversized"
		}
	}
	return "unreadable"
}

// Only expose fields used by the notes view, never policy parameters.
func visibleMetadata(meta map[string]any) (map[string]any, bool) {
	visible := map[string]any{}
	for _, field := range []string{"title", "summary", "created_at", "updated_at", "created_by", "updated_by", "kind"} {
		if v := meta[field]; v != nil {
			if _, ok := v.(string); !ok {
				return nil, false
			}
			visible[field] = v
		}
	}
	for _, field := range []string{"keywords", "source", "pinned"} {
		if v, ok := meta[field]; ok {
			visible[field] = v
		}
	}
	return visible, true
}

// Notes reads stored documents without recording a member lookup.
func (m Memory) Notes() (NoteList, error) {
	people, err := memoryEntries(filepath.Join(m.Root, "personal"))
	if err != nil {
		return NoteList{}, err
	}
	owners := []string{""}
	for _, p := range people {
		if p.IsDir() {
			owners = append(owners, p.Name())
		}
	}
	list := NoteList{Notes: []Note{}, Warnings: map[string]int{}}
	for _, owner := range owners {
		folder := m.folder("team")
		if owner != "" {
			folder = filepath.Join(m.Root, "personal", owner)
		}
		occupied := map[string]bool{}
		for _, archived := range []bool{false, true} {
			if archived {
				folder = filepath.Join(folder, "archived")
			}
			entries, err := memoryEntries(folder)
			if err != nil {
				return NoteList{}, err
			}
			for _, entry := range entries {
				if !archived {
					occupied[entry.Name()] = true
				}
				if !entry.IsDir() || entry.Name() == "archived" {
					continue
				}
				n, err := m.note(filepath.Join(folder, entry.Name()), owner, archived)
				if err != nil {
					list.Warnings[noteFailure(err)]++
					continue
				}
				n.RestoreConflict = archived && occupied[n.ID]
				if !utf8.ValidString(n.Body) || !utf8.ValidString(n.ID) || !utf8.ValidString(owner) {
					list.Warnings["unreadable"]++
					continue
				}
				visible, ok := visibleMetadata(n.Meta)
				if !ok {
					list.Warnings["metadata"]++
					continue
				}
				n.Meta = visible
				list.Notes = append(list.Notes, n)
			}
		}
	}
	return list, nil
}

type NoteChange struct {
	ID       string `json:"id"`
	Owner    string `json:"owner"`
	Revision string `json:"revision"`
	Action   string `json:"action"`
}

func (m Memory) ChangeNote(c NoteChange) error {
	scope := "team"
	if c.Owner != "" {
		scope = "personal"
	}
	folder := m.folder("team")
	if scope == "personal" {
		folder = filepath.Join(m.Root, "personal", c.Owner)
	}
	valid := func(s string) bool { return filepath.IsLocal(s) && filepath.Base(s) == s && s != "." }
	if !valid(c.ID) || c.ID == "archived" || c.Owner != "" && !valid(c.Owner) {
		return Refusal("cli.member.memory_id")
	}
	path := filepath.Join(folder, c.ID)
	restore := c.Action == "restore"
	if restore {
		path = filepath.Join(folder, "archived", c.ID)
	}
	var doc document
	var fields []string
	err := m.Writes.Transaction(func(w *base.Writer) error {
		n, err := m.note(path, c.Owner, restore)
		if errors.Is(err, fs.ErrNotExist) {
			return Refusal("cli.member.memory_stale")
		}
		if err != nil {
			return err
		}
		if n.Revision != c.Revision {
			return Refusal("cli.member.memory_stale")
		}
		if n.Meta["kind"] == "policy" {
			return Refusal("cli.member.memory_policy_approval")
		}
		doc = document{c.ID, scope, path, n.Body, n.Meta}
		switch c.Action {
		case "pin", "unpin":
			fields = []string{"pinned"}
			n.Meta["pinned"] = c.Action == "pin"
			n.Meta["updated_by"], n.Meta["updated_at"] = m.Person, m.Now().UTC().Format(time.RFC3339Nano)
			data, err := yaml.Marshal(n.Meta)
			if err != nil {
				return err
			}
			if len(data) > memoryFileLimit {
				return Refusal("cli.member.memory_too_large")
			}
			return w.WriteText(filepath.Join(path, "meta.yml"), string(data))
		case "restore":
			return moveDocument(w, &doc, filepath.Join(folder, c.ID), "cli.member.memory_restore_exists")
		case "archive":
			return moveDocument(w, &doc, filepath.Join(folder, "archived", c.ID), "cli.member.memory_archive_exists")
		case "promote":
			if scope == "personal" {
				fields = []string{"scope"}
				doc.scope = "team"
				return moveDocument(w, &doc, filepath.Join(m.folder("team"), c.ID), "cli.member.memory_team_exists")
			}
		}
		return Refusal("cli.member.memory_id")
	})
	if err == nil {
		m.auditDoc(c.Action, doc, fields)
	}
	return err
}
