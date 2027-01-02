package store

// Table is a bucket of byte keys and byte values. The names, keys and values
// are those of the Rust build's redb tables, byte for byte.
type Table string

const (
	Meta       Table = "meta"
	Counters   Table = "counters"
	Members    Table = "members"
	Avatars    Table = "avatars"
	Tokens     Table = "tokens"
	Repos      Table = "repos"
	Workspaces Table = "workspaces"
	Tickets    Table = "tickets"
	// TicketMoves leads a moved ticket's old (repository id, number) to its
	// new one, so that its old URL keeps leading to it.
	TicketMoves     Table = "ticket_moves"
	Comments        Table = "comments"
	Attachments     Table = "attachments"
	Landing         Table = "landing"
	Pulls           Table = "pulls"
	Reviews         Table = "reviews"
	Threads         Table = "threads"
	Inline          Table = "inline_comments"
	Refs            Table = "ref_snapshots"
	Journal         Table = "ref_journal"
	Idempotency     Table = "idempotency"
	RepairPending   Table = "repair_pending"
	CINarrowings    Table = "ci_narrowings"
	CIVerifications Table = "ci_verifications"
	// CIReleases is repository id → the latest release time its schedule handled.
	CIReleases Table = "ci_releases"
	// CIReleasePoints is (repository id, commit) → the release points its
	// verification printed.
	CIReleasePoints Table = "ci_release_points"
	CIRuns          Table = "ci_runs"
	CIAttempts      Table = "ci_attempts"
	// CITestFailures is (repository id, test name) → bounded recent failures,
	// independent of artifact retention.
	CITestFailures Table = "ci_test_failures"
	// Registered is upstream repository name → what the registered command
	// that maintains it keeps between its runs.
	Registered Table = "registered"
	// Notices is what the owner was told of, newest first.
	Notices Table = "notices"
)

// The derived indexes, rebuilt from the tables above by
// `guildbotics server hub-data reindex`.
const (
	IxMemberTokens Table = "ix_member_tokens"
	IxPaths        Table = "ix_paths"
	IxCards        Table = "ix_cards"
	// IxNoticeKeys is (source's key, notice key): the notices whose source gave
	// a key, newest first.
	IxNoticeKeys Table = "ix_notice_keys"
	// IxNoticesUnsent is the keys of the notices the landing sweep has yet to
	// deliver.
	IxNoticesUnsent  Table = "ix_notices_unsent"
	IxOpenRepairs    Table = "ix_open_repairs"
	IxTicketLabels   Table = "ix_ticket_labels"
	IxTicketMentions Table = "ix_ticket_mentions"
	IxClosedTickets  Table = "ix_closed_tickets"
	// IxTicketRefs is (to repository, to number, `parent` | `blocked_by`,
	// from repository, from number): the tickets that name a ticket as their
	// parent or blocker.
	IxTicketRefs Table = "ix_ticket_refs"
	// IxAttachmentRefs is (repository id, attachment id, ticket number,
	// source): the ticket bodies (source 0) and ticket comments (their seq)
	// that refer to an attachment.
	IxAttachmentRefs  Table = "ix_attachment_refs"
	IxEntries         Table = "ix_entries"
	IxOpenPulls       Table = "ix_open_pulls"
	IxInvolved        Table = "ix_involved"
	IxTicketPulls     Table = "ix_ticket_pulls"
	IxClosedPulls     Table = "ix_closed_pulls"
	IxIdempotencyTime Table = "ix_idempotency_time"
	IxCINarrowing     Table = "ix_ci_narrowing"
	IxCISha           Table = "ix_ci_sha"
	IxCIPending       Table = "ix_ci_pending"
	IxCIActive        Table = "ix_ci_active"
	IxCIWaiting       Table = "ix_ci_waiting"
	IxCITree          Table = "ix_ci_tree"
	// IxCIPull is (repo id, pull number, sha) → run key: the commits a pull
	// request asked CI of, including heads it has since replaced.
	IxCIPull Table = "ix_ci_pull"
	// IxCIInputs is (repo id, job name, input digest, attempt id) → attempt
	// id: actual, successful executions whose files are kept, by the inputs
	// they ran on.
	IxCIInputs Table = "ix_ci_inputs"
	IxCIMemory Table = "ix_ci_memory"
)

// PrimaryTables are the tables of record.
var PrimaryTables = []Table{
	Meta, Counters, Members, Avatars, Tokens, Repos, Workspaces, Tickets, TicketMoves,
	Comments, Attachments, Pulls, Landing, Reviews, Threads, Inline, Refs, Journal,
	Idempotency, CINarrowings, CIVerifications, CIReleases, CIReleasePoints, RepairPending,
	CIRuns, CIAttempts, CITestFailures, Registered, Notices,
}

// IndexTables are the derived indexes.
var IndexTables = []Table{
	IxMemberTokens, IxPaths, IxCards, IxOpenRepairs, IxNoticeKeys, IxNoticesUnsent, IxTicketLabels,
	IxTicketMentions, IxClosedTickets, IxTicketRefs, IxAttachmentRefs, IxEntries, IxOpenPulls,
	IxInvolved, IxTicketPulls, IxClosedPulls, IxIdempotencyTime, IxCINarrowing, IxCISha,
	IxCIPending, IxCIActive, IxCIWaiting, IxCITree, IxCIPull, IxCIInputs, IxCIMemory,
}
