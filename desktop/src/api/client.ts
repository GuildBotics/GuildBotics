import type { Page } from "../repository/api/types";

// Every request goes to the server that served this page, under `/-/guildbotics/api`. The
// HttpOnly session cookie authenticates it; the session's CSRF value is kept
// only in this module's memory (never in storage) and goes with every write.

export function workspaceFromPath(path: string): string | undefined {
  const [, encoded] = /^\/workspaces\/([^/]+)/.exec(path) ?? [];
  if (!encoded) return undefined;
  try {
    const name = decodeURIComponent(encoded);
    return /^[A-Za-z0-9_.-]+$/.test(name) ? name : undefined;
  } catch {
    return undefined;
  }
}

const API_PREFIX = "/-/guildbotics/api";

const REPOSITORY_PREFIX = "/api/v1";
let csrf: string | null = null;

export function setCsrfToken(value: string | null): void {
  csrf = value;
}

export function getCsrfToken(): string | null {
  return csrf;
}

let apiLanguage = "en";

/** Why the screens can no longer talk to the server. */
export type ConnectionLoss = "signed_out" | "unreachable";

const lossListeners = new Set<(loss: ConnectionLoss) => void>();

/**
 * Name the display language on every request, so error sentences come back
 * in the language the screen is in. Kept in step by i18n's language events.
 */
export function setApiLanguage(language: string) {
  apiLanguage = language;
}

/** Be told when a request finds the session gone or the server unreachable. */
export function onConnectionLost(listener: (loss: ConnectionLoss) => void): () => void {
  lossListeners.add(listener);
  return () => void lossListeners.delete(listener);
}

/** Start this browser's session with an entry link's single-use code. */
export async function enterSession(code: string): Promise<void> {
  setCsrfToken(
    (await request<{ csrf: string }>("/session", { method: "POST", body: { code } })).csrf,
  );
}

/** Take up this browser's session, if it has one. */
export async function resumeSession(): Promise<boolean> {
  try {
    setCsrfToken((await request<{ csrf: string }>("/session")).csrf);
    return true;
  } catch (error) {
    if (error instanceof ApiRequestError && error.code === "unauthorized") {
      return false;
    }
    throw error;
  }
}

/** A local app's request on the consent page, as the server checks it. */
export type AppAuthorizationRequest = {
  runner?: string;
  client: string;
  redirect_uri: string;
  state: string;
  code_challenge: string;
};

/** Allow a local app: the address to send the browser to with its code. */
export async function authorizeApp(body: AppAuthorizationRequest): Promise<{ redirect: string }> {
  return request("/apps/authorizations", { method: "POST", body });
}

export function memberAvatarUrl(personId: string, cacheBust?: number | string): string {
  const query = cacheBust === undefined ? "" : `?${new URLSearchParams({ t: String(cacheBust) })}`;
  return `${API_PREFIX}/config/members/${encodeURIComponent(personId)}/avatar${query}`;
}

export type ConfigStatus = {
  branvil_available?: boolean;
  workspace_problem?: string;
  input_store_problem?: string;
  cwd: string;
  workspace: string | null;
  workspace_name?: string;
  config_dir: string | null;
  project_file: string | null;
  project_file_exists: boolean;
  storage_dir: string | null;
  machine_state_dir?: string | null;
  workspace_state_dir?: string | null;
  workspace_local_dir?: string | null;
};

export type WorkspaceChangeRequest = {
  workspace_dir: string;
};

export type TeamSummary = {
  project: {
    name: string;
    language_code: string;
    language_name: string;
  };
  members: Array<{
    person_id: string;
    name: string;
    person_type?: "human" | "agent" | "";
    is_active: boolean;
    roles: string[];
  }>;
  // Member a command runs as when none is selected: the configured default,
  // else the first active non-human member in person id order. Empty only when
  // no member can execute commands.
  default_person_id: string;
  problem?: string;
};

export type RuntimeMemberRoutine = {
  person_id: string;
  last_routine_at: string;
  next_routine_at: string;
};

export type RuntimeUnitStatus = {
  target: "scheduler" | "events";
  state: "starting" | "running" | "stopping" | "stopped" | "failed";
  running: boolean;
  started_at: string | null;
  stopped_at: string | null;
  error: string | null;
  max_consecutive_errors: number | null;
  routine_interval_minutes: number | null;
  active_member_count: number | null;
  worker_count: number | null;
  scheduled_source_enabled: boolean | null;
  routine_source_enabled: boolean | null;
  event_queue_source_enabled: boolean | null;
  subscription_count: number | null;
  listener_count: number | null;
  cycle_count: number | null;
  cycle_failure_count: number | null;
  events_drained_count: number | null;
  events_auth_failed_count: number | null;
  events_auth_failed_persons: string[];
  events_missing_credential_count: number | null;
  events_missing_credential_persons: string[];
  /** The provider of the listened chat, whose credentials failed. */
  events_chat_provider: string;
  member_routines: RuntimeMemberRoutine[];
};

export type MemberPullRequests = Record<
  string,
  { count: number; limit: number; deferred: boolean } | { error: string }
>;

export type RuntimeActiveWork = {
  id: string;
  source: "manual" | "scheduled" | "routine" | "event_queue";
  person_id: string;
  command: string;
  started_at: string;
};

export type RuntimeStatus = {
  scheduler: RuntimeUnitStatus;
  events: RuntimeUnitStatus;
  active_works?: RuntimeActiveWork[];
  /** Whether stopping the backend now would cut running work off. */
  has_active_work: boolean;
};

export type ChatReceiveResetResponse = {
  members_reset: number;
  channels_reset: number;
};

// How the service runs, saved on the server for every screen and for
// `guildbotics service start`: every start reads it.
export type ServiceSettings = {
  start_with_server: boolean;
  keep_awake: boolean;
  scheduled: boolean;
  routine: boolean;
  event_queue: boolean;
  routine_interval_minutes: number;
  max_consecutive_errors: number;
  max_open_pull_requests: number;
};

export type SchedulerStopRequest = {
  force?: boolean;
};

export type TranscriptSettingsStatus = {
  detail: "standard" | "full";
  retention_days: number;
  sessions_dir: string;
  total_size_bytes: number;
  index_size_bytes: number;
  index_rewrite_threshold_bytes: number;
  memory_size_bytes: number;
  memory_max_size_bytes: number;
};

export type TranscriptSettingsUpdateRequest = {
  detail: "standard" | "full";
  retention_days: number;
};

export type RuntimeDebugStatus = {
  enabled: boolean;
  log_level: string;
  agno_debug: boolean;
};

export type RuntimeDebugUpdateRequest = {
  enabled: boolean;
};

export type VerifyCheck = {
  code: string;
  status: "ok" | "warning" | "error";
  message: string;
  target: string;
  context: Record<string, unknown>;
};

export type VerifyResponse = {
  ok: boolean;
  config: ConfigStatus;
  active_members: string[];
  checks: VerifyCheck[];
  warnings: VerifyCheck[];
  errors: VerifyCheck[];
};

export type DiagnosticCheck = {
  /** A neutral section (config, members, llm, cli_agent, git) or a provider's name. */
  section: string;
  code: string;
  status: "ok" | "warning" | "error";
  message: string;
  target: string;
  person_id: string;
  context: Record<string, unknown>;
};

export type ScenarioDiagnosticsResponse = {
  ok: boolean;
  active_members: string[];
  checks: DiagnosticCheck[];
  warnings: DiagnosticCheck[];
  errors: DiagnosticCheck[];
};

export type SystemAlert = {
  dismissible: boolean;
  id: string;
  code:
    | "credential"
    | "credential_missing"
    | "credential_llm"
    | "credential_jev"
    | "command_failed"
    | "rate_limited"
    | "scheduler_failed"
    | "events_failed"
    | "worker_stopped"
    | "agent_environment_unavailable"
    | "agent_environment_tool_unavailable"
    | "agent_environment_slot_blocked"
    | "agent_environment_image_differs";
  severity: "critical" | "warning";
  opened_at: string;
  updated_at: string;
  occurrence_count: number;
  person_id: string;
  command: string;
  trace_id: string;
  /** The provider a ``credential`` alert is of. */
  provider: string;
  // What the alert is about when the code alone does not say.
  reason?: string;
  // Which setting to open for it, when the code alone does not say.
  setting?: string;
  actions: Array<"diagnostics" | "setup" | "trace" | "service">;
};

export type SystemAlertsResponse = {
  alerts: SystemAlert[];
};

export type CliAgentUsageWindow = {
  window: string;
  used_percent: number;
  resets_at: string;
  window_minutes: number | null;
  // Human-readable qualifier beyond the duration (e.g. a per-model budget's
  // model name).
  label: string;
};

export type CliAgentUsage = {
  agent: string;
  windows: CliAgentUsageWindow[];
  limit_reached: boolean;
  checked_at: string;
};

export type CliAgentUsageCheck = {
  status: "succeeded" | "failed";
  checked_at: string;
  trace_id: string;
};

// One tool's usage: the last successful reading, and the latest completed
// probe. `usage` predates `check` when that probe failed, so it is the
// previous reading rather than a current one. `refreshing` says a newer
// probe is running.
export type CliAgentUsageResponse = {
  agent: string;
  usage: CliAgentUsage | null;
  check: CliAgentUsageCheck | null;
  refreshing: boolean;
};

export type Correlation = {
  trace_id: string | null;
  span_id: string | null;
  parent_id: string | null;
  source: string | null;
  person_id: string;
  command: string;
  workflow: string;
  attributes: Record<string, unknown>;
};

export type CommandRunResponse = {
  trace_id: string;
  output: string;
};

export type CommandInputFileResponse = {
  id: string;
  path: string;
  /** The path as the agent inside the environment names it: what the input field carries. */
  guest_path: string;
};

export type TraceSummary = {
  trace_id: string;
  runner?: string;
  source: string;
  person_id: string;
  command: string;
  workflow: string;
  title: string;
  started_at: string;
  updated_at: string;
  status: string;
  event_count: number;
  log_count: number;
  error_count: number;
  span_count: number;
  attributes: Record<string, unknown>;
};

export type TraceRecord = {
  kind: "event" | "log" | "io" | "memory";
  timestamp: string;
  trace_id: string | null;
  span_id: string | null;
  parent_id: string | null;
  call_id: string | null;
  span: string;
  source: string;
  person_id: string;
  command: string;
  workflow: string;
  type: string;
  level: string;
  message: string;
  attributes: Record<string, unknown>;
  payload: Record<string, unknown>;
  presentation: TracePresentation;
};

export type TracePresentation = {
  label_key: string;
  label_fallback: string;
  message_key: string;
  message: string;
  message_params: Record<string, unknown>;
  tone: string;
  // Resolved effort level of this record, "" when it stated none.
  effort: string;
};

export type TracesResponse = {
  traces: TraceSummary[];
};

export type TraceDetailResponse = {
  trace_id: string;
  summary: TraceSummary | null;
  records: TraceRecord[];
  transcript_available?: boolean;
};

export type ActivityHistoryMember = {
  person_id: string;
  name: string;
  person_type: string;
  roles: string[];
};

export type ActivityHistoryLink = {
  kind: "doc" | "ticket" | "pull_request" | "commit" | "external";
  label: string;
  url: string;
  timestamp?: string;
};

export type ActivityHistorySession = {
  trace_id: string;
  person_id: string;
  source: string;
  command: string;
  workflow: string;
  title: string;
  mode: "interactive" | "workflow";
  status: string;
  runner?: string;
  started_at: string;
  ended_at: string;
  duration_seconds: number;
  links: ActivityHistoryLink[];
  rate_limit?: {
    retry_after_at: string;
    retry_after_text: string;
  } | null;
  /** Whether this device holds the execution's transcript, i.e. a detail view to link to. */
  detail_available: boolean;
};

export type ActivityHistoryEvent = {
  id: string;
  timestamp: string;
  person_id: string;
  type:
    | "pr_create"
    | "pr_merge"
    | "pr_closed"
    | "pr_draft"
    | "push"
    | "issue_create"
    | "issue_resolve"
    | "external";
  title: string;
  detail: string;
  url: string;
  links: ActivityHistoryLink[];
};

export type ActivityHistoryResponse = {
  start: string;
  end: string;
  members: ActivityHistoryMember[];
  sessions: ActivityHistorySession[];
  events: ActivityHistoryEvent[];
  unsupported_event_sources: string[];
};

export type MemoryEvent = {
  timestamp: string;
  action: string;
  person_id: string;
  scope: string;
  doc_id: string;
  path: string;
  title: string;
  summary: string;
  kind: string;
  trace_id: string | null;
  run_id: string;
  task_run_id: string;
  source: Array<Record<string, unknown>>;
  changed_fields: string[];
  query_keywords: string[];
  result_count: number | null;
  duration_ms: number | null;
  body_preview: string;
};

export type MemoryEventsResponse = {
  event_count: number;
  events: MemoryEvent[];
};

export type CommandArgumentOption = {
  name: string;
  kind: "positional" | "keyword";
  required: boolean;
  default: string;
};

export type CommandRequirement = {
  kind:
    | "environment"
    | "cli_agent"
    | "llm"
    | "code_hosting_service"
    | "ticket_service"
    | "chat_service";
  satisfied: boolean;
  message: string;
};

export type CommandInputs = {
  defined_args: "auto" | "hidden";
  extra_args: "hidden" | "optional";
  message: "hidden" | "optional" | "required";
};

export type CommandOption = {
  command: string;
  label: string;
  description: string;
  category: "workflow" | "function" | "example" | "custom";
  source: "workspace" | "template";
  path: string;
  arguments: CommandArgumentOption[];
  inputs: CommandInputs;
  requirements: CommandRequirement[];
  // False when a routine candidate still needs caller-supplied input and so
  // cannot run on a schedule. Absent on the general /commands/options listing.
  routine_eligible?: boolean;
};

export type CommandOptionsResponse = {
  options: CommandOption[];
};

export type CommandFileFormat = "markdown" | "python" | "shell" | "yaml";

export type CommandFileSummary = {
  id: string;
  command: string;
  label: string;
  description: string;
  relative_path: string;
  format: CommandFileFormat;
};

export type CommandFileDetail = CommandFileSummary & {
  content: string;
  revision: string;
  arguments: CommandArgumentOption[];
  inputs: CommandInputs;
};

export type CommandFilesResponse = {
  files: CommandFileSummary[];
};

export type AssistantTurnRequest = {
  conversation_id: string;
  message: string;
  person?: string;
};

export type AssistantTurnResponse = {
  trace_id: string;
  message: string;
};

export type CommandAuthoringResponse = AssistantTurnResponse & {
  action: "answer" | "propose_changes";
  changes: CommandAuthoringChange[];
};

export type CommandAuthoringChange = {
  operation: "create" | "update";
  command: string;
  format: CommandFileFormat;
  relative_path: string;
  content: string;
  file_id: string;
  expected_revision: string;
};

export type CommandAuthoringRequest = AssistantTurnRequest & {
  mode: "create" | "edit";
  command?: string;
  format?: CommandFileFormat;
  content?: string;
  file_id?: string;
  revision?: string;
};

export type CommandAuthoringApplyResponse = {
  files: CommandFileDetail[];
};

export type TroubleshootingFocus = {
  view: "trace" | "global" | "memory";
  trace_id?: string;
  source?: string;
  person_id?: string;
  query?: string;
  /** Set when the user asked about one specific record of the execution. */
  span_id?: string;
  call_id?: string;
  record_timestamp?: string;
  record_type?: string;
  record_message?: string;
};

export type TroubleshootingRequest = AssistantTurnRequest & {
  focus?: TroubleshootingFocus;
};

export type TroubleshootingResponse = AssistantTurnResponse & {
  trace_ids: string[];
};

export type CommandFileBlockingCode =
  | "command_file_changed"
  | "command_file_invalid_source"
  | "command_file_shadowed"
  | "command_requirement_missing"
  | "person_not_found";

export type CommandFileExecutionStatus = {
  matches_selected_file: boolean;
  requirements: CommandRequirement[];
  blocking_code: CommandFileBlockingCode | null;
  blocking_context: Record<string, string>;
};

/** A kind of service a project uses, each served by a provider. */
export type ServiceKind = "code_hosting_service" | "ticket_service" | "chat_service";

export const SERVICE_KINDS: ServiceKind[] = [
  "code_hosting_service",
  "ticket_service",
  "chat_service",
];

/** A kind as `project.services` holds it: the provider's name and its own items. */
export type ServiceSelection = { name: string } & Record<string, unknown>;

export type ProjectServices = Partial<Record<ServiceKind, ServiceSelection>>;

/** A provider the setup screens offer. */
export type ProviderOption = {
  name: string;
  title: string;
  kinds: ServiceKind[];
  /** Whether a member's avatar can be imported from it. */
  avatar: boolean;
};

export type ProjectSetupRequest = {
  config_dir: string;
  language: "en" | "ja";
  description?: string;
  llm_api_type: string;
  cli_agent: string;
  provider_api_keys?: Record<string, string>;
  services: ProjectServices;
};

export type ProjectConfig = {
  config_dir: string;
  /** Config-relative path -> revision, sent back with the save. */
  revisions: ConfigRevisions;
  language: "en" | "ja";
  description: string;
  llm_api_type: string;
  cli_agent: string;
  services: ProjectServices;
  provider_api_keys: Record<string, boolean>;
};

export type ProjectConfigUpdateRequest = ProjectSetupRequest & {
  expected_revisions?: ConfigRevisions;
};

export type MemberPersonType = "human" | "agent";
export type ChatParticipationPolicy = "strict" | "social" | "muted";

type MemberWriteRequestBase = {
  config_dir: string;
  person_type: MemberPersonType;
  person_id: string;
  person_name: string;
  is_active: boolean;
  git_email: string;
  roles?: string[];
  speaking_style?: string;
  relationships?: string;
  character?: Record<string, unknown>;
  /** The member's account with each provider, by the provider's name. */
  accounts?: Record<string, Record<string, unknown>>;
  chat_channels?: string[];
  chat_channel_participation?: Record<string, ChatParticipationPolicy>;
  routine_commands?: string[];
  task_schedules?: MemberTaskSchedule[];
};

export type MemberSetupRequest = MemberWriteRequestBase & {
  /** The revisions of the member's identity and of the workspace's file of it
   * the form was composed against; a file left out must not exist yet. */
  expected_revisions?: ConfigRevisions;
};

export type MemberConfig = {
  /** The workspace config the member was read in, which its save names. */
  config_dir: string;
  revisions: ConfigRevisions;
  person_id: string;
  person_name: string;
  person_type: MemberPersonType | "";
  is_active: boolean;
  git_email: string;
  roles: string[];
  speaking_style: string;
  relationships: string;
  character: Record<string, unknown>;
  /** The member's stored account with each provider, as its setup shows it. */
  accounts: Record<string, Record<string, unknown>>;
  chat_channels: string[];
  chat_channel_participation: Record<string, ChatParticipationPolicy>;
  routine_commands: string[];
  task_schedules: MemberTaskSchedule[];
  avatar_timestamp?: number;
  /** Whether this workspace has the member yet: false for an identity read so
   * that it can be added here. */
  participating: boolean;
};

/** A member's identity, whichever workspaces it works in. */
export type IdentitySummary = {
  person_id: string;
  name: string;
  person_type: MemberPersonType | "";
  /** Whether the selected workspace has the member. */
  participating: boolean;
};

export type MemberTaskSchedule = {
  command: string;
  schedules: string[];
};

export type MemberConfigUpdateRequest = MemberSetupRequest;

export type RoutineCommandOptionsResponse = {
  options: CommandOption[];
  // Command to seed / pre-select for a new member. Empty when no candidate.
  default_command?: string;
};

export type RoleOption = {
  role_id: string;
  summary: string;
  description: string;
};

export type RoleOptionsResponse = {
  roles: RoleOption[];
};

// Effort level -> provider-specific settings. Values are provider-shaped
// (string, number, or nested object), so they are kept as-is rather than
// flattened to strings.
export type EffortOverlay = Record<string, Record<string, unknown>>;

// One editable setting a provider accepts inside an effort level. The editor
// renders a control from `type` alone and holds no provider vocabulary itself.
export type EffortFieldSpec = {
  key: string;
  type: "enum" | "integer" | "boolean" | "string" | "model_id";
  values: string[];
  minimum: number | null;
  maximum: number | null;
};

export type ModelDefinition = {
  path: string;
  provider: string;
  model_class: string;
  // Settings that always apply, whatever effort was asked for. `id` names the
  // model, so it is one of these rather than a field of its own.
  parameters: Record<string, unknown>;
  effort: EffortOverlay;
  // What applies while `effort` is empty; shown read-only, never written back.
  // Server-supplied display metadata, absent on a slot built client-side.
  inherited_effort?: EffortOverlay;
  effort_fields?: EffortFieldSpec[];
};

export type CliAgentDefinition = {
  path: string;
  name: string;
  // Settings that always apply, whatever effort was asked for.
  parameters?: Record<string, unknown>;
  effort: EffortOverlay;
  inherited_effort?: EffortOverlay;
  effort_fields?: EffortFieldSpec[];
  // False when the tool's protocol has nowhere to put these settings, so the
  // editor explains rather than collecting configuration that would be dropped.
  effort_supported?: boolean;
};

export type NetworkMode = "deny" | "allowlist" | "unrestricted";

// One rule for the commands a tool runs and its own web tools alike.
export type NetworkPolicy = {
  mode: NetworkMode;
  allowed_domains: string[];
  allow_local_network: boolean;
};

export type GrantAccess = "read" | "read_write";

// A directory below the home directory the workspace's agents use for their
// work; shared, resolved on every device the same way.
export type DocumentGrant = {
  path: string;
  access: GrantAccess;
};

// The workspace-shared part of what agents may reach.
export type SharedGrants = {
  documents: DocumentGrant[];
};

// A path this device alone grants; may be absolute, never in the workspace config.
export type LocalPathGrant = {
  path: string;
  access: GrantAccess;
};

export type LocalGrants = {
  paths: LocalPathGrant[];
  // Corners of what is open that this device closes.
  deny: string[];
};

export type GrantScope = "document" | "local" | "deny";

// What a grant the user is about to add would mean on this device.
export type GrantEvaluation = {
  scope: GrantScope;
  path: string;
  access: string;
  valid: boolean;
  reason: string;
  present: boolean;
};

// A document or local path grant as it resolves on this device. `path` is for
// display; `grant` is the entry as the grant file spells it, which is what the
// editor's own list holds.
export type EnvironmentGrantStatus = {
  path: string;
  grant: string;
  access: string;
  present: boolean;
  // Granted by GuildBotics itself (the exchange directory): shown, not editable.
  builtin: boolean;
};

export type EnvironmentDenyStatus = {
  path: string;
  builtin: boolean;
};

export type EnvironmentAccessStatus = {
  documents: EnvironmentGrantStatus[];
  paths: EnvironmentGrantStatus[];
  denied: EnvironmentDenyStatus[];
  problem: string;
};

// Which part of the device keeps every turn from starting: the runtime it
// lacks, the shared declaration (or the resolvers it names), the snapshot to
// build, or a build to wait for.
export type DeviceSetting =
  "runtime" | "declaration" | "image" | "snapshot" | "building" | "filesystem";

// Which setting an environment problem is about: a part of the device, one
// tool's row in the environment card, or the directory grants.
export type EnvironmentSetting = DeviceSetting | "image_differs" | "tool" | "grants";

export type EnvironmentProblem = {
  setting: EnvironmentSetting;
  reason: string;
};

export type EnvironmentRuntimeStatus = {
  available: boolean;
  reason: string;
  version: string;
  // Where the runtime and its state live on this device.
  home: string;
};

export type SnapshotState = "missing" | "stale" | "building" | "failed" | "ready";

export type EnvironmentSnapshotStatus = {
  // Unix milliseconds; only failed snapshots have an automatic retry deadline.
  next_retry_at?: number | null;
  state: SnapshotState;
  name: string;
  detail: string;
  // The tail of the build this backend last ran.
  output: string[];
};

export type EnvironmentDnsStatus = {
  declared: string;
  nameservers: string[];
  problem: string;
};

// The declared base image against this device. `reference` is empty when the
// declaration names none and GuildBotics' own (`default`) is used.
// `architecture` is this device's CPU as images name it; `digest` is what the
// declaration names for it (empty when nothing is) and `digests` everything it
// names; `held` is the digest this device holds under the reference.
export type EnvironmentImageStatus = {
  default: string;
  architecture: string;
  reference: string;
  digest: string;
  digests: Record<string, string>;
  present: boolean;
  held: string;
  // Why no turn can start over the image, or "".
  problem: string;
  // Turns run on an image the declaration did not name, or "".
  warning: string;
  load_command: string;
};

// An image this device holds, as the declaration may name it; `declared` says
// the declaration names this very digest for this device's architecture.
export type EnvironmentImage = {
  reference: string;
  digest: string;
  size_bytes: number | null;
  declared: boolean;
};

// The images this device holds for its own `architecture`.
export type EnvironmentImagesResponse = {
  architecture: string;
  images: EnvironmentImage[];
  // Why none could be read, or "".
  problem: string;
};

// One AI CLI tool of the catalog as this device can run it.
export type EnvironmentToolStatus = {
  members: Array<{ person_id: string; name: string; slot: string }>;
  name: string;
  label: string;
  config_reference: string;
  provisioned: boolean;
  credentials_saved: boolean;
  authentication_failed: boolean;
  login_command: string;
  // Current guidance, including a past authentication failure that does not block retries.
  problem: string;
  usage_supported: boolean;
  usage_check: CliAgentUsageCheck | null;
};

// The shared declaration of the agent environment: what every device builds.
// `image` names the base image by reference and, per CPU architecture, its
// content digest; absent, the build starts from GuildBotics' own image.
export type AgentEnvironmentDeclaration = {
  image?: { reference: string; digests: Record<string, string> } | null;
  resources: { memory_mib: number; cpus: number };
  network: NetworkPolicy;
  dns: { nameservers: "host" | string[] };
};

export type EnvironmentSlotStatus = {
  slot: string;
  tool: string;
  problems: EnvironmentProblem[];
};

export type EnvironmentMemberStatus = {
  person_id: string;
  slots: EnvironmentSlotStatus[];
};

export type AgentEnvironmentStatusResponse = {
  platform: string;
  runtime: EnvironmentRuntimeStatus;
  resources: { memory_mib: number; cpus: number } | null;
  snapshot: EnvironmentSnapshotStatus;
  image: EnvironmentImageStatus;
  network: NetworkPolicy | null;
  dns: EnvironmentDnsStatus;
  tools: EnvironmentToolStatus[];
  // Why no turn at all can start on this device, or "" when one can.
  problem: string;
  // What `problem` is about, or "" when there is none.
  problem_setting: DeviceSetting | "";
  // What turns that do start here run on that the declaration did not name, or "".
  warning: string;
  access: EnvironmentAccessStatus;
  members: EnvironmentMemberStatus[];
};

export type BrainAssignment = {
  name: string;
  brain_class: string;
  engine: "llm" | "cli" | "jev";
  target: string;
};

// A selectable LLM provider, discovered server-side from
// `models/<provider>/default.yml`. Single source of truth for the catalog.
export type LlmProviderInfo = {
  provider: string;
  label: string;
  order: number;
  api_key_env: string;
  model_class: string;
  model_id: string;
  // The provider's default effort overlay, seeded when a slot switches to it.
  effort: EffortOverlay;
  // The settings this provider accepts, so a brand-new slot still gets typed
  // controls instead of falling back to raw JSON.
  effort_fields: EffortFieldSpec[];
};

export type IntelligenceConfig = {
  config_dir: string;
  revisions: ConfigRevisions;
  person_id: string | null;
  inherited: boolean;
  model_mapping: Record<string, string>;
  models: ModelDefinition[];
  cli_agent_mapping: Record<string, string>;
  cli_agents: CliAgentDefinition[];
  brain_mapping: BrainAssignment[];
  // The workspace's shared grants (the team's, whichever scope is read) and
  // this device's own extra paths.
  filesystem_grants?: SharedGrants;
  local_grants?: LocalGrants;
  // The workspace's agent environment declaration (the team's, whichever
  // scope is read).
  agent_environment?: AgentEnvironmentDeclaration | null;
  platform?: string;
  // Team-owned slot/feature names. A member may override their value but cannot
  // delete or rename them. Empty for the team scope.
  inherited_model_slots?: string[];
  inherited_cli_slots?: string[];
  inherited_brain_features?: string[];
};

export type IntelligenceConfigUpdateRequest = {
  config_dir: string;
  expected_revisions?: ConfigRevisions;
  person_id?: string | null;
  inherit_team_defaults?: boolean;
  // Every intelligence field replaces its own setting when given; omitted
  // fields keep their current files so separate screens cannot overwrite one another.
  model_mapping?: Record<string, string>;
  models?: ModelDefinition[];
  cli_agent_mapping?: Record<string, string>;
  cli_agents?: CliAgentDefinition[];
  brain_mapping?: BrainAssignment[];
  filesystem_grants?: SharedGrants;
  local_grants?: LocalGrants;
  agent_environment?: AgentEnvironmentDeclaration;
};

export type ConfigWriteResponse = {
  /** Where the written files now stand, for the next save from this screen. */
  revisions: ConfigRevisions;
};

export type ApiErrorPayload = {
  code: string;
  message: string;
  context: Record<string, unknown>;
};

/** Config-relative path -> the revision the screen was composed against. */
export type ConfigRevisions = Record<string, string>;

export class ApiRequestError extends Error {
  code: string;
  context: Record<string, unknown>;

  constructor(payload: ApiErrorPayload) {
    super(payload.message);
    this.name = "ApiRequestError";
    this.code = payload.code;
    this.context = payload.context;
  }
}

export async function getRegisteredWorkspaces(): Promise<string[]> {
  return request("/device/workspaces");
}

export async function unregisterWorkspace(workspace: string): Promise<string[]> {
  return request("/device/workspaces", { method: "DELETE", body: { workspace_dir: workspace } });
}

export async function getConfigStatus(): Promise<ConfigStatus> {
  return request("/config/status");
}

export async function setWorkspace(body: WorkspaceChangeRequest): Promise<ConfigStatus> {
  return request("/workspace", { method: "POST", body });
}

export async function getTeam(): Promise<TeamSummary> {
  return request("/team");
}

export async function getSchedulerStatus(): Promise<RuntimeStatus> {
  return request("/scheduler/status");
}

export async function getMemberPullRequests(): Promise<MemberPullRequests> {
  return request("/service/member-pull-requests");
}

export async function getRoleOptions(language: "en" | "ja"): Promise<RoleOptionsResponse> {
  return request(`/config/roles?language=${encodeURIComponent(language)}`);
}

export async function startScheduler(): Promise<RuntimeStatus> {
  return request("/scheduler/start", { method: "POST" });
}

export async function stopScheduler(body: SchedulerStopRequest = {}): Promise<RuntimeStatus> {
  return request("/scheduler/stop", {
    method: "POST",
    body: body.force ? body : undefined,
  });
}

export async function resetChatReceiveState(): Promise<ChatReceiveResetResponse> {
  return request("/chat/receive-state/reset", { method: "POST" });
}

export async function getTranscriptSettings(): Promise<TranscriptSettingsStatus> {
  return request("/transcripts/settings");
}

export async function updateTranscriptSettings(
  body: TranscriptSettingsUpdateRequest,
): Promise<TranscriptSettingsStatus> {
  return request("/transcripts/settings", {
    method: "PUT",
    body,
  });
}

export async function getRuntimeDebug(): Promise<RuntimeDebugStatus> {
  return request("/runtime/debug");
}

export async function updateRuntimeDebug(
  body: RuntimeDebugUpdateRequest,
): Promise<RuntimeDebugStatus> {
  return request("/runtime/debug", { method: "PUT", body });
}

export async function getServiceSettings(): Promise<ServiceSettings> {
  return request("/service/settings");
}

// Sends only what changed: the server keeps what another screen saved.
export async function updateServiceSettings(
  change: Partial<ServiceSettings>,
): Promise<ServiceSettings> {
  return request("/service/settings", { method: "PATCH", body: change });
}

export async function verify(): Promise<VerifyResponse> {
  return request("/verify", { method: "POST" });
}

export async function getSystemAlerts(): Promise<SystemAlertsResponse> {
  return request("/system-alerts");
}

export async function dismissSystemAlert(alertId: string): Promise<SystemAlertsResponse> {
  return request("/system-alerts/dismiss", {
    method: "POST",
    body: { alert_id: alertId },
  });
}

export async function runScenarioDiagnostics(
  personId?: string,
): Promise<ScenarioDiagnosticsResponse> {
  const query = personId ? `?person_id=${encodeURIComponent(personId)}` : "";
  return request(`/diagnostics/scenario${query}`, { method: "POST" });
}

export async function getTraces(params?: {
  source?: string;
  personId?: string;
  query?: string;
  attrKey?: string;
  attrValue?: string;
  limit?: number;
  preferRunning?: boolean;
}): Promise<TracesResponse> {
  const search = new URLSearchParams();
  if (params?.source) {
    search.set("source", params.source);
  }
  if (params?.personId) {
    search.set("person_id", params.personId);
  }
  if (params?.query) {
    search.set("q", params.query);
  }
  if (params?.attrKey && params?.attrValue) {
    search.set("attr_key", params.attrKey);
    search.set("attr_value", params.attrValue);
  }
  if (params?.limit) {
    search.set("limit", String(params.limit));
  }
  if (params?.preferRunning) {
    search.set("prefer_running", "true");
  }
  const suffix = search.toString();
  return request(`/diagnostics/traces${suffix ? `?${suffix}` : ""}`);
}

export async function getTraceDetail(traceId: string): Promise<TraceDetailResponse> {
  return request(`/diagnostics/traces/${encodeURIComponent(traceId)}`);
}

export async function getGlobalRecords(limit = 200): Promise<TraceDetailResponse> {
  return request(`/diagnostics/global?limit=${encodeURIComponent(String(limit))}`);
}

export async function getActivityHistory(params: {
  start: string;
  end: string;
  refresh?: boolean;
  syncStart?: string;
  syncEnd?: string;
}): Promise<ActivityHistoryResponse> {
  const search = new URLSearchParams({ start: params.start, end: params.end });
  if (params.refresh) {
    search.set("refresh", "true");
  }
  if (params.syncStart && params.syncEnd) {
    search.set("sync_start", params.syncStart);
    search.set("sync_end", params.syncEnd);
  }
  return request(`/activity/history?${search.toString()}`);
}

/** One stretch a run or a conversation actually ran. */
export type TicketTimelineBar = {
  trace_id: string;
  person_id: string;
  mode: "workflow" | "interactive";
  title: string;
  started_at: string;
  ended_at: string;
  /** How the stretch ended: the run's completion, or the state it stopped in. */
  outcome: string | null;
  /** A run still going on: its bar runs until now. */
  running?: boolean;
};

export type TicketTimelineAttempt = {
  id: string;
  job: string;
  sha: string;
  attempt: number;
  runner: string | null;
  status: string;
  conclusion: string | null;
  /** When it was queued: it waited for a runner until `started_at`. */
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
  url: string;
};

export type TicketTimelineEvent = {
  kind: "comment" | "review" | "pull_created" | "pull_merged";
  at: string;
  person_id: string;
  url: string;
  verdict?: string;
};

export type TicketTimelineUpstream = {
  host: string;
  checks: {
    id: string;
    name: string;
    started_at: string;
    completed_at: string | null;
    status: string;
    conclusion: string | null;
  }[];
  merge_wait: { started_at: string; ended_at: string | null } | null;
};

export type TicketTimelinePull = {
  url: string;
  label: string;
  title: string;
  state: string;
  merged: boolean;
  person_id: string;
  created_at: string;
  merged_at: string | null;
  closed_at: string | null;
  work: TicketTimelineBar[];
  reviews: TicketTimelineBar[];
  jobs: { name: string; attempts: TicketTimelineAttempt[] }[];
  upstream: TicketTimelineUpstream | null;
};

export type TicketTimelineTicket = {
  url: string;
  label: string;
  title: string;
  state: string;
  created_at: string;
  closed_at: string | null;
  /** When it first moved into progress: its work, and its waits, began. */
  started_at: string;
  /** Work on the ticket that belongs to none of its pull requests. */
  work: TicketTimelineBar[];
  pulls: TicketTimelinePull[];
  events: TicketTimelineEvent[];
};

export type TicketTimelineResponse = {
  start: string;
  end: string;
  /** What the workspace closed in the span; null when it is not on the code host. */
  summary: { closed_tickets: number; merged_pulls: number } | null;
  members: { person_id: string; name: string; person_type: string }[];
  tickets: TicketTimelineTicket[];
};

export async function getTicketTimeline(params: {
  start: string;
  end: string;
}): Promise<TicketTimelineResponse> {
  const search = new URLSearchParams({ start: params.start, end: params.end });
  return request(`/ticket-timeline?${search.toString()}`);
}

export async function getMemoryEvents(params?: {
  personId?: string;
  docId?: string;
  action?: string;
  traceId?: string;
  source?: string;
  query?: string;
  since?: string;
  until?: string;
  limit?: number;
}): Promise<MemoryEventsResponse> {
  const search = new URLSearchParams();
  if (params?.personId) {
    search.set("person_id", params.personId);
  }
  if (params?.docId) {
    search.set("doc_id", params.docId);
  }
  if (params?.action) {
    search.set("action", params.action);
  }
  if (params?.traceId) {
    search.set("trace_id", params.traceId);
  }
  if (params?.source) {
    search.set("source", params.source);
  }
  if (params?.query) {
    search.set("q", params.query);
  }
  if (params?.since) {
    search.set("since", params.since);
  }
  if (params?.until) {
    search.set("until", params.until);
  }
  if (params?.limit) {
    search.set("limit", String(params.limit));
  }
  const suffix = search.toString();
  return request(`/diagnostics/memory-events${suffix ? `?${suffix}` : ""}`);
}

export type CliAgentLastTurn = {
  person_id: string;
  agent: string;
  model: string;
  model_specified: boolean;
  effort: string;
  timestamp: string;
};

export async function getCliAgentLastTurns(): Promise<CliAgentLastTurn[]> {
  return request("/intelligences/cli-agents/last-turns");
}

// Why the latest call with a workspace key was refused, and when: a key whose
// latest call succeeded is absent.
export type InferenceFailure = {
  category: "authentication" | "credit" | "rate_limit" | "other";
  timestamp: string;
  // What the provider answered, credentials masked, and the status it reported.
  status_code?: number | null;
  response?: string;
};

export type InferenceFailuresResponse = {
  llm: Record<string, InferenceFailure>;
  jev: InferenceFailure | null;
};

export async function getInferenceFailures(): Promise<InferenceFailuresResponse> {
  return request("/intelligences/inference-failures");
}

// `refresh` waits for a new probe instead of answering from the cache.
export async function getCliAgentUsage(
  agent: string,
  refresh = false,
): Promise<CliAgentUsageResponse> {
  return request(
    `/intelligences/cli-agents/${encodeURIComponent(agent)}/usage${refresh ? "?refresh=true" : ""}`,
  );
}

export async function getLlmProviders(): Promise<LlmProviderInfo[]> {
  const response = await request<{ providers: LlmProviderInfo[] }>(
    "/intelligences/model-providers",
  );
  return response.providers;
}

export async function getIntelligenceConfig(personId?: string): Promise<IntelligenceConfig> {
  const query = personId ? `?person_id=${encodeURIComponent(personId)}` : "";
  return request(`/config/intelligences${query}`);
}

export async function getDecisionOptions(): Promise<{
  credential_present: boolean;
}> {
  return request("/intelligences/decisions/options");
}
export async function saveDecisionCredential(value: string): Promise<{ state: string }> {
  return request("/intelligences/decisions/credential", { method: "POST", body: { value } });
}

export async function updateIntelligenceConfig(
  body: IntelligenceConfigUpdateRequest,
): Promise<ConfigWriteResponse> {
  return request("/config/intelligences", { method: "PUT", body });
}

export async function getAgentEnvironmentStatus(): Promise<AgentEnvironmentStatusResponse> {
  return request("/intelligences/agent-environment");
}

/** Start building this device's snapshot; the status reports its progress. */
export async function buildAgentEnvironment(): Promise<AgentEnvironmentStatusResponse> {
  return request("/intelligences/agent-environment/build", { method: "POST" });
}

/** The images this device holds, for the declaration to name one as its base. */
export async function getAgentEnvironmentImages(): Promise<EnvironmentImagesResponse> {
  return request("/intelligences/agent-environment/images");
}

export async function evaluateGrant(query: {
  scope: GrantScope;
  path: string;
  access?: GrantAccess;
}): Promise<GrantEvaluation> {
  const params = new URLSearchParams({ scope: query.scope, path: query.path });
  if (query.access) params.set("access", query.access);
  return request(`/intelligences/grant-evaluation?${params.toString()}`);
}

export async function runCommand(body: {
  command: string;
  input_ids?: string[];
  args?: string[];
  person?: string;
  message?: string;
  cwd?: string;
  expected_command_file_id?: string;
  expected_command_file_revision?: string;
}): Promise<CommandRunResponse> {
  return request("/commands/run", { method: "POST", body });
}

export async function uploadCommandInputFile(file: File): Promise<CommandInputFileResponse> {
  return uploadFile("/commands/input-files", file);
}

export async function authorCommand(
  body: CommandAuthoringRequest,
): Promise<CommandAuthoringResponse> {
  return request("/commands/author", { method: "POST", body });
}

export async function applyCommandAuthoring(
  changes: CommandAuthoringChange[],
): Promise<CommandAuthoringApplyResponse> {
  return request("/commands/author/apply", {
    method: "POST",
    body: { changes },
  });
}

export async function troubleshoot(body: TroubleshootingRequest): Promise<TroubleshootingResponse> {
  return request("/diagnostics/troubleshoot", { method: "POST", body });
}

export async function getCommandOptions(person?: string): Promise<CommandOptionsResponse> {
  const query = person ? `?person=${encodeURIComponent(person)}` : "";
  return request(`/commands/options${query}`);
}

export async function listCommandFiles(): Promise<CommandFilesResponse> {
  return request("/commands/files");
}

export async function getCommandFile(fileId: string): Promise<CommandFileDetail> {
  return request(`/commands/files/${encodeURIComponent(fileId)}`);
}

export async function createCommandFile(body: {
  command: string;
  format: CommandFileFormat;
  content?: string;
}): Promise<CommandFileDetail> {
  return request("/commands/files", { method: "POST", body });
}

export async function updateCommandFile(
  fileId: string,
  body: { content: string; expected_revision: string },
): Promise<CommandFileDetail> {
  return request(`/commands/files/${encodeURIComponent(fileId)}`, { method: "PUT", body });
}

export async function deleteCommandFile(
  fileId: string,
  expectedRevision: string,
): Promise<CommandFilesResponse> {
  const query = `?expected_revision=${encodeURIComponent(expectedRevision)}`;
  return request(`/commands/files/${encodeURIComponent(fileId)}${query}`, {
    method: "DELETE",
  });
}

export async function getCommandFileExecutionStatus(
  fileId: string,
  params: { person?: string; expected_revision: string },
): Promise<CommandFileExecutionStatus> {
  const query = new URLSearchParams({ expected_revision: params.expected_revision });
  if (params.person) {
    query.set("person", params.person);
  }
  return request(`/commands/files/${encodeURIComponent(fileId)}/execution-status?${query}`);
}

export async function getRoutineCommandOptions(
  person?: string,
): Promise<RoutineCommandOptionsResponse> {
  const query = person ? `?person=${encodeURIComponent(person)}` : "";
  return request(`/commands/routine-options${query}`);
}

export async function initConfig(body: ProjectSetupRequest): Promise<ConfigWriteResponse> {
  return request("/config/init", { method: "POST", body });
}

export async function getProjectConfig(): Promise<ProjectConfig> {
  return request("/config/project");
}

export async function getProviders(): Promise<ProviderOption[]> {
  return request("/config/providers");
}

/** Ask a provider's setup for one of its operations. */
export async function providerOperation<T>(
  provider: string,
  operation: string,
  body: unknown,
): Promise<T> {
  return request(`/config/providers/${provider}/${operation}`, { method: "POST", body });
}

export async function updateProjectConfig(
  body: ProjectConfigUpdateRequest,
): Promise<ConfigWriteResponse> {
  return request("/config/project", { method: "PUT", body });
}

export async function updateDefaultPerson(personId: string): Promise<ConfigWriteResponse> {
  return request("/config/project/default-person", {
    method: "PUT",
    body: { person_id: personId },
  });
}

export async function addMemberConfig(body: MemberSetupRequest): Promise<ConfigWriteResponse> {
  return request("/config/members", { method: "POST", body });
}

export async function getMemberConfig(personId: string): Promise<MemberConfig> {
  return request(`/config/members/${encodeURIComponent(personId)}`);
}

export async function updateMemberConfig(
  personId: string,
  body: MemberConfigUpdateRequest,
): Promise<ConfigWriteResponse> {
  return request(`/config/members/${encodeURIComponent(personId)}`, {
    method: "PUT",
    body,
  });
}

/** Take the member out of the workspace; its identity stays for the others. */
export async function deleteMemberConfig(personId: string): Promise<ConfigWriteResponse> {
  return request(`/config/members/${encodeURIComponent(personId)}`, { method: "DELETE" });
}

/** Every member's identity, so that one can be added to the workspace. */
export async function listIdentities(): Promise<IdentitySummary[]> {
  return request("/identities");
}

/** Delete the member everywhere: its identity, and what its accounts obtained
 * from each service. */
export async function deleteIdentity(personId: string): Promise<ConfigWriteResponse> {
  return request(`/identities/${encodeURIComponent(personId)}`, { method: "DELETE" });
}

export type AvatarMutationResponse = {
  avatar_timestamp: number;
};

export async function uploadMemberAvatar(
  personId: string,
  file: File,
): Promise<AvatarMutationResponse> {
  return uploadFile(`/config/members/${encodeURIComponent(personId)}/avatar`, file);
}

/** POST a file as multipart form data to an API path (relative to `/-/guildbotics/api`). */
export async function uploadFile<T>(path: string, file: File): Promise<T> {
  const formData = new FormData();
  formData.append("file", file);
  return (await send(path, { method: "POST", body: formData })).json();
}

export async function importAvatarFromProvider(
  personId: string,
  provider: string,
): Promise<AvatarMutationResponse> {
  return request(
    `/config/members/${encodeURIComponent(personId)}/avatar/${encodeURIComponent(provider)}`,
    { method: "POST" },
  );
}

/** A JSON request to an API path (relative to `/-/guildbotics/api`). */
export async function request<T>(
  path: string,
  options: { method?: string; body?: unknown } = {},
): Promise<T> {
  const response = await send(path, {
    method: options.method ?? "GET",
    headers: { "Content-Type": "application/json" },
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
  });
  return response.json();
}

type Outgoing = RequestInit & { method: string; headers?: Record<string, string> };

async function attempt(
  prefix: string,
  path: string,
  outgoing: Outgoing,
  workspace: string | undefined,
): Promise<Response> {
  const repository = prefix === REPOSITORY_PREFIX;
  const writing = outgoing.method !== "GET" && outgoing.method !== "HEAD";
  let response: Response;
  try {
    response = await fetch(prefix + path, {
      ...outgoing,
      credentials: "same-origin",
      headers: {
        ...(!repository && {
          "X-GuildBotics-Language": apiLanguage,
          ...(workspace && { "X-GuildBotics-Workspace": workspace }),
        }),
        ...outgoing.headers,
        ...(writing && csrf && { "X-GuildBotics-CSRF": csrf }),
      },
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === "AbortError") throw error;
    if (repository) {
      throw new ApiError(0, "network", error instanceof Error ? error.message : String(error));
    }
    lossListeners.forEach((listener) => listener("unreachable"));
    throw error;
  }
  if (response.ok) return response;
  if (response.status === 401) lossListeners.forEach((listener) => listener("signed_out"));
  if (repository) throw await readRepositoryError(response);
  throw Object.assign(new ApiRequestError(await readError(response)), { status: response.status });
}

async function send(path: string, outgoing: Outgoing, prefix = API_PREFIX): Promise<Response> {
  const workspace = workspaceFromPath(window.location.pathname);
  try {
    return await attempt(prefix, path, outgoing, workspace);
  } catch (error) {
    // A CSRF refusal happens before a write runs. Retry it only once.
    if (
      outgoing.method === "GET" ||
      outgoing.method === "HEAD" ||
      !(error instanceof ApiRequestError || error instanceof ApiError) ||
      error.code !== "csrf_mismatch" ||
      !("status" in error) ||
      error.status !== 403
    ) {
      throw error;
    }
  }
  try {
    const response = await attempt(
      API_PREFIX,
      "/session",
      { method: "GET", signal: outgoing.signal },
      undefined,
    );
    setCsrfToken(((await response.json()) as { csrf: string }).csrf);
    return await attempt(prefix, path, outgoing, workspace);
  } catch (error) {
    const sessionExpired =
      (error instanceof ApiError ||
        (prefix === REPOSITORY_PREFIX && error instanceof ApiRequestError)) &&
      "status" in error &&
      error.status === 401;
    if (sessionExpired || isApiError(error, "csrf_mismatch", 403)) {
      setCsrfToken(null);
      throw new ApiError(
        sessionExpired ? 401 : 403,
        "session_changed",
        "The session could not be refreshed. Reload the page and try again.",
      );
    }
    throw error;
  }
}

async function readError(response: Response): Promise<ApiErrorPayload> {
  try {
    const payload = (await response.json()) as Partial<ApiErrorPayload>;
    if (payload.code && payload.message) {
      return {
        code: payload.code,
        message: payload.message,
        context: payload.context ?? {},
      };
    }
  } catch {
    // Fall through to the stable fallback below.
  }
  return {
    code: "http_error",
    message: `HTTP ${response.status}`,
    context: {},
  };
}

/** An error answered by the service, or a network failure (status 0). */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

export function isApiError(err: unknown, code?: string, status?: number): err is ApiError {
  if (!(err instanceof ApiError)) return false;
  if (code !== undefined && err.code !== code) return false;
  if (status !== undefined && err.status !== status) return false;
  return true;
}

/** Encodes a path parameter (repository, workspace, branch) as one segment. */
export function enc(segment: string | number): string {
  return encodeURIComponent(String(segment));
}

export type Query = Record<string, string | number | boolean | undefined | null>;

export interface RepositoryRequestOptions {
  body?: unknown;
  query?: Query;
  signal?: AbortSignal;
  idempotencyKey?: string;
}

function buildUrl(path: string, query?: Query): string {
  let url = path;
  if (query) {
    const params = new URLSearchParams();
    for (const [k, v] of Object.entries(query)) {
      if (v !== undefined && v !== null && v !== "") params.set(k, String(v));
    }
    const qs = params.toString();
    if (qs) url += (url.includes("?") ? "&" : "?") + qs;
  }
  return url;
}

async function readRepositoryError(response: Response): Promise<ApiError> {
  let code = "http_error";
  let message = `${response.status} ${response.statusText}`.trim();
  try {
    const data = (await response.json()) as { error?: { code?: string; message?: string } };
    code = data.error?.code || code;
    message = data.error?.message || message;
  } catch {
    /* Keep the status line for a non-JSON response. */
  }
  return new ApiError(response.status, code, message);
}

export async function repositoryRequest<T>(
  method: string,
  path: string,
  opts: RepositoryRequestOptions = {},
): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  const file = opts.body instanceof Blob ? opts.body : null;
  if (opts.body !== undefined)
    headers["Content-Type"] = file ? file.type || "application/octet-stream" : "application/json";
  if (opts.idempotencyKey) headers["Idempotency-Key"] = opts.idempotencyKey;
  const response = await send(
    buildUrl(path, opts.query),
    {
      method,
      headers,
      body: file ?? (opts.body === undefined ? undefined : JSON.stringify(opts.body)),
      signal: opts.signal,
    },
    REPOSITORY_PREFIX,
  );
  if (response.status === 204) return undefined as T;
  const text = await response.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

export const repositoryGet = <T>(path: string, query?: Query, signal?: AbortSignal) =>
  repositoryRequest<T>("GET", path, { query, signal });

/**
 * Follows `next_cursor` until the collection ends or `maxItems` is reached.
 * Returns the items and whether the collection was cut short.
 */
export async function getAll<T>(
  path: string,
  query: Query = {},
  opts: { maxItems?: number; signal?: AbortSignal } = {},
): Promise<{ items: T[]; complete: boolean }> {
  const items: T[] = [];
  let cursor: string | null = null;
  const max = opts.maxItems ?? Infinity;
  for (;;) {
    const page: Page<T> = await repositoryGet<Page<T>>(
      path,
      { ...query, limit: 100, cursor },
      opts.signal,
    );
    items.push(...page.items);
    cursor = page.next_cursor;
    if (!cursor) return { items, complete: true };
    if (items.length >= max) return { items, complete: false };
  }
}

/** A fresh key for one user-initiated create, so a retried request is not applied twice. */
export function newIdempotencyKey(): string {
  return crypto.randomUUID();
}

/** The name of the machine the server runs on, which "this machine" means. */
export async function getServerMachineName(): Promise<string> {
  return (await request<{ machine_name: string }>("/health")).machine_name;
}

export async function getRunFiles(
  traceId: string,
): Promise<{ files: string[]; oversized?: string[]; pending?: boolean }> {
  return request(`/diagnostics/traces/${encodeURIComponent(traceId)}/files`);
}
export function runFileUrl(traceId: string, path: string): string {
  return `${API_PREFIX}/diagnostics/traces/${encodeURIComponent(traceId)}/file?path=${encodeURIComponent(path)}`;
}

/** A private dialogue lives only as long as this browser connection. */
export function loginCliAgent(
  tool: string,
  onOutput: (output: string) => void,
  onDone: (saved: boolean, error?: string) => void,
): { send: (code: string) => void; close: () => void } {
  const scheme = window.location.protocol === "https:" ? "wss:" : "ws:";
  const socket = new WebSocket(
    `${scheme}//${window.location.host}${API_PREFIX}/intelligences/cli-agents/${encodeURIComponent(tool)}/login`,
  );
  socket.binaryType = "arraybuffer";
  const decoder = new TextDecoder();
  let finished = false;
  socket.onopen = () => {
    if (!finished) socket.send(JSON.stringify({ csrf: getCsrfToken() }));
  };
  socket.onmessage = (event) => {
    if (finished) return;
    if (typeof event.data !== "string") {
      onOutput(decoder.decode(event.data, { stream: true }));
    } else {
      finished = true;
      const result = JSON.parse(event.data) as { saved: boolean; error?: string };
      onDone(result.saved === true, result.error);
      socket.close();
    }
  };
  socket.onclose = () => {
    if (!finished) onDone(false);
  };
  return {
    send: (code) => {
      if (socket.readyState === WebSocket.OPEN) socket.send(code + "\n");
    },
    close: () => {
      finished = true;
      socket.close();
    },
  };
}
