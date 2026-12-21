package member

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"
	"golang.org/x/text/cases"

	"guildbotics"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

const (
	memoryFileLimit  = 1 << 20
	memoryAuditLimit = 8 << 20
)

type Memory struct {
	DecodeMetadata       func(string) (any, error)
	Root, Person, Device string
	Autonomous           bool
	Writes               *base.SharedWrites
	Mask                 observability.Redactor
	Audit                func(map[string]any)
	Now                  func() time.Time
}

type MemoryEdit struct {
	Title, Summary, Body, Kind  *string
	Keywords                    *[]string
	AddKeywords, RemoveKeywords []string
	Source                      []any
	Pinned                      *bool
	Params                      map[string]any
}

type document struct {
	id, scope, path, body string
	meta                  map[string]any
}

func safeID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-'
	})
}

func (m Memory) folder(scope string) string {
	if scope == "team" {
		return filepath.Join(m.Root, "team")
	}
	return filepath.Join(m.Root, "personal", m.Person)
}

func memoryEntries(root string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func (m Memory) read(id, scope string) (document, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == "." || id == ".." || id == "archived" || strings.ContainsAny(id, "/\\") || !filepath.IsLocal(id) {
		return document{}, Refusal("cli.member.memory_id")
	}
	for _, candidate := range []string{"personal", "team"} {
		if scope != "" && scope != candidate {
			continue
		}
		path := filepath.Join(m.folder(candidate), id)
		raw, err := os.ReadFile(filepath.Join(path, "meta.yml"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return document{}, err
		}
		value, err := m.DecodeMetadata(string(raw))
		if err != nil {
			return document{}, err
		}
		meta, ok := value.(map[string]any)
		if !ok {
			return document{}, Refusal("cli.member.memory_metadata")
		}
		body, err := os.ReadFile(filepath.Join(path, "body.md"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return document{}, err
		}
		return document{id, candidate, path, string(body), meta}, nil
	}
	return document{}, Refusal("cli.member.memory_missing")
}

func (m Memory) documents(scopes ...string) ([]document, error) {
	var docs []document
	for _, scope := range scopes {
		entries, err := memoryEntries(m.folder(scope))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name() == "archived" {
				continue
			}
			if doc, err := m.read(entry.Name(), scope); err == nil {
				docs = append(docs, doc)
			}
		}
	}
	return docs, nil
}

func memoryText(o map[string]any, key string) string { text, _ := o[key].(string); return text }

func (m Memory) reference(d document) map[string]any {
	relative, _ := filepath.Rel(m.Root, d.path)
	return map[string]any{"doc_id": d.id, "path": "documents/" + filepath.ToSlash(relative)}
}

func (m Memory) summary(d document) map[string]any {
	result := m.reference(d)
	result["title"], result["summary"] = memoryText(d.meta, "title"), memoryText(d.meta, "summary")
	return result
}

func (m Memory) policy(approved bool) error {
	if m.Autonomous {
		return Refusal("cli.member.memory_policy_autonomous")
	}
	if !approved {
		return Refusal("cli.member.memory_policy_approval")
	}
	return nil
}

func (m Memory) Record(scope string, edit MemoryEdit, approved bool) (map[string]any, error) {
	if !safeID(m.Person) || !safeID(m.Device) {
		return nil, Refusal("cli.member.memory_identity")
	}
	kind := "note"
	if edit.Kind != nil && strings.TrimSpace(*edit.Kind) != "" {
		kind = strings.TrimSpace(*edit.Kind)
	}
	edit.Kind = &kind
	action := "record"
	var saved document
	var fields []string
	err := m.Writes.Transaction(func(w *base.Writer) error {
		if kind == "policy" {
			if err := m.policy(approved); err != nil {
				return err
			}
			scope = "team"
			pinned := true
			edit.Pinned = &pinned
			docs, err := m.documents("team")
			if err != nil {
				return err
			}
			for _, doc := range docs {
				if doc.meta["kind"] == "policy" {
					saved, fields, err = m.writeEdit(w, doc, edit, approved)
					action = "update"
					return err
				}
			}
		}
		id := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		path := filepath.Join(m.folder(scope), id)
		if _, err := os.Lstat(path); err == nil {
			return Refusal("cli.member.memory_archive_exists")
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		d := document{id: id, scope: scope, path: path, meta: map[string]any{
			"title": "", "summary": "", "keywords": []string{}, "source": []any{}, "kind": "note",
			"created_at": m.Now().UTC().Format(time.RFC3339), "created_by": m.Person, "pinned": kind == "policy",
		}}
		var err error
		saved, _, err = m.writeEdit(w, d, edit, approved)
		return err
	})
	if err != nil {
		return nil, err
	}
	m.auditDoc(action, saved, fields)
	return m.summary(saved), nil
}

func (m Memory) Update(id, scope string, edit MemoryEdit, approved bool) (map[string]any, error) {
	var saved document
	var fields []string
	err := m.Writes.Transaction(func(w *base.Writer) error {
		current, err := m.read(id, scope)
		if err != nil {
			return err
		}
		saved, fields, err = m.writeEdit(w, current, edit, approved)
		return err
	})
	if err != nil {
		return nil, err
	}
	m.auditDoc("update", saved, fields)
	return m.summary(saved), nil
}

func (m Memory) writeEdit(w *base.Writer, d document, edit MemoryEdit, approved bool) (document, []string, error) {
	kind := memoryText(d.meta, "kind")
	if kind == "" {
		kind = "note"
	}
	if edit.Kind != nil {
		kind = *edit.Kind
	}
	if kind != "note" && kind != "policy" {
		return d, nil, Refusal("cli.member.memory_kind")
	}
	if kind == "policy" || d.meta["kind"] == "policy" || len(edit.Params) > 0 {
		if kind != "policy" {
			return d, nil, Refusal("cli.member.memory_set_note")
		}
		if err := m.policy(approved); err != nil {
			return d, nil, err
		}
	}
	before := maps.Clone(d.meta)
	for key, value := range map[string]*string{"title": edit.Title, "summary": edit.Summary, "kind": edit.Kind} {
		if value != nil {
			d.meta[key] = strings.TrimSpace(*value)
		}
	}
	fields := []string{}
	if edit.Body != nil {
		d.body = *edit.Body
		fields = append(fields, "body")
	}
	if edit.Pinned != nil {
		d.meta["pinned"] = *edit.Pinned
	}
	if edit.Source != nil {
		d.meta["source"] = edit.Source
	}
	keywords := []string{}
	if edit.Keywords != nil {
		keywords = *edit.Keywords
	} else {
		if items, ok := d.meta["keywords"].([]any); ok {
			for _, item := range items {
				if word, ok := item.(string); ok {
					keywords = append(keywords, word)
				}
			}
		}
		for _, word := range edit.AddKeywords {
			if !slices.Contains(keywords, word) {
				keywords = append(keywords, word)
			}
		}
		keywords = slices.DeleteFunc(keywords, func(word string) bool { return slices.Contains(edit.RemoveKeywords, word) })
	}
	list := make([]any, len(keywords))
	for i, word := range keywords {
		list[i] = word
	}
	d.meta["keywords"] = list
	maps.Copy(d.meta, edit.Params)
	for _, key := range slices.Sorted(maps.Keys(d.meta)) {
		if slices.Contains([]string{"created_at", "updated_at", "updated_by", "schema_version"}, key) {
			continue
		}
		a, _ := base.CompactJSON(before[key])
		b, _ := base.CompactJSON(d.meta[key])
		if a != b {
			fields = append(fields, key)
		}
	}
	d.meta["updated_at"], d.meta["updated_by"] = m.Now().UTC().Format(time.RFC3339), m.Person
	d.meta["schema_version"] = base.SharedRecordSchemaVersion
	d.meta = m.Mask.Local(d.meta).(map[string]any)
	d.body = m.Mask.Local(d.body).(string)
	yml, err := yaml.Marshal(d.meta)
	if err != nil {
		return d, nil, err
	}
	if len(yml) > memoryFileLimit || len(d.body) > memoryFileLimit {
		return d, nil, Refusal("cli.member.memory_too_large")
	}
	if err := w.WriteText(filepath.Join(d.path, "meta.yml"), string(yml)); err != nil {
		return d, nil, err
	}
	if err := w.WriteText(filepath.Join(d.path, "body.md"), d.body); err != nil {
		return d, nil, err
	}
	return d, fields, m.touch(w, d.id)
}

func (m Memory) Get(id, scope string) (map[string]any, error) {
	doc, err := m.read(id, scope)
	if err != nil {
		return nil, err
	}
	result := m.summary(doc)
	result["meta"], result["body"] = doc.meta, doc.body
	m.auditDoc("get", doc, nil)
	return result, nil
}

func (m Memory) Touch(id, scope string) (map[string]any, error) {
	var doc document
	err := m.Writes.Transaction(func(w *base.Writer) error {
		var err error
		doc, err = m.read(id, scope)
		if err != nil {
			return err
		}
		return m.touch(w, doc.id)
	})
	if err != nil {
		return nil, err
	}
	m.auditDoc("touch", doc, nil)
	return m.reference(doc), nil
}

func (m Memory) Move(id, scope string, promote, approved bool) (map[string]any, error) {
	var doc document
	action := "archive"
	var fields []string
	err := m.Writes.Transaction(func(w *base.Writer) error {
		var err error
		if promote {
			scope = "personal"
		}
		doc, err = m.read(id, scope)
		if err != nil {
			return err
		}
		target := filepath.Join(m.folder(doc.scope), "archived", doc.id)
		conflict := "cli.member.memory_archive_exists"
		if doc.meta["kind"] == "policy" {
			if promote {
				return Refusal("cli.member.memory_promote_policy")
			}
			if err := m.policy(approved); err != nil {
				return err
			}
		}
		if promote {
			action, doc.scope, fields = "promote", "team", []string{"scope"}
			target, conflict = filepath.Join(m.folder("team"), doc.id), "cli.member.memory_team_exists"
		}
		if err := moveDocument(w, &doc, target, conflict); err != nil {
			return err
		}
		if promote {
			return m.touch(w, doc.id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.auditDoc(action, doc, fields)
	if promote {
		return m.summary(doc), nil
	}
	return m.reference(doc), nil
}

func (m Memory) Recall(queries []string, metaOnly bool, limit int) (map[string]any, error) {
	start := time.Now()
	docs, err := m.documents("personal", "team")
	if err != nil {
		return nil, err
	}
	normalized := []any{}
	var folded []string
	fold := cases.Fold()
	for _, query := range queries {
		if query = strings.TrimSpace(query); query != "" {
			normalized = append(normalized, query)
			folded = append(folded, fold.String(query))
		}
	}
	results := []map[string]any{}
	for _, doc := range docs {
		if len(results) >= limit {
			break
		}
		meta, err := yaml.Marshal(doc.meta)
		if err != nil {
			return nil, err
		}
		haystack := string(meta)
		if !metaOnly {
			haystack += doc.body
		}
		if len(folded) == 0 {
			results = append(results, m.summary(doc))
		} else if slices.ContainsFunc(folded, func(q string) bool { return strings.Contains(fold.String(haystack), q) }) {
			result := m.summary(doc)
		lines:
			for line := range strings.Lines(haystack) {
				for _, q := range folded {
					lower := fold.String(line)
					if pos := strings.Index(lower, q); pos >= 0 {
						chars := []rune(strings.TrimRight(line, "\r\n"))
						from := min(len(chars), max(0, utf8.RuneCountInString(lower[:pos])-80))
						result["snippet"] = string(chars[from:min(len(chars), from+200)])
						break lines
					}
				}
			}
			results = append(results, result)
		}
	}
	m.audit("recall", map[string]any{"query_keywords": normalized, "result_count": len(results), "duration_ms": float64(time.Since(start)) / float64(time.Millisecond)}, nil)
	return map[string]any{"results": results}, nil
}

func (m Memory) latest() (map[string]string, error) {
	latest := map[string]string{}
	root := filepath.Join(m.Root, "recency")
	entries, err := memoryEntries(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			return nil, err
		}
		raw, err := base.ParseJSON(data)
		if err != nil {
			return nil, err
		}
		doc, _ := raw.(map[string]any)
		users, _ := doc["members"].(map[string]any)
		uses, _ := users[m.Person].(map[string]any)
		for id, raw := range uses {
			if stamp, ok := raw.(string); ok && stamp > latest[id] {
				latest[id] = stamp
			}
		}
	}
	return latest, nil
}

func (m Memory) touch(w *base.Writer, id string) error {
	if !safeID(m.Person) || !safeID(m.Device) {
		return Refusal("cli.member.memory_identity")
	}
	latest, err := m.latest()
	if err != nil {
		return err
	}
	layout := "2006-01-02T15:04:05.000000Z"
	stamp := m.Now().UTC().Format(layout)
	var greatest string
	for value := range maps.Values(latest) {
		greatest = max(greatest, value)
	}
	if greatest >= stamp {
		old, err := time.Parse(time.RFC3339Nano, greatest)
		if err != nil {
			return err
		}
		stamp = old.UTC().Add(time.Microsecond).Format(layout)
	}
	_, _, err = w.UpdateJSON(filepath.Join(m.Root, "recency", m.Device+".json"), func(current any, present bool) (any, bool, error) {
		record, _ := current.(map[string]any)
		if !present {
			record = map[string]any{"schema_version": base.SharedRecordSchemaVersion, "members": map[string]any{}}
		}
		members, _ := record["members"].(map[string]any)
		if members == nil {
			return nil, false, Refusal("cli.member.memory_metadata")
		}
		uses, _ := members[m.Person].(map[string]any)
		if uses == nil {
			uses = map[string]any{}
			members[m.Person] = uses
		}
		uses[id] = stamp
		for {
			data, err := base.DumpSharedJSON(record)
			if err != nil || len(data) <= memoryFileLimit {
				return record, true, err
			}
			var oldest, person, key string
			for _, user := range slices.Sorted(maps.Keys(members)) {
				uses, _ := members[user].(map[string]any)
				for _, id := range slices.Sorted(maps.Keys(uses)) {
					if at := memoryText(uses, id); key == "" || at < oldest {
						oldest, person, key = at, user, id
					}
				}
			}
			if key == "" {
				return nil, false, Refusal("cli.member.memory_too_large")
			}
			delete(members[person].(map[string]any), key)
		}
	})
	return err
}

func (m Memory) Context() (map[string]any, error) {
	latest, err := m.latest()
	if err != nil {
		return nil, err
	}
	docs, err := m.documents("personal", "team")
	if err != nil {
		return nil, err
	}
	baseline, err := guildbotics.Assets.ReadFile("go/internal/member/baseline-policy.txt")
	if err != nil {
		return nil, err
	}
	digest := []map[string]any{}
	pinned := []map[string]any{{
		"doc_id": "baseline-policy", "path": "documents/team/baseline-policy", "title": "Baseline memory policy",
		"summary": "Default memory rules used when no team policy overrides them.", "body": string(baseline),
	}}
	byID := map[string]document{}
	limit := 20
	policyFound := false
	for _, doc := range docs {
		if _, ok := byID[doc.id]; !ok {
			byID[doc.id] = doc
		}
		if doc.meta["pinned"] == true {
			row := m.summary(doc)
			row["body"] = doc.body
			pinned = append(pinned, row)
		}
		if !policyFound && doc.scope == "team" && doc.meta["kind"] == "policy" {
			policyFound = true
			switch n := doc.meta["digest_n"].(type) {
			case uint64:
				if n > 0 {
					limit = int(min(n, uint64(len(docs))))
				}
			case string:
				if n, err := strconv.Atoi(n); err == nil && n > 0 {
					limit = n
				}
			}
		}
	}
	keys := slices.Collect(maps.Keys(latest))
	slices.SortFunc(keys, func(a, b string) int {
		if diff := strings.Compare(latest[b], latest[a]); diff != 0 {
			return diff
		}
		return strings.Compare(b, a)
	})
	for _, id := range keys {
		if len(digest) >= limit {
			break
		}
		if doc, ok := byID[id]; ok {
			digest = append(digest, m.summary(doc))
		}
	}
	return map[string]any{"digest": digest, "pinned": pinned}, nil
}

func moveDocument(w *base.Writer, doc *document, target, conflict string) error {
	if err := w.Check(target); err != nil {
		return err
	}
	if err := w.Check(doc.path); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return Refusal(conflict)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	if err := os.Rename(doc.path, target); err != nil {
		return err
	}
	doc.path = target
	return nil
}
