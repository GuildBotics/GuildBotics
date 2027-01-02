import { Notifications, notifications } from "@mantine/notifications";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, vi } from "vitest";

import {
  ApiRequestError,
  type AgentEnvironmentStatusResponse,
  type CommandOption,
  type ConfigStatus,
  type IntelligenceConfig,
  type MemberConfig,
  type MemberSetupRequest,
  type ProjectConfig,
  type ProjectServices,
  type ProviderOption,
} from "../api/client";
import i18n from "../i18n";
import { SetupPage } from "../setup/SetupPage";
import {
  configStatus as baseConfigStatus,
  projectConfig as baseProjectConfig,
  runtimeStatus,
} from "./factories";
import { fill } from "./fill";
import { fakeApi, json, type Recorded } from "./http";
import { renderWithProviders } from "./render";
import { selectedTool } from "./cliTerms";

export const t = i18n.getFixedT("en");
export const apiRoot = "/-/guildbotics/api";
export const paths = {
  selectWorkspace: "POST " + apiRoot + "/workspace",
  decisionOptions: "GET " + apiRoot + "/intelligences/decisions/options",
  build: "POST " + apiRoot + "/intelligences/agent-environment/build",
  images: "GET " + apiRoot + "/intelligences/agent-environment/images",
  saveDecision: "POST " + apiRoot + "/intelligences/decisions/credential",
  addMember: "POST " + apiRoot + "/config/members",
  workspaces: "GET " + apiRoot + "/device/workspaces",
  health: "GET " + apiRoot + "/health",
  removeMember: "DELETE " + apiRoot + "/config/members/",
  removeIdentity: "DELETE " + apiRoot + "/identities/",
  identities: "GET " + apiRoot + "/identities",
  models: "GET " + apiRoot + "/intelligences/model-providers",
  commands: "GET " + apiRoot + "/commands/options",
  routines: "GET " + apiRoot + "/commands/routine-options",
  config: "GET " + apiRoot + "/config/status",
  lastTurns: "GET " + apiRoot + "/intelligences/cli-agents/last-turns",
  inferenceFailures: "GET " + apiRoot + "/intelligences/inference-failures",
  intelligences: "GET " + apiRoot + "/config/intelligences",
  member: "GET " + apiRoot + "/config/members/",
  environment: "GET " + apiRoot + "/intelligences/agent-environment",
  project: "GET " + apiRoot + "/config/project",
  providers: "GET " + apiRoot + "/config/providers",
  avatar: "POST " + apiRoot + "/config/members/",
  team: "GET " + apiRoot + "/team",
  init: "POST " + apiRoot + "/config/init",
  diagnostics: "POST " + apiRoot + "/diagnostics/scenario",
  stop: "POST " + apiRoot + "/scheduler/stop",
  saveDefaultPerson: "PUT " + apiRoot + "/config/project/default-person",
  saveIntelligences: "PUT " + apiRoot + "/config/intelligences",
  saveMember: "PUT " + apiRoot + "/config/members/",
  saveProject: "PUT " + apiRoot + "/config/project",
  startSlack: "POST " + apiRoot + "/config/providers/slack/app-registrations",
  verifySlack: "POST " + apiRoot + "/config/providers/slack/verify-tokens",
};

export let routes: Parameters<typeof fakeApi>[0];
export let http: ReturnType<typeof fakeApi>;
type Reply = ReturnType<typeof json>;

function matchesRoute({ method, path }: Recorded, route: string) {
  const key = method + " " + path;
  return route.endsWith("/") ? key.startsWith(route) : key === route;
}

export function requests(route: string) {
  return http.requests.filter((request) => matchesRoute(request, route));
}

export function writes<T>(route: string) {
  return requests(route).map(({ body }) => body as T);
}

export function answerOnce(
  route: string,
  ...answers: Array<Reply | ((request: Recorded) => Reply | Promise<Reply>)>
) {
  const fallback = routes[route];
  routes[route] = (request) => {
    const answer = answers.shift()!;
    if (!answers.length) routes[route] = fallback;
    return typeof answer === "function" ? answer(request) : answer;
  };
}

/** Keep the next answers of a route waiting until they are released. */
export function hold(route: string) {
  const answer = routes[route] as Reply | ((request: Recorded) => Reply | Promise<Reply>);
  let release = () => {};
  const released = new Promise<void>((resolve) => (release = resolve));
  routes[route] = async (request) => {
    await released;
    return typeof answer === "function" ? answer(request) : answer;
  };
  return release;
}

export function refusal(error: Error) {
  if (error instanceof ApiRequestError) {
    const status = error.code === "not_found" ? 404 : 409;
    return json(status, { code: error.code, message: error.message, context: error.context });
  }
  return json(500, { code: "test_error", message: error.message });
}

export function defaultTeam() {
  return {
    project: { name: "Demo", language_code: "en", language_name: "English" },
    default_person_id: "",
    members: [{ person_id: "alice", name: "Alice", is_active: true }],
  };
}

export function mockSetupPageApi() {
  beforeEach(() => {
    localStorage.clear();
    routes = {
      [paths.selectWorkspace]: json(200, configStatus()),
      [paths.decisionOptions]: json(200, { credential_present: true }),
      [paths.build]: json(200, { state: "building", output: [] }),
      [paths.images]: json(200, {
        architecture: "arm64",
        images: [],
        problem: "",
      }),
      [paths.saveDecision]: json(200, {}),
      [paths.addMember]: json(200, configWriteResponse()),
      [paths.workspaces]: json(200, ["/workspace", "/other-workspace"]),
      [paths.health]: json(200, { machine_name: "studio" }),
      [paths.removeMember]: json(200, configWriteResponse()),
      [paths.removeIdentity]: json(200, configWriteResponse()),
      [paths.identities]: json(200, []),
      [paths.models]: json(200, {
        providers: [
          {
            provider: "openai",
            label: "OpenAI",
            order: 10,
            api_key_env: "OPENAI_API_KEY",
            model_class: "OpenAIModel",
            parameters: { id: "gpt-5-mini" },
            effort: {},
          },
          {
            provider: "gemini",
            label: "Google Gemini",
            order: 20,
            api_key_env: "GOOGLE_API_KEY",
            model_class: "GeminiModel",
            parameters: { id: "gemini-3-flash" },
            effort: {},
          },
          {
            provider: "anthropic",
            label: "Anthropic Claude",
            order: 30,
            api_key_env: "ANTHROPIC_API_KEY",
            model_class: "ClaudeModel",
            parameters: { id: "claude-haiku" },
            effort: {},
          },
        ],
      }),
      [paths.commands]: json(200, { options: [] }),
      [paths.routines]: json(200, {
        options: [],
        default_command: "workflows/ticket_driven_workflow",
      }),
      [paths.config]: json(200, configStatus({ project_file_exists: true })),
      [paths.lastTurns]: json(200, []),
      [paths.inferenceFailures]: json(200, { llm: {}, jev: null }),
      [paths.intelligences]: json(200, {
        config_dir: "/workspace/.guildbotics/config",
        revisions: {},
        person_id: null,
        inherited: false,
        model_mapping: { default: "models/openai.yml", openai: "models/openai.yml" },
        models: [
          {
            path: "models/openai.yml",
            provider: "openai",
            model_class: "OpenAIModel",
            parameters: { id: "gpt-5" },
            effort: {},
            inherited_effort: { high: { reasoning_effort: "high" } },
            effort_fields: [
              {
                key: "reasoning_effort",
                type: "enum",
                values: ["low", "high"],
                minimum: null,
                maximum: null,
              },
              { key: "id", type: "model_id", values: [], minimum: null, maximum: null },
            ],
          },
        ],
        cli_agent_mapping: { default: "cli_agents/codex/default.yml" },
        cli_agents: [
          {
            path: "cli_agents/codex/default.yml",
            name: "codex",
            effort: {},
          },
        ],
        brain_mapping: [],
        agent_environment: {
          image: null,
          network: { mode: "deny", allowed_domains: [], allow_local_network: false },
          dns: { nameservers: "host" },
        },
      }),
      [paths.member]: json(200, memberConfig()),
      [paths.environment]: json(
        200,
        environmentStatus({
          tools: [
            {
              name: "codex",
              label: "OpenAI Codex CLI",
              members: [],
              config_reference: "cli_agents/codex/default.yml",
              provisioned: true,
              credentials_saved: true,
              authentication_failed: false,
              usage_supported: false,
              usage_check: null,
              login_command: "/Users/me/.guildbotics/bin/guildbotics environment login codex",
              terms: null,
              selection: selectedTool,
              problem: "",
            },
            {
              name: "claude",
              label: "Claude Code",
              members: [],
              config_reference: "cli_agents/claude/default.yml",
              provisioned: true,
              credentials_saved: false,
              authentication_failed: false,
              usage_supported: false,
              usage_check: null,
              login_command: "/Users/me/.guildbotics/bin/guildbotics environment login claude",
              terms: null,
              selection: selectedTool,
              problem: "",
            },
          ],
        }),
      ),
      [paths.project]: json(200, projectConfig({ description: "Demo project" })),
      [paths.providers]: json(200, PROVIDERS),
      [paths.avatar]: json(200, { avatar_timestamp: 2 }),
      [paths.team]: json(200, defaultTeam()),
      [paths.init]: json(200, configWriteResponse()),
      [paths.diagnostics]: json(200, {
        ok: true,
        active_members: ["alice"],
        checks: [],
        warnings: [],
        errors: [],
      }),
      [paths.stop]: json(200, runtimeStatus()),
      [paths.saveDefaultPerson]: json(200, configWriteResponse()),
      [paths.saveIntelligences]: json(200, configWriteResponse()),
      [paths.saveMember]: json(200, configWriteResponse()),
      [paths.saveProject]: json(200, configWriteResponse()),
      [paths.startSlack]: json(200, {
        app_name: "alice",
        registration_url: "https://api.slack.com/apps?new_app=1&manifest_json=%7B%7D",
        app_directory_url: "https://api.slack.com/apps",
      }),
      [paths.verifySlack]: json(200, {
        bot_ok: true,
        bot_user_id: "U0BOT",
        bot_display_name: "alice-bot",
        workspace: "GuildBotics HQ",
        bot_error: "",
        bot_source: "input",
        scopes_ok: true,
        scope_error: "",
        scope_needed: "",
        app_token_ok: true,
        app_token_error: "",
        app_token_source: "input",
        channels: [],
      }),
    };
    const memberRoutes = [
      paths.member,
      paths.saveMember,
      paths.removeMember,
      paths.removeIdentity,
      paths.avatar,
    ];
    http = fakeApi(routes, (request) => memberRoutes.find((route) => matchesRoute(request, route)));
    vi.spyOn(window, "open").mockReturnValue(null);
  });

  afterEach(() => {
    notifications.clean();
    vi.useRealTimers();
  });
}

// Settings are written only by the save button. A test that proves nothing is
// written behind the user's back lets this much time pass on a fake clock, far
// beyond any autosave debounce, instead of waiting for it in real time.
export const LONGER_THAN_ANY_AUTOSAVE_MS = 60_000;

export function userOnFakeClock() {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  return userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
}

export function renderSetupPage(
  path: string,
  strict = false,
  repositoriesAvailable = false,
  workspace?: string,
) {
  return renderWithProviders(
    <>
      <Notifications />
      <SetupPage repositoriesAvailable={repositoriesAvailable} workspace={workspace} />
    </>,
    { router: "memory", initialPath: path, strict },
  );
}

export function environmentStatus(
  overrides: Partial<AgentEnvironmentStatusResponse> = {},
): AgentEnvironmentStatusResponse {
  return {
    runtime: {
      available: true,
      reason: "",
      version: "0.6.17",
      home: "/Users/me/.guildbotics/data/msb",
    },
    snapshot: { state: "ready", name: "guildbotics-abc", detail: "", output: [] },
    image: {
      default: "node:24.22.1-bookworm",
      architecture: "arm64",
      reference: "",
      digest: "",
      digests: {},
      present: true,
      held: "",
      problem: "",
      warning: "",
      load_command: "/Users/me/.guildbotics/bin/guildbotics environment image load <archive.tar>",
    },
    network: { mode: "deny", allowed_domains: [], allow_local_network: false },
    dns: { declared: "host", nameservers: ["192.168.3.1"], problem: "" },
    tools: [
      {
        name: "codex",
        label: "OpenAI Codex CLI",
        members: [],
        config_reference: "cli_agents/codex/default.yml",
        provisioned: true,
        credentials_saved: true,
        authentication_failed: false,
        usage_supported: false,
        usage_check: null,
        login_command: "/Users/me/.guildbotics/bin/guildbotics environment login codex",
        terms: null,
        selection: selectedTool,
        problem: "",
      },
      {
        name: "claude",
        label: "Claude Code",
        members: [],
        config_reference: "cli_agents/claude/default.yml",
        provisioned: true,
        credentials_saved: false,
        authentication_failed: false,
        usage_supported: false,
        usage_check: null,
        login_command: "/Users/me/.guildbotics/bin/guildbotics environment login claude",
        terms: null,
        selection: selectedTool,
        problem: "No credentials are saved for Claude Code on this device.",
      },
    ],
    members: [],
    ...overrides,
  };
}

export const PROVIDERS: ProviderOption[] = [
  {
    name: "branvil",
    title: "Branvil",
    avatar: true,
  },
  {
    name: "slack",
    title: "Slack",
    avatar: true,
  },
];

/** A Branvil project with Slack chat. */
export const CODE_HOST_AND_SLACK: ProjectServices = {
  code_hosting_service: { name: "branvil" },
  ticket_service: { name: "branvil" },
  chat_service: { name: "slack" },
};

function memberConfig(): MemberConfig {
  return {
    config_dir: "/workspace/.guildbotics/config",
    revisions: {},
    person_id: "alice",
    person_name: "Alice",
    person_type: "agent",
    is_active: true,
    git_email: "",
    speaking_style: "Professional",
    accounts: {},
    chat_channels: [],
    chat_channel_participation: {},
    routine_commands: [],
    task_schedules: [],
  };
}

export function configWriteResponse(revisions: Record<string, string> = {}) {
  return { revisions };
}

export function configStatus(overrides: Partial<ConfigStatus> = {}) {
  return baseConfigStatus({ project_file_exists: false, ...overrides });
}

export function projectConfig(
  overrides: Partial<ProjectConfig> & { github_enabled?: boolean } = {},
) {
  return baseProjectConfig({
    revisions: { "team/project.yml": "abc123" },
    description: "Existing project",
    ...overrides,
  });
}

export function commandOption(overrides: Partial<CommandOption> = {}): CommandOption {
  return {
    command: "workflows/ticket_driven_workflow",
    label: "Ticket workflow",
    description: "",
    source: "template",
    path: "workflows/ticket_driven_workflow.md",
    arguments: [],
    requirements: [],
    ...overrides,
  };
}

export function memberConfigDetail(overrides: Partial<MemberConfig> = {}): MemberConfig {
  return {
    config_dir: "/workspace/.guildbotics/config",
    revisions: {},
    person_id: "alice",
    person_name: "Alice",
    // No account with any provider keeps the loaded member valid for save
    // without extra identity fields.
    person_type: "agent",
    is_active: true,
    git_email: "",
    speaking_style: "Professional and concise",
    accounts: {},
    chat_channels: [],
    chat_channel_participation: {},
    routine_commands: [],
    task_schedules: [],
    ...overrides,
  };
}

export async function openNewMember(user = userEvent.setup()) {
  await user.click(await screen.findByRole("button", { name: t("setup.members.newButton") }));
  return screen.findByRole("dialog", { name: t("setup.members.addTitle") });
}

// Fill the required Basic-tab fields so the member form can be submitted.
export async function fillRequiredMemberBasics(
  user: ReturnType<typeof userEvent.setup>,
  { personId = "bob", personName = "Bob" }: { personId?: string; personName?: string } = {},
) {
  await fill(user, await screen.findByLabelText("Member ID"), personId);
  await fill(user, screen.getByLabelText("Display name"), personName);
}

export function lastMemberAddRequest() {
  const calls = writes<MemberSetupRequest>(paths.addMember);
  return calls.at(-1)!;
}

/** The warning a member editor tab carries while its fields hold an error. */
export function tabErrorMark(tab: HTMLElement) {
  return tab.querySelector<HTMLElement>(".mantine-Tabs-tabSection .mantine-ThemeIcon-root");
}

export async function selectBasicMemberType(
  user: ReturnType<typeof userEvent.setup>,
  optionLabel: string,
) {
  await user.click(await screen.findByRole("combobox", { name: t("setup.members.type") }));
  await user.click(await screen.findByRole("option", { name: optionLabel }));
}

export function teamIntelligenceConfig(
  overrides: Partial<IntelligenceConfig> = {},
): IntelligenceConfig {
  return {
    config_dir: "/workspace/.guildbotics/config",
    revisions: {},
    person_id: null,
    inherited: false,
    model_mapping: { default: "models/openai/default.yml" },
    models: [
      {
        path: "models/openai/default.yml",
        provider: "openai",
        model_class: "OpenAIModel",
        parameters: { id: "gpt-5" },
        effort: {},
        // The backend always sends these for a known provider: what the slot
        // inherits, and which settings the provider accepts.
        inherited_effort: { high: { reasoning_effort: "high" } },
        effort_fields: [
          { key: "id", type: "model_id", values: [], minimum: null, maximum: null },
          {
            key: "reasoning_effort",
            type: "enum",
            values: ["low", "high"],
            minimum: null,
            maximum: null,
          },
        ],
      },
    ],
    cli_agent_mapping: { default: "cli_agents/codex/default.yml" },
    cli_agents: [
      {
        path: "cli_agents/codex/default.yml",
        name: "codex",
        effort: {},
      },
    ],
    brain_mapping: [
      { name: "writer", brain_class: "WriterBrain", engine: "llm", target: "default" },
    ],
    agent_environment: {
      image: null,
      network: { mode: "deny", allowed_domains: [], allow_local_network: false },
      dns: { nameservers: "host" },
    },
    ...overrides,
  };
}

/** Saving is deliberate now, so every settings test has to press the button. */
export async function chooseSlack(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("combobox", { name: t("setup.integrations.service") }));
  await user.click(await screen.findByRole("option", { name: "Slack" }));
}

export async function saveSection(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: t("setup.save.action") }));
}

/** The button that opens the terms under this title, while the settings use them. */
export function termsButton(title: string) {
  return screen.queryByRole("button", { name: t("setup.showServiceTerms", { title }) });
}

/** Read the open terms, and close them as a person does. */
export async function readTerms(user: ReturnType<typeof userEvent.setup>, title: string) {
  const dialog = await screen.findByRole("dialog", { name: title });
  const links = within(dialog)
    .getAllByRole<HTMLAnchorElement>("link")
    .map((link) => link.href);
  const text = dialog.textContent;
  await user.click(
    within(dialog).getByRole("button", { name: t("setup.intelligence.environment.termsClose") }),
  );
  await waitFor(() => expect(dialog).not.toBeInTheDocument());
  return { links, text };
}

export function mockMemberProject() {
  // The member's account tabs are those of the providers the project uses.
  routes[paths.project] = json(200, projectConfig({ services: CODE_HOST_AND_SLACK }));
}
