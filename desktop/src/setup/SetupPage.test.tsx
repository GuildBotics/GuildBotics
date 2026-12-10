import { Notifications } from "@mantine/notifications";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link } from "react-router";
import { describe, expect, it, vi } from "vitest";

import {
  ApiRequestError,
  type DiagnosticCheck,
  type IntelligenceConfigUpdateRequest,
  type ProjectConfigUpdateRequest,
  type ScenarioDiagnosticsResponse,
} from "../api/client";
import { json } from "../test/http";
import { fill } from "../test/fill";
import { renderWithProviders } from "../test/render";
import {
  answerOnce,
  chooseSlack,
  CODE_HOST_AND_SLACK,
  configStatus,
  configWriteResponse,
  environmentStatus,
  LONGER_THAN_ANY_AUTOSAVE_MS,
  mockSetupPageApi,
  paths,
  projectConfig,
  refusal,
  renderSetupPage,
  requests,
  routes,
  saveSection,
  t,
  teamIntelligenceConfig,
  userOnFakeClock,
  writes,
} from "../test/setupPage";
import { SetupPage } from "./SetupPage";

mockSetupPageApi();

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
