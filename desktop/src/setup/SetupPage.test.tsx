import { Notifications, notifications } from "@mantine/notifications";
import type { QueryClient } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  ApiRequestError,
  type CommandOption,
  type ProjectConfigUpdateRequest,
  type MemberConfigUpdateRequest,
  type MemberSetupRequest,
  type IntelligenceConfigUpdateRequest,
  type ConfigStatus,
  type ProjectConfig,
  type IntelligenceConfig,
  type MemberConfig,
  type ProjectServices,
  type ProviderOption,
  type ScenarioDiagnosticsResponse,
  type DiagnosticCheck,
} from "../api/client";
import { type AgentEnvironmentStatusResponse } from "../api/client";
import i18n from "../i18n";
import { apiError, fakeApi, json, ME, SESSION, type Recorded } from "../repository/test/fakeApi";
import { fill } from "../test/fill";
import {
  configStatus as baseConfigStatus,
  projectConfig as baseProjectConfig,
  runtimeStatus,
} from "../test/factories";
import { renderWithProviders } from "../test/render";
import {
  type ScheduledCommandDraft,
  SetupPage,
  buildCharacterPayload,
  buildScheduledCommandExpression,
  buildTaskSchedules,
  createProjectSchema,
  createScheduledCommandDraft,
  draftToCron,
  getMemberFieldErrors,
  initialProjectValues,
  isValidCron,
  parseCharacterFields,
  parseCommandExpression,
  parseCron,
  quoteCommandArg,
  splitCommandLine,
  toProjectSetupRequest,
  toProjectUpdateRequest,
} from "./SetupPage";
import "../i18n";

const t = i18n.getFixedT("en");
const apiRoot = "/-/guildbotics/api";
const paths = {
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
  roles: "GET " + apiRoot + "/config/roles",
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
  gitConfig: "POST " + apiRoot + "/config/providers/branvil/git_config",
};

let routes: Parameters<typeof fakeApi>[0];
let http: ReturnType<typeof fakeApi>;
type Reply = ReturnType<typeof json>;

function matchesRoute({ method, path }: Recorded, route: string) {
  const key = method + " " + path;
  return route.endsWith("/") ? key.startsWith(route) : key === route;
}

function requests(route: string) {
  return http.requests.filter((request) => matchesRoute(request, route));
}

function writes<T>(route: string) {
  return requests(route).map(({ body }) => body as T);
}

function answerOnce(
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

function refusal(error: Error) {
  if (error instanceof ApiRequestError) {
    const status = error.code === "not_found" ? 404 : 409;
    return json(status, { code: error.code, message: error.message, context: error.context });
  }
  return json(500, { code: "test_error", message: error.message });
}

function defaultTeam() {
  return {
    project: { name: "Demo", language_code: "en", language_name: "English" },
    default_person_id: "",
    members: [{ person_id: "alice", name: "Alice", is_active: true, roles: ["product"] }],
  };
}

const CODE_HOST_GIT_CONFIG =
  '[credential "http://127.0.0.1:8866"]\n\thelper = "!guildbotics git-credential"';

beforeEach(() => {
  localStorage.clear();
  routes = {
    [paths.selectWorkspace]: json(200, configStatus()),
    [paths.decisionOptions]: json(200, { credential_present: true }),
    [paths.build]: json(200, environmentStatus()),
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
        resources: { memory_mib: 4096, cpus: 2 },
        network: { mode: "deny", allowed_domains: [], allow_local_network: false },
        dns: { nameservers: "host" },
      },
      filesystem_grants: { documents: [] },
      local_grants: { paths: [], deny: [] },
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
            problem: "",
          },
        ],
      }),
    ),
    [paths.project]: json(200, projectConfig({ description: "Demo project" })),
    [paths.providers]: json(200, PROVIDERS),
    [paths.avatar]: json(200, { avatar_timestamp: 2 }),
    [paths.roles]: json(200, {
      roles: [{ role_id: "product", summary: "Product", description: "" }],
    }),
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
    [paths.gitConfig]: json(200, { git_config: CODE_HOST_GIT_CONFIG }),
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

// Settings are written only by the save button. A test that proves nothing is
// written behind the user's back lets this much time pass on a fake clock, far
// beyond any autosave debounce, instead of waiting for it in real time.
const LONGER_THAN_ANY_AUTOSAVE_MS = 60_000;

function userOnFakeClock() {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  return userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
}

describe("SetupPage", () => {
  it("opens the requested member and provider account tab from a deep link", async () => {
    routes[paths.project] = json(200, projectConfig({ services: CODE_HOST_AND_SLACK }));
    renderSetupPage("/setup?section=members&person_id=alice&tab=slack");

    await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));
    expect(await screen.findByRole("heading", { name: "Alice" })).toBeInTheDocument();
    expect(await screen.findByRole("tab", { name: "Slack" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });

  it("opens a member's AI CLI slot from a sandbox alert link", async () => {
    renderSetupPage("/setup?section=members&person_id=alice&tab=intelligence&slot=default");

    await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));
    expect(screen.getByRole("tab", { name: t("setup.members.tabs.intelligence") })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(
      await screen.findByRole("button", { name: t("setup.intelligence.advanced") }),
    ).toHaveAttribute("aria-expanded", "true");
    expect(
      await screen.findByRole("link", { name: t("setup.intelligence.defaultCliAgent") }),
    ).toBeVisible();
  });

  it("opens the device access settings from an environment alert link", async () => {
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    renderSetupPage("/setup?section=environment&focus=grants-device");

    expect(
      await screen.findByRole("heading", { name: t("setup.agentEnvironment.title") }),
    ).toBeInTheDocument();
    expect(await screen.findByTestId("grants:device")).toBeInTheDocument();
  });

  it("groups shared settings before local status, login, and directories", async () => {
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    renderSetupPage("/setup?section=environment");

    const shared = await screen.findByRole("region", {
      name: t("setup.agentEnvironment.workspace.title"),
    });
    const device = screen.getByRole("region", { name: t("setup.agentEnvironment.scope.device") });
    const declaration = within(shared).getByTestId("agent-environment-declaration");
    const docs = within(shared).getByTestId("grants:document");
    const status = within(device).getByTestId("agent-environment");
    const login = within(device).getByRole("heading", {
      name: t("setup.intelligence.environment.toolLoginTitle"),
    });
    const dirs = within(device).getByTestId("grants:device");

    expect(
      declaration.compareDocumentPosition(docs) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(docs.compareDocumentPosition(status) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(status.compareDocumentPosition(login) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(login.compareDocumentPosition(dirs) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("links each AI CLI tool to its own login row and back to its settings", async () => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    renderSetupPage("/setup?section=intelligence");

    const link = (tool: string) =>
      screen.findByRole("link", {
        name: t("setup.intelligence.toolLoginLink", { tool }),
      });
    expect(await link("OpenAI Codex CLI")).toHaveAttribute(
      "href",
      "/setup?section=environment&focus=agent-environment-tool-codex",
    );
    await user.click(await link("Claude Code"));
    const back = await screen.findByRole("link", {
      name: t("setup.intelligence.environment.toolSettingsLink", { tool: "Claude Code" }),
    });
    expect(back.closest(".environment-tool-row")).toHaveAttribute("data-focused", "true");
    expect(back).toHaveAttribute(
      "href",
      "/setup?section=intelligence&focus=intelligence-tool-claude",
    );
    await user.click(back);
    expect(await link("Claude Code")).toBeVisible();
  });

  it.each([
    [new Error("Raw write error"), "setup.agentEnvironment.saveError"],
    [
      new ApiRequestError({
        code: "config_changed",
        message: "Raw revision conflict",
        context: {},
      }),
      "setup.agentEnvironment.staleSave",
    ],
  ])("shows the localized save failure near Save and retains the draft", async (error, message) => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    answerOnce(paths.saveIntelligences, refusal(error));
    renderSetupPage("/setup?section=environment");

    const memory = await screen.findByRole("textbox", {
      name: t("setup.intelligence.environment.declaration.memory"),
    });
    await user.clear(memory);
    await user.type(memory, "8192");
    const save = screen.getByRole("button", { name: t("setup.save.action") });
    await user.click(save);
    const header = within(save.closest(".setting-editor-header") as HTMLElement);
    expect(await header.findByRole("alert")).toHaveTextContent(t(message));
    expect(header.queryByText(error.message)).not.toBeInTheDocument();
    expect(memory).toHaveValue("8192");
  });

  it("shows on each provider why its key was refused until a call succeeds", async () => {
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    routes[paths.inferenceFailures] = json(200, {
      llm: {
        openai: { category: "credit", timestamp: "2026-10-08T10:00:00Z" },
        anthropic: { category: "rate_limit", timestamp: "2026-10-08T11:00:00Z" },
      },
      jev: null,
    });
    renderSetupPage("/setup?section=intelligence");

    const summary = (category: string, timestamp: string) =>
      t("setup.intelligence.inferenceFailure.summary", {
        reason: t(`setup.intelligence.inferenceFailure.categories.${category}`),
        time: new Date(timestamp).toLocaleString("en"),
        machine: "studio",
      });
    const openai = await screen.findByRole("button", { name: "OpenAI" });
    expect(openai).toHaveAccessibleDescription(
      expect.stringContaining(summary("credit", "2026-10-08T10:00:00Z")),
    );
    expect(screen.getByRole("button", { name: "Anthropic Claude" })).toHaveAccessibleDescription(
      expect.stringContaining(summary("rate_limit", "2026-10-08T11:00:00Z")),
    );
    // A provider whose latest call succeeded shows nothing.
    const prefix = t("setup.intelligence.inferenceFailure.summary", {
      reason: "|",
      time: "|",
    }).split("|")[0];
    expect(screen.getByRole("button", { name: "Google Gemini" })).not.toHaveAccessibleDescription(
      expect.stringContaining(prefix),
    );
  });

  it("keeps environment controls out of the intelligence advanced settings", async () => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    renderSetupPage("/setup?section=intelligence");

    await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));
    await screen.findByText(t("setup.intelligence.tabs.models"));

    expect(screen.queryByTestId("agent-environment")).not.toBeInTheDocument();
    expect(screen.queryByTestId("agent-environment-declaration")).not.toBeInTheDocument();
    expect(screen.queryByTestId("grants:document")).not.toBeInTheDocument();
    expect(screen.queryByTestId("grants:device")).not.toBeInTheDocument();
  });

  it("saves only environment settings against the revisions that were loaded", async () => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({ revisions: { "intelligences/agent_environment.yml": "env-1" } }),
    );
    renderSetupPage("/setup?section=environment");

    const memory = await screen.findByRole("textbox", {
      name: t("setup.intelligence.environment.declaration.memory"),
    });
    await user.clear(memory);
    await fill(user, memory, "8192");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body).toMatchObject({
      expected_revisions: { "intelligences/agent_environment.yml": "env-1" },
      agent_environment: { resources: { memory_mib: 8192, cpus: 2 } },
      filesystem_grants: { documents: [] },
      local_grants: { paths: [], deny: [] },
    });
    expect(body).not.toHaveProperty("model_mapping");
    expect(body).not.toHaveProperty("cli_agent_mapping");
    expect(body).not.toHaveProperty("brain_mapping");
  });

  it("keeps snapshot build as an immediate device action outside Save", async () => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    const missing = environmentStatus({
      snapshot: { state: "missing", name: "guildbotics-new", detail: "", output: [] },
    });
    routes[paths.environment] = json(200, missing);
    routes[paths.build] = json(200, {
      ...missing,
      snapshot: { state: "building", name: "guildbotics-new", detail: "", output: [] },
    });
    renderSetupPage("/setup?section=environment");

    await user.click(
      await screen.findByRole("button", { name: t("setup.intelligence.environment.build") }),
    );

    await waitFor(() => expect(requests(paths.build)).toHaveLength(1));
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("puts the integrations before the members whose accounts follow them", async () => {
    renderSetupPage("/setup");

    const integrations = await screen.findByRole("link", { name: t("setup.nav.integrations") });
    const members = screen.getByRole("link", { name: t("setup.nav.members") });

    expect(
      integrations.compareDocumentPosition(members) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("allows sidebar navigation after opening a members deep link", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members&tab=patrol");

    expect(await screen.findByText("Alice", { exact: true })).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "Workspace" }));

    expect(await screen.findByLabelText("Workspace")).toBeInTheDocument();
    expect(screen.queryByText("Alice", { exact: true })).not.toBeInTheDocument();
  });

  it("switches from settings mode to first setup mode when the selected workspace is unconfigured", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup");

    expect(await screen.findByRole("heading", { name: "Settings" })).toBeInTheDocument();

    answerOnce(
      paths.config,
      json(
        200,
        configStatus({
          cwd: "/empty-workspace",
          workspace: "/empty-workspace",
          config_dir: "/empty-workspace/.guildbotics/config",
          project_file_exists: false,
        }),
      ),
    );
    answerOnce(paths.team, refusal(new Error("project config missing")));

    await openWorkspace(user, "/empty-workspace");

    await waitFor(() =>
      expect(writes(paths.selectWorkspace)).toContainEqual({ workspace_dir: "/empty-workspace" }),
    );
    expect(await screen.findByRole("heading", { name: "First setup" })).toBeInTheDocument();
    expect(screen.getByText("Input progress: 1 of 4 sections completed")).toBeInTheDocument();
    expect(screen.getByLabelText("Workspace")).toHaveValue("/empty-workspace");
  });

  it("takes a typed server path in the browser only once it is entered", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup");
    const field = await screen.findByLabelText("Workspace");
    await waitFor(() => expect(field).toHaveValue("/workspace"));

    expect(
      screen.getByText(t("app.serverMachine.pathHint", { machine: "studio" }), { exact: false }),
    ).toBeInTheDocument();
    await user.clear(field);
    await user.type(field, "/srv/demo");
    // A partial path is never opened as a workspace.
    expect(requests(paths.selectWorkspace)).toHaveLength(0);

    await user.keyboard("{Enter}");

    await waitFor(() =>
      expect(writes(paths.selectWorkspace)).toContainEqual({ workspace_dir: "/srv/demo" }),
    );
    expect(requests(paths.selectWorkspace)).toHaveLength(1);
  });

  it("switches to a registered workspace picked from the list", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup");
    await waitFor(() => expect(screen.getByLabelText("Workspace")).toHaveValue("/workspace"));

    await user.click(
      screen.getByRole("link", { name: t("setup.device.registeredWorkspaces.title") }),
    );
    const list = await screen.findByRole("list", {
      name: t("setup.device.registeredWorkspaces.title"),
    });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).getByText(t("setup.device.registeredWorkspaces.active"))).toBeVisible();
    const other = within(rows[1]);
    expect(
      other.getByRole("button", {
        name: t("setup.device.registeredWorkspaces.remove", { path: "/other-workspace" }),
      }),
    ).toBeEnabled();
    await user.click(
      other.getByRole("button", {
        name: t("setup.device.registeredWorkspaces.select", { path: "/other-workspace" }),
      }),
    );

    await waitFor(() =>
      expect(writes(paths.selectWorkspace)).toContainEqual({ workspace_dir: "/other-workspace" }),
    );
  });

  it("names the server machine beside the device settings", async () => {
    renderSetupPage("/setup?section=device");

    const badge = await screen.findByLabelText(
      t("app.serverMachine.tooltip", { machine: "studio" }),
    );
    expect(badge).toHaveTextContent("studio");
    expect(badge.parentElement).toContainElement(
      screen.getByRole("heading", { name: t("setup.device.title") }),
    );
  });

  it("drops the previous workspace API key status after switching to an unconfigured workspace", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup");

    expect(await screen.findByRole("heading", { name: "Settings" })).toBeInTheDocument();
    // The configured workspace has a stored OpenAI key.
    await waitFor(() => expect(requests(paths.project)).not.toHaveLength(0));

    routes[paths.config] = json(
      200,
      configStatus({
        cwd: "/empty-workspace",
        workspace: "/empty-workspace",
        config_dir: "/empty-workspace/.guildbotics/config",
        project_file_exists: false,
      }),
    );
    routes[paths.team] = refusal(new Error("project config missing"));

    await openWorkspace(user, "/empty-workspace");

    expect(await screen.findByRole("heading", { name: "First setup" })).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "LLM / AI CLI tools" }));
    expect(await screen.findByText(t("setup.intelligence.defaultProvider"))).toBeInTheDocument();

    // The new workspace stores no key yet, so no provider may claim otherwise
    // and the section explains what is still missing.
    expect(screen.queryByText(t("setup.intelligence.apiKeyConfigured"))).not.toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.apiKeyRequiredTitle"))).toBeInTheDocument();
    expect(screen.getByText("Input progress: 1 of 4 sections completed")).toBeInTheDocument();
  });

  it("completes the LLM section in first setup once the selected provider key is typed", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");

    await screen.findByRole("heading", { name: "First setup" });
    await user.click(screen.getByRole("link", { name: "LLM / AI CLI tools" }));

    // Selecting a provider and an AI CLI tool is not enough on its own.
    expect(
      await screen.findByText(t("setup.intelligence.apiKeyRequiredTitle")),
    ).toBeInTheDocument();
    expect(screen.getByText("Input progress: 1 of 4 sections completed")).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", {
        name: t("setup.intelligence.apiKeyButtonLabel", { provider: "OpenAI" }),
      }),
    );
    await fill(user, await screen.findByLabelText("OpenAI API key"), "sk-test");

    await waitFor(() =>
      expect(
        screen.queryByText(t("setup.intelligence.apiKeyRequiredTitle")),
      ).not.toBeInTheDocument(),
    );
    expect(screen.getByText("Input progress: 2 of 4 sections completed")).toBeInTheDocument();
  });

  it("keeps the stored key valid for the LLM section of a configured workspace", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup");

    expect(await screen.findByRole("heading", { name: "Settings" })).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "LLM / AI CLI tools" }));

    expect(await screen.findByText(t("setup.intelligence.defaultProvider"))).toBeInTheDocument();
    // The stored OpenAI key counts as configured without retyping it.
    expect(screen.getByText(t("setup.intelligence.apiKeyConfigured"))).toBeInTheDocument();
    expect(screen.queryByText(t("setup.intelligence.apiKeyRequiredTitle"))).not.toBeInTheDocument();
  });

  it("switches from first setup mode to settings mode when the selected workspace is configured", async () => {
    const user = userEvent.setup();
    answerOnce(
      paths.config,
      json(
        200,
        configStatus({
          cwd: "/empty-workspace",
          workspace: "/empty-workspace",
          config_dir: "/empty-workspace/.guildbotics/config",
          project_file_exists: false,
        }),
      ),
    );
    renderSetupPage("/setup");

    expect(await screen.findByRole("heading", { name: "First setup" })).toBeInTheDocument();

    answerOnce(
      paths.config,
      json(
        200,
        configStatus({
          cwd: "/configured-workspace",
          workspace: "/configured-workspace",
          config_dir: "/configured-workspace/.guildbotics/config",
          project_file_exists: true,
        }),
      ),
    );
    answerOnce(
      paths.project,
      json(
        200,
        projectConfig({
          config_dir: "/configured-workspace/.guildbotics/config",
          description: "Configured workspace",
        }),
      ),
    );
    answerOnce(
      paths.team,
      json(200, {
        project: { language_code: "en" },
        default_person_id: "",
        members: [{ person_id: "bob", name: "Bob", is_active: true }],
      }),
    );

    await openWorkspace(user, "/configured-workspace");

    await waitFor(() =>
      expect(writes(paths.selectWorkspace)).toContainEqual({
        workspace_dir: "/configured-workspace",
      }),
    );
    expect(await screen.findByRole("heading", { name: "Settings" })).toBeInTheDocument();
    expect(screen.getByLabelText("Workspace")).toHaveValue("/configured-workspace");
  });

  it("offers force stop when workspace switching is blocked by active work", async () => {
    const user = userEvent.setup();
    answerOnce(
      paths.selectWorkspace,
      refusal(
        new ApiRequestError({
          code: "workspace_switch_blocked_by_active_work",
          message: "Service or command work is still running.",
          context: {},
        }),
      ),
      json(200, configStatus()),
    );
    renderSetupPage("/setup");

    expect(await screen.findByRole("heading", { name: "Settings" })).toBeInTheDocument();

    await openWorkspace(user, "/busy-workspace");

    expect(await screen.findByText(t("setup.workspaceSwitchBlocked.body"))).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.workspaceSwitchBlocked.force") }));

    await waitFor(() => expect(writes(paths.stop)).toContainEqual({ force: true }));
    await waitFor(() => expect(requests(paths.selectWorkspace)).toHaveLength(2));
    expect(writes(paths.selectWorkspace).at(-1)).toEqual({ workspace_dir: "/busy-workspace" });
  });

  it("renders the first-setup required progress and project section fields", async () => {
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");

    expect(await screen.findByRole("heading", { name: "First setup" })).toBeInTheDocument();
    expect(screen.getByText("Input progress: 1 of 4 sections completed")).toBeInTheDocument();
    expect(screen.getByText(t("setup.saveMode.manual"))).toBeInTheDocument();

    await waitFor(() => expect(screen.getByLabelText("Workspace")).toHaveValue("/workspace"));
    // In first-setup mode the existing project config is not loaded, so the
    // description starts empty.
    expect(screen.getByLabelText("Project description")).toHaveValue("");
    expect(screen.getByText(t("setup.project.agentLanguage"))).toBeInTheDocument();
  });

  it("opens this machine's section before the project is saved", async () => {
    // The machine-scoped section does not belong to a workspace, so it cannot
    // wait for a saved project.
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");
    await screen.findByRole("heading", { name: "First setup" });

    await user.click(screen.getByRole("link", { name: t("setup.nav.device") }));

    expect(
      await screen.findByText(t("setup.device.registeredWorkspaces.body")),
    ).toBeInTheDocument();
  });

  it("lists only the sections that can be opened", async () => {
    // A nav entry that leaves the screen where it was reads as a broken app,
    // so sections the first-setup flow does not serve are not offered.
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");
    await screen.findByRole("heading", { name: "First setup" });

    expect(screen.getByRole("link", { name: t("setup.nav.device") })).toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: t("setup.nav.environment") }),
    ).not.toBeInTheDocument();
  });

  it("follows a section link while the page is already open", async () => {
    // A link into Settings (a system alert's setup target) changes only the
    // search params and never remounts the page, so the open section must
    // track the URL rather than a mount-time copy of it.
    const user = userEvent.setup();
    renderWithProviders(
      <>
        <Notifications />
        <Link to="/setup?section=project">open project from outside</Link>
        <SetupPage />
      </>,
      { router: "memory", initialPath: "/setup?section=device" },
    );
    expect(
      await screen.findByRole("heading", { name: t("setup.device.title") }),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "open project from outside" }));

    expect(
      await screen.findByRole("heading", { name: t("setup.project.title") }),
    ).toBeInTheDocument();
  });

  it("shows the LLM provider and AI CLI tool selection with API-key availability", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");

    await screen.findByRole("heading", { name: "First setup" });
    await user.click(screen.getByRole("link", { name: "LLM / AI CLI tools" }));

    expect(await screen.findByText(t("setup.intelligence.defaultProvider"))).toBeInTheDocument();
    // The provider buttons expose the provider label as their accessible name;
    // anchor the OpenAI match so it is not confused with the "OpenAI Codex CLI"
    // agent button.
    expect(screen.getByRole("button", { name: /^OpenAI$/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /^Anthropic Claude$/ })).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", {
        name: t("setup.intelligence.apiKeyButtonLabel", { provider: "OpenAI" }),
      }),
    );

    const keyInput = await screen.findByLabelText("OpenAI API key");
    await fill(user, keyInput, "sk-test");
    expect(keyInput).toHaveValue("sk-test");

    expect(screen.getByRole("button", { name: "OpenAI Codex CLI" })).toBeEnabled();
    // Not logged in on this device is a warning on the card, not a block:
    // which tools can be chosen is the catalog's and the same on every device.
    expect(screen.getByRole("button", { name: "Claude Code" })).toBeEnabled();
    expect(
      screen.getByText(
        t("setup.intelligence.environment.toolCredentialsMissing", { machine: "studio" }),
      ),
    ).toBeInTheDocument();
  });

  it("offers only the tools the isolated agent environment provisions", async () => {
    const user = userEvent.setup();
    routes[paths.environment] = json(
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
            problem: "",
          },
          {
            name: "grok",
            label: "Grok Build",
            members: [],
            config_reference: "cli_agents/grok/default.yml",
            provisioned: false,
            credentials_saved: false,
            authentication_failed: false,
            usage_supported: false,
            usage_check: null,
            login_command: "/Users/me/.guildbotics/bin/guildbotics environment login grok",
            problem: "Grok Build is not provisioned in the agent environment yet.",
          },
        ],
      }),
    );
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");

    await screen.findByRole("heading", { name: "First setup" });
    await user.click(screen.getByRole("link", { name: "LLM / AI CLI tools" }));

    expect(await screen.findByRole("button", { name: "OpenAI Codex CLI" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Grok Build" })).toBeDisabled();
    expect(
      screen.getByText(t("setup.intelligence.environment.toolNotProvisioned")),
    ).toBeInTheDocument();
  });

  it("shows Slack as the only integration", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup?section=integrations");
    const chat = await screen.findByRole("combobox", { name: t("setup.integrations.chat") });
    expect(screen.getAllByRole("combobox")).toEqual([chat]);
    await user.click(chat);
    expect((await screen.findAllByRole("option")).map((option) => option.textContent)).toEqual([
      t("setup.integrations.none"),
      "Slack",
    ]);
  });

  it("saves Slack without replacing the workspace's code and ticket services", async () => {
    const user = userEvent.setup();
    const internal = { name: "branvil" };
    routes[paths.project] = json(
      200,
      projectConfig({ services: { code_hosting_service: internal, ticket_service: internal } }),
    );
    renderSetupPage("/setup?section=integrations");
    await chooseSlack(user);
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(writes<ProjectConfigUpdateRequest>(paths.saveProject)[0].services).toEqual(
      CODE_HOST_AND_SLACK,
    );
  });

  it("displays the Git credential helper in this machine's settings", async () => {
    renderSetupPage("/setup?section=device", false, true);
    const config = await screen.findByLabelText(t("setup.device.git.title"));
    expect(config).toHaveTextContent('helper = "!guildbotics git-credential"');
  });

  it("navigates between sections with the next and back buttons", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = refusal(
      new ApiRequestError({ code: "not_found", message: "missing", context: {} }),
    );
    renderSetupPage("/setup");

    await screen.findByRole("heading", { name: "First setup" });
    await waitFor(() => expect(screen.getByLabelText("Workspace")).toHaveValue("/workspace"));

    // The Next button stays disabled until the current section is complete, so
    // fill in the required project description.
    await fill(user, screen.getByLabelText("Project description"), "Demo project");
    const nextButton = screen.getByRole("button", { name: t("setup.status.next") });
    await waitFor(() => expect(nextButton).toBeEnabled());

    await user.click(nextButton);
    expect(await screen.findByText(t("setup.intelligence.defaultProvider"))).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.status.back") }));
    expect(await screen.findByLabelText("Workspace")).toBeInTheDocument();
  });

  it("saves an existing project through updateProjectConfig when asked to", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup");

    const description = await screen.findByLabelText("Project description");
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await user.clear(description);
    await fill(user, description, "Updated description");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(writes<ProjectConfigUpdateRequest>(paths.saveProject)[0]).toMatchObject({
      description: "Updated description",
      expected_revisions: { "team/project.yml": "abc123" },
    });
    expect(requests(paths.init)).toHaveLength(0);
  });

  it("does not write while the user is only typing", async () => {
    const user = userOnFakeClock();
    renderSetupPage("/setup");

    const description = await screen.findByLabelText("Project description");
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await user.clear(description);
    await user.type(description, "Half a thou");

    await vi.advanceTimersByTimeAsync(LONGER_THAN_ANY_AUTOSAVE_MS);
    expect(requests(paths.saveProject)).toHaveLength(0);
  });

  it("does not save when the form has a validation error", async () => {
    const user = userOnFakeClock();
    renderSetupPage("/setup");

    const description = await screen.findByLabelText("Project description");
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await user.clear(description);
    await saveSection(user);

    await vi.advanceTimersByTimeAsync(LONGER_THAN_ANY_AUTOSAVE_MS);
    expect(requests(paths.saveProject)).toHaveLength(0);
  });

  it("rebuilds the form when its snapshot is read in another workspace", async () => {
    const user = userEvent.setup();
    const { queryClient } = renderSetupPage("/setup");
    const description = await screen.findByLabelText("Project description");
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await user.clear(description);
    await fill(user, description, "Typed for this workspace");

    // Another workspace, set up alike, is opened elsewhere, and its snapshot
    // arrives before the status does.
    routes[paths.project] = json(
      200,
      projectConfig({ description: "Demo project", config_dir: "/other/.guildbotics/config" }),
    );
    await queryClient.refetchQueries({ queryKey: ["project-config"] });

    await waitFor(() => expect(description).toHaveValue("Demo project"));
    // Until the status agrees, the screen shows one workspace and holds the
    // other's snapshot: nothing typed meanwhile can be saved.
    expect(screen.queryByRole("button", { name: t("setup.save.action") })).not.toBeInTheDocument();
    await fill(user, description, " typed while the status lags");

    routes[paths.config] = json(
      200,
      configStatus({
        project_file_exists: true,
        workspace: "/other",
        config_dir: "/other/.guildbotics/config",
      }),
    );
    await queryClient.refetchQueries({ queryKey: ["config"] });
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(writes<ProjectConfigUpdateRequest>(paths.saveProject)[0]).toMatchObject({
      config_dir: "/other/.guildbotics/config",
      description: "Demo project",
    });
  });

  it("saves twice in a row without colliding with its own first save", async () => {
    // The second save must not carry the revision the first one replaced: that
    // would report a conflict with another edit where there is none, and
    // throw the second edit away.
    const user = userEvent.setup();
    // Stand in for the file the save actually changes, so a later read of it
    // reports what the save left rather than what it replaced.
    routes[paths.saveProject] = async () => {
      routes[paths.project] = json(
        200,
        projectConfig({ revisions: { "team/project.yml": "after-first-save" } }),
      );
      return json(200, configWriteResponse({ "team/project.yml": "after-first-save" }));
    };
    renderSetupPage("/setup");

    const description = await screen.findByLabelText("Project description");
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await user.clear(description);
    await fill(user, description, "First");
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));

    await user.clear(description);
    await fill(user, description, "Second");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(2));
    expect(writes<ProjectConfigUpdateRequest>(paths.saveProject)[1]).toMatchObject({
      expected_revisions: { "team/project.yml": "after-first-save" },
    });
  });

  it("keeps a failed save beside the clicked Save button until retry", async () => {
    const user = userEvent.setup();
    answerOnce(paths.saveProject, refusal(new Error("Workspace write failed")));
    renderSetupPage("/setup?section=integrations");
    const save = await screen.findByRole("button", { name: t("setup.save.action") });
    const card = within(save.closest(".mantine-Card-root")! as HTMLElement);
    await user.click(save);
    const alert = await card.findByRole("alert");
    expect(alert).toHaveTextContent(t("setup.saveErrorTitle"));
    expect(alert).toHaveTextContent("Workspace write failed");
    await user.click(screen.getByRole("link", { name: t("setup.nav.project") }));
    expect(screen.queryByText(t("setup.saveErrorTitle"))).not.toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: t("setup.nav.integrations") }));
    await user.click(await screen.findByRole("button", { name: t("setup.save.action") }));
    expect(await screen.findByText(t("setup.save.saved"))).toHaveAttribute("role", "status");
    expect(screen.queryByText(t("setup.saveErrorTitle"))).not.toBeInTheDocument();
  });

  it("reloads instead of resending when the save is refused as stale", async () => {
    // Another edit (the member CLI, another browser) arrived while this
    // screen was open. Re-sending the form is exactly the overwrite the
    // backend refused, so the screen takes the current content instead.
    const user = userEvent.setup();
    answerOnce(
      paths.saveProject,
      refusal(
        new ApiRequestError({
          code: "config_changed",
          message: "changed since it was read",
          context: { path: "config/team/project.yml", revisions: {} },
        }),
      ),
    );
    renderSetupPage("/setup");

    const description = await screen.findByLabelText("Project description");
    await waitFor(() => expect(description).toHaveValue("Demo project"));
    await user.clear(description);
    await fill(user, description, "From the stale screen");
    routes[paths.project] = json(200, projectConfig({ description: "From elsewhere" }));
    await saveSection(user);

    expect(await screen.findByText(t("setup.staleSave.title"))).toBeInTheDocument();
    await waitFor(() => expect(description).toHaveValue("From elsewhere"));
    expect(requests(paths.saveProject)).toHaveLength(1);
  });

  it("renders the verification section and runs diagnostics", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(
      200,
      projectConfig({ services: { ticket_service: CODE_HOST_AND_SLACK.ticket_service } }),
    );
    routes[paths.diagnostics] = json(200, scenarioResponse());
    renderSetupPage("/setup?section=verification");

    await screen.findByRole("heading", { name: t("setup.verification.title") });

    expect(await screen.findByText(t("overview.ready"))).toBeInTheDocument();
    expect(screen.getByText("1")).toBeInTheDocument();
    const status = (key: string) => screen.getByText(t(key)).nextElementSibling;
    await waitFor(() => expect(status("setup.verification.tickets")).toHaveTextContent("Hub"));
    expect(status("setup.verification.codeHosting")).toHaveTextContent(t("overview.disabled"));
    expect(status("setup.integrations.chat")).toHaveTextContent(t("overview.disabled"));

    await user.click(screen.getByRole("button", { name: t("overview.scenarioDiagnostics.run") }));

    await waitFor(() => expect(requests(paths.diagnostics)).toHaveLength(1));
    const result = await screen.findByText(t("overview.scenarioDiagnostics.ok"));
    const run = screen.getByRole("button", { name: t("overview.scenarioDiagnostics.run") });
    expect(run.compareDocumentPosition(result) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(
      result.compareDocumentPosition(status("setup.verification.tickets")!) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("renders warning and error scenario checks in verification section", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(200, projectConfig({ github_enabled: true }));
    routes[paths.diagnostics] = json(
      200,
      scenarioResponse({
        ok: false,
        checks: [
          diagnosticCheck({ status: "ok", code: "config_load" }),
          diagnosticCheck({
            status: "warning",
            section: "slack",
            code: "slack_missing",
            message: "Slack token is not configured",
          }),
          diagnosticCheck({
            status: "error",
            section: "llm",
            code: "llm_missing",
            message: "LLM API key is missing",
          }),
        ],
      }),
    );
    renderSetupPage("/setup?section=verification");

    const runBtn = await screen.findByRole("button", {
      name: t("overview.scenarioDiagnostics.run"),
    });
    await user.click(runBtn);

    const results = await screen.findByRole("list", { name: t("setup.verification.results") });
    expect(within(results).getAllByRole("listitem")).toHaveLength(3);
    expect((await screen.findAllByText("Slack token is not configured")).length).toBeGreaterThan(0);
    expect(screen.getAllByText("LLM API key is missing").length).toBeGreaterThan(0);
    expect(screen.queryByText(t("overview.scenarioDiagnostics.ok"))).not.toBeInTheDocument();
  });

  it.each(["authentication", "credit", "rate_limit"])(
    "explains an LLM live check refused for %s by why",
    async (category) => {
      const user = userEvent.setup();
      routes[paths.project] = json(200, projectConfig({ github_enabled: true }));
      routes[paths.diagnostics] = json(
        200,
        scenarioResponse({
          ok: false,
          checks: [
            diagnosticCheck({
              status: "error",
              section: "llm",
              code: "llm_live_call",
              message: "LLM live check failed: The inference call failed (RateLimitError).",
              context: { provider: "openai", error_type: "RateLimitError", category },
            }),
          ],
        }),
      );
      renderSetupPage("/setup?section=verification");

      await user.click(
        await screen.findByRole("button", { name: t("overview.scenarioDiagnostics.run") }),
      );

      expect(
        (
          await screen.findAllByText(
            t(`overview.diagnosticChecks.llm_live_call.categories.${category}`),
          )
        ).length,
      ).toBeGreaterThan(0);
      expect(
        screen.queryByText(t("overview.diagnosticChecks.llm_live_call.description")),
      ).not.toBeInTheDocument();
    },
  );

  it("names the server machine in a check of what that machine holds", async () => {
    // "This machine" is the server's, not the browser's: the check says which.
    const user = userEvent.setup();
    routes[paths.project] = json(200, projectConfig({ github_enabled: true }));
    routes[paths.diagnostics] = json(
      200,
      scenarioResponse({
        ok: false,
        checks: [
          diagnosticCheck({
            status: "error",
            section: "github",
            code: "provider_secret",
            target: "GITHUB_TOKEN",
            message: "GITHUB_TOKEN is missing",
          }),
        ],
      }),
    );
    renderSetupPage("/setup?section=verification");

    await user.click(
      await screen.findByRole("button", { name: t("overview.scenarioDiagnostics.run") }),
    );

    const description = t("overview.diagnosticChecks.provider_secret.description", {
      target: "GITHUB_TOKEN",
      machine: "studio",
    });
    expect(description).toContain("studio");
    expect((await screen.findAllByText(description)).length).toBeGreaterThan(0);
  });

  it("shows an alert when scenario diagnostics fail in verification section", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(200, projectConfig({ github_enabled: true }));
    routes[paths.diagnostics] = refusal(new Error("scenario blew up"));
    renderSetupPage("/setup?section=verification");

    const runBtn = await screen.findByRole("button", {
      name: t("overview.scenarioDiagnostics.run"),
    });
    await user.click(runBtn);

    expect(await screen.findByText(t("overview.scenarioDiagnostics.failed"))).toBeInTheDocument();
    expect(screen.getByText("scenario blew up")).toBeInTheDocument();
  });
});

/** Open `path` as the workspace, the way the user takes a typed server path. */
async function openWorkspace(user: ReturnType<typeof userEvent.setup>, path: string) {
  const field = screen.getByLabelText("Workspace");
  // The open workspace arrives with the config; replacing it before then
  // would type after it.
  await waitFor(() => expect(field).not.toHaveValue(""));
  await user.clear(field);
  await user.type(field, `${path}{Enter}`);
}

function renderSetupPage(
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

function environmentStatus(
  overrides: Partial<AgentEnvironmentStatusResponse> = {},
): AgentEnvironmentStatusResponse {
  return {
    runtime: {
      available: true,
      reason: "",
      version: "0.6.17",
      home: "/Users/me/.guildbotics/data/msb",
    },
    resources: { memory_mib: 4096, cpus: 2 },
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
        problem: "No credentials are saved for Claude Code on this device.",
      },
    ],
    access: { documents: [], paths: [], denied: [] },
    members: [],
    ...overrides,
  };
}

const PROVIDERS: ProviderOption[] = [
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
const CODE_HOST_AND_SLACK: ProjectServices = {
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
    roles: ["product"],
    speaking_style: "Professional",
    relationships: "",
    character: {},
    accounts: {},
    chat_channels: [],
    chat_channel_participation: {},
    routine_commands: [],
    task_schedules: [],
  };
}

function configWriteResponse(revisions: Record<string, string> = {}) {
  return { revisions };
}

type ProjectFormValues = Parameters<typeof toProjectSetupRequest>[0];
type MemberFormValues = Parameters<typeof getMemberFieldErrors>[0];

function baseProjectValues(overrides: Partial<ProjectFormValues> = {}): ProjectFormValues {
  return {
    workspaceDir: "/workspace",
    language: "en",
    description: "Demo project",
    llmApiType: "openai",
    cliAgent: "codex",
    providerApiKeys: {},
    services: {},
    ...overrides,
  };
}

function baseMemberValues(overrides: Partial<MemberFormValues> = {}): MemberFormValues {
  return {
    personType: "human",
    personId: "alice",
    personName: "Alice",
    chatChannels: [],
    isChatChannel: (reference) => reference.trim() !== "",
    roles: ["product"],
    speakingStyle: "Professional",
    characterArchetype: "manager",
    characterTraits: ["organized"],
    characterInterests: ["planning"],
    characterJoinWhenText: "When planning is needed",
    characterAvoidWhenText: "When chatting",
    characterContributionText: "Clarify next actions",
    existingPersonIds: [],
    originalPersonId: null,
    ...overrides,
  };
}

function configStatus(overrides: Partial<ConfigStatus> = {}) {
  return baseConfigStatus({ project_file_exists: false, ...overrides });
}

function projectConfig(overrides: Partial<ProjectConfig> & { github_enabled?: boolean } = {}) {
  return baseProjectConfig({
    revisions: { "team/project.yml": "abc123" },
    description: "Existing project",
    ...overrides,
  });
}

function commandOption(overrides: Partial<CommandOption> = {}): CommandOption {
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

function firstError(
  result: ReturnType<ReturnType<typeof createProjectSchema>["safeParse"]>,
  path: string,
) {
  if (result.success) {
    return undefined;
  }
  return result.error.issues.find((issue) => issue.path.join(".") === path)?.message;
}

function scenarioResponse(
  overrides: Partial<ScenarioDiagnosticsResponse> = {},
): ScenarioDiagnosticsResponse {
  const checks = overrides.checks ?? [diagnosticCheck({ status: "ok", code: "config_load" })];
  return {
    ok: overrides.ok ?? true,
    checks,
  };
}

function diagnosticCheck(overrides: Partial<DiagnosticCheck> = {}): DiagnosticCheck {
  return {
    section: "config",
    code: "config_load",
    status: "ok",
    message: "ok",
    target: "",
    person_id: "",
    context: {},
    ...overrides,
  };
}

describe("createProjectSchema", () => {
  const schema = createProjectSchema(t);

  it("requires a workspace", () => {
    const result = schema.safeParse(baseProjectValues({ workspaceDir: "" }));
    expect(firstError(result, "workspaceDir")).toBe(t("setup.validation.workspaceRequired"));
  });

  it("requires a project description", () => {
    const result = schema.safeParse(baseProjectValues({ description: "   " }));
    expect(firstError(result, "description")).toBe(t("setup.validation.descriptionRequired"));
  });

  it("accepts a project that uses no service", () => {
    expect(schema.safeParse(baseProjectValues({ services: {} })).success).toBe(true);
  });

  it("accepts the code host without a second workspace selection", () => {
    expect(
      schema.safeParse(
        baseProjectValues({
          services: { ticket_service: { name: "branvil" } },
        }),
      ).success,
    ).toBe(true);
  });

  it("accepts every chosen provider with valid items", () => {
    expect(schema.safeParse(baseProjectValues({ services: CODE_HOST_AND_SLACK })).success).toBe(
      true,
    );
  });
});

describe("initialProjectValues", () => {
  it("ignores legacy browser-stored workspace when no config exists", () => {
    localStorage.setItem("guildbotics.workspace", "/legacy-workspace");
    const values = initialProjectValues(undefined, "ja", null, undefined);
    expect(values).toMatchObject({
      workspaceDir: "",
      language: "ja",
      description: "",
      llmApiType: "openai",
      cliAgent: "codex",
      services: {},
    });
  });

  it("derives workspace from config status", () => {
    const values = initialProjectValues(configStatus(), "en", null, undefined);
    expect(values.workspaceDir).toBe("/workspace");
    expect("envFileOption" in values).toBe(false);
  });

  it("uses the project language when the project file exists", () => {
    const values = initialProjectValues(
      configStatus({ project_file_exists: true }),
      "en",
      "ja",
      undefined,
    );
    expect(values.language).toBe("ja");
  });

  it("hydrates from an existing project config without exposing API keys", () => {
    const values = initialProjectValues(
      configStatus(),
      "en",
      null,
      projectConfig({
        language: "ja",
        description: "Existing",
        services: CODE_HOST_AND_SLACK,
      }),
    );
    expect(values.language).toBe("ja");
    expect(values.description).toBe("Existing");
    expect(values.services).toEqual(CODE_HOST_AND_SLACK);
    expect(values.providerApiKeys).toEqual({});
  });
});

describe("toProjectSetupRequest", () => {
  it("sends the chosen services as the form holds them", () => {
    const request = toProjectSetupRequest(baseProjectValues({ services: CODE_HOST_AND_SLACK }));
    expect(request).not.toHaveProperty("env_file_path");
    expect(request).not.toHaveProperty("env_file_option");
    expect(request.config_dir).toBe("/workspace/.guildbotics/config");
    expect(request.services).toEqual(CODE_HOST_AND_SLACK);
  });

  it("sends no service when none is chosen", () => {
    expect(toProjectSetupRequest(baseProjectValues()).services).toEqual({});
  });
});

describe("toProjectUpdateRequest", () => {
  const snapshot = projectConfig();

  it("omits empty API keys so existing secrets are preserved", () => {
    const request = toProjectUpdateRequest(
      baseProjectValues({ providerApiKeys: { openai: "", gemini: "" } }),
      configStatus(),
      snapshot,
    );
    expect(request.provider_api_keys).toEqual({});
  });

  it("forwards non-empty API keys", () => {
    const request = toProjectUpdateRequest(
      baseProjectValues({ providerApiKeys: { openai: "sk-new" } }),
      configStatus(),
      snapshot,
    );
    expect(request.provider_api_keys).toEqual({ openai: "sk-new" });
  });

  it("sends the chosen services against the revisions it was composed against", () => {
    const request = toProjectUpdateRequest(
      baseProjectValues({ services: CODE_HOST_AND_SLACK }),
      configStatus(),
      snapshot,
    );
    expect(request.services).toEqual(CODE_HOST_AND_SLACK);
    expect(request.expected_revisions).toEqual(snapshot.revisions);
  });
});

describe("getMemberFieldErrors", () => {
  it("returns no errors for a valid human member without GitHub auth", () => {
    const errors = getMemberFieldErrors(baseMemberValues({ personType: "human" }), t);
    expect(errors).toEqual({});
  });

  it("does not require agent profile fields for human members", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "human",
        speakingStyle: "",
        characterArchetype: "",
        characterTraits: [],
        characterInterests: [],
        characterJoinWhenText: "",
        characterAvoidWhenText: "",
        characterContributionText: "",
      }),
      t,
    );
    expect(errors.speakingStyle).toBeUndefined();
    expect(errors.characterArchetype).toBeUndefined();
    expect(errors.characterTraits).toBeUndefined();
    expect(errors.characterInterests).toBeUndefined();
    expect(errors.characterJoinWhenText).toBeUndefined();
    expect(errors.characterAvoidWhenText).toBeUndefined();
    expect(errors.characterContributionText).toBeUndefined();
  });

  it("flags missing core member fields", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "agent",
        personId: "",
        personName: "",
        roles: [],
        speakingStyle: "",
        characterArchetype: "",
        characterTraits: [],
        characterInterests: [],
        characterJoinWhenText: "",
        characterAvoidWhenText: "",
        characterContributionText: "",
      }),
      t,
    );
    expect(errors.personId).toBe(t("setup.validation.memberIdRequired"));
    expect(errors.personName).toBe(t("setup.validation.memberNameRequired"));
    expect(errors.roles).toBe(t("setup.validation.memberRolesRequired"));
    expect(errors.speakingStyle).toBe(t("setup.validation.memberSpeakingStyleRequired"));
    expect(errors.characterArchetype).toBe(t("setup.validation.memberCharacterArchetypeRequired"));
    expect(errors.characterTraits).toBe(t("setup.validation.memberCharacterTraitsRequired"));
    expect(errors.characterInterests).toBe(t("setup.validation.memberCharacterInterestsRequired"));
    expect(errors.characterJoinWhenText).toBe(
      t("setup.validation.memberCharacterJoinWhenRequired"),
    );
    expect(errors.characterAvoidWhenText).toBe(
      t("setup.validation.memberCharacterAvoidWhenRequired"),
    );
    expect(errors.characterContributionText).toBe(
      t("setup.validation.memberCharacterContributionRequired"),
    );
  });

  it("rejects invalid and duplicate member ids", () => {
    expect(getMemberFieldErrors(baseMemberValues({ personId: "Has Space" }), t).personId).toBe(
      t("setup.validation.memberIdInvalid"),
    );
    expect(
      getMemberFieldErrors(
        baseMemberValues({
          personId: "bob",
          existingPersonIds: ["bob"],
          originalPersonId: "alice",
        }),
        t,
      ).personId,
    ).toBe(t("setup.validation.memberIdDuplicate"));
  });

  it("rejects a chat channel the project's chat does not accept", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "agent",
        chatChannels: ["general", "not ok"],
        isChatChannel: (reference) => !reference.includes(" "),
      }),
      t,
    );
    expect(errors.chatChannels).toBe(t("setup.validation.chatChannelsInvalid"));
  });

  it("accepts chat channels the project's chat accepts", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "agent",
        chatChannels: ["general", "開発"],
        isChatChannel: () => true,
      }),
      t,
    );
    expect(errors.chatChannels).toBeUndefined();
  });
});

describe("character payload round trip", () => {
  it("parses list fields and preserves extra character fields", () => {
    const parsed = parseCharacterFields({
      archetype: "manager",
      traits: [" organized ", "", "strategic"],
      interests: ["planning"],
      conversation_preferences: {
        join_when: ["When planning"],
        avoid_when: ["When chatting"],
        contribution_style: ["Clarify"],
        custom_pref: "keep me",
      },
      extra_top_level: { nested: true },
    });
    expect(parsed.archetype).toBe("manager");
    expect(parsed.traits).toEqual(["organized", "strategic"]);
    expect(parsed.joinWhen).toEqual(["When planning"]);
    expect(parsed.extras).toEqual({
      extra_top_level: { nested: true },
      conversation_preferences: { custom_pref: "keep me" },
    });
  });

  it("handles a malformed character object gracefully", () => {
    const parsed = parseCharacterFields({
      traits: "not-a-list" as unknown as string[],
      conversation_preferences: 42 as unknown as Record<string, unknown>,
    });
    expect(parsed.archetype).toBe("");
    expect(parsed.traits).toEqual([]);
    expect(parsed.joinWhen).toEqual([]);
  });

  it("rebuilds a payload that preserves extras and drops empty lists", () => {
    const parsed = parseCharacterFields({
      archetype: "manager",
      traits: ["organized"],
      interests: ["planning"],
      conversation_preferences: {
        join_when: ["When planning"],
        custom_pref: "keep me",
      },
      extra_top_level: "x",
    });
    const payload = buildCharacterPayload({ ...parsed, avoidWhen: [], contributionStyle: [] });
    expect(payload.archetype).toBe("manager");
    expect(payload.traits).toEqual(["organized"]);
    expect(payload.extra_top_level).toBe("x");
    expect(payload.conversation_preferences).toEqual({
      custom_pref: "keep me",
      join_when: ["When planning"],
    });
  });
});

describe("patrol / schedule helpers", () => {
  it("creates a catalog draft when a command is supplied", () => {
    const draft = createScheduledCommandDraft("workflows/ticket_driven_workflow");
    expect(draft.commandMode).toBe("catalog");
    expect(draft.command).toBe("workflows/ticket_driven_workflow");
    expect(draft.scheduleMode).toBe("daily");
    expect(draft.cron).toBe("0 9 * * *");
  });

  it("creates a custom draft when no command is supplied", () => {
    expect(createScheduledCommandDraft().commandMode).toBe("custom");
  });

  it("converts schedule presets to cron expressions", () => {
    const base = createScheduledCommandDraft("cmd");
    expect(draftToCron({ ...base, scheduleMode: "hourly", minute: 15 })).toBe("15 * * * *");
    expect(draftToCron({ ...base, scheduleMode: "daily", minute: 30, hour: 8 })).toBe("30 8 * * *");
    expect(draftToCron({ ...base, scheduleMode: "weekly", minute: 0, hour: 9, weekday: "3" })).toBe(
      "0 9 * * 3",
    );
    expect(draftToCron({ ...base, scheduleMode: "custom", cron: " */5 * * * * " })).toBe(
      "*/5 * * * *",
    );
  });

  it("clamps out-of-range minute and hour values", () => {
    const base = createScheduledCommandDraft("cmd");
    expect(draftToCron({ ...base, scheduleMode: "daily", minute: 99, hour: 99 })).toBe(
      "59 23 * * *",
    );
  });

  it("parses cron expressions back into preset drafts", () => {
    expect(parseCron("15 * * * *")).toEqual({
      mode: "hourly",
      minute: 15,
      hour: 9,
      weekday: "1",
    });
    expect(parseCron("30 8 * * *")).toEqual({
      mode: "daily",
      minute: 30,
      hour: 8,
      weekday: "1",
    });
    expect(parseCron("0 9 * * 3")).toEqual({
      mode: "weekly",
      minute: 0,
      hour: 9,
      weekday: "3",
    });
    expect(parseCron("0 9 1 * *").mode).toBe("custom");
    expect(parseCron("not valid").mode).toBe("custom");
  });

  it("validates cron field count", () => {
    expect(isValidCron("0 9 * * *")).toBe(true);
    expect(isValidCron("  0   9 * * *  ")).toBe(true);
    expect(isValidCron("0 9 * *")).toBe(false);
  });

  it("splits and quotes command-line arguments", () => {
    expect(splitCommandLine('foo "bar baz" qux')).toEqual(["foo", "bar baz", "qux"]);
    expect(splitCommandLine("a   b")).toEqual(["a", "b"]);
    expect(quoteCommandArg("simple")).toBe("simple");
    expect(quoteCommandArg("has space")).toBe('"has space"');
    expect(quoteCommandArg('quote"and\\slash here')).toBe('"quote\\"and\\\\slash here"');
  });

  it("builds a scheduled command expression with catalog args and raw args", () => {
    const option = commandOption({
      command: "report",
      arguments: [
        { name: "target", kind: "positional", required: true, default: "" },
        { name: "--format", kind: "keyword", required: false, default: "" },
      ],
    });
    const draft: ScheduledCommandDraft = {
      ...createScheduledCommandDraft("report"),
      argValues: { target: "weekly report", "--format": "pdf" },
      extraArgs: "--verbose",
    };
    const expression = buildScheduledCommandExpression(draft, new Map([[option.command, option]]));
    expect(expression).toBe('report "weekly report" --format=pdf --verbose');
  });

  it("uses the trimmed custom command for custom mode", () => {
    const draft: ScheduledCommandDraft = {
      ...createScheduledCommandDraft(),
      commandMode: "custom",
      customCommand: "  my/custom_command  ",
    };
    expect(buildScheduledCommandExpression(draft, new Map())).toBe("my/custom_command");
  });

  it("groups task schedules by command and skips invalid drafts", () => {
    const drafts: ScheduledCommandDraft[] = [
      { ...createScheduledCommandDraft("alpha"), scheduleMode: "daily", minute: 0, hour: 9 },
      { ...createScheduledCommandDraft("alpha"), scheduleMode: "hourly", minute: 30 },
      {
        ...createScheduledCommandDraft(),
        commandMode: "custom",
        customCommand: "",
        scheduleMode: "daily",
      },
    ];
    const schedules = buildTaskSchedules(drafts, new Map());
    expect(schedules).toEqual([{ command: "alpha", schedules: ["0 9 * * *", "30 * * * *"] }]);
  });

  it("parses catalog commands and falls back to custom commands", () => {
    const catalog = [
      commandOption({ command: "report" }),
      commandOption({ command: "report/weekly" }),
    ];
    const matched = parseCommandExpression("report/weekly arg1 arg2", catalog);
    expect(matched.option?.command).toBe("report/weekly");
    expect(matched.command).toBe("report/weekly");
    expect(matched.args).toBe("arg1 arg2");

    const custom = parseCommandExpression('my/cmd "a b" c', catalog);
    expect(custom.option).toBeNull();
    expect(custom.command).toBe("my/cmd");
    expect(custom.args).toBe("a b c");
  });

  it("round trips a catalog command through expression and parse", () => {
    const option = commandOption({ command: "report" });
    const draft: ScheduledCommandDraft = {
      ...createScheduledCommandDraft("report"),
      extraArgs: "alpha beta",
    };
    const expression = buildScheduledCommandExpression(draft, new Map([[option.command, option]]));
    const parsed = parseCommandExpression(expression, [option]);
    expect(parsed.option?.command).toBe("report");
    expect(parsed.args).toBe("alpha beta");
  });
});

function memberConfigDetail(overrides: Partial<MemberConfig> = {}): MemberConfig {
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
    roles: ["product"],
    speaking_style: "Professional and concise",
    relationships: "",
    character: {
      archetype: "manager",
      traits: ["organized"],
      interests: ["planning"],
      conversation_preferences: {
        join_when: ["When planning is needed"],
        avoid_when: ["When chatting"],
        contribution_style: ["Clarify next actions"],
      },
    },
    accounts: {},
    chat_channels: [],
    chat_channel_participation: {},
    routine_commands: [],
    task_schedules: [],
    ...overrides,
  };
}

// Fill the required Basic-tab fields so the member form can be submitted.
async function fillRequiredMemberBasics(
  user: ReturnType<typeof userEvent.setup>,
  { personId = "bob", personName = "Bob" }: { personId?: string; personName?: string } = {},
) {
  await fill(user, await screen.findByLabelText("Member ID"), personId);
  await fill(user, screen.getByLabelText("Display name"), personName);
  await fill(user, screen.getByLabelText("Roles"), "product");
  await user.click(await screen.findByRole("option", { name: /^product\b/ }));
}

function lastMemberAddRequest() {
  const calls = writes<MemberSetupRequest>(paths.addMember);
  return calls.at(-1)!;
}

describe("MembersSection", () => {
  it("names missing Basic fields beside Save from another tab", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ person_name: "" }));
    renderSetupPage("/setup?section=members");
    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await user.click(
      await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    );
    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    expect(save).toBeDisabled();
    const summary = within(save.closest(".setting-editor-header") as HTMLElement).getByRole("note");
    expect(summary).toHaveTextContent(t("setup.members.tabs.basic"));
    expect(summary).toHaveTextContent(t("setup.validation.memberNameRequired"));
  });

  it("explains missing Slack tokens beside Save while editing another tab", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ chat_channels: ["general"] }));
    renderSetupPage("/setup?section=members");
    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await user.click(
      await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    );

    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    expect(save).toBeDisabled();
    const footer = save.closest(".setting-editor-header") as HTMLElement;
    const summary = within(footer).getByRole("note");
    expect(summary).toHaveTextContent("Slack");
    expect(summary).toHaveTextContent(t("setup.validation.slackBotTokenRequired"));
    expect(summary).toHaveTextContent(t("setup.validation.slackAppTokenRequired"));
    expect(save).toHaveAccessibleDescription(expect.stringContaining("Slack"));

    await user.click(screen.getByRole("tab", { name: /Slack/ }));
    await fill(
      user,
      await screen.findByLabelText(t("setup.members.slackBotToken")),
      "xoxb-testtoken",
    );
    await fill(user, screen.getByLabelText(t("setup.members.slackAppToken")), "xapp-testtoken");
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.intelligence") }));
    expect(within(footer).queryByRole("note")).not.toBeInTheDocument();
    expect(save).toBeEnabled();
  });

  it("saves the member, reviewers and account together and retries a refused credential", async () => {
    const user = userEvent.setup();
    const alice = {
      name: "alice",
      display_name: "Alice",
      kind: "agent",
      accounts: [{ provider: "github", login: "alice-bot", kind: "token", set_at: "" }],
      reviewers: ["owner"],
    };
    const bob = { ...alice, name: "bob", display_name: "Bob", accounts: [] };
    const items = (found: unknown[]) => json(200, { items: found, next_cursor: null });
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": items([ME, alice, bob]),
      "GET /api/v1/members/alice/tokens": items([]),
      "DELETE /api/v1/members/alice/reviewers/owner": json(200, { ...alice, reviewers: [] }),
      "PUT /api/v1/members/alice/accounts/github": json(200, alice),
    });
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members", false, true, "demo");

    const members = await screen.findByRole("list", { name: t("setup.members.title") });
    expect(await within(members).findByText("alice-bot")).toBeInTheDocument();
    const outside = () => screen.queryByRole("list", { name: "Members outside this workspace" });
    expect(outside()).toHaveTextContent("Bob");

    await user.click(within(members).getByRole("button", { name: t("setup.members.editButton") }));
    await user.click(screen.getByRole("tab", { name: "Review and authentication" }));
    expect(
      await screen.findByRole("button", {
        name: "Reviewers of Alice's pull requests: Owner — click to change",
      }),
    ).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Accounts on code hosts" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Tokens" })).toBeInTheDocument();

    const save = { name: t("setup.members.saveButton") };
    const reviewerPath = "/api/v1/members/alice/reviewers/owner";
    const accountPath = "/api/v1/members/alice/accounts/github";
    await user.click(screen.getByRole("button", { name: /Reviewers of Alice's pull requests/ }));
    await user.click(screen.getByRole("menuitem", { name: /Owner/ }));
    await user.keyboard("{Escape}");
    await fill(user, screen.getByLabelText("Replace the GitHub token"), "example-credential");
    expect(http.calls("DELETE", reviewerPath)).toHaveLength(0);
    expect(http.calls("PUT", accountPath)).toHaveLength(0);
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.basic") }));
    expect(screen.getByRole("button", save)).toBeEnabled();
    await user.click(screen.getByRole("tab", { name: "Review and authentication" }));
    expect(screen.getByLabelText("Replace the GitHub token")).toHaveValue("example-credential");

    answerOnce("PUT " + accountPath, apiError(400, "invalid_account", "Check the credentials."));
    await user.click(screen.getByRole("button", save));
    const controls = screen
      .getByRole("button", save)
      .closest(".setting-editor-header") as HTMLElement;
    expect(await within(controls).findByText("Check the credentials.")).toBeVisible();
    expect(http.calls("DELETE", reviewerPath)).toHaveLength(1);
    expect(requests(paths.saveMember)).toHaveLength(1);
    const credential = screen.getByLabelText("Replace the GitHub token");
    expect(credential).toHaveValue("example-credential");

    await user.click(screen.getByRole("button", save));
    await waitFor(() => expect(credential).toHaveValue(""));
    expect(http.calls("PUT", accountPath).map((request) => request.body)).toEqual([
      { token: "example-credential" },
      { token: "example-credential" },
    ]);
    expect(http.calls("DELETE", reviewerPath)).toHaveLength(1);

    // The others stay at hand: an open form has no way back to the list alone.
    expect(outside()).toHaveTextContent("Bob");

    // A member being added has nothing on the code host yet.
    await user.click(screen.getByRole("button", { name: t("setup.members.newButton") }));
    await user.click(screen.getByRole("tab", { name: "Review and authentication" }));
    expect(screen.getByText(/Save the member first/)).toBeInTheDocument();
  });

  it("puts the one-time token and an issuance failure beside the issuance button", async () => {
    const user = userEvent.setup();
    const tokenPath = "/api/v1/members/alice/tokens";
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": json(200, {
        items: [ME, { ...ME, name: "alice", display_name: "Alice", kind: "agent" }],
        next_cursor: null,
      }),
      ["GET " + tokenPath]: json(200, { items: [], next_cursor: null }),
      ["POST " + tokenPath]: json(201, { token: "example-token" }),
    });
    routes[paths.member] = json(200, memberConfigDetail());
    answerOnce("POST " + tokenPath, apiError(403, "forbidden", "Issuance refused."));
    renderSetupPage("/setup?section=members", false, true, "demo");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await user.click(await screen.findByRole("tab", { name: "Review and authentication" }));
    const issue = await screen.findByRole("button", { name: "Issue token" });
    const form = issue.closest("form");
    await user.click(issue);
    const failure = await screen.findByText(/Issuance refused/);
    expect(failure.closest('[role="alert"]')).toBe(form?.nextElementSibling);
    expect(http.calls("POST", tokenPath)).toHaveLength(1);

    await user.click(issue);
    const result = (await screen.findByText("example-token")).closest('[role="status"]');
    expect(result).toBe(form?.nextElementSibling);
    expect(screen.queryByText(/Issuance refused/)).not.toBeInTheDocument();
  });

  it("says that the code host cannot be read, not that a saved member is to be saved", async () => {
    const user = userEvent.setup();
    let answer!: (reply: ReturnType<typeof apiError>) => void;
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": () => new Promise((resolve) => (answer = resolve)),
    });
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members", false, true, "demo");
    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await user.click(await screen.findByRole("tab", { name: "Review and authentication" }));
    expect(screen.queryByText(/Save the member first/)).not.toBeInTheDocument();
    await waitFor(() => expect(answer).toBeDefined());
    answer(apiError(403, "forbidden", "Not readable."));
    const panel = screen.getByRole("tabpanel", { name: "Review and authentication" });
    expect(await within(panel).findByText(/Not readable/)).toBeInTheDocument();
    expect(screen.queryByText(/Save the member first/)).not.toBeInTheDocument();
  });

  it.each([
    ["the team is empty", { members: [] }],
    ["the team cannot be read", null],
  ])("lets the owner revoke what members left on the code host when %s", async (_, team) => {
    const user = userEvent.setup();
    const items = (found: unknown[]) => json(200, { items: found, next_cursor: null });
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": items([
        ME,
        { ...ME, name: "bob", display_name: "Bob", kind: "agent" },
      ]),
      "GET /api/v1/members/bob/tokens": items([
        { id: "tok1", label: "left", created_at: "2026-11-01T00:00:00Z", last_used_at: null },
      ]),
      "DELETE /api/v1/members/bob/tokens/tok1": json(204, null),
    });
    if (team) {
      const read = defaultTeam();
      routes[paths.team] = json(200, { ...read, ...team });
    } else {
      routes[paths.team] = refusal(new Error("unreadable"));
    }
    renderSetupPage("/setup?section=members", false, true, "demo");

    const others = await screen.findByRole("list", { name: "Members outside this workspace" });
    const [owner, bob] = within(others).getAllByRole("listitem");
    expect(owner).toHaveTextContent("Owner");
    await user.click(within(bob).getByRole("button", { name: "Edit" }));
    await user.click(await within(bob).findByRole("button", { name: "Revoke" }));
    const dialog = await screen.findByRole("dialog", { name: "Revoke" });
    await user.click(within(dialog).getByRole("button", { name: "Revoke" }));
    await waitFor(() =>
      expect(http.calls("DELETE", "/api/v1/members/bob/tokens/tok1")).toHaveLength(1),
    );
  });

  it("does not take the team for members outside the workspace before it is read", async () => {
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": json(200, { items: [ME], next_cursor: null }),
    });
    routes[paths.team] = () =>
      Promise.resolve(new Promise(() => {})).then((body) => json(200, body));
    renderSetupPage("/setup?section=members", false, true, "demo");
    await waitFor(() => expect(http.calls("GET", "/api/v1/members")).toHaveLength(1));
    await screen.findByRole("tab", { name: "Review and authentication" });
    expect(
      screen.queryByRole("list", { name: "Members outside this workspace" }),
    ).not.toBeInTheDocument();
  });

  it("offers nothing of the code host to a viewer other than its owner", async () => {
    Object.assign(routes, {
      "GET /api/v1/session": json(200, { ...SESSION, me: { ...ME, name: "a", kind: "agent" } }),
    });
    renderSetupPage("/setup?section=members", false, true, "demo");
    await screen.findByRole("list", { name: t("setup.members.title") });
    await waitFor(() => expect(http.calls("GET", "/api/v1/session")).toHaveLength(1));
    await userEvent
      .setup()
      .click(screen.getByRole("button", { name: t("setup.members.editButton") }));
    expect(
      screen.queryByRole("tab", { name: "Review and authentication" }),
    ).not.toBeInTheDocument();
    expect(http.calls("GET", "/api/v1/members")).toHaveLength(0);
  });

  describe("member form busy state", () => {
    async function editAlice(user: ReturnType<typeof userEvent.setup>) {
      routes[paths.member] = json(200, memberConfigDetail());
      renderSetupPage("/setup?section=members");
      await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
      await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });
    }

    function pending<T>() {
      let settle: (value: T) => void = () => {};
      const promise = new Promise<T>((done) => {
        settle = done;
      });
      return { promise, settle };
    }

    function expectFormHeld(held: boolean) {
      for (const name of ["editButton", "newButton", "deleteButton"]) {
        const button = screen.getByRole("button", { name: t(`setup.members.${name}`) });
        if (held) {
          expect(button).toBeDisabled();
        } else {
          expect(button).not.toBeDisabled();
        }
      }
    }

    it("keeps the form on its member until the save answers", async () => {
      const user = userEvent.setup();
      const save = pending<ReturnType<typeof configWriteResponse>>();
      answerOnce(paths.saveMember, () => save.promise.then((body) => json(200, body)));
      await editAlice(user);
      await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
      await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));

      expectFormHeld(true);
      save.settle(configWriteResponse());
      await waitFor(() => expectFormHeld(false));
    });

    it("keeps the form on its member until a reload answers", async () => {
      const user = userEvent.setup();
      await editAlice(user);
      const reload = pending<MemberConfig>();
      answerOnce(paths.member, () => reload.promise.then((body) => json(200, body)));
      answerOnce(
        paths.saveMember,
        refusal(
          new ApiRequestError({
            code: "config_changed",
            message: "changed since it was read",
            context: { path: "config/team/members/alice/person.yml", revisions: {} },
          }),
        ),
      );
      await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
      await screen.findByText(t("setup.staleSave.title"));

      expectFormHeld(true);
      reload.settle(memberConfigDetail());
      await waitFor(() => expectFormHeld(false));
    });

    it("keeps the form on its member until a deletion answers", async () => {
      const user = userEvent.setup();
      const deletion = pending<ReturnType<typeof configWriteResponse>>();
      answerOnce(paths.removeMember, () => deletion.promise.then((body) => json(200, body)));
      await editAlice(user);
      await user.click(screen.getByRole("button", { name: t("setup.members.removeButton") }));
      await user.click(
        within(screen.getByRole("dialog")).getByRole("button", {
          name: t("setup.members.removeButton"),
        }),
      );
      await waitFor(() => expect(requests(paths.removeMember)).toHaveLength(1));

      for (const name of ["editButton", "newButton"]) {
        expect(screen.getByRole("button", { name: t(`setup.members.${name}`) })).toBeDisabled();
      }
      deletion.settle(configWriteResponse());
    });
  });

  beforeEach(() => {
    // The member's account tabs are those of the providers the project uses.
    routes[paths.project] = json(200, projectConfig({ services: CODE_HOST_AND_SLACK }));
  });

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("can reload a deep-linked member after StrictMode remounts the subscription", async () => {
    const path = "team/members/alice/person.yml";
    routes[paths.member] = json(200, memberConfigDetail({ revisions: { [path]: "before" } }));
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice", true);
    const name = await screen.findByLabelText(t("setup.members.personName"));
    await waitFor(() => expect(name).toHaveValue("Alice"));
    routes[paths.member] = json(
      200,
      memberConfigDetail({ person_name: "Adopted", revisions: { [path]: "adopted" } }),
    );
    await queryClient.invalidateQueries({ queryKey: ["member-config"] });
    expect(await screen.findByText(t("setup.members.changedTitle"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.reloadButton") })).toBeEnabled();
  });

  it("keeps entries when a reload leaves this member unchanged", async () => {
    const snapshot = memberConfigDetail({ revisions: { "team/members/alice/person.yml": "same" } });
    routes[paths.member] = json(200, snapshot);
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    const name = await screen.findByLabelText(t("setup.members.personName"));
    await waitFor(() => expect(name).toHaveValue("Alice"));
    fireEvent.change(name, { target: { value: "Unsaved name" } });

    await queryClient.invalidateQueries({ queryKey: ["member-config"] });

    expect(name).toHaveValue("Unsaved name");
    expect(screen.queryByText(t("setup.members.changedTitle"))).not.toBeInTheDocument();
    expect(screen.queryByText(t("setup.members.changedSaveHint"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeEnabled();
  });

  it("does not mark its own save stale when an older background read finishes", async () => {
    const user = userEvent.setup();
    const path = "team/members/alice/person.yml";
    const snapshot = memberConfigDetail({ revisions: { [path]: "before" } });
    let finishRead: (snapshot: MemberConfig) => void = () => {};
    const delayedRead = new Promise<MemberConfig>((resolve) => {
      finishRead = resolve;
    });
    answerOnce(paths.member, json(200, snapshot), () =>
      Promise.resolve(delayedRead).then((body) => json(200, body)),
    );
    routes[paths.saveMember] = json(200, configWriteResponse({ [path]: "saved" }));
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    const name = await screen.findByLabelText(t("setup.members.personName"));
    await waitFor(() => expect(name).toHaveValue("Alice"));
    fireEvent.change(name, { target: { value: "Own saved name" } });
    void queryClient.invalidateQueries({ queryKey: ["member-config"] });
    await waitFor(() => expect(requests(paths.member)).toHaveLength(2));

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: t("setup.members.saveButton") }),
      ).not.toHaveAttribute("data-loading"),
    );
    finishRead(snapshot);
    await delayedRead;

    expect(name).toHaveValue("Own saved name");
    expect(screen.queryByText(t("setup.members.changedTitle"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeEnabled();
  });

  it.each(["en", "ja"] as const)(
    "refreshes the member list and explains reloading (%s)",
    async (language) => {
      await i18n.changeLanguage(language);
      const t = i18n.getFixedT(language);
      const user = userEvent.setup();
      const revisionPath = "team/members/alice/person.yml";
      routes[paths.member] = json(
        200,
        memberConfigDetail({ revisions: { [revisionPath]: "before" } }),
      );
      const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
      const name = await screen.findByLabelText(t("setup.members.personName"));
      await waitFor(() => expect(name).toHaveValue("Alice"));
      fireEvent.change(name, { target: { value: "Unsaved name" } });

      const adopted = memberConfigDetail({
        person_name: "Adopted name",
        revisions: { [revisionPath]: "adopted" },
      });
      routes[paths.member] = json(200, adopted);
      const team = defaultTeam();
      routes[paths.team] = json(200, {
        ...team,
        members: team.members.map((member) =>
          member.person_id === "alice" ? { ...member, name: "Adopted name" } : member,
        ),
      });
      // What the app does when the server reports a change it did not make.
      await queryClient.invalidateQueries();

      const list = screen.getByRole("list", { name: t("setup.members.title") });
      expect(
        await within(list).findByText("Adopted name", { selector: ".list-line", exact: true }),
      ).toBeInTheDocument();
      expect(await screen.findByText(t("setup.members.changedTitle"))).toBeInTheDocument();
      const body = screen.getByText(t("setup.members.changedBody"));
      expect(body).toHaveTextContent(language === "en" ? "all tabs" : "すべてのタブ");
      // It names the tabs neutrally, not the providers the project happens to use.
      expect(body).toHaveTextContent("AI");
      expect(body).not.toHaveTextContent("GitHub");
      expect(name).toHaveValue("Unsaved name");
      const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
      expect(save).toBeDisabled();
      expect(save).toHaveAccessibleDescription(t("setup.members.changedSaveHint"));
      expect(
        within(save.closest(".setting-editor-header") as HTMLElement).getByText(
          t("setup.members.changedSaveHint"),
        ),
      ).toBeInTheDocument();
      expect(requests(paths.saveMember)).toHaveLength(0);

      await user.click(screen.getByRole("button", { name: t("setup.members.reloadButton") }));
      await waitFor(() => expect(name).toHaveValue("Adopted name"));
      expect(screen.queryByText(t("setup.members.changedTitle"))).not.toBeInTheDocument();
      expect(screen.queryByText(t("setup.members.changedSaveHint"))).not.toBeInTheDocument();
      expect(save).not.toHaveAttribute("aria-describedby");
      await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
      await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
      expect(writes<MemberConfigUpdateRequest>(paths.saveMember)[0].expected_revisions).toEqual({
        [revisionPath]: "adopted",
      });
    },
  );

  it.each([
    ["a new member's", "/setup?section=members", []],
    ["an edited member's", "/setup?section=members&person_id=alice", undefined],
  ] as const)(
    "puts %s form away when the server opens another workspace",
    async (_, url, members) => {
      routes[paths.config] = json(200, configStatus({ project_file_exists: true }));
      if (members) {
        routes[paths.team] = json(200, {
          project: { language_code: "en" },
          default_person_id: "",
          members: [...members],
        });
      }
      const { queryClient } = renderSetupPage(url);
      const name = await screen.findByLabelText(t("setup.members.personName"));
      if (!members) {
        await waitFor(() => expect(name).toHaveValue("Alice"));
      }
      // The form is composed once this workspace is open.
      await waitFor(() =>
        expect(queryClient.getQueryData(["config"])).toMatchObject({ workspace: "/workspace" }),
      );
      fireEvent.change(name, { target: { value: "Typed for this workspace" } });

      // The server opens another workspace, by way of none selected; the
      // member the page names reads differently there.
      routes[paths.member] = json(
        200,
        memberConfigDetail({
          config_dir: "/other/.guildbotics/config",
          person_name: "Alice in the other workspace",
        }),
      );
      for (const workspace of [null, "/other"]) {
        routes[paths.config] = json(
          200,
          configStatus({
            project_file_exists: true,
            workspace,
            config_dir: workspace && `${workspace}/.guildbotics/config`,
          }),
        );
        await queryClient.refetchQueries({ queryKey: ["config"] });
      }

      await waitFor(() =>
        expect(screen.queryByDisplayValue("Typed for this workspace")).not.toBeInTheDocument(),
      );
      // The member the page names is read again, in the workspace open now.
      const rebuilt = await screen.findByLabelText(t("setup.members.personName"));
      await waitFor(() =>
        expect(rebuilt).toHaveValue(members ? "" : "Alice in the other workspace"),
      );
    },
  );

  async function openWorkspace(queryClient: QueryClient, workspace: string) {
    routes[paths.config] = json(
      200,
      configStatus({
        project_file_exists: true,
        workspace,
        config_dir: `${workspace}/.guildbotics/config`,
      }),
    );
    await queryClient.refetchQueries({ queryKey: ["config"] });
  }

  it("composes a member's form only from a read of the workspace it shows", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: true }));
    // The server has opened another workspace, which answers the read, while
    // this screen still shows the first one.
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        config_dir: "/other/.guildbotics/config",
        person_name: "Alice there",
        revisions: { "team/members/alice/member.yml": "read-there" },
      }),
    );
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    // The read is dropped, and the screen reads again which workspace is open.
    await waitFor(() => expect(requests(paths.member)).not.toHaveLength(0));
    await waitFor(() => expect(requests(paths.config).length).toBeGreaterThanOrEqual(2));
    expect(screen.queryByDisplayValue("Alice there")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeDisabled();

    // Once the screen shows that workspace, the read composes the form there.
    await openWorkspace(queryClient, "/other");
    const name = await screen.findByDisplayValue("Alice there");
    fireEvent.change(name, { target: { value: "Alice B" } });
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    expect(writes<MemberConfigUpdateRequest>(paths.saveMember)[0]).toMatchObject({
      config_dir: "/other/.guildbotics/config",
      expected_revisions: { "team/members/alice/member.yml": "read-there" },
    });
  });

  it("never composes a rebuilt member form from a read begun in the previous workspace", async () => {
    routes[paths.config] = json(200, configStatus({ project_file_exists: true }));
    let answerFirst: (member: MemberConfig) => void = () => {};
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        config_dir: "/other/.guildbotics/config",
        person_name: "Alice there",
      }),
    );
    answerOnce(
      paths.member,
      async () => new Promise((resolve) => (answerFirst = (answer) => resolve(json(200, answer)))),
    );
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    await waitFor(() => expect(requests(paths.member)).toHaveLength(1));
    await waitFor(() =>
      expect(queryClient.getQueryData(["config"])).toMatchObject({ workspace: "/workspace" }),
    );

    await openWorkspace(queryClient, "/other");
    expect(await screen.findByDisplayValue("Alice there")).toBeInTheDocument();
    // The first workspace's read answers late; the form stays the new one's.
    await act(async () => {
      answerFirst(memberConfigDetail({ person_name: "Alice here" }));
      await new Promise((settled) => setTimeout(settled, 0));
    });
    expect(screen.queryByDisplayValue("Alice here")).not.toBeInTheDocument();
    expect(screen.getByDisplayValue("Alice there")).toBeInTheDocument();
  });

  it("shows the add form when there are no members", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    expect(await screen.findByText(t("setup.members.requiredTitle"))).toBeInTheDocument();
    expect(await screen.findByLabelText("Member ID")).toBeInTheDocument();
    // The form header ("Add member") and the submit button share the same text;
    // assert on the submit button explicitly.
    expect(screen.getByRole("button", { name: t("setup.members.addButton") })).toBeInTheDocument();
    // With no members configured there is no "Add new member" toggle button.
    expect(
      screen.queryByRole("button", { name: t("setup.members.newButton") }),
    ).not.toBeInTheDocument();
    // The avatar controls are visible but disabled until the member is saved.
    expect(screen.getByRole("button", { name: "Upload File" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Import from Slack" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Import from Slack" })).toBeDisabled();
  });

  it("marks a member whose AI CLI slot cannot start on this device, with the reasons", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "kenji", name: "Kenji", person_type: "agent", is_active: true },
      ],
    });
    routes[paths.environment] = json(
      200,
      environmentStatus({
        members: [
          {
            person_id: "alice",
            slots: [
              {
                slot: "default",
                problems: [],
              },
            ],
          },
          {
            person_id: "kenji",
            slots: [
              {
                slot: "default",
                problems: [
                  {
                    reason: "local path '/opt/nowhere' does not exist on this device",
                  },
                ],
              },
            ],
          },
        ],
      }),
    );
    renderSetupPage("/setup?section=members");

    const badge = await screen.findByText(t("setup.members.blockedBadge"));
    expect(screen.getAllByText(t("setup.members.blockedBadge"))).toHaveLength(1);
    const reason = "local path '/opt/nowhere' does not exist on this device";
    expect(screen.queryByText(reason)).not.toBeInTheDocument();
    const row = badge.closest('[role="listitem"]') as HTMLElement;
    const edit = within(row).getByRole("button", { name: t("setup.members.editButton") });
    await userEvent.click(edit);
    expect(await within(row).findByText(reason)).toBeVisible();
    expect(edit).toHaveAttribute("aria-expanded", "true");
    await userEvent.click(edit);
    expect(within(row).queryByText(reason)).not.toBeInTheDocument();
  });

  it("sorts members by name and shows the AI CLI tool badge only for agents", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        { person_id: "charlie", name: "Charlie", person_type: "agent", is_active: true },
        { person_id: "bob", name: "Bob", person_type: "human", is_active: false },
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
      ],
    });
    renderSetupPage("/setup?section=members");

    // Members are rendered in ascending name order (Alice, Bob, Charlie).
    const list = await screen.findByRole("list", { name: "Members" });
    const labels = within(list)
      .getAllByText(/^(Alice|Bob|Charlie)$/)
      .map((el) => el.textContent);
    expect(labels).toEqual(["Alice", "Bob", "Charlie"]);

    // Both agents show the effective AI CLI tool badge; the human member does not.
    expect(screen.getAllByText("OpenAI Codex CLI")).toHaveLength(2);
    // The human member is labelled "Human" instead of an AI CLI tool badge.
    expect(screen.getByText("Human")).toBeInTheDocument();
  });

  it("saves the picked default executor and marks that member in the list", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "alice",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "charlie", name: "Charlie", person_type: "agent", is_active: true },
      ],
    });
    renderSetupPage("/setup?section=members");

    expect(await screen.findByText(t("setup.members.defaultPersonBadge"))).toBeInTheDocument();

    await user.click(screen.getByDisplayValue("Alice"));
    await user.click(await screen.findByRole("option", { name: /^Charlie/ }));

    await waitFor(() =>
      expect(writes(paths.saveDefaultPerson)).toContainEqual({ person_id: "charlie" }),
    );
  });

  it("hides the default executor select when only one member can run commands", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "alice",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "bob", name: "Bob", person_type: "human", is_active: false },
        { person_id: "carol", name: "Carol", person_type: "agent", is_active: false },
      ],
    });
    renderSetupPage("/setup?section=members");

    // The sole active agent is the default without any configuration.
    expect(await screen.findByText(t("setup.members.defaultPersonBadge"))).toBeInTheDocument();
    expect(screen.queryByDisplayValue("Alice")).not.toBeInTheDocument();
  });

  it("keeps a deactivated default executor selectable so it can be changed", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "carol",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "carol", name: "Carol", person_type: "agent", is_active: false },
      ],
    });
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByDisplayValue("Carol"));
    await user.click(await screen.findByRole("option", { name: /^Alice/ }));

    await waitFor(() =>
      expect(writes(paths.saveDefaultPerson)).toContainEqual({ person_id: "alice" }),
    );
  });

  it("adds a member through addMemberConfig with the built payload", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await fillRequiredMemberBasics(user, { personId: "bob", personName: "Bob" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    const request = lastMemberAddRequest();
    expect(request).toMatchObject({
      person_id: "bob",
      person_name: "Bob",
      person_type: "agent",
      is_active: true,
      roles: ["product"],
      config_dir: "/workspace/.guildbotics/config",
      git_email: "",
      chat_channels: [],
      chat_channel_participation: {},
    });
    // The default add form links the agent to no provider: each account is
    // sent empty, with no credential. Branvil has no member account.
    expect(request.accounts).toEqual({ slack: { bot_token: "", app_token: "" } });
  });

  it("sends each provider's account and the neutral chat channels of a new agent", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
    await fill(user, screen.getByLabelText(t("setup.members.gitEmail")), " bot@example.com ");
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    await user.click(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    );
    const verify = screen.getByRole("button", { name: t("setup.members.slackTokenVerify.button") });
    const appToken = screen.getByLabelText(t("setup.members.slackAppToken"));
    const channel = screen.getByLabelText(t("setup.members.chatChannelAdd"));
    expect(
      appToken.compareDocumentPosition(verify) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(verify.compareDocumentPosition(channel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await fill(user, screen.getByLabelText(t("setup.members.chatChannelAdd")), "#general");
    await user.click(screen.getByRole("button", { name: t("setup.members.chatChannelAddButton") }));
    await fill(user, screen.getByLabelText(t("setup.members.slackBotToken")), "xoxb-0123456789");
    await fill(user, screen.getByLabelText(t("setup.members.slackAppToken")), "xapp-0123456789");
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(lastMemberAddRequest()).toMatchObject({
      git_email: "bot@example.com",
      chat_channels: ["#general"],
      chat_channel_participation: { general: "strict" },
      accounts: {
        slack: { bot_token: "xoxb-0123456789", app_token: "xapp-0123456789" },
      },
    });
  });

  it("offers the account tabs of the providers the project uses only", async () => {
    routes[paths.project] = json(
      200,
      projectConfig({ services: { chat_service: { name: "slack" } } }),
    );
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    expect(await screen.findByRole("tab", { name: "Slack" })).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "GitHub" })).not.toBeInTheDocument();
  });

  it("offers no account tab for Branvil", async () => {
    routes[paths.providers] = json(200, PROVIDERS);
    routes[paths.project] = json(
      200,
      projectConfig({ services: { ticket_service: { name: "branvil" } } }),
    );
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    expect(
      await screen.findByRole("tab", { name: t("setup.members.tabs.basic") }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Branvil" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "GitHub" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Slack" })).not.toBeInTheDocument();
  });

  it("offers the account tabs of the integrations once they are saved", async () => {
    const user = userEvent.setup();
    const saved = projectConfig({ services: {} });
    routes[paths.project] = json(200, saved);
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=integrations");
    await chooseSlack(user);

    // Chosen but not saved: a member's save would not reach Slack yet.
    await user.click(screen.getByRole("link", { name: t("setup.nav.members") }));
    expect(
      await screen.findByRole("tab", { name: t("setup.members.tabs.basic") }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Slack" })).not.toBeInTheDocument();

    // Stand in for the project file the save changes.
    routes[paths.saveProject] = async (req) => {
      const request = req.body as ProjectConfigUpdateRequest;

      routes[paths.project] = json(200, { ...saved, services: request.services });
      return json(200, configWriteResponse());
    };
    await user.click(screen.getByRole("link", { name: t("setup.nav.integrations") }));
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    await user.click(screen.getByRole("link", { name: t("setup.nav.members") }));
    expect(await screen.findByRole("tab", { name: "Slack" })).toBeInTheDocument();
  });

  it("keeps the chat channels in a tab of their own for a chat without an account", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(
      200,
      projectConfig({ services: { chat_service: { name: "local" } } }),
    );
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("tab", { name: t("setup.integrations.chat") }));

    expect(
      await screen.findByRole("textbox", { name: t("setup.members.chatChannelAdd") }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Slack" })).not.toBeInTheDocument();
  });

  it("blocks saving while a chat channel is one the chat does not accept", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
        chat_channels: ["general"],
        chat_channel_participation: { general: "strict" },
      }),
    );
    renderSetupPage("/setup?section=members&tab=slack");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    const channel = await screen.findByDisplayValue("general");
    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    await waitFor(() => expect(save).toBeEnabled());

    await user.clear(channel);
    await fill(user, channel, "Not A Channel");

    expect(await screen.findByText(t("setup.validation.chatChannelsInvalid"))).toBeInTheDocument();
    expect(save).toBeDisabled();
    expect(tabErrorMark(screen.getByRole("tab", { name: "Slack" }))).not.toBeNull();
    await user.click(screen.getByRole("tab", { name: "Basic" }));
    expect(save).toHaveAccessibleDescription(
      expect.stringContaining(t("setup.validation.chatChannelsInvalid")),
    );
  });

  it("marks the account tab and blocks saving while the account is incomplete", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
    const add = screen.getByRole("button", { name: t("setup.members.addButton") });
    await waitFor(() => expect(add).toBeEnabled());
    const tab = await screen.findByRole("tab", { name: "Slack" });
    expect(tabErrorMark(tab)).toBeNull();
    await user.click(tab);
    await user.click(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    );
    await fill(user, screen.getByLabelText(t("setup.members.slackBotToken")), "invalid-token");
    expect(await screen.findByText(t("setup.validation.slackBotTokenInvalid"))).toBeInTheDocument();
    expect(add).toBeDisabled();
    const mark = tabErrorMark(tab);
    expect(mark).not.toBeNull();
    await user.hover(mark!);
    expect(await screen.findByText(t("setup.members.tabHasError"))).toBeInTheDocument();
  });

  it.each([
    ["has a ticket service", CODE_HOST_AND_SLACK, ["workflows/ticket_driven_workflow"]],
    ["has no ticket service", { chat_service: { name: "slack" } }, []],
  ])(
    "preselects the ticket workflow for a new agent only when the project %s",
    async (_, services: ProjectServices, routine: string[]) => {
      const user = userEvent.setup();
      routes[paths.project] = json(200, projectConfig({ services }));
      routes[paths.team] = json(200, {
        project: { language_code: "en" },
        default_person_id: "",
        members: [],
      });
      renderSetupPage("/setup?section=members");

      await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
      await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

      await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
      expect(lastMemberAddRequest().routine_commands).toEqual(routine);
    },
  );

  it("adds an agent while there is no default routine to offer yet", async () => {
    // Before the project is saved there are no commands to read a default
    // from; the form must not ask for a routine the save will seed itself.
    const user = userEvent.setup();
    routes[paths.routines] = json(200, { options: [], default_command: "" });
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(lastMemberAddRequest().routine_commands).toEqual([]);
  });

  it("does not touch the Agent field when the saved member has no GitHub link", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await fillRequiredMemberBasics(user, { personId: "bob", personName: "Bob" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
  });

  it("preselects patrol commands for a new agent when the project has a ticket service", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    routes[paths.routines] = json(200, {
      options: [
        commandOption({
          command: "workflows/ticket_driven_workflow",
          label: "Routine Ticket Workflow",
          routine_eligible: true,
        }),
      ],
      default_command: "workflows/ticket_driven_workflow",
    });
    renderSetupPage("/setup?section=members&tab=patrol");

    expect(
      (await screen.findAllByText("Routine Ticket Workflow (workflows/ticket_driven_workflow)"))
        .length,
    ).toBeGreaterThan(0);
    expect(
      screen.getByRole("switch", { name: new RegExp(t("setup.members.patrol.overrideRoutine")) }),
    ).toBeChecked();
  });

  it("edits a persisted member and submits an update payload", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ person_name: "Alice" }));
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));

    const list = screen.getByRole("list", { name: t("setup.members.title") });
    const row = within(list).getByRole("listitem");
    expect(within(row).getByRole("heading", { name: "Alice" })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Upload File" })).toBeInTheDocument();

    const nameInput = await screen.findByLabelText("Display name");
    await waitFor(() => expect(nameInput).toHaveValue("Alice"));
    await user.clear(nameInput);
    await fill(user, nameInput, "Alice Cooper");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const personId = requests(paths.saveMember)[0].path.split("/").at(-1);
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(personId).toBe("alice");
    expect(body).toMatchObject({ person_id: "alice", person_name: "Alice Cooper" });
    expect(body).not.toHaveProperty("original_person_id");
    // Other workspaces know the member by its ID.
    expect(screen.getByLabelText("Member ID")).toBeDisabled();
  });

  it("adds a member another workspace has, as its identity was read", async () => {
    const user = userEvent.setup();
    routes[paths.identities] = json(200, [{ person_id: "bob", name: "Bob", participating: false }]);
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        person_id: "bob",
        person_name: "Bob",
        revisions: { "team/members/bob/identity.yml": "rev-1" },
      }),
    );
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: t("setup.members.newButton") }));
    await user.click(await screen.findByRole("combobox", { name: t("setup.members.joinLabel") }));
    await user.click(await screen.findByRole("option", { name: /^Bob/ }));
    await waitFor(() => expect(screen.getByLabelText("Display name")).toHaveValue("Bob"));
    expect(screen.getByLabelText("Member ID")).toBeDisabled();
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(writes<MemberSetupRequest>(paths.addMember)[0]).toMatchObject({
      person_id: "bob",
      person_name: "Bob",
      expected_revisions: { "team/members/bob/identity.yml": "rev-1" },
    });
  });

  it("imports an avatar from a configured provider and uploads a replacement", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(
      200,
      projectConfig({ services: { chat_service: { name: "slack" } } }),
    );
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    const slack = await screen.findByRole("button", {
      name: t("setup.members.avatar.importFrom", { provider: "Slack" }),
    });
    expect(
      screen.queryByRole("button", {
        name: t("setup.members.avatar.importFrom", { provider: "GitHub" }),
      }),
    ).not.toBeInTheDocument();

    await user.click(slack);

    await waitFor(() =>
      expect(requests(paths.avatar).map(({ path }) => path)).toContain(
        apiRoot + "/config/members/alice/avatar/slack",
      ),
    );
    await waitFor(() =>
      expect(
        within(screen.getByRole("list", { name: t("setup.members.title") }))
          .getByRole("listitem")
          .querySelector('img[src$="?t=2"]'),
      ).toBeInTheDocument(),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    const avatarPath = apiRoot + "/config/members/alice/avatar";
    routes["POST " + avatarPath] = json(200, { avatar_timestamp: 3 });
    const image = new File(["small picture"], "avatar.png", { type: "image/png" });
    await user.upload(document.querySelector<HTMLInputElement>('input[type="file"]')!, image);
    await waitFor(() => expect(http.calls("POST", avatarPath)).toHaveLength(1));
    await waitFor(() =>
      expect(
        within(screen.getByRole("list", { name: t("setup.members.title") }))
          .getByRole("listitem")
          .querySelector('img[src$="?t=3"]'),
      ).toBeInTheDocument(),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    const uploads = http.calls("POST", avatarPath);
    expect(uploads).toHaveLength(1);
    expect((uploads[0].body as FormData).get("file")).toEqual(image);
  });

  it("offers no avatar import until the member is saved", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    expect(
      await screen.findByRole("button", {
        name: t("setup.members.avatar.importFrom", { provider: "Slack" }),
      }),
    ).toBeDisabled();
  });

  it("defaults a new member to registering a Slack app and can switch to an existing one", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members&tab=slack");

    expect(
      await screen.findByRole("button", {
        name: t("setup.members.slackAppRegistration.register"),
      }),
    ).toBeInTheDocument();
    // The token fields stay available in both modes.
    expect(screen.getByLabelText(t("setup.members.slackBotToken"))).toBeInTheDocument();

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    );

    expect(
      screen.queryByRole("button", { name: t("setup.members.slackAppRegistration.register") }),
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText(t("setup.members.slackBotToken"))).toBeInTheDocument();
  });

  it("defaults a member that already has Slack tokens to the existing-app mode", async () => {
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
      }),
    );
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members&tab=slack");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });

    expect(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    ).toBeChecked();
    expect(
      screen.queryByRole("button", { name: t("setup.members.slackAppRegistration.register") }),
    ).not.toBeInTheDocument();
  });

  it("keeps the Slack registration name when moving between tabs", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await fillRequiredMemberBasics(user);
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    const label = t("setup.members.slackAppRegistration.appName");
    await user.clear(await screen.findByLabelText(label));
    await fill(user, await screen.findByLabelText(label), "edited-app");
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.basic") }));
    await user.click(screen.getByRole("tab", { name: "Slack" }));
    expect(screen.getByLabelText(label)).toHaveValue("edited-app");
  });

  it("resets the Slack app registration panel when switching members", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "bob", name: "Bob", person_type: "agent", is_active: true },
      ],
    });
    routes[paths.member] = async (req) => {
      const personId = req.path.split("/").at(-1)!;
      return json(200, memberConfigDetail({ person_id: personId, person_name: personId }));
    };
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members&tab=slack");

    const [aliceEdit, bobEdit] = await screen.findAllByRole("button", {
      name: t("setup.members.editButton"),
    });
    await user.click(aliceEdit);
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });

    const appNameField = () =>
      screen.getByRole("textbox", { name: t("setup.members.slackAppRegistration.appName") });
    expect(appNameField()).toHaveValue("alice");

    // Hand-editing the name must not make the next member inherit it.
    await user.clear(appNameField());
    await fill(user, appNameField(), "custom-app");

    await user.click(bobEdit);
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });

    expect(appNameField()).toHaveValue("bob");
  });

  it("verifies the entered Slack tokens and reports the resolved bot", async () => {
    routes[paths.verifySlack] = json(200, {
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
    });
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members&tab=slack");

    await fill(user, await screen.findByLabelText(t("setup.members.slackBotToken")), "xoxb-1");
    await fill(user, screen.getByLabelText(t("setup.members.slackAppToken")), "xapp-1");
    await user.click(
      screen.getByRole("button", { name: t("setup.members.slackTokenVerify.button") }),
    );

    await waitFor(() =>
      expect(writes(paths.verifySlack)).toContainEqual({
        bot_token: "xoxb-1",
        app_token: "xapp-1",
        // A member being added has no saved tokens to fall back to.
        person_id: "",
        channels: [],
      }),
    );
    const botLabel = t("setup.members.slackTokenVerify.labels.bot");
    const botDetail = t("setup.members.slackTokenVerify.ok.bot", {
      displayName: "alice-bot",
      userId: "U0BOT",
      workspace: "GuildBotics HQ",
    });
    expect(await screen.findByText(`${botLabel}: ${botDetail}`)).toBeInTheDocument();
  });

  it("edits Slack channel participation policies", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
        chat_channels: ["general", "random"],
        chat_channel_participation: { general: "strict", random: "social" },
      }),
    );
    renderSetupPage("/setup?section=members&tab=slack");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });
    await screen.findByDisplayValue("general");
    await screen.findByDisplayValue("random");

    // Mantine 9 labels the Select listbox as well as its input, so query by
    // the combobox role to get the inputs alone.
    const policyInputs = screen.getAllByRole("combobox", {
      name: t("setup.members.chatParticipationPolicy"),
    });
    expect(policyInputs[0]).toHaveValue("Join when needed");
    expect(policyInputs[1]).toHaveValue("Join actively");

    await user.click(policyInputs[1]);
    expect(
      (await screen.findAllByText(t("setup.members.chatParticipationDescriptions.social"))).length,
    ).toBeGreaterThan(0);
    await user.keyboard("{ArrowDown}{ArrowDown}{Enter}");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.chat_channels).toEqual(["general", "random"]);
    expect(body.chat_channel_participation).toEqual({
      general: "strict",
      random: "muted",
    });
  });

  it("keeps participation choices on their own rows while both names are empty", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
        chat_channels: ["general", "random"],
        chat_channel_participation: { general: "strict", random: "muted" },
      }),
    );
    renderSetupPage("/setup?section=members&tab=slack");
    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    const first = await screen.findByDisplayValue("general");
    const second = screen.getByDisplayValue("random");
    await user.clear(first);
    await user.clear(second);
    await user.type(second, "ops");
    await user.type(first, "general");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.chat_channel_participation).toEqual({ general: "strict", ops: "muted" });
  });

  it.each([
    ["removeButton", "removeConfirmTitle", paths.removeMember],
    ["deleteButton", "deleteConfirmTitle", paths.removeIdentity],
  ] as const)(
    "takes the member out after confirming %s in the modal",
    async (button, title, call) => {
      const user = userEvent.setup();
      routes[paths.member] = json(200, memberConfigDetail());
      renderSetupPage("/setup?section=members");

      await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
      await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));

      // The footer button opens the confirmation modal; the modal's own
      // button performs it.
      await user.click(await screen.findByRole("button", { name: t(`setup.members.${button}`) }));
      expect(await screen.findByText(t(`setup.members.${title}`))).toBeInTheDocument();
      const modal = screen.getByRole("dialog");
      await user.click(within(modal).getByRole("button", { name: t(`setup.members.${button}`) }));

      await waitFor(() => expect(requests(call)).toHaveLength(1));
      expect(requests(call)[0]?.path.split("/").at(-1)).toBe("alice");
      expect(
        requests(button === "removeButton" ? paths.removeIdentity : paths.removeMember),
      ).toHaveLength(0);
    },
  );

  it("reloads a saved member after leaving the members section during first setup", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    let members: Array<{
      person_id: string;
      name: string;
      person_type: "agent";
      is_active: boolean;
      roles: string[];
    }> = [];
    routes[paths.team] = async () => {
      return json(200, {
        project: { name: "", language_code: "en", language_name: "English" },
        default_person_id: "",
        members,
      });
    };
    answerOnce(paths.addMember, async (req) => {
      const request = req.body as MemberSetupRequest;

      members = [
        {
          person_id: request.person_id,
          name: request.person_name,
          person_type: "agent",
          is_active: request.is_active,
          roles: request.roles ?? [],
        },
      ];
      return json(200, configWriteResponse());
    });
    renderSetupPage("/setup?section=members");

    await fillRequiredMemberBasics(user, { personId: "carol", personName: "Carol" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
    expect(screen.getByText("Input progress: 2 of 4 sections completed")).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "Workspace" }));
    expect(screen.queryByText("Carol", { exact: true })).not.toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "Members" }));

    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
  });

  it("loads saved members again after remounting first setup", async () => {
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        {
          person_id: "carol",
          name: "Carol",
          person_type: "agent",
          is_active: true,
        },
      ],
    });

    const firstMount = renderSetupPage("/setup?section=members");
    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
    firstMount.unmount();

    renderSetupPage("/setup?section=members");

    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
    expect(requests(paths.team)).toHaveLength(2);
  });

  it("locks human members inactive and uses Slack User ID settings", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await screen.findByLabelText("Member ID");
    await selectBasicMemberType(user, "Human");

    expect(
      screen.queryByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("tab", { name: t("setup.members.tabs.patrol") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("tab", { name: t("setup.members.tabs.diagnostics") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("setup.members.diagnostics.run") }),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.speakingStyle"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterTraits"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterInterests"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterArchetype"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterJoinWhen"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterAvoidWhen"))).not.toBeInTheDocument();
    expect(
      screen.queryByLabelText(t("setup.members.characterContributionStyle")),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.relationships"))).not.toBeInTheDocument();

    const activeSwitch = screen.getByRole("switch", {
      name: new RegExp(t("setup.members.activeSwitch")),
    });
    expect(activeSwitch).toBeDisabled();
    await waitFor(() => expect(activeSwitch).not.toBeChecked());
    expect(screen.getByText(t("setup.members.activeHumanHint"))).toBeInTheDocument();

    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    expect(await screen.findByLabelText(t("setup.members.slackUserId"))).toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.chatChannelAdd"))).not.toBeInTheDocument();
    expect(
      screen.queryByLabelText(t("setup.members.chatParticipationPolicy")),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.slackBotToken"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.slackAppToken"))).not.toBeInTheDocument();
  });

  it("saves human members with agent execution settings cleared", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await fillRequiredMemberBasics(user, { personId: "bob", personName: "Bob" });
    await selectBasicMemberType(user, "Human");
    await fill(user, screen.getByLabelText(t("setup.members.gitEmail")), "bob@example.com");
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    await fill(user, await screen.findByLabelText(t("setup.members.slackUserId")), "U012345678");
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(lastMemberAddRequest()).toMatchObject({
      person_type: "human",
      is_active: false,
      git_email: "bob@example.com",
      speaking_style: "",
      relationships: "",
      character: {},
      routine_commands: [],
      task_schedules: [],
      chat_channels: [],
      chat_channel_participation: {},
      // A human's accounts are the human's own: no token of any provider.
      accounts: {
        slack: { user_id: "U012345678" },
      },
    });
  });

  it("validates Slack channels and tokens", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    await screen.findByLabelText("Member ID");
    await user.click(await screen.findByRole("tab", { name: "Slack" }));

    const channelInput = await screen.findByLabelText(t("setup.members.chatChannelAdd"));
    await user.type(channelInput, "Dev");
    await user.click(screen.getByRole("button", { name: t("setup.members.chatChannelAddButton") }));
    expect(await screen.findByText(t("setup.validation.chatChannelsInvalid"))).toBeInTheDocument();
    expect(screen.queryAllByLabelText(t("setup.members.chatParticipationPolicy"))).toHaveLength(0);

    await user.clear(channelInput);
    await user.type(channelInput, "開発");
    fireEvent.keyDown(channelInput, { key: "Enter", isComposing: true });
    expect(screen.queryAllByLabelText(t("setup.members.chatParticipationPolicy"))).toHaveLength(0);
    fireEvent.keyDown(channelInput, { key: "Enter", isComposing: false });
    await screen.findByDisplayValue("開発");

    await fill(user, screen.getByLabelText(t("setup.members.slackBotToken")), "not-a-token");
    expect(await screen.findByText(t("setup.validation.slackBotTokenInvalid"))).toBeInTheDocument();
  });

  it("applies and clears the character preset on the Basic tab", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    // The archetype field's label embeds a "Set default value" action button, so
    // target the input by its preset placeholder instead of the label text.
    const archetype = (await screen.findByPlaceholderText(
      "rapid_prototyper_and_accelerator",
    )) as HTMLInputElement;
    // The default add form applies the "energetic" preset, so the archetype
    // is pre-filled.
    await waitFor(() => expect(archetype.value).toBe("rapid_prototyper_and_accelerator"));

    await user.click(screen.getByRole("button", { name: t("setup.members.clearDefaults") }));
    await waitFor(() => expect(archetype).toHaveValue(""));
  });

  it("surfaces a roles loading error", async () => {
    routes[paths.roles] = refusal(new Error("roles down"));
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");

    expect(await screen.findByText(t("setup.members.rolesLoadError"))).toBeInTheDocument();
  });

  it("runs member diagnostics from the diagnostics tab", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail());
    routes[paths.diagnostics] = json(200, {
      ok: false,
      checks: [
        {
          section: "github",
          code: "github_token_missing",
          status: "error",
          target: "alice",
          message: "Token missing",
          person_id: "alice",
          context: {},
        },
      ],
    });
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
    await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.diagnostics") }));
    await user.click(
      await screen.findByRole("button", { name: t("setup.members.diagnostics.run") }),
    );

    await waitFor(() =>
      expect(new URLSearchParams(requests(paths.diagnostics)[0]?.search).get("person_id")).toBe(
        "alice",
      ),
    );
    const panel = screen.getByRole("tabpanel", { name: t("setup.members.tabs.diagnostics") });
    const results = await within(panel).findByRole("list");
    expect(within(results).getByRole("listitem")).toHaveTextContent("Token missing");
    expect(within(results).queryByRole("alert")).not.toBeInTheDocument();
  });
});

/** The warning a member editor tab carries while its fields hold an error. */
function tabErrorMark(tab: HTMLElement) {
  return tab.querySelector<HTMLElement>(".mantine-Tabs-tabSection .mantine-ThemeIcon-root");
}

async function selectBasicMemberType(
  user: ReturnType<typeof userEvent.setup>,
  optionLabel: string,
) {
  await user.click(await screen.findByRole("combobox", { name: t("setup.members.type") }));
  await user.click(await screen.findByRole("option", { name: optionLabel }));
}

const PATROL_COMMAND_OPTIONS: CommandOption[] = [
  commandOption({
    command: "workflows/ticket_driven_workflow",
    label: "Ticket workflow",
  }),
  commandOption({
    command: "report",
    label: "Report",
    source: "workspace",
    path: "report.md",
    arguments: [
      { name: "target", kind: "positional", required: true, default: "" },
      { name: "--format", kind: "keyword", required: false, default: "" },
    ],
  }),
];

// The routine selector reads its own catalog (commands that self-declare
// `routine: true`, discovered across workspace + template). A distinctive label
// proves the routine MultiSelect uses this catalog rather than the plain
// /commands/options list, and an ineligible entry proves declared-but-unrunnable
// routines stay visible instead of being dropped.
const PATROL_ROUTINE_OPTIONS: CommandOption[] = [
  commandOption({
    command: "workflows/ticket_driven_workflow",
    label: "Routine Ticket Workflow",
    source: "template",
    routine_eligible: true,
  }),
  commandOption({
    command: "workflows/needs_input",
    label: "Needs Input",
    source: "template",
    routine_eligible: false,
  }),
];

async function openPatrolTab(user: ReturnType<typeof userEvent.setup>) {
  renderSetupPage("/setup?section=members&tab=patrol");
  await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
  await screen.findByText(t("setup.members.patrol.title"));
}

describe("PatrolSettingsEditor", () => {
  beforeEach(() => {
    // The loaded member has no GitHub linking, so the rest of the form stays
    // valid and save reflects only the patrol/schedule changes under test.
    routes[paths.member] = json(200, memberConfigDetail());
    routes[paths.commands] = json(200, { options: PATROL_COMMAND_OPTIONS });
    routes[paths.routines] = json(200, {
      options: PATROL_ROUTINE_OPTIONS,
      default_command: "workflows/ticket_driven_workflow",
    });
  });

  it.each(["routine-empty", "routine-ineligible", "command-empty", "cron-empty", "cron-invalid"])(
    "explains %s beside Save from Basic and clears the reason after repair",
    async (kind) => {
      const user = userEvent.setup();
      if (kind === "routine-ineligible") {
        routes[paths.member] = json(
          200,
          memberConfigDetail({ routine_commands: ["workflows/needs_input"] }),
        );
      }
      await openPatrolTab(user);
      let reason: string;
      if (kind === "routine-empty") {
        await user.click(screen.getByText(t("setup.members.patrol.overrideRoutine")));
        expect(
          screen.queryByText(t("setup.members.patrol.routineRequired")),
        ).not.toBeInTheDocument();
        const input = screen
          .getAllByLabelText(t("setup.members.patrol.routineCommands"))
          .find((element) => element instanceof HTMLInputElement && element.type !== "hidden");
        await user.click(input as HTMLElement);
        await user.keyboard("{Backspace}{Escape}");
        reason = t("setup.members.patrol.routineRequired");
      } else if (kind === "routine-ineligible") {
        reason = t("setup.members.patrol.routineIneligible");
      } else {
        await user.click(
          screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }),
        );
        if (kind === "command-empty") {
          await user.click(screen.getByRole("radio", { name: t("commands.modeCustom") }));
          reason = t("setup.members.patrol.commandRequired");
        } else {
          await user.click(
            screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.custom") }),
          );
          const input = screen.getByLabelText(t("setup.members.patrol.cron"));
          await user.clear(input);
          if (kind === "cron-invalid") await user.type(input, "0 9 * *");
          reason = t("setup.members.patrol.cronInvalid");
        }
      }
      await user.click(screen.getByRole("tab", { name: /Basic/ }));
      const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
      expect(save).toBeDisabled();
      expect(save).toHaveAccessibleDescription(expect.stringContaining(`Patrol: ${reason}`));
      const summary = document.getElementById(save.getAttribute("aria-describedby")!);
      expect(summary).toHaveTextContent(reason);
      expect(summary).not.toHaveAttribute("role", "alert");
      expect(summary).not.toHaveAttribute("aria-live");
      expect(tabErrorMark(screen.getByRole("tab", { name: "Patrol" }))).not.toBeNull();
      await user.click(screen.getByRole("tab", { name: /Patrol/ }));
      if (kind.startsWith("routine")) {
        await user.click(screen.getByText(t("setup.members.patrol.overrideRoutine")));
      } else {
        await user.click(
          screen.getByRole("button", { name: t("setup.members.patrol.removeSchedule") }),
        );
      }
      await user.click(screen.getByRole("tab", { name: /Basic/ }));
      expect(save).toBeEnabled();
      expect(save).not.toHaveAttribute("aria-describedby");
      expect(tabErrorMark(screen.getByRole("tab", { name: "Patrol" }))).toBeNull();
    },
  );

  it("lists routine candidates from the dedicated routine catalog", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    // Enabling the override seeds the default routine; the selected
    // value renders with the routine catalog's label rather than the plain
    // /commands/options entry, proving the routine selector reads its own
    // catalog.
    await user.click(await screen.findByText(t("setup.members.patrol.overrideRoutine")));
    expect(
      (await screen.findAllByText("Routine Ticket Workflow (workflows/ticket_driven_workflow)"))
        .length,
    ).toBeGreaterThan(0);
  });

  it("does not seed the default routine while editing an existing GitHub member with no patrol commands", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(200, projectConfig({ services: CODE_HOST_AND_SLACK }));
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        git_email: "bot@example.com",
        accounts: {
          github: {
            account_type: "machine_user",
            username: "bot",
            installation_id: null,
            app_id: null,
            has_private_key: false,
            has_access_token: true,
          },
        },
        routine_commands: [],
      }),
    );
    await openPatrolTab(user);

    expect(
      await screen.findByText(t("setup.members.patrol.noRoutineCommands")),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("Routine Ticket Workflow (workflows/ticket_driven_workflow)"),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.routine_commands).toEqual([]);
  });

  it("keeps an ineligible routine candidate visible with a reason", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    // Enable the override, then open the routine selector dropdown. The declared
    // but input-requiring candidate is shown with its ineligibility reason
    // rather than hidden.
    await user.click(await screen.findByText(t("setup.members.patrol.overrideRoutine")));
    const routineInput = screen
      .getAllByLabelText(t("setup.members.patrol.routineCommands"))
      .find((element) => element instanceof HTMLInputElement && element.type !== "hidden");
    await user.click(routineInput as HTMLElement);

    expect(
      await screen.findByText(t("setup.members.patrol.routineIneligible")),
    ).toBeInTheDocument();
  });

  it("shows a routine catalog loading error and disables patrol command editing", async () => {
    const user = userEvent.setup();
    routes[paths.routines] = refusal(new Error("routine catalog failed"));
    await openPatrolTab(user);

    expect(await screen.findByText(t("setup.members.patrol.routineLoadError"))).toBeInTheDocument();
    expect(
      screen.getByRole("switch", { name: new RegExp(t("setup.members.patrol.overrideRoutine")) }),
    ).toBeDisabled();
  });

  it("explains that patrol is skipped when no routine commands are configured", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    expect(
      await screen.findByText(t("setup.members.patrol.noRoutineCommands")),
    ).toBeInTheDocument();
    expect(
      screen.queryByLabelText(t("setup.members.patrol.routineCommands")),
    ).not.toBeInTheDocument();
  });

  it("adds and removes a scheduled command", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    expect(await screen.findByText(t("setup.members.patrol.noSchedules"))).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));

    // A freshly added schedule defaults to the first catalog command.
    expect(
      await screen.findByDisplayValue("Ticket workflow (workflows/ticket_driven_workflow)"),
    ).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", { name: t("setup.members.patrol.removeSchedule") }),
    );
    expect(await screen.findByText(t("setup.members.patrol.noSchedules"))).toBeInTheDocument();
  });

  it("links a workspace command's script to the command screen, keeping the path to copy", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));

    // A bundled template is not on the command screen: its path is only shown.
    expect(await screen.findByText("workflows/ticket_driven_workflow.md")).toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: "workflows/ticket_driven_workflow.md" }),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.copyScriptPath") })).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: t("commands.command") }));
    await user.click(await screen.findByRole("option", { name: /Report \(report\)/ }));

    const link = await screen.findByRole("link", { name: "report.md" });
    expect(link).toHaveAttribute("href", "/commands?command=report");
    expect(screen.getByRole("button", { name: t("commands.copyScriptPath") })).toBeInTheDocument();
  });

  it("converts catalog command args into the task_schedules payload", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));
    // Switch the schedule's command to the catalog "report" command, which
    // exposes positional and keyword argument inputs.
    await user.click(await screen.findByRole("combobox", { name: t("commands.command") }));
    await user.click(await screen.findByRole("option", { name: /Report \(report\)/ }));

    await fill(user, await screen.findByLabelText("target *"), "weekly report");
    await fill(user, screen.getByLabelText("--format"), "pdf");

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.task_schedules).toEqual([
      { command: 'report "weekly report" --format=pdf', schedules: ["0 9 * * *"] },
    ]);
  });

  it("edits custom command raw args and converts them into task_schedules", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));
    await user.click(await screen.findByRole("radio", { name: t("commands.modeCustom") }));

    await fill(user, await screen.findByLabelText(t("commands.command")), "my/custom_command");
    await fill(user, screen.getByLabelText(t("commands.extraArgs")), "--verbose");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.task_schedules).toEqual([
      { command: "my/custom_command --verbose", schedules: ["0 9 * * *"] },
    ]);
  });

  it("switches schedule presets and converts each to a cron expression", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));

    // Default is daily at 09:00.
    expect(await screen.findByDisplayValue("0 9 * * *")).toBeInTheDocument();

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.hourly") }),
    );
    await waitFor(() => expect(screen.getByDisplayValue("0 * * * *")).toBeInTheDocument());

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.weekly") }),
    );
    await waitFor(() => expect(screen.getByDisplayValue("0 9 * * 1")).toBeInTheDocument());

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.custom") }),
    );
    // The custom-cron input is seeded from the draft's stored cron string (the
    // original daily expression), independent of the preset-driven generated cron.
    const cronField = await screen.findByLabelText(t("setup.members.patrol.cron"));
    expect(cronField).toHaveValue("0 9 * * *");
  });
});

function teamIntelligenceConfig(overrides: Partial<IntelligenceConfig> = {}): IntelligenceConfig {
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
      resources: { memory_mib: 4096, cpus: 2 },
      network: { mode: "deny", allowed_domains: [], allow_local_network: false },
      dns: { nameservers: "host" },
    },
    filesystem_grants: { documents: [] },
    local_grants: { paths: [], deny: [] },
    ...overrides,
  };
}

function memberIntelligenceConfig(overrides: Partial<IntelligenceConfig> = {}): IntelligenceConfig {
  return teamIntelligenceConfig({
    person_id: "alice",
    inherited: false,
    model_mapping: {
      default: "models/openai.yml",
      openai: "models/openai.yml",
      gemini: "models/gemini.yml",
    },
    models: [
      {
        path: "models/openai.yml",
        provider: "openai",
        model_class: "OpenAIModel",
        parameters: { id: "gpt-5" },
        effort: {},
      },
      {
        path: "models/gemini.yml",
        provider: "gemini",
        model_class: "GeminiModel",
        parameters: { id: "gemini-2.5" },
        effort: {},
        effort_fields: [{ key: "id", type: "model_id", values: [], minimum: null, maximum: null }],
      },
    ],
    cli_agent_mapping: {
      default: "cli_agents/codex/default.yml",
      codex: "cli_agents/codex/codex.yml",
      claude: "cli_agents/claude/claude.yml",
    },
    cli_agents: [
      {
        path: "cli_agents/codex/default.yml",
        name: "codex",
        effort: {},
      },
      {
        path: "cli_agents/claude/default.yml",
        name: "claude",
        effort: {},
      },
    ],
    brain_mapping: [],
    ...overrides,
  });
}

/** Saving is deliberate now, so every settings test has to press the button. */
async function chooseSlack(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("combobox", { name: t("setup.integrations.chat") }));
  await user.click(await screen.findByRole("option", { name: "Slack" }));
}

async function saveSection(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: t("setup.save.action") }));
}

async function openTeamIntelligenceAdvanced(user: ReturnType<typeof userEvent.setup>) {
  renderSetupPage("/setup");
  // The intelligence section is reached through the sidebar nav (only the
  // members section is deep-linkable via the URL).
  await user.click(await screen.findByRole("link", { name: t("setup.nav.intelligence") }));
  await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));
  // The advanced editor loads its config lazily; wait for a unique label.
  await screen.findByText(t("setup.intelligence.tabs.models"));
}

async function openMemberIntelligenceTab(user: ReturnType<typeof userEvent.setup>) {
  renderSetupPage("/setup?section=members");
  await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));
  await user.click(await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }));
}

// The member intelligence tab mirrors the team layout: the friendly default
// provider/CLI cards on top, with the full editor behind a "詳細設定" accordion.
// Tests that drive the full editor must expand it first.
async function openMemberIntelligenceAdvanced(user: ReturnType<typeof userEvent.setup>) {
  await openMemberIntelligenceTab(user);
  await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));
  await screen.findByText(t("setup.intelligence.tabs.models"));
}

describe("IntelligenceEditor (team default)", () => {
  beforeEach(() => {
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
    routes[paths.environment] = json(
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
            problem: "",
          },
        ],
      }),
    );
  });

  it("renames an LLM slot on blur and sends it on save, without losing focus while typing", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        model_mapping: {
          default: "models/openai/default.yml",
          custom_slot: "models/openai/custom.yml",
        },
        models: [
          {
            path: "models/openai/default.yml",
            provider: "openai",
            model_class: "OpenAIModel",
            parameters: { id: "gpt-5" },
            effort: {},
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
          {
            path: "models/openai/custom.yml",
            provider: "openai",
            model_class: "OpenAIModel",
            parameters: { id: "gpt-5" },
            effort: {},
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
      }),
    );

    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const inputs = await screen.findAllByLabelText(t("setup.intelligence.slot"));
    const slotInput = inputs.find((input) => (input as HTMLInputElement).value === "custom_slot");
    expect(slotInput).toBeInTheDocument();

    await user.click(slotInput!);
    await user.clear(slotInput!);
    await fill(user, slotInput!, "renamed-slot");

    expect(slotInput).toHaveFocus();
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    // The rename commits on blur; the save button is what sends it.
    fireEvent.blur(slotInput!);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.model_mapping).toHaveProperty("renamed-slot");
    expect(body.model_mapping).not.toHaveProperty("custom_slot");
  });

  it("gives a new CLI slot its own definition on the same tool", async () => {
    // Two slots sharing one definition could never differ, which is the whole
    // point of having slots.
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    await user.click(
      await screen.findByRole("button", { name: t("setup.intelligence.addCliSlot") }),
    );

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.cli_agent_mapping).toMatchObject({
      default: "cli_agents/codex/default.yml",
      new_cli_slot: "cli_agents/codex/new_cli_slot.yml",
    });
    // Same tool, separate definitions.
    const definitions = body.cli_agents?.map((agent) => agent.path) ?? [];
    expect(new Set(definitions).size).toBe(definitions.length);
  });

  it("renames a CLI slot on blur and sends it on save, without losing focus while typing", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        cli_agent_mapping: {
          default: "cli_agents/codex/default.yml",
          custom_cli: "cli_agents/codex/custom_cli.yml",
        },
        // The backend returns one definition per referenced path, so a slot
        // with its own definition on the same tool gets its own entry.
        cli_agents: [
          {
            path: "cli_agents/codex/default.yml",
            name: "codex",
            effort: {},
          },
          {
            path: "cli_agents/codex/custom_cli.yml",
            name: "codex",
            effort: {},
          },
        ],
      }),
    );

    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const inputs = await screen.findAllByLabelText(t("setup.intelligence.slot"));
    const slotInput = inputs.find((input) => (input as HTMLInputElement).value === "custom_cli");
    expect(slotInput).toBeInTheDocument();

    await user.click(slotInput!);
    await user.clear(slotInput!);
    await fill(user, slotInput!, "renamed-cli");

    expect(slotInput).toHaveFocus();
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    // The rename commits on blur; the save button is what sends it.
    fireEvent.blur(slotInput!);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.cli_agent_mapping).toHaveProperty("renamed-cli");
    expect(body.cli_agent_mapping).not.toHaveProperty("custom_cli");
  });

  it("only changes the defaults using the cards and keeps custom slots editable", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    expect(
      screen.queryByRole("combobox", { name: t("setup.intelligence.provider") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("combobox", { name: t("setup.intelligence.cliAgent") }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.intelligence.addLlmSlot") }));
    await user.click(screen.getByRole("button", { name: t("setup.intelligence.addCliSlot") }));
    expect(
      screen.getAllByRole("combobox", { name: t("setup.intelligence.provider") }),
    ).toHaveLength(1);
    expect(
      screen.getAllByRole("combobox", { name: t("setup.intelligence.cliAgent") }),
    ).toHaveLength(1);
  });

  it("shows a localized advanced-load failure next to Save", async () => {
    routes[paths.intelligences] = json(500, { message: "Internal detail from the server" });
    renderSetupPage("/setup?section=intelligence&advanced=intelligence");

    const error = await screen.findByText(t("setup.intelligence.loadAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent(
      "Internal detail from the server",
    );
    expect(error.closest(".intelligence-settings-heading")).toContainElement(
      screen.getByRole("button", { name: t("setup.save.action") }),
    );
  });

  it.each([
    ["refused as stale", "config_changed"],
    ["refused because another writer holds the files", "config_busy"],
  ])("does not save the advanced half when the basic half is %s", async (_name, code) => {
    // One button, two writes. Applying only the second is worse than applying
    // neither, and it contradicts the message the user was just shown.
    const user = userEvent.setup();
    routes[paths.saveProject] = refusal(
      new ApiRequestError({ code, message: "refused", context: { revisions: {} } }),
    );
    await openTeamIntelligenceAdvanced(user);
    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("composes the advanced save against what the basic save just wrote", async () => {
    // One button saves both halves, and the basic half rewrites two of the
    // files the advanced half guards. Sending the revisions read before that
    // write would make the screen collide with itself on every provider
    // change, and report it as a conflict with another edit.
    const user = userEvent.setup();
    routes[paths.saveProject] = json(
      200,
      configWriteResponse({
        "team/project.yml": "p2",
        "intelligences/model_mapping.yml": "m2",
        "intelligences/cli_agent_mapping.yml": "c2",
      }),
    );
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].expected_revisions,
    ).toMatchObject({
      "intelligences/model_mapping.yml": "m2",
      "intelligences/cli_agent_mapping.yml": "c2",
    });
  });

  it("carries the revisions its own save reported into the next one", async () => {
    // The editor stays open after a save, so a second one composed against what
    // it was loaded with would collide with the first and be reported as a
    // conflict with another edit -- discarding the second edit.
    const user = userEvent.setup();
    // The refetch a save starts is held open, because that is the case the
    // reply has to cover: a save that overtakes it would otherwise send the
    // revision it has already replaced.
    let releaseRefetch = () => {};
    const refetched = new Promise<void>((resolve) => {
      releaseRefetch = resolve;
    });
    let loaded = false;
    routes[paths.intelligences] = async () => {
      if (loaded) {
        await refetched;
      }
      loaded = true;
      return json(200, teamIntelligenceConfig({ revisions: { "intelligences/": "tree-1" } }));
    };
    routes[paths.saveIntelligences] = json(
      200,
      configWriteResponse({ "intelligences/": "tree-2" }),
    );
    await openTeamIntelligenceAdvanced(user);
    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));

    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-7");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(2));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].expected_revisions,
    ).toMatchObject({
      "intelligences/": "tree-1",
    });
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[1].expected_revisions,
    ).toMatchObject({
      "intelligences/": "tree-2",
    });
    releaseRefetch();
  });

  it("sends a model definition edit through updateIntelligenceConfig on save", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body).toMatchObject({ person_id: null, inherit_team_defaults: false });
    expect(body.models?.[0]).toMatchObject({
      path: "models/openai/default.yml",
      parameters: { id: "gpt-6" },
    });
  });

  it("writes nothing until the save button is pressed", async () => {
    const user = userOnFakeClock();
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await fill(user, modelId, "X");

    await vi.advanceTimersByTimeAsync(LONGER_THAN_ANY_AUTOSAVE_MS);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
  });

  it("does not offer Jev for ordinary command assignments", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const engine = screen.getAllByRole("combobox", { name: t("setup.intelligence.engine") })[0];
    await user.click(engine);
    expect(screen.getByRole("option", { name: "LLM" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "CLI" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Jev" })).not.toBeInTheDocument();
  });

  it.each(["LLM", "Jev"])("creates an absent chat assignment by selecting %s", async (label) => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(
      screen.getByText(t("decision.title")).closest(".mantine-Card-root")! as HTMLElement,
    );
    const engine = card.getByRole("combobox", { name: t("setup.intelligence.engine") });
    expect(engine).toHaveValue("");
    expect(card.getByRole("combobox", { name: t("setup.intelligence.target") })).toBeDisabled();
    await user.click(engine);
    await user.click(await screen.findByRole("option", { name: label }));
    if (label === "Jev") {
      expect(
        card.queryByRole("combobox", { name: t("setup.intelligence.target") }),
      ).not.toBeInTheDocument();
      expect(card.getByText(t("decision.jevLatest"))).toBeInTheDocument();
    }
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].brain_mapping,
    ).toEqual([
      teamIntelligenceConfig().brain_mapping[0],
      expect.objectContaining({
        name: "chat_decision",
        engine: label.toLowerCase(),
        target: label === "Jev" ? "jev-latest" : "default",
      }),
    ]);
  });

  it("shows an existing CLI chat assignment as unresolved", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        brain_mapping: [
          {
            name: "chat_decision",
            brain_class: "guildbotics.guest.cli_agent.CliAgentBrain",
            engine: "cli",
            target: "default",
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(document.getElementById("decision-settings")!);
    const engine = card.getByRole("combobox", { name: t("setup.intelligence.engine") });
    expect(engine).toHaveValue("");
    await user.click(engine);
    expect(screen.getByRole("option", { name: "LLM" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Jev" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "CLI" })).not.toBeInTheDocument();
  });

  it("saves a Jev key through the section save without including it in config", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(document.getElementById("decision-settings")!);
    expect(card.queryByLabelText(t("decision.key"))).not.toBeInTheDocument();
    await user.click(card.getByRole("combobox", { name: t("setup.intelligence.engine") }));
    await user.click(screen.getByRole("option", { name: "Jev" }));
    const key = card.getByLabelText(t("decision.key"));
    await fill(user, key, "synthetic-new-key");
    expect(requests(paths.saveDecision)).toHaveLength(0);
    await saveSection(user);
    await waitFor(() =>
      expect(writes(paths.saveDecision)).toContainEqual({ value: "synthetic-new-key" }),
    );
    await waitFor(() => expect(key).toHaveValue(""));
    expect(
      JSON.stringify(writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)),
    ).not.toContain("synthetic-new-key");
    expect(JSON.stringify(writes<ProjectConfigUpdateRequest>(paths.saveProject))).not.toContain(
      "synthetic-new-key",
    );
  });

  it.each(["blank", "hidden"])(
    "keeps the registered Jev key when the input is %s",
    async (kind) => {
      const user = userEvent.setup();
      await openTeamIntelligenceAdvanced(user);
      const card = within(document.getElementById("decision-settings")!);
      await user.click(card.getByRole("combobox", { name: t("setup.intelligence.engine") }));
      await user.click(screen.getByRole("option", { name: "Jev" }));
      if (kind === "hidden") {
        await fill(user, card.getByLabelText(t("decision.key")), "do-not-save-hidden-key");
        await user.click(card.getByRole("combobox", { name: t("setup.intelligence.engine") }));
        await user.click(screen.getByRole("option", { name: "LLM" }));
        expect(card.queryByLabelText(t("decision.key"))).not.toBeInTheDocument();
      }
      await saveSection(user);
      await waitFor(() => expect(requests(paths.saveIntelligences)).not.toHaveLength(0));
      expect(requests(paths.saveDecision)).toHaveLength(0);
    },
  );

  it("retries a key-only save after failure without losing the input", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        brain_mapping: [
          {
            name: "chat_decision",
            brain_class: "guildbotics.intelligences.brains.jev.JevBrain",
            engine: "jev",
            target: "jev-latest",
          },
        ],
      }),
    );
    answerOnce(paths.saveDecision, refusal(new Error("save failed")));
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(document.getElementById("decision-settings")!);
    const key = card.getByLabelText(t("decision.key"));
    await fill(user, key, "synthetic-retry-key");
    await saveSection(user);
    await screen.findByText(t("setup.intelligence.saveAdvancedError"));
    expect(key).toHaveValue("synthetic-retry-key");
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await saveSection(user);
    await waitFor(() => expect(key).toHaveValue(""));
    expect(requests(paths.saveDecision)).toHaveLength(2);
  });

  it("edits the brain feature-to-engine mapping and sends the new assignment", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const engineSelect = (
      await screen.findAllByRole("combobox", {
        name: t("setup.intelligence.engine"),
      })
    )[0];
    await user.click(engineSelect);
    await user.click(await screen.findByRole("option", { name: "CLI" }));

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.brain_mapping?.[0]).toMatchObject({
      name: "writer",
      engine: "cli",
      target: "default",
    });
  });

  it("sends a typed effort edit through the API on save", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.customize") }))[0],
    );
    await user.click(screen.getByLabelText("low reasoning_effort"));
    await user.click(await screen.findByRole("option", { name: "low" }));
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    // Customizing one level keeps the inherited settings of the other, instead
    // of saving a mapping that silently drops `high`.
    expect(body.models?.[0].effort).toEqual({
      high: { reasoning_effort: "high" },
      low: { reasoning_effort: "low" },
    });
  });

  it("saves neither half while the advanced settings hold an invalid entry", async () => {
    // One button, two writes: an invalid advanced draft must stop the button
    // as a whole. Saving the basic half and reporting success while the
    // advanced half is dropped would contradict what the screen says.
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.customize") }))[0],
    );
    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.showJson") }))[0],
    );
    const effortInput = await screen.findByLabelText(t("setup.intelligence.effortJson"));
    await user.click(effortInput);
    await user.paste("{not json");
    expect(await screen.findByText(t("setup.intelligence.effortJsonError"))).toBeInTheDocument();

    await saveSection(user);

    expect(await screen.findByText(t("setup.invalidSave.body"))).toBeInTheDocument();
    expect(requests(paths.saveProject)).toHaveLength(0);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("reseeds the model effort editor when the slot switches provider", async () => {
    // The editor seeds its state once per mount. Switching provider replaces
    // what the slot inherits, so a field that did not remount would keep
    // showing the previous provider's settings.
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    expect(await screen.findByText(/reasoning_effort = high/)).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", {
        name: t("setup.intelligence.apiKeyButtonLabel", { provider: "Google Gemini" }),
      }),
    );
    await user.type(
      screen.getByLabelText(t("setup.intelligence.apiKeyLabel", { provider: "Google Gemini" })),
      "synthetic-gemini-key",
    );
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Google Gemini" }));

    expect(screen.queryByText(/reasoning_effort = high/)).not.toBeInTheDocument();
  });

  it("shows each slot's tool as this device can run it", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    await screen.findByText(t("setup.intelligence.tabs.cli"));
    const configuredLabels = screen
      .getAllByText(t("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" }))
      .filter((label) => label.classList.contains("detection"));
    expect(configuredLabels.length).toBeGreaterThan(0);
    for (const label of configuredLabels) {
      expect(label).toHaveStyle({ color: "var(--color-text-subtle)" });
    }
  });

  it("surfaces a save error returned by updateIntelligenceConfig", async () => {
    const user = userEvent.setup();
    answerOnce(paths.saveIntelligences, refusal(new Error("write blew up")));
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "broken-model");
    await saveSection(user);

    const error = await screen.findByText(t("setup.intelligence.saveAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent("write blew up");
    expect(error.closest(".intelligence-settings-heading")).toContainElement(
      screen.getByRole("button", { name: t("setup.save.action") }),
    );
  });
});

describe("IntelligenceEditor (member override)", () => {
  beforeEach(() => {
    routes[paths.lastTurns] = json(200, []);
    // Two providers and two AI CLI tools are available so the full editor offers
    // a non-default option to select for the member override.
    routes[paths.project] = json(
      200,
      projectConfig({
        description: "Demo project",
        provider_api_keys: { openai: true, gemini: true, anthropic: false },
      }),
    );
    routes[paths.environment] = json(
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
            problem: "",
          },
          {
            name: "claude",
            label: "Claude Code",
            members: [],
            config_reference: "cli_agents/claude/default.yml",
            provisioned: true,
            credentials_saved: true,
            authentication_failed: false,
            usage_supported: false,
            usage_check: null,
            login_command: "/Users/me/.guildbotics/bin/guildbotics environment login claude",
            problem: "",
          },
        ],
      }),
    );
    routes[paths.member] = json(200, memberConfigDetail());
    routes[paths.intelligences] = json(200, memberIntelligenceConfig());
  });

  it.each(
    [
      { model: "actual-model", specified: true, key: "specified", effort: "high" },
      { model: "actual-model", specified: false, key: "default", effort: "xhigh" },
      { model: "actual-model", specified: false, key: "default", effort: "" },
      { model: "", specified: false, key: "defaultModelNotReported", effort: "" },
      { model: "", specified: true, key: "specified", effort: "high" },
      { model: null, specified: false, key: "noRecord", effort: "" },
    ].flatMap((entry) => [false, true].map((inherited) => ({ ...entry, inherited }))),
  )(
    "shows the member card's $key last turn on this machine (inherited=$inherited)",
    async ({ model, specified, key, inherited, effort }) => {
      routes[paths.intelligences] = async (req) => {
        const personId = new URLSearchParams(req.search).get("person_id");
        return json(
          200,
          personId ? memberIntelligenceConfig({ inherited }) : teamIntelligenceConfig(),
        );
      };
      const timestamp = "2026-09-29T10:02:00Z";
      routes[paths.lastTurns] = json(200, [
        {
          person_id: "another-member",
          agent: "codex",
          model: "other-model",
          effort: "other-effort",
          model_specified: true,
          timestamp,
        },
        ...(model === null
          ? []
          : [
              {
                person_id: "alice",
                agent: "codex",
                model,
                model_specified: specified,
                effort,
                timestamp,
              },
            ]),
      ]);
      await openMemberIntelligenceTab(userEvent.setup());
      const role = inherited ? "group" : "button";
      const card = await screen.findByRole(role, { name: "OpenAI Codex CLI" });
      const expectedSummary =
        model === null
          ? t("setup.intelligence.lastTurn.noRecord", { machine: "studio" })
          : model || specified
            ? t("setup.intelligence.lastTurn.modelWithSource", {
                model: model || t("setup.intelligence.lastTurn.modelNotReported"),
                source: t(`setup.intelligence.lastTurn.${key}`),
              })
            : t("setup.intelligence.lastTurn.defaultModelNotReported");
      await waitFor(() => expect(card).toHaveTextContent(expectedSummary));
      expect(card).not.toHaveTextContent("other-model");
      expect(card).not.toHaveTextContent("other-effort");
      if (model !== null) {
        const effortText = t("setup.intelligence.lastTurn.effort", {
          effort: effort || t("setup.intelligence.lastTurn.effortUnknown"),
        });
        expect(card).toHaveTextContent(effortText);
        expect(card).toHaveAccessibleDescription(new RegExp(effortText));
        expect(card).toHaveTextContent(
          t("setup.intelligence.lastTurn.time", {
            time: new Date(timestamp).toLocaleString(i18n.language),
            machine: "studio",
          }),
        );
      }
      if (model) expect(card).toHaveTextContent(model);
      expect(card).toHaveAccessibleDescription(
        new RegExp(t("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" })),
      );
      if (model) expect(card).toHaveAccessibleDescription(new RegExp(model));
      const noRecordCard = screen.getByRole(role, { name: "Claude Code" });
      const noRecord = t("setup.intelligence.lastTurn.noRecord", { machine: "studio" });
      expect(noRecordCard).toHaveTextContent(noRecord);
      expect(noRecordCard).toHaveAccessibleDescription(new RegExp(noRecord));
    },
  );

  it("shows the team tool while inheriting and preserves the editable member choice", async () => {
    routes[paths.intelligences] = async (req) => {
      const personId = new URLSearchParams(req.search).get("person_id");
      return json(
        200,
        personId
          ? memberIntelligenceConfig()
          : teamIntelligenceConfig({
              cli_agent_mapping: { default: "cli_agents/claude/default.yml" },
            }),
      );
    };
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);
    expect(await screen.findByRole("button", { name: "OpenAI Codex CLI" })).toHaveClass("active");
    const inherit = screen.getByRole("switch", {
      name: t("setup.intelligence.inheritTeamDefaults"),
    });
    await user.click(inherit);
    const teamCard = await screen.findByRole("group", { name: "Claude Code" });
    await waitFor(() => expect(teamCard).toHaveClass("active"));
    const codex = screen.getByRole("group", { name: "OpenAI Codex CLI" });
    expect(codex).not.toHaveClass("active");
    expect(screen.queryByRole("button", { name: "Claude Code" })).not.toBeInTheDocument();
    await user.click(codex);
    expect(teamCard).toHaveClass("active");
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await user.click(inherit);
    expect(await screen.findByRole("button", { name: "OpenAI Codex CLI" })).toHaveClass("active");
    await user.click(screen.getByRole("button", { name: "Claude Code" }));
    expect(screen.getByRole("button", { name: "Claude Code" })).toHaveClass("active");
  });

  it("saves the workspace Jev key from an inheriting member's save button", async () => {
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({
        inherited: true,
        brain_mapping: [
          {
            name: "chat_decision",
            brain_class: "guildbotics.intelligences.brains.jev.JevBrain",
            engine: "jev",
            target: "jev-latest",
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);
    const key = await screen.findByLabelText(t("decision.key"));
    await fill(user, key, "synthetic-member-key");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() =>
      expect(writes(paths.saveDecision)).toContainEqual({ value: "synthetic-member-key" }),
    );
    await waitFor(() => expect(key).toHaveValue(""));
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    expect(JSON.stringify(writes<MemberConfigUpdateRequest>(paths.saveMember))).not.toContain(
      "synthetic-member-key",
    );
  });

  it("carries the revisions its own save reported into the next one", async () => {
    // The editor stays open on the member it just saved. Sending the revision
    // that save replaced would report a conflict with another edit where
    // there is none, and discard the second round of edits.
    const user = userEvent.setup();
    routes[paths.saveMember] = json(
      200,
      configWriteResponse({ "team/members/alice/person.yml": "after-first-save" }),
    );
    renderSetupPage("/setup?section=members");
    await user.click(await screen.findByRole("button", { name: t("setup.members.editButton") }));

    const name = await screen.findByLabelText(t("setup.members.personName"));
    await user.clear(name);
    await fill(user, name, "First");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));

    await user.clear(name);
    await fill(user, name, "Second");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(2));
    expect(writes<MemberConfigUpdateRequest>(paths.saveMember)[1]).toMatchObject({
      expected_revisions: { "team/members/alice/person.yml": "after-first-save" },
    });
  });

  it("registers an external save callback and persists a member override on save", async () => {
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);

    // The member editor is the same full advanced editor as the team scope:
    // edit the default model slot's model id.
    const modelIds = await screen.findAllByLabelText(
      t("setup.intelligence.effort.modelAlwaysLabel"),
    );
    await user.clear(modelIds[0]);
    await fill(user, modelIds[0], "gpt-6");

    // External save mode: nothing persists until the member Save button is used.
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body).toMatchObject({ person_id: "alice", inherit_team_defaults: false });
    // The full editor state (definitions and assignments) is sent so the
    // backend can reduce it to a member diff.
    expect(body.models?.some((model) => model.parameters?.id === "gpt-6")).toBe(true);
    expect("brain_mapping" in body).toBe(true);
  });

  it("shows the member AI settings load failure beside the common Save button", async () => {
    routes[paths.intelligences] = json(500, { message: "Internal load detail" });
    await openMemberIntelligenceTab(userEvent.setup());

    const error = await screen.findByText(t("setup.intelligence.loadAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent("Internal load detail");
    expect(error.closest(".setting-editor-header")).toContainElement(
      screen.getByRole("button", { name: t("setup.members.saveButton") }),
    );
  });

  it("shows a failed member AI settings save beside Save and keeps the draft for retry", async () => {
    const user = userEvent.setup();
    answerOnce(paths.saveIntelligences, refusal(new Error("Internal write detail")));
    await openMemberIntelligenceAdvanced(user);

    const modelId = (
      await screen.findAllByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"))
    )[0];
    await user.clear(modelId);
    await fill(user, modelId, "member-retry-model");
    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    await user.click(save);

    const error = await screen.findByText(t("setup.intelligence.saveAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent("Internal write detail");
    expect(error.closest(".setting-editor-header")).toContainElement(save);
    expect(modelId).toHaveValue("member-retry-model");

    await user.click(save);
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(2));
    expect(writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[1].models).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          parameters: expect.objectContaining({ id: "member-retry-model" }),
        }),
      ]),
    );
    await waitFor(() => expect(error).not.toBeInTheDocument());
  });

  it("saves AI settings edited before moving to another tab", async () => {
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);
    const modelIds = await screen.findAllByLabelText(
      t("setup.intelligence.effort.modelAlwaysLabel"),
    );
    await user.clear(modelIds[0]);
    await fill(user, modelIds[0], "gpt-6");

    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.basic") }));
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.models?.some((model) => model.parameters?.id === "gpt-6")).toBe(true);
  });

  it("switches the member default provider via the simple card (no accordion)", async () => {
    const user = userEvent.setup();
    // The friendly default-provider cards are shared with the team scope and
    // restored on the member tab, above the "詳細設定" accordion.
    await openMemberIntelligenceTab(user);

    await user.click(await screen.findByRole("button", { name: "Google Gemini" }));
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].model_mapping?.default,
    ).toBe("models/gemini/default.yml");
  });

  it("keeps the default CLI slot renderable after a simple-card switch", async () => {
    // Load a member config whose cli_agents does NOT yet include the tool we
    // pick, so the simple card must register its definition itself.
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({
        cli_agent_mapping: { default: "cli_agents/codex/default.yml" },
        cli_agents: [
          {
            path: "cli_agents/codex/default.yml",
            name: "codex",
            effort: {},
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);

    await user.click(await screen.findByRole("button", { name: "Claude Code" }));
    await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));

    const loginLinks = await screen.findAllByRole("link", {
      name: t("setup.intelligence.toolLoginLink", { tool: "Claude Code" }),
    });
    expect(loginLinks).toHaveLength(2);
    for (const link of loginLinks)
      expect(link).toHaveAttribute(
        "href",
        expect.stringContaining("/setup?section=environment&focus=agent-environment-tool-claude"),
      );
    expect(
      screen.queryByRole("combobox", { name: t("setup.intelligence.cliAgent") }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: t("setup.intelligence.defaultProvider") }),
    ).toBeVisible();
  });

  it("saves neither the member nor its advanced settings while an entry is invalid", async () => {
    // The effort JSON editor needs a model with effort levels to edit.
    const team = teamIntelligenceConfig();
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({ model_mapping: team.model_mapping, models: team.models }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);
    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.customize") }))[0],
    );
    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.showJson") }))[0],
    );
    const effortInput = await screen.findByLabelText(t("setup.intelligence.effortJson"));
    await user.click(effortInput);
    await user.paste("{not json");
    expect(await screen.findByText(t("setup.intelligence.effortJsonError"))).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    expect(await screen.findByText(t("setup.invalidSave.body"))).toBeInTheDocument();
    expect(requests(paths.saveMember)).toHaveLength(0);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("locks rename of team-owned slots but keeps member-added ones editable", async () => {
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({
        model_mapping: {
          default: "models/openai.yml",
          translation: "models/gemini.yml",
          custom: "models/openai.yml",
        },
        // "custom" is member-added; "default"/"translation" are team-owned.
        inherited_model_slots: ["default", "translation"],
      }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);

    const slotInputs = await screen.findAllByLabelText(t("setup.intelligence.slot"));
    const byValue = (value: string) =>
      slotInputs.find((input) => (input as HTMLInputElement).value === value);
    expect(byValue("translation")).toBeDisabled();
    expect(byValue("custom")).not.toBeDisabled();
  });

  it("shows the member's own editor when inheriting is switched off", async () => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({ person_id: "alice", inherited: true }),
    );
    await openMemberIntelligenceTab(user);
    expect(await screen.findByText(t("setup.intelligence.inheritingTitle"))).toBeInTheDocument();

    await user.click(
      screen.getByRole("switch", { name: t("setup.intelligence.inheritTeamDefaults") }),
    );

    expect(
      await screen.findByRole("button", { name: t("setup.intelligence.advanced") }),
    ).toBeInTheDocument();
    expect(screen.queryByText(t("setup.intelligence.inheritingTitle"))).not.toBeInTheDocument();
  });

  it("sends inherit_team_defaults when the inherit switch is enabled", async () => {
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);

    await user.click(
      await screen.findByRole("switch", {
        name: t("setup.intelligence.inheritTeamDefaults"),
      }),
    );
    expect(await screen.findByText(t("setup.intelligence.inheritingTitle"))).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0]).toEqual({
      config_dir: "/workspace/.guildbotics/config",
      expected_revisions: {},
      person_id: "alice",
      inherit_team_defaults: true,
    });
  });
});
