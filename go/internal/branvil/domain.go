package branvil

import (
	"bytes"
	"crypto/subtle"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
)

// Domain operations: each is one API operation. It checks what the caller's
// kind may do, reads and writes the store in short transactions (never
// across Git), and returns the API view.

// Page is one page of a collection.
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// pageReq is a page request whose cursor was verified against the
// collection's binding.
type pageReq struct {
	limit   int
	after   []byte
	binding string
	key     []byte
}

// newPageReq verifies a page request. binding names the collection and every
// condition of the request; a cursor from any other collection or condition
// does not verify. limit 0 is the default.
func newPageReq(key []byte, binding string, limit int, hasLimit bool, cursor string) (*pageReq, error) {
	if !hasLimit {
		limit = 30
	}
	if limit < 1 || limit > 100 {
		return nil, errInvalid("limit must be between 1 and 100.")
	}
	req := &pageReq{limit: limit, binding: binding, key: key}
	if cursor == "" {
		return req, nil
	}
	pos, mac, found := strings.Cut(cursor, ".")
	if !found {
		return nil, errInvalidCursor()
	}
	position, ok1 := loopbackauth.DecodeB64(pos)
	sum, ok2 := loopbackauth.DecodeB64(mac)
	if !ok1 || !ok2 || subtle.ConstantTimeCompare(sum, req.mac(position)) != 1 {
		return nil, errInvalidCursor()
	}
	req.after = position
	return req, nil
}

func (p *pageReq) mac(position []byte) []byte {
	message := append(append([]byte(p.binding), 0), position...)
	return loopbackauth.HMACSHA256(p.key, message)[:16]
}

func (p *pageReq) cursor(position []byte) *string {
	c := loopbackauth.B64(position) + "." + loopbackauth.B64(p.mac(position))
	return &c
}

// positioned is an item at its position in a collection.
type positioned[T any] struct {
	pos  []byte
	item T
}

// slicePage pages a list already sorted by ascending position.
func slicePage[T any](p *pageReq, items []positioned[T]) Page[T] {
	out := Page[T]{Items: []T{}}
	var last []byte
	for _, it := range items {
		if p.after != nil && bytes.Compare(it.pos, p.after) <= 0 {
			continue
		}
		if len(out.Items) == p.limit {
			out.NextCursor = p.cursor(last)
			break
		}
		last = it.pos
		out.Items = append(out.Items, it.item)
	}
	return out
}

// scanPrefixes scans prefixes of a table, in ascending order and not
// overlapping, as one collection from the cursor, keeping the entries f maps
// to an item, until one page and one more are found. Entries between the
// prefixes are never read.
func scanPrefixes[T any](p *pageReq, r *store.Reader, table store.Table, prefixes [][]byte,
	f func(key, value []byte) (*T, error),
) (Page[T], error) {
	out := Page[T]{Items: []T{}}
	var lastTaken []byte
	for _, prefix := range prefixes {
		// A cursor past this prefix skips it; one inside it starts there.
		var position []byte
		if p.after != nil {
			if end := store.PrefixEnd(prefix); end != nil && bytes.Compare(p.after, end) >= 0 {
				continue
			}
			if bytes.Compare(p.after, prefix) >= 0 {
				position = p.after
			}
		}
		for {
			batch, err := r.PrefixRaw(table, prefix, position, 256)
			if err != nil || len(batch) == 0 {
				if err != nil {
					return out, err
				}
				break
			}
			for _, kv := range batch {
				item, err := f(kv.Key, kv.Value)
				if err != nil {
					return out, err
				}
				if item == nil {
					continue
				}
				if len(out.Items) == p.limit {
					out.NextCursor = p.cursor(lastTaken)
					return out, nil
				}
				out.Items = append(out.Items, *item)
				lastTaken = kv.Key
			}
			position = batch[len(batch)-1].Key
		}
	}
	return out, nil
}

func pathID(r *store.Reader, kind, path string) (string, bool, error) {
	raw, err := r.GetRaw(store.IxPaths, pathKey(kind, path))
	return string(raw), raw != nil, err
}

func repoByPath(r *store.Reader, path string) (*Repo, error) {
	id, found, err := pathID(r, "repo", path)
	if err != nil {
		return nil, err
	}
	var repo Repo
	if found {
		found, err = r.Get(store.Repos, idKey(id), &repo)
	}
	if err != nil || !found {
		return nil, cmpErr(err, errNotFound("Repository %s was not found.", path))
	}
	return &repo, nil
}

// cmpErr is err, or missing when there is none.
func cmpErr(err error, missing *AppError) error {
	if err != nil {
		return err
	}
	return missing
}

// writable refuses a change to an archived repository: its records, its Git
// refs, and its CI stay as they are until it is unarchived. repo is read in
// the change's write transaction or under the repository's lock, which
// archiving takes, so an archiving committed meanwhile is seen.
func writable(repo *Repo) error {
	if repo.Archived {
		return errConflictCode("repo_archived",
			"Repository %s is archived; unarchive it in its settings to change it.", repo.Path)
	}
	return nil
}

// writableByID is writable of the repository id as r has it.
func writableByID(r *store.Reader, id string) (*Repo, error) {
	repo, err := repoByID(r, id)
	if err != nil {
		return nil, err
	}
	return repo, writable(repo)
}

func repoByID(r *store.Reader, id string) (*Repo, error) {
	var repo Repo
	found, err := r.Get(store.Repos, idKey(id), &repo)
	if err != nil || !found {
		return nil, cmpErr(err, errInternal(fmt.Sprintf("repository %s is missing", id)))
	}
	return &repo, nil
}

func workspaceByName(r *store.Reader, name string) (*Workspace, error) {
	id, found, err := pathID(r, "workspace", name)
	if err != nil {
		return nil, err
	}
	var ws Workspace
	if found {
		found, err = r.Get(store.Workspaces, idKey(id), &ws)
	}
	if err != nil || !found {
		return nil, cmpErr(err, errNotFound("Workspace %s was not found.", name))
	}
	return &ws, nil
}

func memberByName(r *store.Reader, name string) (*Member, error) {
	var m Member
	found, err := r.Get(store.Members, memberKey(name), &m)
	if err != nil || !found {
		return nil, cmpErr(err, errNotFound("Member %s was not found.", name))
	}
	return &m, nil
}

// The text limits of titles, bodies and comments, and of a comment's meta.
const (
	maxText  = 256 << 10
	maxTitle = 1024
	maxMeta  = 4 << 10
)

func checkText(field, value string, limit int) error {
	if len(value) > limit {
		return errTooLarge("%s is longer than %d bytes.", field, limit)
	}
	return nil
}

// imageType is the media type of an image (a member's picture, a ticket's
// attachment), read from its first bytes: PNG, JPEG, GIF, or WebP (no SVG,
// which can carry script).
func imageType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

func checkTitle(title string) error {
	if strings.TrimSpace(title) == "" {
		return errInvalid("title must not be empty.")
	}
	return checkText("title", title, maxTitle)
}

// normalMeta checks a comment's meta and gives it as serde_json writes it
// in the hub, where its preserve_order feature keeps the members in their
// order.
func normalMeta(meta *jsontext.Value) (*jsontext.Value, error) {
	if meta == nil || meta.Kind() == 'n' {
		return nil, nil
	}
	if meta.Kind() != '{' {
		return nil, errInvalid("meta must be a JSON object.")
	}
	text, err := orderedJSON(jsontext.NewDecoder(bytes.NewReader(*meta), jsontext.AllowDuplicateNames(true)))
	if err != nil {
		return nil, errInvalid("meta must be a JSON object.")
	}
	if len(text) > maxMeta {
		return nil, errTooLarge("meta is larger than 4 KiB.")
	}
	v := jsontext.Value(text)
	return &v, nil
}

// orderedJSON writes the next value as serde_json with preserve_order does:
// members keep their order, and a repeated name keeps its first place and
// its last value.
func orderedJSON(dec *jsontext.Decoder) ([]byte, error) {
	kind := dec.PeekKind()
	if kind != '{' && kind != '[' {
		raw, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		tree, err := base.ParseJSON(raw)
		if err != nil {
			return nil, err
		}
		text, err := base.CompactJSON(tree)
		return []byte(text), err
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	var names []string
	values := map[string][]byte{}
	for dec.PeekKind() != '}' && dec.PeekKind() != ']' {
		name := ""
		if kind == '{' {
			token, err := dec.ReadToken()
			if err != nil {
				return nil, err
			}
			key, _ := base.CompactJSON(token.String())
			name = key + ":"
		} else {
			name = strconv.Itoa(len(names))
		}
		value, err := orderedJSON(dec)
		if err != nil {
			return nil, err
		}
		if _, ok := values[name]; !ok {
			names = append(names, name)
		}
		values[name] = value
	}
	end, err := dec.ReadToken()
	text := []byte{byte(kind)}
	for i, name := range names {
		if i > 0 {
			text = append(text, ',')
		}
		if kind == '{' {
			text = append(text, name...)
		}
		text = append(text, values[name]...)
	}
	return append(text, byte(end.Kind())), err
}

var reactions = []string{"ack", "agree", "celebrate", "support"}

func checkReaction(reaction string) error {
	if !slices.Contains(reactions, reaction) {
		return errInvalid("reaction must be one of %s.", strings.Join(reactions, ", "))
	}
	return nil
}

// setReaction gives (on) or takes back an author's reaction in a list.
// Giving one the author already gave keeps it, taking back one they did not
// give changes nothing; the reaction given is returned.
func setReaction(list *[]Reaction, author, reaction string, on bool) *Reaction {
	theirs := func(r Reaction) bool { return fold(r.Author) == fold(author) && r.Reaction == reaction }
	if !on {
		*list = slices.DeleteFunc(*list, theirs)
		return nil
	}
	if i := slices.IndexFunc(*list, theirs); i >= 0 {
		r := (*list)[i]
		return &r
	}
	r := Reaction{ID: newID("rct"), Author: author, Reaction: reaction}
	*list = append(*list, r)
	return &r
}

// ReactionView is a reaction as the API shows it.
type ReactionView struct {
	Author   string `json:"author"`
	Reaction string `json:"reaction"`
}

func reactionViews(list []Reaction) []ReactionView {
	out := make([]ReactionView, len(list))
	for i, r := range list {
		out[i] = ReactionView{Author: r.Author, Reaction: r.Reaction}
	}
	return out
}

// CommentView is a comment as the API shows it.
type CommentView struct {
	ID        string          `json:"id"`
	Author    string          `json:"author"`
	Body      string          `json:"body"`
	Mentions  []string        `json:"mentions"`
	Meta      *jsontext.Value `json:"meta"`
	CreatedAt string          `json:"created_at"`
	Reactions []ReactionView  `json:"reactions"`
	URL       string          `json:"url"`
}

func commentView(c *Comment, itemURL string) CommentView {
	return CommentView{
		ID: c.ID, Author: c.Author, Body: c.Body, Mentions: c.Mentions, Meta: c.Meta,
		CreatedAt: c.CreatedAt, Reactions: reactionViews(c.Reactions), URL: itemURL + "#" + c.ID,
	}
}

// entry resolves an entry id to where it points, only when it belongs to
// owner.
func entry(r *store.Reader, id, owner string) (*EntryRef, error) {
	var e EntryRef
	found, err := r.Get(store.IxEntries, store.Key{}.S(id), &e)
	if err != nil || !found || e.Owner != owner {
		return nil, err
	}
	return &e, nil
}

func entryKey(e *EntryRef) ([]byte, error) {
	key, ok := loopbackauth.DecodeB64(e.Key)
	if !ok {
		return nil, errInternal("bad entry key")
	}
	return key, nil
}

// read runs f in a read transaction and gives its value.
func read[T any](s *store.Store, f func(r *store.Reader) (T, error)) (out T, err error) {
	err = s.Read(func(r *store.Reader) (err error) {
		out, err = f(r)
		return err
	})
	return out, err
}

// write runs f in a write transaction, committed when it succeeds, and gives
// its value.
func write[T any](s *store.Store, f func(w *store.Writer) (T, error)) (out T, err error) {
	err = s.Write(func(w *store.Writer) (err error) {
		out, err = f(w)
		return err
	})
	return out, err
}
