// Shapes of the Branvil HTTP API v1. Only the fields the GUI
// reads are typed; the service may send more.

export interface Page<T> {
  items: T[];
  next_cursor: string | null;
}

export type MemberKind = "owner" | "agent" | "runner";

/** A member: the owner, an agent, or a runner; its kind decides what it may do. */
export interface Member {
  name: string;
  display_name: string;
  kind: MemberKind;
  /** Accounts on upstream hosts, one per provider (tokens are never returned). */
  accounts: Account[];
  /** The members asked to review every pull request this member opens. */
  reviewers: string[];
  /** Where the member's picture is (the address changes with it); null for none. */
  avatar_url?: string | null;
}

/** A member's account on an upstream host: a token of its own, or an app's identity. */
export interface Account {
  provider: string;
  login: string;
  kind: "token" | "app";
  set_at: string;
}

/** What an account is set with; sent once and never returned. */
export type AccountCredential =
  { token: string } | { app: { app_id: string; installation_id: string; private_key: string } };

/** The upstream hosts this build knows, by provider name. */
export const PROVIDERS = [{ name: "github", label: "GitHub" }] as const;

export interface Session {
  me: Member;
}

export interface TokenInfo {
  id: string;
  label: string;
  created_at: string;
  last_used_at: string | null;
}

export interface IssuedToken {
  token: string;
}

export interface Repository {
  path: string;
  default_branch: string;
  clone_url: string;
  protected_branches: string[];
  /** The approvals a merge or a publish needs; 0 needs none. */
  required_approvals: number;
  /** Its pull requests land by themselves (merged, or published to the upstream) once they can. */
  publish_previews?: boolean;
  preview_registered?: boolean;
  release_plan?: { schedule: string[]; time_zone: string };
  auto_land: boolean;
  hold_while_failing: boolean;
  /** The heads a member reviews before its automatic re-review stops (1–20). */
  review_rounds: number;
  /** Whether its CI jobs may reach public network destinations. */
  ci_network: boolean;
  responder: { member: string; chosen: boolean };
  /** The labels its tickets may carry. */
  labels: string[];
  /** The upstream host it follows and publishes to. */
  upstream: Upstream | null;
  /** Read-only, and out of every choice and roll-up. */
  archived: boolean;
  revision: number;
}

export interface Upstream {
  provider: string;
  /** The provider's name for people ("GitHub"). */
  host: string;
  repository: string;
  url: string;
  /** Whose account reads it; `member` is "" when no member has an account there. */
  reader: { member: string; chosen: boolean };
  following: {
    tip: string | null;
    checked_at: string | null;
    error: string | null;
    stopped: string | null;
  };
}

export interface Commit {
  sha: string;
  message: string;
  author: string;
  author_member?: string | null;
  authored_at: string;
  parents: string[];
}

/** A commit of a pull request (`base..head`); `committed_at` is UTC like the service's own times. */
export interface PullCommit {
  sha: string;
  author: string;
  author_member?: string | null;
  committed_at: string;
  subject: string;
}

export const LANES = ["new", "ready", "in_progress", "done"] as const;
export type Lane = (typeof LANES)[number];
export type CreateLane = Exclude<Lane, "done">;

export type Reaction = "ack" | "agree" | "celebrate" | "support";
export const REACTIONS: Reaction[] = ["ack", "agree", "celebrate", "support"];

export interface ReactionEntry {
  author: string;
  reaction: Reaction;
}

export interface Comment {
  id: string;
  author: string;
  body: string;
  meta: Record<string, unknown> | null;
  created_at: string;
  reactions: ReactionEntry[];
}

/** A file attached to a repository’s tickets. */
export interface Attachment {
  media_type: string;
  url: string;
}

export interface Assignee {
  name: string;
}

export interface Ticket {
  repair: boolean;
  url: string;
  repository: string;
  /** The ticket's number in its repository, as a string ("1"). */
  key: string;
  title: string;
  body: string;
  state: "open" | "closed";
  state_reason: "completed" | "not_planned" | null;
  author: string;
  assignee: Assignee | null;
  labels: string[];
  /** A person works on it interactively: members leave it to them. */
  interactive: boolean;
  /** The nearest ancestor whose own `interactive` is on: it makes this one interactive too. */
  interactive_ancestor: TicketRef | null;
  /** The issue it stands for on its repository's upstream host. */
  upstream_issue: string | null;
  /** The lane on its workspace's board (every ticket is on it). */
  lane: Lane;
  /** The ticket this one is a part of: it completes only once its children are closed. */
  parent: TicketRef | null;
  children: TicketRef[];
  /** The tickets that must be closed before this one is started (moved into in_progress). */
  blocked_by: TicketRef[];
  /** The tickets this one must be closed before. */
  blocks: TicketRef[];
  created_at: string;
  revision: number;
}

/** A ticket another ticket is related to (same workspace). */
export interface TicketRef {
  url: string;
  repository: string;
  key: string;
  title: string;
  state: "open" | "closed";
}

/**
 * How a ticket is named where tickets of several repositories meet
 * (`acme/demo#1`): numbers repeat across repositories. It is also the card
 * name `PUT .../board` takes in `before`/`after`.
 */
export const ticketRef = (t: Pick<Ticket, "repository" | "key">) => `${t.repository}#${t.key}`;

export interface PullSummary {
  url: string;
  label: string;
  title: string;
  state: "open" | "closed";
  merged: boolean;
  closes?: boolean;
}

export interface Card extends Ticket {
  awaiting_start: boolean;
  /** Whether the owner has seen it in the new tickets panel, on any screen. */
  seen: boolean;
  /** Its comments, when it is an open New ticket with any. */
  comment_summary: { count: number; last_at: string } | null;
  pull_requests: PullSummary[];
}

/** A workspace: its repositories are `<name>/<repository>`, and it has one board. */
export interface Workspace {
  name: string;
  /** The lanes of its board. */
  lanes: Lane[];
}

export interface TicketLink {
  url: string;
  closes: boolean;
}

/** A statement on a pull request that waits on its author's answer: the entry the author answers. */
export interface Unanswered {
  kind: "comment" | "review" | "thread";
  id: string;
  author: string;
}

export interface PublicPullText {
  title: string;
  body: string;
}

export interface PullRequest {
  url: string;
  repository: string;
  number: number;
  label: string;
  title: string;
  body: string;
  public_text: PublicPullText | null;
  state: "open" | "closed";
  merged: boolean;
  draft: boolean;
  author: string;
  head: string;
  head_sha: string;
  base: string;
  base_sha: string;
  /** Every member's part in the review, as the server decides it. */
  review_states: ReviewState[];
  /** The statements that wait on the author's answer; none when its author is the owner. */
  unanswered: Unanswered[];
  tickets: TicketLink[];
  diff_error?: "no_merge_base";
  changed_files: number;
  created_at: string;
  updated_at: string;
  /** Set once published to the repository's upstream host. */
  upstream: Published | null;
  landing: Landing | null;
  revision: number;
}

/** The readiness-sorted list carries its server-computed comparison key. */
export type ListedPull = PullRequest & {
  merge_order: [number, number, number];
  post_merge_status?: "pending" | "failing";
};

/** How many pull requests of a repository wait on the owner. */
export interface OwnerPulls {
  repository: string;
  count: number;
}

/** What the owner was told of; the webhook has the same. */
export interface Notice {
  /** Increases with time. */
  id: number;
  /** About the Hub rather than the workspace. */
  hub: boolean;
  /** Empty on a notice kept before kinds were. */
  kind:
    | ""
    | "question"
    | "stopped"
    | "merge_ready"
    | "startable"
    | "verification"
    | "automation"
    | "hub_update";
  title: string;
  /** Empty when it has no one page to open. */
  url: string;
  body: string;
  created_at: string;
}

/** How many notices are newer than the last one seen of the workspace (`seen`) and of the Hub (`hub_seen`). */
export interface UnseenNotices {
  count: number;
  seen: number;
  hub_seen: number;
}

export type LandingNext =
  | "conditions"
  | "publishing"
  | "owner_publish"
  | "host_checks"
  | "owner_merge_host"
  | "following"
  | "owner_fix_following"
  | "host_closed"
  | "owner_fix_auto"
  | "auto_merge"
  | "owner_merge";
export interface LandingCondition {
  held?: { number: number; assignee: string | null } | null;
  code: string;
  message: string;
  jobs: string[];
  files: string[];
  count?: number;
  required?: number;
}
export interface Landing {
  blockers: LandingCondition[];
  /** The conditions every pull is held to that this head meets, under their blocker codes. */
  met: LandingCondition[];
  next: LandingNext;
  host_url: string | null;
  next_detail: string | null;
}

/** A pull request published to the upstream host. */
export interface Published {
  /** Where it was published; it stays there if the repository's upstream changes. */
  provider: string;
  host: string;
  repository: string;
  /** The member whose account posts it there (the author). */
  account: string;
  number: number | null;
  url: string | null;
  /** The host's state; `none` until a pull request is open there. */
  state: "none" | "open" | "closed" | "merged";
  error: string | null;
  /** Why sending the branch stopped; publishing again replaces what the host has. */
  stopped: string | null;
  /** Published by Branvil itself, the repository landing automatically. */
  auto: boolean;
}

/** The webhook told of automatic publishes; its URL is never shown, only its host. */
export interface Webhook {
  set: boolean;
  host: string | null;
  /** Why the last send failed. */
  problem: string | null;
}

/** What publishing would post. */
export interface PublishPreview {
  title: string;
  body: string;
  account: string;
  login: string | null;
}

export type Verdict = "approve" | "request_changes" | "comment";

/** A member's part in a pull request's review: an open request, and their verdict (a comment keeps an earlier one). */
export interface ReviewState {
  member: string;
  requested: boolean;
  verdict: Verdict | null;
  /** That review is on a commit other than the current head. */
  outdated: boolean;
}

export interface Review {
  id: string;
  author: string;
  verdict: Verdict;
  body: string;
  commit: string;
  submitted_at: string;
  reactions: ReactionEntry[];
}

export interface Thread {
  id: string;
  resolved: boolean;
  outdated: boolean;
  path: string;
  line: number;
  side: "LEFT" | "RIGHT";
  comments: Comment[];
}

export interface Activity {
  comments: Comment[];
  reviews: Review[];
}

export interface FileChange {
  path: string;
  previous_path: string | null;
  status: "added" | "removed" | "modified" | "renamed";
  additions: number;
  deletions: number;
  patch: string | null;
  patch_complete: boolean;
}

export type CheckStatus = "queued" | "in_progress" | "completed";
export type CheckConclusion =
  "success" | "failure" | "cancelled" | "timed_out" | "skipped" | "startup_failure" | null;

export interface ReusedFrom {
  attempt_id: string;
  sha: string;
  /** `tree`: the source's commit has the same tree; `paths`: only the job's `paths` have the same contents. */
  basis: "tree" | "paths";
}

export interface PathSkip {
  reason: "paths" | "post_merge";
  paths: string[];
  bases: { pull: number; base: string; base_sha: string; merge_base: string | null }[];
}

export interface RunnerRecovery {
  failed_attempt: string;
  failed_runner: string;
  successful_runner: string;
}

export interface RunnerSelection {
  runner?: string;
  exclude_runners?: string[];
}

interface RetryDecision {
  source_attempt: string;
  requested_by: string | null;
  selection: RunnerSelection;
  failed_runner: string | null;
}

export interface ResourceShortfall {
  cpu_shortfall: number;
  memory_shortfall_mib: number;
  commit_shortfall_mib?: number;
}

type RetryWait =
  | { reason: "offline" | "unavailable" | "busy" | "waiting" }
  | ({ reason: "resources" } & ResourceShortfall)
  | { reason: "prefer_other"; until: string };

/** A sentence on why no runner could start a job or what follows, and what it names. */
export interface CINotice {
  key:
    | "runners_silent"
    | "runners_never_seen"
    | "image_unavailable"
    | "claimed_image_missing"
    | "runner_image_missing"
    | "runner_ci_off"
    | "runner_unavailable"
    | "runner_diagnostic"
    | "register_linux_image"
    | "register_windows_image"
    | "register_macos_image"
    | "check_windows_network"
    | "retry_job"
    | "automatic_retry_queued"
    | "queued_again"
    | "probe_follows"
    | "historical";
  params: Record<string, string>;
}

export interface Check {
  runner_recovery?: RunnerRecovery | null;
  path_skip?: PathSkip | null;
  name: string;
  status: CheckStatus;
  conclusion: CheckConclusion;
  attempt_id?: string;
  attempt?: number;
  runner: string | null;
  details_url?: string;
  details?: string;
  ci_disabled_runners?: string[];
  notices?: CINotice[];
  awaited_runners?: string[];
  reused_from?: ReusedFrom;
  started_at?: string;
  finished_at?: string;
  /** For a running check, the median duration of up to 20 recent successful runs. */
  expected_secs?: number;
}

/** The checks of one commit. */
export interface CheckSet {
  checks: Check[];
  checks_expected: boolean;
}

/** How a merge lands the head: as it is (fast-forward, or a merge commit), or as one new commit. */
export type MergeMethod = "merge" | "squash";

export interface MergeChecks {
  source: "merge" | "publication" | "upstream_merge";
  required_checks: "passed" | "running" | "failed";
  head_sha: string;
  checks: Pick<Check, "name" | "status" | "conclusion" | "attempt_id" | "attempt" | "path_skip">[];
}

export type PostMergeStatus = "pending" | "failing" | "passing";

export interface PostMergeChecks extends CheckSet {
  verification?: CommitVerification;
  status: PostMergeStatus | null;
  sha: string;
  branch: string;
  pulls: number[];
}

export interface Checks extends CheckSet {
  conflicts: string[] | null;
  head_sha: string;
  base_sha: string;
  /** null when a branch is gone. */
  behind_by: number | null;
  base_failure: {
    branch: string;
    sha: string;
    failed_jobs: { name: string; attempt_id: string | null }[];
    repair: { number: number } | null;
  } | null;
  /** What the pull request's base requires of this head. */
  required_names: string[];
  merge_checks?: MergeChecks | null;
  post_merge_checks?: PostMergeChecks | null;
}

export interface CommitChecks extends CheckSet {
  sha: string;
  verification?: CommitVerification;
}

export type TestFailure = {
  attempt_id: string;
  job: string;
  runner: string;
  sha: string;
  finished_at: string;
  url: string;
};

export interface RunnerMachineSnapshot {
  logical_cpus: number;
  total_memory_mib: number;
  available_memory_mib: number;
  commit_available_mib: number | null;
}

interface RunnerClaim {
  machine: RunnerMachineSnapshot | null;
  memory_samples: number | null;
  budget: {
    memory_reserve_mib: number;
    remaining_cpus: number;
    remaining_memory_mib: number;
    remaining_commit_mib: number | null;
  } | null;
}

interface PhaseResources {
  disk_write_bytes: number | null;
  cpu_time_ms: number | null;
  host_cpu_average_bps: number | null;
  host_cpu_peak_bps: number | null;
}

export interface Job {
  peak_memory_mib?: number | null;
  resources?: {
    restore: PhaseResources;
    commands: PhaseResources;
    save: PhaseResources;
    guest_peak_memory_mib: number | null;
  } | null;
  path_skip?: PathSkip | null;
  retry_supported: boolean;
  retry_runners?: string[];
  runner_deferrals?: Record<
    string,
    ResourceShortfall & { at: string; machine: RunnerMachineSnapshot | null }
  >;
  runner_claim?: RunnerClaim | null;
  allocation?: { cpus: number; vm_memory_mib: number; reserved_memory_mib: number } | null;
  retry_decision?: RetryDecision | null;
  retry_wait?: RetryWait | null;
  runner_recovery?: RunnerRecovery | null;
  id: string;
  job: string;
  attempt: number;
  runner: string | null;
  sha: string;
  status: CheckStatus;
  conclusion: CheckConclusion;
  started_at: string | null;
  finished_at: string | null;
  details: string | null;
  ci_disabled_runners?: string[];
  notices?: CINotice[];
  awaited_runners?: string[];
  artifact_names: string[];
  reused_from: ReusedFrom | null;
}

/** One attempt in the list of every attempt of a commit's job. */
export type JobAttempt = Pick<
  Job,
  "id" | "attempt" | "runner" | "status" | "conclusion" | "started_at" | "finished_at"
>;

export interface JobLog {
  log: string;
  log_bytes: number;
  truncated: boolean;
}

type RunnerVersionMismatch = { name: string; version: string };

/** What `/admin/diagnostics` says that the warnings use; the rest is for people reading the API. */
export interface Diagnostics {
  runner?: {
    runners?: CiRunner[];
    state: "ready" | "no_runner" | "executor_unavailable" | "stopping" | string;
    detail: string;
    version_mismatch?: RunnerVersionMismatch | null;
  };
  upstream?: { problems?: { repository: string; problem: string }[] };
}

/** The CI runner, its executor, job limits, and image cache, as `/admin/ci` shows them to the owner. */
export interface CiSettings {
  runner: {
    state: "ready" | "no_runner" | "executor_unavailable" | "stopping" | "disabled";
    absent_secs: number;
    stopping_until: string | null;
    version_mismatch?: RunnerVersionMismatch | null;
    runners: CiRunner[];
  };
  executor: {
    /** The msb in use, or null when none is usable (`problem` says why). */
    msb: string | null;
    problem: string | null;
    /** The image cache. */
    home: string;
  };
  images: {
    /** Why the cache could not be read, or null. */
    error: string | null;
    cached: CachedImage[];
    /** The images pipelines name that the cache cannot run; empty when none is missing. */
    missing: MissingImage[];
  };
  operation: ImageOperation | null;
}

export interface DiskSample {
  total: number;
  used: number;
  available: number;
  measured_at: string;
}

export interface CiRunner {
  disk_paused?: boolean;
  disk_wait?: string[];
  name: string;
  ci_state: "enabled" | "draining" | "disabled";
  member_runs_enabled: boolean;
  member_run_preparation:
    | { state: "preparing" | "ready" }
    | {
        state: "failed";
        reason:
          | "check"
          | "runtime"
          | "package"
          | "image_missing"
          | "image_mismatch"
          | "image_architecture"
          | "snapshot";
      }
    | null;
  connection: "online" | "offline" | "never_seen";
  last_seen_at: string | null;
  /** The attempts the runner holds. */
  running: { repo: string; id: string; job: string; sha: string }[];
  version: string | null;
  version_matches: boolean | null;
  max_jobs: number | null;
  executor: string | null;
  executor_state: "ready" | "unavailable" | null;
  executor_detail: string | null;
  architecture: string | null;
  machine: {
    disk?: DiskSample;
    logical_cpus: number;
    total_memory_mib: number;
    available_memory_mib: number;
  } | null;
  resource_wait: ({ attempt_id: string; repo: string; job: string } & ResourceShortfall) | null;
  missing_images: string[] | null;
  limits: CiLimits;
  limits_source: "default" | "runner";
}

interface CapacityShortfall {
  resource: "cpu" | "memory";
  estimate: number;
  limit: number;
  other_count: number;
}
interface Recommendation {
  job_shortfalls?: CapacityShortfall[];
  run_shortfalls?: CapacityShortfall[];
  max_jobs: number;
  max_member_runs: number;
  cpu_limit: number;
  memory_limit_mib: number;
}
interface EstimateSource {
  cpu_fallback: boolean;
  memory_fallback: boolean;
}
export interface RunnerCapacity {
  full: Recommendation;
  spare: Recommendation;
  ci: EstimateSource;
  members: EstimateSource;
  allocated_cpus: number;
  estimated_cpus: number;
  estimated_memory_mib: number;
}

export interface CiLimits {
  max_cpus: number;
  max_memory_mib: number;
  work_quota_mib: number;
  max_timeout_secs: number;
  cache_max_mib: number;
  max_jobs: number;
  memory_reserve_percent: number;
  max_member_runs: number;
  member_cpus: number;
  member_memory_mib: number;
}

export interface CachedImage {
  /** The tag: what to write as `image` in `.guildbotics-ci.toml`. */
  reference: string;
  /** The configuration digest: which version of the tag the cache holds. */
  digest: string;
  size_bytes: number;
  created_at: string;
  /** The repositories whose default-branch pipeline names this image; empty when none does. */
  used_by: ImageUse[];
}

/** A repository whose default-branch pipeline names an image, and the jobs that do. */
export interface ImageUse {
  repository: string;
  jobs: string[];
}

/** An image pipelines name that the cache does not hold. */
export interface MissingImage {
  image: string;
  repositories: ImageUse[];
}

export interface ImageOperation {
  /** The reference pulled or the path loaded. */
  target: string;
  state: "running" | "succeeded" | "failed";
  detail: string | null;
  finished_at: string | null;
  /** The images the operation brought, also those already in the cache. */
  loaded: { reference: string }[];
}

export type ChangeKind =
  | "workspace.changed"
  | "command"
  | "hub_status_changed"
  | "verification"
  | "release"
  | "ticket"
  | "pull"
  | "board"
  | "check"
  | "upstream"
  | "repo"
  | "notice";

export interface ChangeEvent {
  kind: ChangeKind;
  path?: string;
  id?: string;
}

/** A release point a verification job of the commit printed. */
export interface ReleaseNote {
  job: string;
  attempt_id: string;
  message: string;
}
export interface ReleasePoint {
  sha: string;
  notes: ReleaseNote[];
}
export interface Publication {
  status: "running" | "published" | "waiting" | "stopped";
  stage: "tag" | "assets" | "publish";
  reason?: "conflict" | "permission" | "network" | "manifest";
  next_at?: string;
  url?: string;
}
export interface Promotion {
  name: string;
  previous: string;
  changes: string[];
  manual: { manual_update_version: number; instructions: string }[];
  reason?:
    "unavailable" | "required" | "manifest" | "files" | "conversion" | "permission" | "network";
  required?: string;
}
export interface Release {
  has_other_commits?: boolean;
  running?: boolean;
  promotable?: boolean;
  publication?: Publication;
  name: string;
  sha: string;
  title: string;
  author: string;
  author_member?: string | null;
  authored_at: string;
}
export interface Releases {
  pending_stable?: string;
  publish_previews?: boolean;
  tag_prefix: string;
  /** `HH:MM` every day, `*:MM` every hour. */
  schedule: string[];
  time_zone: string;
  next_at: string | null;
  problem: string | null;
  next_name: string;
  /** Unreleased release points, newest first. */
  points: ReleasePoint[];
  /** Commits waiting for their reserved release, newest first. */
  reserved: {
    sha: string;
    mark: VerificationMark | "waiting";
    include_later?: boolean;
    target_sha?: string;
  }[];
  releases: Release[];
}
export type VerificationMark = "verified" | "verifying" | "failed";

export interface CommitVerification {
  mark: VerificationMark | "waiting" | null;
  covered_by?: { sha: string; mark: VerificationMark };
}

export interface VerificationCommit extends CommitVerification {
  sha: string;
  title: string;
  author: string;
  author_member?: string | null;
  authored_at: string;
}

export type SpaceLevel = "normal" | "caution" | "warning";
export interface SpacePoint {
  id: string;
  at: string;
  runner: string | null;
  peak: number;
  limit: number;
  percent: number;
  level: SpaceLevel;
}
export interface SpaceRow {
  job: string;
  area: string;
  state: SpaceLevel;
  latest: SpacePoint;
  previous: SpacePoint | null;
  alert: SpacePoint | null;
}
export interface JobPeak {
  id: string;
  value: number;
  peak: number;
  limit: number;
}
export interface JobSummary {
  job: string;
  since: string;
  runs: number;
  failed: number;
  startup: number;
  timeout: number;
  recent: { id: string; at: string; kind: "failure" | "startup_failure" | "timed_out" }[];
  median: number | null;
  longest: JobPeak | null;
  memory: JobPeak | null;
  space: JobPeak | null;
  areas: SpaceRow[];
  times: (number | null)[];
  failure_rates: (number | null)[];
  previous_rate: number | null;
  recent_rate: number | null;
  memories: (number | null)[];
  spaces: (number | null)[];
}
