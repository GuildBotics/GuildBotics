package branvil

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
)

// Records are the stored form, not the API shape: views are assembled from
// these records plus live Git state. Every derived index entry of a record
// comes from one function here, used both when the record is written and
// when the indexes are rebuilt, so the two cannot disagree. The JSON of a
// record is serde's of the Rust build: members in declaration order.

// MemberKind is what a member may do, which follows from its kind alone.
type MemberKind string

const (
	// MemberOwner is the one person who uses Branvil, created at the first
	// start: may do everything.
	MemberOwner MemberKind = "owner"
	// MemberAgent is a GuildBotics AI member: reads everything and works on
	// tickets, pull requests, and unprotected branches of every repository.
	MemberAgent MemberKind = "agent"
	// MemberRunner is a CI runner: uses the runner API only.
	MemberRunner MemberKind = "runner"
)

// Member is a person or an agent of the service.
type Member struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Kind        MemberKind `json:"kind"`
	// Accounts on upstream code hosts, one per provider. Their credentials
	// are in the service's vault, never in this record.
	Accounts []Account `json:"accounts"`
	// Reviewers are the members asked to review every pull request this
	// member opens, by their names: owners and agents other than this member.
	Reviewers []string `json:"reviewers"`
	CreatedAt string   `json:"created_at"`
	// Avatar is the version of the member's picture, whose bytes are in
	// Avatars under the member's key; nil for none.
	Avatar *string `json:"avatar,omitzero"`
	// NativeImages are the images of its machine's own OS a ready runner
	// last reported. The reports start empty when the service does, while
	// the jobs of a disconnected machine keep waiting for it.
	NativeImages []ci.Image `json:"native_images,omitzero"`
}

// Account is a member's account on an upstream code host.
type Account struct {
	// Provider is the host (`github`).
	Provider string `json:"provider"`
	// Login is what the host reported for the credential when it was set.
	Login string `json:"login"`
	// Kind is `token` (a token of the account itself) or `app` (an app's
	// identity, of which the host makes short-lived tokens).
	Kind  string `json:"kind"`
	SetAt string `json:"set_at"`
}

func memberKey(name string) []byte { return store.Key{}.S(fold(name)) }

// Token is a member's API token; the token itself is never stored.
type Token struct {
	ID     string `json:"id"`
	Member string `json:"member"`
	Label  string `json:"label"`
	// Hash is the hex SHA-256 of the token's secret part.
	Hash       string  `json:"hash"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
}

func idKey(id string) []byte { return store.Key{}.S(id) }

// Workspace is the repositories under it and its one board.
type Workspace struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	ExecutionRoot *string `json:"execution_root"`
	CreatedAt     string  `json:"created_at"`
}

// Repo is a repository.
type Repo struct {
	PublishPreviews   bool   `json:"publish_previews,omitzero"`
	RetiredPreviewKey string `json:"retired_preview_key,omitempty"`
	PreviewCredential string `json:"preview_credential,omitempty"`
	ID                string `json:"id"`
	// Path is `<workspace name>/<name>`.
	Path string `json:"path"`
	// Workspace is the id of the workspace it is in.
	Workspace     string `json:"workspace"`
	DefaultBranch string `json:"default_branch"`
	// ProtectedBranches are configured; the default branch is protected in
	// addition to these.
	ProtectedBranches []string `json:"protected_branches"`
	// RequiredApprovals is the approvals a merge or a publish needs.
	RequiredApprovals uint64       `json:"required_approvals"`
	ReleasePlan       *ReleasePlan `json:"release_plan,omitempty"`
	// AutoLand lands its pull requests by themselves once they can.
	AutoLand         bool `json:"auto_land"`
	HoldWhileFailing bool `json:"hold_while_failing"`
	// ReviewRounds is the heads a member reviews before its automatic
	// re-review of a pull request stops and the pull request becomes a draft.
	ReviewRounds uint32  `json:"review_rounds"`
	CINetwork    bool    `json:"ci_network"`
	Responder    *string `json:"responder"`
	// Labels are the labels its tickets may carry.
	Labels []string `json:"labels"`
	// Upstream is the code host its default branch follows and its pull
	// requests are published to.
	Upstream *Upstream `json:"upstream"`
	// Archived is read-only and out of every choice and roll-up.
	Archived  bool   `json:"archived"`
	Revision  uint64 `json:"revision"`
	CreatedAt string `json:"created_at"`
}

// Upstream is where a repository's work goes: a repository on an upstream
// code host.
type Upstream struct {
	// Provider is the host (`github`).
	Provider string `json:"provider"`
	// Repository is the repository there, as the provider names it.
	Repository string `json:"repository"`
	// Reader is the member whose account reads the upstream.
	Reader UpstreamReader `json:"reader"`
}

// UpstreamReader is who reads an upstream. Chosen once and kept: only the
// owner's choice, or removing that member's account, changes it.
type UpstreamReader struct {
	Member string `json:"member"`
	// Chosen is by the owner, as opposed to picked when nobody was named.
	Chosen bool `json:"chosen"`
}

// Protected are the default branch and the configured protected branches.
func (r *Repo) Protected() []string {
	all := []string{r.DefaultBranch}
	for _, b := range r.ProtectedBranches {
		if !slices.Contains(all, b) {
			all = append(all, b)
		}
	}
	return all
}

// IsProtected is whether branch is protected.
func (r *Repo) IsProtected(branch string) bool { return slices.Contains(r.Protected(), branch) }

// lanes are the board's lanes, in order.
var lanes = []string{"new", "ready", "in_progress", "done"}

func laneIndex(lane string) (uint64, bool) {
	i := slices.Index(lanes, lane)
	return uint64(i), i >= 0
}

// Assignee is who works on a ticket, since when.
type Assignee struct {
	Name       string `json:"name"`
	AssignedAt string `json:"assigned_at"`
}

// Repair is what a repair ticket repairs.
type Repair struct {
	// Branch nil is the verification of the repository's default branch.
	Branch   *string  `json:"branch"`
	Notice   *string  `json:"notice"`
	Jobs     []string `json:"jobs"`
	Reported string   `json:"reported"`
}

// ItemID is a ticket's or pull request's (repository id, number), written as
// a JSON pair.
type ItemID struct {
	Repo   string
	Number uint64
}

// MarshalJSONTo writes the pair.
func (id ItemID) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, []any{id.Repo, id.Number})
}

// UnmarshalJSONFrom reads the pair.
func (id *ItemID) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var pair []jsontext.Value
	if err := json.UnmarshalDecode(dec, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("invalid length %d, expected a tuple of size 2", len(pair))
	}
	if err := json.Unmarshal(pair[0], &id.Repo); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], &id.Number)
}

// Ticket is a ticket of a repository, and a card of its workspace's board.
type Ticket struct {
	Repair *Repair `json:"repair"`
	// Repo is the id of the repository the ticket belongs to.
	Repo string `json:"repo"`
	// Workspace is the id of that repository's workspace, whose board the
	// ticket is on.
	Workspace   string    `json:"workspace"`
	Number      uint64    `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	Mentions    []string  `json:"mentions"`
	State       string    `json:"state"`
	StateReason *string   `json:"state_reason"`
	Author      string    `json:"author"`
	Assignee    *Assignee `json:"assignee"`
	Labels      []string  `json:"labels"`
	// Interactive is whether a person works on the ticket interactively, with
	// an agent at hand: set by whoever edits the ticket, and only kept and
	// shown here.
	Interactive bool `json:"interactive"`
	// Seen is whether the owner has seen the ticket in a list of the GUI.
	Seen bool `json:"seen,omitzero"`
	// UpstreamIssue is the issue it stands for on its repository's upstream.
	UpstreamIssue *string `json:"upstream_issue"`
	// Lane and Rank place it on the workspace's board.
	Lane string `json:"lane"`
	Rank string `json:"rank"`
	// Parent is the ticket this one is a part of: the parent completes only
	// once its children are closed.
	Parent *ItemID `json:"parent"`
	// BlockedBy are the tickets that must be closed before this one starts.
	BlockedBy []ItemID `json:"blocked_by"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
	ClosedAt  *string  `json:"closed_at"`
	// StartedAt is when it first moved into the in_progress lane: its work
	// started.
	StartedAt *string `json:"started_at"`
	Revision  uint64  `json:"revision"`
}

func itemKey(repo string, number uint64) []byte { return store.Key{}.S(repo).U(number) }

// ticketRefsPrefix is the prefix of the relation index entries that name
// ticket to as kind (`parent` or `blocked_by`) of another ticket.
func ticketRefsPrefix(to ItemID, kind string) store.Key {
	return store.Key{}.S(to.Repo).U(to.Number).S(kind)
}

func cardKey(workspace, lane, rank, repo string, number uint64) []byte {
	i, ok := laneIndex(lane)
	if !ok {
		i = ^uint64(0)
	}
	return store.Key{}.S(workspace).U(i).S(rank).S(repo).U(number)
}

// Reaction is a member's reaction to an entry.
type Reaction struct {
	ID       string `json:"id"`
	Author   string `json:"author"`
	Reaction string `json:"reaction"`
}

// Comment is a conversation comment of a ticket or a pull request.
type Comment struct {
	ID       string   `json:"id"`
	Seq      uint64   `json:"seq"`
	Author   string   `json:"author"`
	Body     string   `json:"body"`
	Mentions []string `json:"mentions"`
	// Meta is the JSON its author attached, as serde_json writes it.
	Meta      *jsontext.Value `json:"meta"`
	CreatedAt string          `json:"created_at"`
	Reactions []Reaction      `json:"reactions"`
}

// Attachment is a file attached to a repository's tickets and pull requests.
// Its bytes are the file `<data>/attachments/<id>`; ticket bodies and comments
// and pull request bodies refer to it by its id.
type Attachment struct {
	ID string `json:"id"`
	// Repo is the id of the repository it belongs to.
	Repo string `json:"repo"`
	Name string `json:"name"`
	// MediaType was read from its bytes when it was uploaded.
	MediaType string `json:"media_type"`
	Size      uint64 `json:"size"`
	Author    string `json:"author"`
	CreatedAt string `json:"created_at"`
}

// attachmentKey is an attachment's key, and the prefix of the
// IxAttachmentRefs entries of the tickets that refer to it.
func attachmentKey(repo, id string) store.Key { return store.Key{}.S(repo).S(id) }

// Target is what a comment belongs to: a ticket or a pull request.
type Target struct {
	// Kind is `ticket` or `pull`.
	Kind   string
	Repo   string
	Number uint64
}

func (t Target) prefix() store.Key { return store.Key{}.S(t.Kind).S(t.Repo).U(t.Number) }

func (t Target) commentKey(seq uint64) []byte { return t.prefix().U(seq) }

// owner is the owner string kept with an entry id, compared when an id is
// used.
func (t Target) owner() string { return fmt.Sprintf("%s:%s:%d", t.Kind, t.Repo, t.Number) }

// TicketLink is a ticket a pull request names.
type TicketLink struct {
	URL    string `json:"url"`
	Closes bool   `json:"closes"`
	// Local is the ticket of this Branvil it is.
	Local *ItemID `json:"local"`
}

// PublicPullText is the upstream pull request's single-line title and
// nonblank Markdown description. Publication rewrites references and appends
// linked issues before sending.
type PublicPullText struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// ImportedPublicText is the provenance of the already-composed fields copied
// from a published pull request.
type ImportedPublicText struct {
	Title bool                `json:"title"`
	Body  *ImportedPublicBody `json:"body"`
}

// ImportedPublicBody is the provenance of an imported body.
type ImportedPublicBody struct {
	IssueLines []string `json:"issue_lines"`
	// HasGeneratedFooter is whether the last sent body matches the old source
	// with these lines appended.
	HasGeneratedFooter bool `json:"has_generated_footer"`
}

// Pull is a pull request.
type Pull struct {
	Repo               string              `json:"repo"`
	Number             uint64              `json:"number"`
	Title              string              `json:"title"`
	Body               string              `json:"body"`
	PublicText         *PublicPullText     `json:"public_text"`
	PublicTextImported *ImportedPublicText `json:"public_text_imported"`
	State              string              `json:"state"`
	Merged             bool                `json:"merged"`
	Draft              bool                `json:"draft"`
	Author             string              `json:"author"`
	Head               string              `json:"head"`
	Base               string              `json:"base"`
	Reviewers          []string            `json:"reviewers"`
	Tickets            []TicketLink        `json:"tickets"`
	Labels             []string            `json:"labels"`
	// ReviewedBy are the members who reviewed; with the author and reviewers
	// they make up who the pull request involves.
	ReviewedBy []string `json:"reviewed_by"`
	ReadyAt    *string  `json:"ready_at"`
	CreatedAt  string   `json:"created_at"`
	UpdatedAt  string   `json:"updated_at"`
	ClosedAt   *string  `json:"closed_at"`
	MergedAt   *string  `json:"merged_at"`
	MergeSHA   *string  `json:"merge_sha"`
	// MergedHead is the reviewed head, distinct from the merge commit placed
	// on the base.
	MergedHead *string `json:"merged_head"`
	// MergedBase is the base tip the merge moved from (so the merged diff
	// stays available).
	MergedBase *string `json:"merged_base"`
	// MergeChecks is the check evidence the merge saved, kept as written.
	MergeChecks *jsontext.Value `json:"merge_checks,omitzero"`
	// Upstream is set once the pull request was published to the upstream
	// host, and kept as written.
	Upstream *jsontext.Value `json:"upstream"`
	Revision uint64          `json:"revision"`
}

func openPullKey(repo, head, base string) []byte { return store.Key{}.S(repo).S(head).S(base) }

// involved are the author, the reviewers and who reviewed, folded, once each.
func (p *Pull) involved() []string {
	var all []string
	for _, m := range slices.Concat([]string{p.Author}, p.Reviewers, p.ReviewedBy) {
		if m = fold(m); !slices.Contains(all, m) {
			all = append(all, m)
		}
	}
	return all
}

// Review is a pull request's review.
type Review struct {
	ID          string `json:"id"`
	Seq         uint64 `json:"seq"`
	Author      string `json:"author"`
	Verdict     string `json:"verdict"`
	Body        string `json:"body"`
	Commit      string `json:"commit"`
	SubmittedAt string `json:"submitted_at"`
	// The stored review schema requires this array. New reviews leave it empty.
	AcceptedRemovals []string   `json:"accepted_removals"`
	Reactions        []Reaction `json:"reactions"`
}

// Thread is an inline review thread.
type Thread struct {
	ID        string  `json:"id"`
	RootSeq   uint64  `json:"root_seq"`
	Path      string  `json:"path"`
	Line      uint64  `json:"line"`
	Side      string  `json:"side"`
	StartLine *uint64 `json:"start_line"`
	StartSide *string `json:"start_side"`
	Commit    string  `json:"commit"`
	Resolved  bool    `json:"resolved"`
}

// InlineComment is a comment of an inline thread.
type InlineComment struct {
	ID        string     `json:"id"`
	Seq       uint64     `json:"seq"`
	RootSeq   uint64     `json:"root_seq"`
	Author    string     `json:"author"`
	Body      string     `json:"body"`
	CreatedAt string     `json:"created_at"`
	Reactions []Reaction `json:"reactions"`
	ReplyToID *string    `json:"reply_to_id"`
}

func reviewKey(repo string, number, seq uint64) []byte {
	return store.Key{}.S(repo).U(number).U(seq)
}

func threadKey(repo string, number, rootSeq uint64) []byte {
	return store.Key{}.S(repo).U(number).U(rootSeq)
}

func inlineKey(repo string, number, rootSeq, seq uint64) []byte {
	return store.Key{}.S(repo).U(number).U(rootSeq).U(seq)
}

// EntryRef is where an entry id points: the table, the record key, and the
// item that owns it.
type EntryRef struct {
	Kind  string `json:"kind"`
	Owner string `json:"owner"`
	Key   string `json:"key"`
}

// IdempotencyRecord is the response kept for a repeated request.
type IdempotencyRecord struct {
	BodyHash  string `json:"body_hash"`
	Status    uint16 `json:"status"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

// ixEntry is one derived index entry.
type ixEntry struct {
	table      store.Table
	key, value []byte
}

func mark(table store.Table, key []byte) ixEntry { return ixEntry{table: table, key: key} }

func (e ixEntry) same(o ixEntry) bool {
	return e.table == o.table && string(e.key) == string(o.key) && string(e.value) == string(o.value)
}

func pathKey(kind, path string) []byte { return store.Key{}.S(kind).S(fold(path)) }

func tokenIndex(t *Token) []ixEntry {
	return []ixEntry{mark(store.IxMemberTokens, store.Key{}.S(t.Member).S(t.ID))}
}

func repoIndex(r *Repo) []ixEntry {
	return []ixEntry{{store.IxPaths, pathKey("repo", r.Path), []byte(r.ID)}}
}

func workspaceIndex(w *Workspace) []ixEntry {
	return []ixEntry{{store.IxPaths, pathKey("workspace", w.Name), []byte(w.ID)}}
}

func ticketIndex(t *Ticket) []ixEntry {
	out := []ixEntry{mark(store.IxCards, cardKey(t.Workspace, t.Lane, t.Rank, t.Repo, t.Number))}
	if t.Repair != nil && t.State == "open" {
		out = append(out, mark(store.IxOpenRepairs, itemKey(t.Repo, t.Number)))
	}
	if t.Repair != nil && t.Repair.Notice != nil {
		out = append(out, mark(store.IxRepairUnnotified, itemKey(t.Repo, t.Number)))
	}
	out = append(out, mentionIndex(t.Mentions, t.Repo, t.Number, 0)...)
	out = append(out, attachmentIndex(t.Body, t.Repo, t.Number, 0)...)
	for _, label := range t.Labels {
		out = append(out, mark(store.IxTicketLabels, store.Key{}.S(t.Repo).S(label).U(t.Number)))
	}
	ref := func(kind string, other ItemID) {
		out = append(out, mark(store.IxTicketRefs, ticketRefsPrefix(other, kind).S(t.Repo).U(t.Number)))
	}
	if t.Parent != nil {
		ref("parent", *t.Parent)
	}
	for _, b := range t.BlockedBy {
		ref("blocked_by", b)
	}
	if t.ClosedAt != nil && t.State == "closed" {
		out = append(out, mark(store.IxClosedTickets, store.Key{}.S(t.Workspace).S(*t.ClosedAt).S(t.Repo).U(t.Number)))
	}
	return out
}

func pullIndex(p *Pull) []ixEntry {
	var out []ixEntry
	if p.State == "open" {
		out = append(out, ixEntry{store.IxOpenPulls, openPullKey(p.Repo, p.Head, p.Base), fmt.Appendf(nil, "%d", p.Number)})
		for _, m := range p.involved() {
			out = append(out, mark(store.IxInvolved, store.Key{}.S(m).S(p.Repo).U(p.Number)))
		}
	}
	for _, link := range p.Tickets {
		if link.Local != nil {
			out = append(out, mark(store.IxTicketPulls, store.Key{}.S(link.Local.Repo).U(link.Local.Number).S(p.Repo).U(p.Number)))
		}
	}
	if p.ClosedAt != nil && p.State == "closed" {
		out = append(out, mark(store.IxClosedPulls, store.Key{}.S(p.Repo).S(*p.ClosedAt).U(p.Number)))
	}
	return out
}

func entryIndex(id, kind, owner string, tableKey []byte) []ixEntry {
	value, _ := store.Encode(EntryRef{Kind: kind, Owner: owner, Key: loopbackauth.B64(tableKey)})
	return []ixEntry{{store.IxEntries, store.Key{}.S(id), value}}
}

// mentionIndex: mentions belong to each source record, so removing one
// source cannot remove another comment's (or the body's) mention of the same
// member.
func mentionIndex(names []string, repo string, number, source uint64) []ixEntry {
	out := make([]ixEntry, len(names))
	for i, name := range names {
		out[i] = mark(store.IxTicketMentions, store.Key{}.S(fold(name)).S(repo).U(number).U(source))
	}
	return out
}

func commentIndex(c *Comment, key []byte) []ixEntry {
	parts, ok := store.DecodeKey(key, "ssuu")
	owner := ""
	if ok {
		owner = fmt.Sprintf("%s:%s:%d", parts[0].Str, parts[1].Str, parts[2].Num)
	}
	out := entryIndex(c.ID, "comment", owner, key)
	if ok && parts[0].Str == "ticket" {
		out = append(out, mentionIndex(c.Mentions, parts[1].Str, parts[2].Num, c.Seq)...)
		out = append(out, attachmentIndex(c.Body, parts[1].Str, parts[2].Num, c.Seq)...)
	}
	return out
}

// attachmentIndex: like mentions, references belong to each source:
// deleting a comment removes only its own.
func attachmentIndex(text, repo string, number, source uint64) []ixEntry {
	ids := attachmentIDs(text)
	out := make([]ixEntry, len(ids))
	for i, id := range ids {
		out[i] = mark(store.IxAttachmentRefs, attachmentKey(repo, id).U(number).U(source))
	}
	return out
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// attachmentIDs are the attachment ids (`atc_` and a ULID) in text, once
// each, in occurrence order: whatever URL spelling carries them (a
// same-origin path, an absolute URL), and also inside code.
func attachmentIDs(text string) []string {
	const prefix = "atc_"
	alnum := func(i int) bool { return i >= 0 && i < len(text) && isAlnum(text[i]) }
	var out []string
	for from := 0; ; {
		i := strings.Index(text[from:], prefix)
		if i < 0 {
			return out
		}
		at := from + i
		from = at + len(prefix)
		end := from + 26
		ok := end <= len(text) && !alnum(at-1) && !alnum(end)
		for j := from; ok && j < end; j++ {
			ok = alnum(j)
		}
		if ok && !slices.Contains(out, text[at:end]) {
			out = append(out, text[at:end])
		}
	}
}

// mentions resolves only existing member names, preserving occurrence order
// and the member's canonical spelling. Boundaries match the ASCII provider
// grammar.
func mentions(r *store.Reader, text string) ([]string, error) {
	members, err := store.PrefixAll[Member](r, store.Members, nil)
	if err != nil {
		return nil, err
	}
	word := func(b byte) bool { return isAlnum(b) || b == '_' }
	var out []string
	for at := 0; at < len(text); at++ {
		if text[at] != '@' || at > 0 && (word(text[at-1]) || strings.IndexByte(".@-", text[at-1]) >= 0) {
			continue
		}
		for _, m := range members {
			end := at + 1 + len(m.Name)
			if end > len(text) || !asciiEqualFold(text[at+1:end], m.Name) {
				continue
			}
			if end < len(text) {
				next := text[end]
				if word(next) || next == '-' || next == '.' && end+1 < len(text) && (word(text[end+1]) || text[end+1] == '-') {
					continue
				}
			}
			if !slices.Contains(out, m.Name) {
				out = append(out, m.Name)
			}
		}
	}
	return out, nil
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if asciiLower(a[i]) != asciiLower(b[i]) {
			return false
		}
	}
	return true
}

func asciiLower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func idempotencyIndex(member, key string, r *IdempotencyRecord) []ixEntry {
	return []ixEntry{mark(store.IxIdempotencyTime, store.Key{}.S(r.CreatedAt).S(member).S(key))}
}

// reindex replaces the index entries of a record: removes those of old that
// new does not have and inserts the rest of new.
func reindex(w *store.Writer, old, new []ixEntry) error {
	for _, o := range old {
		if !slices.ContainsFunc(new, o.same) {
			if _, err := w.Del(o.table, o.key); err != nil {
				return err
			}
		}
	}
	for _, n := range new {
		if !slices.ContainsFunc(old, n.same) {
			if err := w.PutRaw(n.table, n.key, n.value); err != nil {
				return err
			}
		}
	}
	return nil
}

// putIndexed writes a record and keeps its derived indexes in the same
// transaction.
func putIndexed(w *store.Writer, table store.Table, key []byte, old []ixEntry, value any, new []ixEntry) error {
	if err := w.Put(table, key, value); err != nil {
		return err
	}
	return reindex(w, old, new)
}
