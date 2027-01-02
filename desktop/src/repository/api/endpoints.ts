// Typed calls of the Branvil HTTP API v1 used by the GUI.

import {
  enc,
  repositoryGet as get,
  getAll,
  newIdempotencyKey,
  repositoryRequest as request,
} from "../../api/client";
import type { RunnerSelection } from "./types";
import type {
  JobSummary,
  SpaceRow,
  Releases,
  Promotion,
  VerificationCommit,
  AccountCredential,
  Activity,
  Attachment,
  Card,
  Checks,
  CiLimits,
  CiSettings,
  RunnerCapacity,
  Comment,
  Commit,
  CommitChecks,
  CreateLane,
  Diagnostics,
  FileChange,
  IssuedToken,
  Job,
  JobAttempt,
  JobLog,
  Lane,
  ListedPull,
  Member,
  Page,
  PullCommit,
  MergeMethod,
  Notice,
  OwnerPulls,
  PullRequest,
  PublishPreview,
  PublicPullText,
  PullSummary,
  Reaction,
  Repository,
  Review,
  Session,
  TestFailure,
  Thread,
  Ticket,
  TicketLink,
  TokenInfo,
  UnseenNotices,
  Verdict,
  Webhook,
  Workspace,
} from "./types";

const create = <T>(path: string, body: unknown) =>
  request<T>("POST", path, { body, idempotencyKey: newIdempotencyKey() });

/** Read-only resolution; no idempotency record should cache target states. */
export const markdown = (repo: string, source: string, signal?: AbortSignal) =>
  request<{ markdown: string }>("POST", `/repos/${enc(repo)}/markdown`, {
    body: { source },
    signal,
  });

// Session -------------------------------------------------------------------

export const session = {
  get: () => get<Session>("/session"),
};

// Members (owner) -----------------------------------------------------------

export const members = {
  list: () => getAll<Member>("/members"),
  update: (name: string, body: { display_name: string }) =>
    request<Member>("PATCH", `/members/${enc(name)}`, { body }),
  setReviewer: (name: string, reviewer: string, on: boolean) =>
    request<Member>(on ? "PUT" : "DELETE", `/members/${enc(name)}/reviewers/${enc(reviewer)}`),
  tokens: (name: string) => getAll<TokenInfo>(`/members/${enc(name)}/tokens`),
  issueToken: (name: string, label: string) =>
    create<IssuedToken>(`/members/${enc(name)}/tokens`, { label }),
  revokeToken: (name: string, id: string) =>
    request<void>("DELETE", `/members/${enc(name)}/tokens/${enc(id)}`),
  /** Sets a member's account on an upstream host; the host checks the token first. */
  setAccount: (name: string, provider: string, credential: AccountCredential) =>
    request<Member>("PUT", `/members/${enc(name)}/accounts/${enc(provider)}`, { body: credential }),
  deleteAccount: (name: string, provider: string) =>
    request<Member>("DELETE", `/members/${enc(name)}/accounts/${enc(provider)}`),
};

// Repositories ---------------------------------------------------------------

export interface RepoPatch {
  revision: number;
  default_branch?: string;
  required_approvals?: number;
  publish_previews?: boolean;
  preview_app?: { app_id: string; installation_id: string; private_key: string };
  release_plan?: { schedule: string[]; time_zone: string };
  auto_land?: boolean;
  hold_while_failing?: boolean;
  review_rounds?: number;
  ci_network?: boolean;
  responder?: string | null;
  protected_branches?: string[];
  labels?: string[];
  archived?: boolean;
}

export const repos = {
  list: () => getAll<Repository>("/repos"),
  get: (repo: string) => get<Repository>(`/repos/${enc(repo)}`),
  create: (body: { path: string; default_branch: string; labels: string[] }) =>
    create<Repository>("/repos", body),
  update: (repo: string, body: RepoPatch) =>
    request<Repository>("PATCH", `/repos/${enc(repo)}`, { body }),
  pulls: (
    repo: string,
    state: "open" | "closed" | "all",
    cursor?: string | null,
    postMerge?: "active",
  ) =>
    get<Page<ListedPull>>(`/repos/${enc(repo)}/pulls`, {
      state,
      sort: "readiness",
      post_merge: postMerge,
      cursor,
      limit: 30,
    }),

  commit: (repo: string, sha: string) => get<Commit>(`/repos/${enc(repo)}/commits/${enc(sha)}`),
  verificationCommits: (repo: string, range: string, cursor?: string | null) =>
    get<Page<VerificationCommit>>(`/repos/${enc(repo)}/verification/commits`, {
      range,
      cursor,
      limit: 30,
    }),
  releases: (repo: string) => get<Releases>(`/repos/${enc(repo)}/releases`),
  promotion: (repo: string, promote: string) =>
    request<{ promotion: Promotion }>("POST", `/repos/${enc(repo)}/releases`, {
      body: { promote },
    }),
  promote: (repo: string, promote: string, confirm: string) =>
    request<Releases>("POST", `/repos/${enc(repo)}/releases`, { body: { promote, confirm } }),
  retryPreview: (repo: string, tag: string) =>
    request<Releases>("POST", `/repos/${enc(repo)}/releases`, { body: { retry: tag } }),
  /** `name` follows the release tag prefix; absent takes the default name. */
  release: (repo: string, sha: string, name?: string) =>
    request<Releases>("POST", `/repos/${enc(repo)}/releases`, { body: { sha, name } }),
  reserveRelease: (
    repo: string,
    body: { sha: string; reserve: boolean; include_later?: boolean },
  ) => request<Releases>("POST", `/repos/${enc(repo)}/releases`, { body }),
  commitChecks: (repo: string, sha: string) =>
    get<CommitChecks>(`/repos/${enc(repo)}/commits/${enc(sha)}/checks`),
  /** `reader`: a member names it, `null` picks again, absent keeps it. */
  setUpstream: (
    repo: string,
    body: { provider: string; repository: string; reader?: string | null; revision: number },
  ) => request<Repository>("PUT", `/repos/${enc(repo)}/upstream`, { body }),
  deleteUpstream: (repo: string, revision: number) =>
    request<Repository>("DELETE", `/repos/${enc(repo)}/upstream`, { query: { revision } }),
  /** Polls the upstream now and answers with what it found. */
  refreshUpstream: (repo: string) =>
    request<Repository>("POST", `/repos/${enc(repo)}/upstream/refresh`),
};

// Tickets (under their repository) -------------------------------------------

export interface TicketPatch {
  title?: string;
  body?: string;
  define_labels?: string[];
  add_labels?: string[];
  remove_labels?: string[];
  interactive?: boolean;
  state?: "open" | "closed";
  state_reason?: "completed" | "not_planned" | null;
  upstream_issue?: string | null;
  /** Ticket URLs: the parent (null for none), tickets it is blocked by. */
  parent?: string | null;
  add_blocked_by?: string[];
  remove_blocked_by?: string[];
  revision?: number;
}

const ticketPath = (repo: string, key: string) => `/repos/${enc(repo)}/tickets/${enc(key)}`;

export const tickets = {
  /** The ticket goes first in its lane on the workspace board. */
  create: (
    repo: string,
    body: {
      title: string;
      body: string;
      labels: string[];
      define_labels?: string[];
      lane?: CreateLane;
    },
  ) => create<Ticket>(`/repos/${enc(repo)}/tickets`, body),
  get: (repo: string, key: string) => get<Ticket>(ticketPath(repo, key)),
  delete: (repo: string, key: string) => request<void>("DELETE", ticketPath(repo, key)),
  update: (repo: string, key: string, body: TicketPatch) =>
    request<{ ticket: Ticket }>("PATCH", ticketPath(repo, key), { body }),
  comments: (repo: string, key: string) => getAll<Comment>(`${ticketPath(repo, key)}/comments`),
  addComment: (repo: string, key: string, body: string) =>
    create<Comment>(`${ticketPath(repo, key)}/comments`, { body }),
  editComment: (repo: string, key: string, id: string, body: string) =>
    request<Comment>("PATCH", `${ticketPath(repo, key)}/comments/${enc(id)}`, { body: { body } }),
  deleteComment: (repo: string, key: string, id: string) =>
    request<void>("DELETE", `${ticketPath(repo, key)}/comments/${enc(id)}`),
  react: (repo: string, key: string, targetId: string, reaction: Reaction, on: boolean) =>
    request<unknown>(on ? "POST" : "DELETE", `${ticketPath(repo, key)}/reactions`, {
      body: { target_id: targetId, reaction },
    }),
  pulls: (repo: string, key: string) => getAll<PullSummary>(`${ticketPath(repo, key)}/pulls`),
  /** Uploads a file for a ticket body or comment. */
  attach: (repo: string, file: Blob, name: string) =>
    request<Attachment>("POST", `/repos/${enc(repo)}/attachments`, {
      body: file,
      query: { name },
    }),
  assign: (repo: string, key: string, name: string) =>
    request<Ticket>("PUT", `${ticketPath(repo, key)}/assignee`, { body: { name } }),
  unassign: (repo: string, key: string) =>
    request<Ticket>("DELETE", `${ticketPath(repo, key)}/assignee`),
  /** Moves the ticket to another repository of its workspace, under that repository's next number; its old URL keeps leading to it. */
  move: (repo: string, key: string, body: { repository: string; revision?: number }) =>
    request<{ ticket: Ticket }>("PUT", `${ticketPath(repo, key)}/repository`, { body }),
  /** Moves the ticket to a lane of its workspace's board; `before`/`after` name a card of the lane by its `ticketRef`. */
  place: (repo: string, key: string, body: { lane: Lane; before?: string; after?: string }) =>
    request<unknown>("PUT", `${ticketPath(repo, key)}/board`, { body }),
};

// Workspaces and their boards -------------------------------------------------

export const workspaces = {
  list: () => getAll<Workspace>("/workspaces"),
  get: (workspace: string) => get<Workspace>(`/workspaces/${enc(workspace)}`),
  create: (name: string) => create<Workspace>("/workspaces", { name }),
  /** The board's cards without their comments (the board does not show them); `state` defaults to open. */
  cards: (workspace: string, state: "open" | "all", lane?: Lane) =>
    getAll<Card>(`/workspaces/${enc(workspace)}/board/cards`, { state, lane, comments: "none" }),
  /** Records that the owner has seen the tickets, each named by its `ticketRef`. */
  markSeen: (workspace: string, tickets: string[]) =>
    request<unknown>("PUT", `/workspaces/${enc(workspace)}/board/seen`, { body: { tickets } }),
  ownerPulls: (workspace: string) =>
    get<{ items: OwnerPulls[] }>(`/workspaces/${enc(workspace)}/owner-pulls`),
  /** The notices of the workspace and of the Hub, newest first. */
  notices: (workspace: string, cursor?: string | null) =>
    get<Page<Notice>>(`/workspaces/${enc(workspace)}/notices`, { cursor, limit: 30 }),
  unseenNotices: (workspace: string) =>
    get<UnseenNotices>(`/workspaces/${enc(workspace)}/notices/unseen`),
  /** Records that the owner has seen the notices up to one of them. */
  markNoticesSeen: (workspace: string, through: number) =>
    request<void>("PUT", `/workspaces/${enc(workspace)}/notices/seen`, { body: { through } }),
};

// Pull requests --------------------------------------------------------------

const pullPath = (repo: string, number: number) => `/repos/${enc(repo)}/pulls/${enc(number)}`;

/** The most file entries the review screen loads for one pull request. */
export const MAX_FILES = 300;

export const pulls = {
  get: (repo: string, number: number) => get<PullRequest>(pullPath(repo, number)),
  update: (
    repo: string,
    number: number,
    body: {
      title?: string;
      body?: string;
      draft?: boolean;
      public_text?: PublicPullText;
      tickets?: TicketLink[];
      revision?: number;
    },
  ) => request<PullRequest>("PATCH", pullPath(repo, number), { body }),
  activity: (repo: string, number: number) => get<Activity>(`${pullPath(repo, number)}/activity`),
  threads: (repo: string, number: number) => getAll<Thread>(`${pullPath(repo, number)}/threads`),
  commits: (repo: string, number: number) =>
    getAll<PullCommit>(`${pullPath(repo, number)}/commits`),
  files: (repo: string, number: number) =>
    getAll<FileChange>(`${pullPath(repo, number)}/files`, {}, { maxItems: MAX_FILES }),
  checks: (repo: string, number: number) => get<Checks>(`${pullPath(repo, number)}/checks`),
  comment: (repo: string, number: number, body: string) =>
    create<Comment>(`${pullPath(repo, number)}/comments`, { body }),
  review: (repo: string, number: number, verdict: Verdict, body: string, commit: string) =>
    create<Review>(`${pullPath(repo, number)}/reviews`, { verdict, body, commit }),
  reply: (repo: string, number: number, threadId: string, body: string) =>
    create<Comment>(`${pullPath(repo, number)}/threads/${enc(threadId)}/replies`, { body }),
  resolve: (repo: string, number: number, threadId: string, resolved: boolean) =>
    request<unknown>("PUT", `${pullPath(repo, number)}/threads/${enc(threadId)}/resolved`, {
      body: { resolved },
    }),
  requestReviewer: (repo: string, number: number, name: string) =>
    request<unknown>("PUT", `${pullPath(repo, number)}/reviewers/${enc(name)}`),
  withdrawReviewer: (repo: string, number: number, name: string) =>
    request<unknown>("DELETE", `${pullPath(repo, number)}/reviewers/${enc(name)}`),
  react: (repo: string, number: number, targetId: string, reaction: Reaction, on: boolean) =>
    request<unknown>(on ? "POST" : "DELETE", `${pullPath(repo, number)}/reactions`, {
      body: { target_id: targetId, reaction },
    }),
  merge: (
    repo: string,
    number: number,
    expectedHead: string,
    expectedBase: string,
    method: MergeMethod,
  ) =>
    request<PullRequest>("POST", `${pullPath(repo, number)}/merge`, {
      body: { expected_head: expectedHead, expected_base: expectedBase, method },
    }),
  /** What publishing to the upstream host would post. */
  publishPreview: (repo: string, number: number) =>
    get<PublishPreview>(`${pullPath(repo, number)}/publish`),
  publish: (repo: string, number: number, expectedHead: string, expectedBase: string) =>
    request<PullRequest>("POST", `${pullPath(repo, number)}/publish`, {
      body: { expected_head: expectedHead, expected_base: expectedBase },
    }),
  close: (repo: string, number: number) =>
    request<PullRequest>("POST", `${pullPath(repo, number)}/close`),
  reopen: (repo: string, number: number) =>
    request<PullRequest>("POST", `${pullPath(repo, number)}/reopen`),
};

// CI -------------------------------------------------------------------------

const jobPath = (repo: string, id: string) => `/repos/${enc(repo)}/jobs/${enc(id)}`;

export const jobs = {
  spaces: (repo: string) => get<JobSummary[]>(`/repos/${enc(repo)}/ci-spaces`),
  attemptSpaces: (repo: string, attempt: string) =>
    get<SpaceRow[]>(`/repos/${enc(repo)}/ci-spaces`, { attempt }),
  testFailures: (repo: string, name: string) =>
    get<TestFailure[]>(`/repos/${enc(repo)}/test-failures`, { name }),
  get: (repo: string, id: string) => get<Job>(jobPath(repo, id)),
  attempts: (repo: string, id: string) => get<JobAttempt[]>(`${jobPath(repo, id)}/attempts`),
  log: (repo: string, id: string, tailBytes: number) =>
    get<JobLog>(`${jobPath(repo, id)}/log`, { tail_bytes: tailBytes }),
  retry: (repo: string, id: string, selection: RunnerSelection) =>
    request<Job>("POST", `${jobPath(repo, id)}/retry`, { body: selection }),
  cancel: (repo: string, id: string) => request<unknown>("POST", `${jobPath(repo, id)}/cancel`),
  artifactUrl: (repo: string, sha: string, name: string) =>
    `/api/v1/repos/${enc(repo)}/commits/${enc(sha)}/artifacts/${enc(name)}`,
};

// Administration -------------------------------------------------------------

export const admin = {
  diagnostics: () => get<Diagnostics>("/admin/diagnostics"),
  ci: () => get<CiSettings>("/admin/ci"),
  setRunnerCi: (runner: string, enabled: boolean) =>
    request<CiSettings>("PUT", `/admin/ci/runners/${encodeURIComponent(runner)}/ci`, {
      body: { enabled },
    }),
  runnerCapacity: (
    runner: string,
    limits: { limits: CiLimits; ci_enabled: boolean; member_runs_enabled: boolean },
  ) =>
    request<RunnerCapacity | null>(
      "POST",
      `/admin/ci/runners/${encodeURIComponent(runner)}/capacity`,
      { body: limits },
    ),
  setRunnerLimits: (runner: string, limits: CiLimits) =>
    request<CiSettings>("PUT", `/admin/ci/runners/${encodeURIComponent(runner)}/limits`, {
      body: limits,
    }),
  setRunnerMemberRuns: (runner: string, enabled: boolean) =>
    request<CiSettings>("PUT", `/admin/ci/runners/${encodeURIComponent(runner)}/member-runs`, {
      body: { enabled },
    }),
  /** Starts an image operation (one at a time); the answer's `operation` is running. */
  pullImage: (reference: string) =>
    request<CiSettings>("POST", "/admin/ci/images/pull", { body: { reference } }),
  loadImage: (path: string) =>
    request<CiSettings>("POST", "/admin/ci/images/load", { body: { path } }),
  webhook: () => get<Webhook>("/admin/webhook"),
  setWebhook: (url: string) => request<Webhook>("PUT", "/admin/webhook", { body: { url } }),
  deleteWebhook: () => request<Webhook>("DELETE", "/admin/webhook"),
};
