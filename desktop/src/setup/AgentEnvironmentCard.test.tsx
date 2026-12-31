import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { type CliAgentUsageResponse, type AgentEnvironmentStatusResponse } from "../api/client";
import i18n from "../i18n";
import "../i18n";
import { cliTerms, selectedTool } from "../test/cliTerms";
import { fakeApi, json } from "../test/http";
import { AgentEnvironmentCard } from "./AgentEnvironmentCard";
import { theme } from "../ui/theme";
import { TestMantineProvider } from "../test/TestMantineProvider";

const environment = "GET /-/guildbotics/api/intelligences/agent-environment";
const build = "POST /-/guildbotics/api/intelligences/agent-environment/build";
const usagePath = "/-/guildbotics/api/intelligences/cli-agents/codex/usage";
const usage = "GET " + usagePath;
let routes: Parameters<typeof fakeApi>[0];
let http: ReturnType<typeof fakeApi>;

const t = i18n.getFixedT("en");

function status(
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
    network: {
      mode: "allowlist",
      allowed_domains: ["github.com", "pypi.org"],
      allow_local_network: false,
    },
    dns: { declared: "host", nameservers: ["192.168.3.1"], problem: "" },
    tools: [
      {
        name: "codex",
        label: "Codex",
        members: [],
        config_reference: "cli_agents/codex/default.yml",
        provisioned: true,
        credentials_saved: true,
        authentication_failed: false,
        usage_supported: true,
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
        credentials: "own",
        machines: [
          { machine: "hub-runner", state: "ready" },
          { machine: "runner-studio", state: "signed_out" },
          { machine: "runner-attic", state: "" },
        ],
        credentials_saved: false,
        authentication_failed: false,
        usage_supported: true,
        usage_check: null,
        login_command: "guildbotics environment login claude --local",
        terms: null,
        selection: { ...selectedTool, login: false },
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
        usage_supported: true,
        usage_check: null,
        login_command: "/Users/me/.guildbotics/bin/guildbotics environment login grok",
        terms: null,
        selection: selectedTool,
        problem: "Grok Build is not provisioned in the agent environment yet.",
      },
    ],
    members: [],
    ...overrides,
  };
}

async function expectReadyAfterPoll() {
  routes[environment] = json(200, status());
  await act(async () => vi.advanceTimersByTimeAsync(2000));
  expect(
    await screen.findByText(t("setup.intelligence.environment.snapshotStates.ready")),
  ).toBeVisible();
}

function renderCard(focusElement?: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rendered = render(
    <TestMantineProvider theme={theme}>
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <AgentEnvironmentCard focusElement={focusElement} />
        </MemoryRouter>
      </QueryClientProvider>
    </TestMantineProvider>,
  );
  return { ...rendered, client };
}

describe("AgentEnvironmentCard", () => {
  it("shows when a failed snapshot will automatically rebuild, until a build starts", async () => {
    const at = Date.parse("2026-11-17T12:00:00Z");
    routes[environment] = json(
      200,
      status({
        snapshot: {
          state: "failed",
          name: "recipe",
          detail: "temporary failure",
          output: [],
          next_retry_at: at,
          partial: "Runs that do not use Grok Build go on.",
        },
      }),
    );
    renderCard();
    await screen.findByText("Next automatic build:");
    expect(screen.getByText("Runs that do not use Grok Build go on.")).toBeVisible();
    expect(document.querySelector("time")).toHaveAttribute("datetime", new Date(at).toISOString());

    routes[build] = json(200, { state: "building", output: [] });
    await userEvent.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.build") }),
    );
    await screen.findByText(t("setup.intelligence.environment.snapshotStates.building"));
    expect(screen.queryByText("Next automatic build:")).not.toBeInTheDocument();
    expect(screen.getByText("Runs that do not use Grok Build go on.")).toBeVisible();
  });
  beforeEach(async () => {
    await i18n.changeLanguage("en");
    routes = { "GET /-/guildbotics/api/health": json(200, { machine_name: "studio" }) };
    http = fakeApi(routes);
  });

  it.each([
    { language: "en", used: false },
    { language: "ja", used: true },
  ])(
    "shows a failed usage check and verifies recovery in $language (used: $used)",
    async ({ language, used }) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const user = userEvent.setup();
      const data = status();
      const check = {
        status: "failed" as const,
        checked_at: "2026-09-12T12:00:00Z",
        trace_id: "system:usage-test",
      };
      data.tools[0] = {
        ...data.tools[0],
        members: used ? [{ person_id: "aiko", name: "Aiko", slot: "default" }] : [],
        usage_supported: true,
        usage_check: check,
        problem: "Usage retrieval failed.",
      };
      routes[environment] = json(200, data);
      let finish!: (value: CliAgentUsageResponse) => void;
      routes[usage] = () =>
        new Promise((resolve) => {
          finish = (reading) => resolve(json(200, reading));
        });
      const { client } = renderCard("agent-environment-tool-codex");
      const failed = await screen.findByText(tr("setup.intelligence.environment.usageFailed"));
      expect(failed.closest(".mantine-Badge-root")).toHaveStyle({
        "--badge-bg": used ? "var(--color-danger-bg)" : "var(--color-bg-hover)",
      });
      const row = within(document.getElementById("agent-environment-tool-codex")!);
      expect(
        await row.findByText(
          tr("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" }),
        ),
      ).toBeVisible();
      expect(row.queryByText("Usage retrieval failed.")).not.toBeInTheDocument();
      expect(
        row.getByRole("link", { name: tr("setup.intelligence.environment.errorDetails") }),
      ).toHaveAttribute("href", "/diagnostics?tab=executions&trace_id=system%3Ausage-test");
      expect(document.querySelector("#agent-environment-tool-codex time")).toHaveAttribute(
        "datetime",
        check.checked_at,
      );
      const login = row.getByRole("button", { name: tr("setup.intelligence.environment.login") });
      const recheck = row.getByRole("button", {
        name: tr("setup.intelligence.environment.recheck"),
      });
      expect(
        login.compareDocumentPosition(recheck) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
      expect(
        within(recheck.parentElement!).getByText(
          tr("setup.intelligence.environment.loginRecheckHint"),
        ),
      ).toBeVisible();
      // Rereading saved state must not be presented as a new provider check.
      await user.click(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.refresh") }),
      );
      expect(http.calls("GET", usagePath)).toHaveLength(0);
      await user.click(
        row.getByRole("button", { name: tr("setup.intelligence.environment.recheck") }),
      );
      expect(http.calls("GET", usagePath).map(({ search }) => search)).toEqual(["?refresh=true"]);
      expect(
        row
          .getByText(tr("setup.intelligence.environment.usageChecking"))
          .closest(".mantine-Badge-root"),
      ).toHaveStyle({ "--badge-bg": used ? "var(--color-warning-bg)" : "var(--color-bg-hover)" });
      expect(
        row.getByRole("button", { name: tr("setup.intelligence.environment.recheck") }),
      ).toBeDisabled();
      const recovered = status({
        tools: [
          {
            ...data.tools[0],
            problem: "",
            usage_check: { ...check, status: "succeeded", checked_at: "2026-09-12T12:01:00Z" },
          },
        ],
      });
      routes[environment] = json(200, recovered);
      const invalidate = vi.spyOn(client, "invalidateQueries");
      const reading: CliAgentUsageResponse = {
        usage: null,
        check: recovered.tools[0].usage_check,
        refreshing: false,
      };
      await act(async () => finish(reading));
      await screen.findByText(tr("setup.intelligence.environment.usageSucceeded"));
      // The activity view's query for the same tool shows the new reading.
      expect(client.getQueryData(["cli-agent-usage", "codex"])).toEqual(reading);
      expect(screen.queryByText("Usage retrieval failed.")).not.toBeInTheDocument();
      expect(
        screen.queryByRole("link", { name: tr("setup.intelligence.environment.errorDetails") }),
      ).not.toBeInTheDocument();
      expect(invalidate).toHaveBeenCalledWith({ queryKey: ["system-alerts"] });
      await i18n.changeLanguage("en");
    },
  );

  it("shows all terms before selection without the internal judgments", async () => {
    const data = status();
    data.tools[1].terms = cliTerms();
    routes[environment] = json(200, data);
    renderCard();
    const name = t("setup.intelligence.environment.termsTitle", { tool: "Claude Code" });
    await userEvent.click(await screen.findByRole("button", { name }));
    const dialog = await screen.findByRole("dialog", { name });
    expect(within(dialog).getByText("Each tool comes from its provider.")).toBeVisible();
    expect(within(dialog).getByText(/^Version 1/)).toBeVisible();
    expect(
      within(dialog)
        .getAllByRole("link")
        .map((link) => link.getAttribute("href")),
    ).toEqual(["https://example.com/terms", "https://example.com/prices"]);
    expect(within(dialog).queryByText("Terms for each use")).not.toBeInTheDocument();
    expect(within(dialog).queryByText("Login kept by the Hub")).not.toBeInTheDocument();
    await userEvent.click(
      within(dialog).getByRole("button", { name: t("setup.intelligence.environment.termsClose") }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("downloads a tool only once its machines are chosen under its terms", async () => {
    const none = { login: false, machines: [], downloads: false, outdated: false };
    const data = status();
    data.tools = [{ ...data.tools[0], terms: cliTerms(), selection: none }];
    routes["GET /api/v1/session"] = json(200, { me: { kind: "owner" } });
    routes["GET /api/v1/members"] = json(200, {
      items: [{ kind: "runner", name: "hub-runner", display_name: "Studio Hub" }],
    });
    routes["GET /api/v1/admin/ci"] = json(200, {
      runner: { runners: [{ name: "studio-2-runner", member_runs_enabled: false }] },
    });
    const [download, login] = data.tools[0].terms!.routes;
    data.tools[0].terms!.routes = [
      download,
      { ...login, offer: "choice" },
      { ...login, use: "scheduled", name: "Your schedules and patrols", offer: "choice" },
    ];
    routes[environment] = json(200, data);
    routes["GET /-/guildbotics/api/machines"] = json(200, {
      schedule: { Minutes: 0, Daily: "" },
      machines: [
        { id: "m1", name: "studio-2", roles: ["runner"], last_seen: "", runner: "studio-2-runner" },
      ],
      pending: [],
      fingerprint: "",
      host: "",
      port: "",
      hub: { name: "studio", runner: "hub-runner" },
    });
    renderCard();
    expect(
      await screen.findByText(t("setup.intelligence.environment.selectionNone")),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "Log in" })).not.toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.buildDownloadsNone"))).toBeVisible();

    const name = t("setup.intelligence.environment.termsTitle", { tool: "Codex" });
    await userEvent.click(screen.getByRole("button", { name }));
    const dialog = await screen.findByRole("dialog", { name });
    expect(
      within(dialog).getByText(t("setup.intelligence.environment.selectHelpHub")),
    ).toBeVisible();
    // No other machine gets the tool without the Hub.
    const hub = await within(dialog).findByRole("checkbox", { name: "Studio Hub" });
    const runner = await within(dialog).findByRole("checkbox", { name: "studio-2" });
    expect(runner).toHaveAccessibleDescription(/Member runs off/);
    expect(runner).toBeDisabled();
    await userEvent.click(hub);
    await userEvent.click(runner);
    expect(runner).toBeChecked();
    await userEvent.click(hub);
    expect(runner).not.toBeChecked();
    expect(runner).toBeDisabled();
    await userEvent.click(hub);
    // What the tool runs for is told, and nothing of it is asked.
    expect(within(dialog).getAllByRole("checkbox")).toHaveLength(2);

    routes["PUT /-/guildbotics/api/intelligences/cli-agents/codex/selection"] = json(409, {
      code: "cli_tool_terms_changed",
      message: "The terms changed.",
    });
    const save = within(dialog).getByRole("button", {
      name: t("setup.intelligence.environment.selectSave"),
    });
    await userEvent.click(save);
    expect(await within(dialog).findByText("The terms changed.")).toBeVisible();

    routes["PUT /-/guildbotics/api/intelligences/cli-agents/codex/selection"] = (request) => {
      expect(request.body).toEqual({
        judgment: "terms-1",
        method: "plan",
        login: true,
        machines: ["hub-runner"],
      });
      routes[environment] = json(
        200,
        status({
          snapshot: {
            state: "missing",
            name: "next",
            detail: "",
            output: [],
            waiting_tools: ["codex"],
          },
          tools: [{ ...data.tools[0], selection: selectedTool }],
        }),
      );
      return json(200, {});
    };
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    routes[build] = json(200, { state: "building", output: [] });
    await userEvent.click(save);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() =>
      expect(http.requests.some((sent) => sent.path.endsWith("/build"))).toBe(true),
    );
    expect(
      await screen.findByText(t("setup.intelligence.environment.snapshotStates.building")),
    ).toBeVisible();
    // The login waits from the start of the build, before the state is read again.
    expect(
      screen.getByRole("button", { name: t("setup.intelligence.environment.login") }),
    ).toBeDisabled();
    expect(screen.getByText(t("setup.intelligence.environment.loginAfterBuild"))).toBeVisible();
    await expectReadyAfterPoll();
  });

  it.each(["missing", "failed"] as const)(
    "holds a login back until its tool is in the environment, from %s through the build",
    async (state) => {
      const waiting = status();
      waiting.snapshot = {
        state,
        name: "next",
        detail: "",
        output: [],
        waiting_tools: ["grok"],
      };
      waiting.tools[2] = { ...waiting.tools[2], provisioned: true };
      routes[environment] = json(200, waiting);
      routes[build] = json(200, { state: "building", output: [] });
      vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
      renderCard();
      const row = (tool: string) =>
        within(document.getElementById(`agent-environment-tool-${tool}`)!);
      const login = (tool: string) =>
        row(tool).getByRole("button", { name: t("setup.intelligence.environment.login") });
      const expectHeldBack = (hint: string) => {
        expect(login("grok")).toBeDisabled();
        expect(row("grok").getByText(hint)).toBeVisible();
        // The environment in use has this one, so its login works meanwhile.
        expect(login("codex")).toBeEnabled();
        expect(row("codex").queryByText(hint)).not.toBeInTheDocument();
      };
      const buildFirst = t("setup.intelligence.environment.loginNeedsBuild");
      const afterBuild = t("setup.intelligence.environment.loginAfterBuild");
      const start = await screen.findByRole("button", {
        name: t("setup.intelligence.environment.build"),
      });
      expectHeldBack(buildFirst);

      await userEvent.click(start);
      await screen.findByText(t("setup.intelligence.environment.snapshotStates.building"));
      expectHeldBack(afterBuild);
      expect(screen.queryByText(buildFirst)).not.toBeInTheDocument();

      const ready = status();
      ready.tools = waiting.tools;
      routes[environment] = json(200, ready);
      await act(async () => vi.advanceTimersByTimeAsync(2000));
      await waitFor(() => expect(login("grok")).toBeEnabled());
      expect(screen.queryByText(afterBuild)).not.toBeInTheDocument();
    },
  );

  it("chooses a machine without the Hub for a tool that signs in on each machine", async () => {
    const data = status();
    data.tools = [
      {
        ...data.tools[0],
        terms: cliTerms({ needs_hub: false }),
        selection: { login: false, machines: [], downloads: false, outdated: false },
      },
    ];
    routes[environment] = json(200, data);
    routes["GET /-/guildbotics/api/machines"] = json(200, {
      schedule: { Minutes: 0, Daily: "" },
      machines: [
        { id: "m1", name: "studio-2", roles: ["runner"], last_seen: "", runner: "studio-2-runner" },
      ],
      pending: [],
      fingerprint: "",
      host: "",
      port: "",
      hub: { name: "studio", runner: "hub-runner" },
    });
    let sent: unknown;
    routes["PUT /-/guildbotics/api/intelligences/cli-agents/codex/selection"] = (request) => {
      sent = request.body;
      return json(200, {});
    };
    renderCard();
    const name = t("setup.intelligence.environment.termsTitle", { tool: "Codex" });
    await userEvent.click(await screen.findByRole("button", { name }));
    const dialog = await screen.findByRole("dialog", { name });
    // Nobody is sent to a login on the Hub that the tool does not offer.
    expect(within(dialog).getByText("guildbotics environment login codex --local")).toBeVisible();
    await userEvent.click(await within(dialog).findByRole("checkbox", { name: "studio-2" }));
    expect(within(dialog).getByRole("checkbox", { name: "studio" })).not.toBeChecked();
    await userEvent.click(
      within(dialog).getByRole("button", { name: t("setup.intelligence.environment.selectSave") }),
    );
    await waitFor(() =>
      expect(sent).toMatchObject({ login: false, machines: ["studio-2-runner"] }),
    );
  });

  it("saves all readers off without changing the Claude execution machines", async () => {
    const data = status();
    const selection = { ...data.tools[1].selection, machines: ["hub-runner", "remote"] };
    data.tools = [{ ...data.tools[1], terms: cliTerms({ needs_hub: false }), selection }];
    routes[environment] = json(200, data);
    let sent: unknown;
    routes["PUT /-/guildbotics/api/intelligences/cli-agents/claude/selection"] = (request) => {
      sent = request.body;
      data.tools[0].selection = { ...selection, usage_machines: [] };
      routes[environment] = json(200, data);
      return json(200, {});
    };
    renderCard();
    const name = t("setup.intelligence.environment.termsTitle", { tool: "Claude Code" });
    await userEvent.click(await screen.findByRole("button", { name }));
    const dialog = within(await screen.findByRole("dialog", { name }));
    const [hub, remote] = dialog.getAllByRole("switch");
    expect(hub).toBeChecked();
    expect(remote).not.toBeChecked();
    await userEvent.click(remote);
    expect(remote).toBeChecked();
    await userEvent.click(hub);
    await userEvent.click(remote);
    await userEvent.click(
      dialog.getByRole("button", { name: t("setup.intelligence.environment.selectSave") }),
    );
    await waitFor(() =>
      expect(sent).toMatchObject({
        machines: selection.machines,
        usage_machines: [],
        login: false,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await userEvent.click(screen.getByRole("button", { name }));
    const reopened = within(await screen.findByRole("dialog", { name }));
    expect(reopened.getAllByRole("switch", { checked: false })).toHaveLength(2);
    expect(reopened.getAllByRole("checkbox", { checked: true })).toHaveLength(2);
  });

  it("tells what stopping does once every machine is cleared", async () => {
    const data = status();
    data.tools = [{ ...data.tools[0], terms: cliTerms(), selection: selectedTool }];
    routes[environment] = json(200, data);
    let sent: unknown;
    routes["PUT /-/guildbotics/api/intelligences/cli-agents/codex/selection"] = (request) => {
      sent = request.body;
      return json(200, {});
    };
    renderCard();
    const name = t("setup.intelligence.environment.termsTitle", { tool: "Codex" });
    await userEvent.click(await screen.findByRole("button", { name }));
    const dialog = await screen.findByRole("dialog", { name });
    const stop = t("setup.intelligence.environment.selectHelpStop");
    expect(within(dialog).queryByText(stop)).not.toBeInTheDocument();
    for (const box of within(dialog).getAllByRole("checkbox", {
      name: /studio|hub/,
      checked: true,
    }))
      await userEvent.click(box);
    expect(within(dialog).getByText(stop)).toBeVisible();
    await userEvent.click(
      within(dialog).getByRole("button", { name: t("setup.intelligence.environment.selectSave") }),
    );
    await waitFor(() => expect(sent).toMatchObject({ login: false, machines: [] }));
  });

  it.each([true, false])(
    "tells how to end a login that a machine keeps itself (chosen: %s)",
    async (chosen) => {
      const data = status();
      const own = { credentials: "own" as const, usage_supported: false, machines: [] };
      const selection = { ...selectedTool, login: false, machines: chosen ? ["hub-runner"] : [] };
      data.tools = [{ ...data.tools[1], ...own, provisioned: true, terms: cliTerms(), selection }];
      routes[environment] = json(200, data);
      renderCard();
      await userEvent.click(
        await screen.findByText(t("setup.intelligence.environment.machineLogoutTitle")),
      );
      for (const action of ["logout", "delete"])
        expect(
          screen.getByText(`guildbotics environment login claude --local --action ${action}`),
        ).toBeVisible();
    },
  );

  it("keeps the previous result visible when a recheck request fails", async () => {
    const data = status();
    data.tools[0] = {
      ...data.tools[0],
      usage_supported: true,
      usage_check: {
        status: "failed",
        checked_at: "2026-09-12T12:00:00Z",
        trace_id: "system:failed",
      },
      problem: "Previous failure",
    };
    routes[environment] = json(200, data);
    routes[usage] = json(503, { code: "unavailable", message: "offline" });
    renderCard();
    await userEvent.click(
      await screen.findByRole("button", { name: t("setup.intelligence.environment.recheck") }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      t("setup.intelligence.environment.recheckError"),
    );
    expect(screen.getByText(t("setup.intelligence.environment.usageFailed"))).toBeVisible();
    expect(screen.queryByText("Previous failure")).not.toBeInTheDocument();
  });

  it.each([
    { language: "en", stopped: false },
    { language: "ja", stopped: true },
  ])(
    "deletes one tool's saved login once confirmed, in $language (stopped: $stopped)",
    async ({ language, stopped }) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const user = userEvent.setup();
      const saved = status();
      saved.tools[2] = { ...saved.tools[2], provisioned: true, credentials: "saved" };
      for (const index of [0, 2]) {
        const selection = stopped ? { ...selectedTool, login: false, machines: [] } : selectedTool;
        Object.assign(saved.tools[index], {
          credentials_saved: true,
          terms: cliTerms(),
          selection,
        });
      }
      routes[environment] = json(200, saved);
      const path = "/-/guildbotics/api/intelligences/cli-agents/grok/login";
      routes["DELETE " + path] = json(409, { code: "cli_tool_login_busy", message: "Still busy." });
      renderCard();
      const label = (tool: string) => tr("setup.intelligence.environment.deleteLogin", { tool });
      const open = async () => {
        await user.click(await screen.findByRole("button", { name: label("Grok Build") }));
        return within(await screen.findByRole("dialog", { name: label("Grok Build") }));
      };
      const row = within(document.body);
      const state = (key: string) =>
        within(document.getElementById("agent-environment-tool-grok")!).findByText(
          tr(`setup.intelligence.environment.${key}`, { machine: "studio" }),
        );

      let dialog = await open();
      expect(
        dialog.getByText(
          language === "ja"
            ? "この Hub に保存した Grok Build のログイン情報を削除します。次に使うときは、再ログインが必要です。提供元のアカウントや、ほかのツールのログイン情報には影響しません。"
            : tr("setup.intelligence.environment.deleteLoginConfirm", { tool: "Grok Build" }),
        ),
      ).toBeVisible();
      await user.click(
        dialog.getByRole("button", {
          name: i18n.getFixedT(language, "repository")("common.cancel"),
        }),
      );
      expect(http.calls("DELETE", path)).toHaveLength(0);

      dialog = await open();
      await user.click(dialog.getByRole("button", { name: label("Grok Build") }));
      expect(await row.findByRole("alert")).toHaveTextContent("Still busy.");
      expect(await state("toolCredentialsSaved")).toBeVisible();

      routes["DELETE " + path] = json(200, {});
      const deleted = structuredClone(saved);
      Object.assign(deleted.tools[2], { credentials: "missing", credentials_saved: false });
      routes[environment] = json(200, deleted);
      dialog = await open();
      await user.click(dialog.getByRole("button", { name: label("Grok Build") }));
      expect(await state("toolCredentialsMissing")).toBeVisible();
      expect(http.calls("DELETE", path)).toHaveLength(2);
      expect(row.queryByRole("alert")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: label("Grok Build") })).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: label("Codex") })).toBeVisible();
      // Claude Code keeps its login on each machine, so the Hub has none to delete.
      expect(screen.queryByRole("button", { name: label("Claude Code") })).not.toBeInTheDocument();
      await i18n.changeLanguage("en");
    },
  );

  it("offers to delete a login that cannot be read only where the Hub keeps one", async () => {
    const data = status();
    Object.assign(data.tools[0], { credentials: "corrupt", credentials_saved: false });
    // How a tool that signs in by itself stands is unknown while the choices cannot be read.
    Object.assign(data.tools[1], {
      credentials: "unavailable",
      machines: [],
      terms: cliTerms(),
      selection: { login: false, machines: [], downloads: false, outdated: false },
      problem: "Down.",
    });
    routes[environment] = json(200, data);
    renderCard();
    expect(
      await screen.findByRole("button", {
        name: t("setup.intelligence.environment.deleteLogin", { tool: "Codex" }),
      }),
    ).toBeVisible();
    expect(screen.getByText("Down.")).toBeVisible();
    expect(
      screen.queryByRole("button", {
        name: t("setup.intelligence.environment.deleteLogin", { tool: "Claude Code" }),
      }),
    ).not.toBeInTheDocument();
  });

  it("marks an authentication failure on an in-use tool as danger", async () => {
    const data = status();
    data.tools[0] = {
      ...data.tools[0],
      members: [{ person_id: "aiko", name: "Aiko", slot: "default" }],
      authentication_failed: true,
    };
    routes[environment] = json(200, data);
    renderCard();

    const failed = await screen.findByText(
      t("setup.intelligence.environment.toolAuthenticationFailed"),
    );
    expect(failed.closest(".mantine-Badge-root")).toHaveStyle({
      "--badge-bg": "var(--color-danger-bg)",
    });
  });

  it("shows the runtime, the snapshot, the resolvers, and each tool's login on this device", async () => {
    routes[environment] = json(200, status());
    renderCard();

    expect(
      await screen.findByText(
        t("setup.intelligence.environment.runtimeAvailable", { version: "0.6.17" }),
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(t("setup.intelligence.environment.snapshotStates.ready")),
    ).toBeInTheDocument();
    expect(screen.getByText("guildbotics-abc")).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.imageDefault"))).toBeInTheDocument();
    expect(screen.getByText("node:24.22.1-bookworm")).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.network.modes.allowlist"))).toBeInTheDocument();
    expect(screen.getByText("github.com, pypi.org")).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.dnsHost"))).toBeInTheDocument();
    expect(screen.getByText(/192\.168\.3\.1/)).toBeInTheDocument();
    // The catalog's three answers: logged in on the Hub, signing in by itself
    // on each machine, not provisioned at all.
    expect(
      await screen.findByText(
        t("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" }),
      ),
    ).toBeInTheDocument();
    const claude = within(document.getElementById("agent-environment-tool-claude")!);
    const machines = claude.getByRole("table", {
      name: t("setup.intelligence.environment.machineLogins", { tool: "Claude Code" }),
    });
    expect(
      within(machines)
        .getAllByRole("row")
        .map((row) => row.textContent),
    ).toEqual([
      "studio" + t("setup.intelligence.environment.machineLogin.ready"),
      "runner-studio" + t("setup.intelligence.environment.machineLogin.signed_out"),
      "runner-attic" + t("setup.intelligence.environment.machineLogin.unknown"),
    ]);
    // Only the person's own terminal signs it in: the browser of the Hub does not.
    expect(claude.getByText("guildbotics environment login claude --local")).toBeInTheDocument();
    expect(
      claude.queryByRole("button", { name: t("setup.intelligence.environment.login") }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByText(t("setup.intelligence.environment.toolNotProvisioned")),
    ).toBeInTheDocument();
    // Nothing to build when the snapshot is ready.
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();
  });

  it.each(["en", "ja"])("shows tool users, slots and unused tools in %s", async (language) => {
    await i18n.changeLanguage(language);
    const tr = i18n.getFixedT(language);
    const data = status();
    data.tools[0].members = [
      { person_id: "aiko", name: "Aiko", slot: "default" },
      { person_id: "aiko", name: "Aiko", slot: "review" },
    ];
    routes[environment] = json(200, data);
    renderCard();
    expect(
      await screen.findByRole("button", {
        name: tr("setup.intelligence.environment.toolMembers", {
          members:
            "Aiko, " +
            tr("setup.intelligence.environment.toolMemberSlot", {
              name: "Aiko",
              slot: "review",
            }),
        }),
      }),
    ).toBeVisible();
    const unused = within(document.getElementById("agent-environment-tool-claude")!);
    expect(unused.getByText(tr("setup.intelligence.environment.toolNoMembers"))).toBeVisible();
    const badgeText = await unused.findByText(
      tr("setup.intelligence.environment.machineLogin.signed_out"),
    );
    const badge = badgeText.closest(".mantine-Badge-root");
    expect(badge).toHaveStyle({ "--badge-bg": "var(--color-bg-hover)" });
    await i18n.changeLanguage("en");
  });

  it("keeps an unrestricted network visible on the status card", async () => {
    routes[environment] = json(
      200,
      status({
        network: {
          mode: "unrestricted",
          allowed_domains: [],
          allow_local_network: false,
        },
      }),
    );
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.network.modes.unrestricted")),
    ).toBeInTheDocument();
    expect(
      screen.getByText(t("setup.intelligence.environment.networkUnrestricted")),
    ).toBeInTheDocument();
  });

  it("does not report deny when the declaration could not be read", async () => {
    routes[environment] = json(200, status({ network: null }));
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.environment.networkUnavailable")),
    ).toBeInTheDocument();
    expect(screen.queryByText(t("setup.intelligence.network.modes.deny"))).not.toBeInTheDocument();
  });

  it.each(["en", "ja"])(
    "keeps a login refused by its provider to log in again, until it recovers, in %s",
    async (language) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const user = userEvent.setup();
      const data = status();
      data.tools = [{ ...data.tools[0], authentication_failed: true }];
      routes[environment] = json(200, data);
      renderCard();
      const failed = await screen.findByText(
        tr("setup.intelligence.environment.toolAuthenticationFailed"),
      );
      expect(failed.closest(".mantine-Badge-root")).toHaveStyle({
        "--badge-bg": "var(--color-bg-hover)",
      });
      expect(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.login") }),
      ).toBeInTheDocument();
      const recovered = {
        ...data,
        tools: data.tools.map((tool) => ({ ...tool, authentication_failed: false })),
      };
      routes[environment] = json(200, recovered);
      await user.click(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.refresh") }),
      );
      await waitFor(() =>
        expect(
          screen.queryByText(tr("setup.intelligence.environment.toolAuthenticationFailed")),
        ).not.toBeInTheDocument(),
      );
      await i18n.changeLanguage("en");
    },
  );

  it("shows the declared image with the command that loads it here, and no build until then", async () => {
    const digest = "sha256:" + "c".repeat(64);
    const problem = "The base image local/agent:1 is not loaded on this device.";
    const data = status({
      snapshot: { state: "missing", name: "guildbotics-def", detail: "", output: [] },
    });
    data.image = {
      ...data.image,
      reference: "local/agent:1",
      digest,
      digests: { arm64: digest, amd64: "sha256:" + "d".repeat(64) },
      present: false,
      problem,
    };
    routes[environment] = json(200, data);
    renderCard("agent-environment-image-status");

    expect(
      await screen.findByText(t("setup.intelligence.environment.imageMissing")),
    ).toBeInTheDocument();
    const row = within(document.getElementById("agent-environment-image-status")!);
    expect(row.getByText("local/agent:1 arm64")).toBeInTheDocument();
    expect(
      row.getByText(
        t("setup.intelligence.environment.imageDeclaredFor", { architectures: "amd64, arm64" }),
      ),
    ).toBeInTheDocument();
    expect(row.getByText(problem)).toBeInTheDocument();
    expect(row.getByText(data.image.load_command)).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();

    const loaded = { ...data, problem: "", problem_setting: "" as const };
    loaded.image = { ...data.image, present: true, held: digest, problem: "" };
    routes[environment] = json(200, loaded);
    await userEvent.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.refresh") }),
    );
    expect(
      await screen.findByText(t("setup.intelligence.environment.imagePresent")),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).toBeInTheDocument();
  });

  it("says when turns run on a loaded image the declaration did not name", async () => {
    const held = "sha256:" + "e".repeat(64);
    const data = status();
    data.image = {
      ...data.image,
      reference: "local/agent:1",
      digest: "",
      digests: { amd64: "sha256:" + "d".repeat(64) },
      present: false,
      held,
      warning: "runs on e...",
    };
    routes[environment] = json(200, data);
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.environment.imageUndeclared")),
    ).toBeInTheDocument();
    const row = within(document.getElementById("agent-environment-image-status")!);
    expect(row.getByText(`local/agent:1 arm64 ${held.slice(0, 19)}`)).toBeInTheDocument();
    expect(row.getByText("runs on e...")).toBeInTheDocument();
    // The snapshot can be built from what is held.
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();

    const differs = { ...data, snapshot: { ...data.snapshot, state: "stale" as const } };
    differs.image = {
      ...data.image,
      digest: "sha256:" + "c".repeat(64),
      digests: { arm64: "sha256:" + "c".repeat(64) },
    };
    routes[environment] = json(200, differs);
    await userEvent.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.refresh") }),
    );
    expect(
      await screen.findByText(t("setup.intelligence.environment.imageDiffers")),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).toBeInTheDocument();
  });

  it("offers a build for a missing snapshot and shows the build's output while it runs", async () => {
    routes[environment] = json(
      200,
      status({ snapshot: { state: "missing", name: "guildbotics-abc", detail: "", output: [] } }),
    );
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    routes[build] = json(200, { state: "building", output: [] });
    renderCard();

    await userEvent.click(
      await screen.findByRole("button", { name: t("setup.intelligence.environment.build") }),
    );

    expect(
      http.calls("POST", "/-/guildbotics/api/intelligences/agent-environment/build"),
    ).toHaveLength(1);
    expect(
      await screen.findByText(t("setup.intelligence.environment.snapshotStates.building")),
    ).toBeInTheDocument();
    routes[environment] = json(
      200,
      status({
        snapshot: {
          state: "building",
          name: "guildbotics-abc",
          detail: "",
          output: ["[home]", "[npm]"],
        },
      }),
    );
    await act(async () => vi.advanceTimersByTimeAsync(2000));
    await userEvent.click(await screen.findByText(t("setup.intelligence.environment.buildOutput")));
    expect(screen.getByText(/\[home\].*\[npm\]/)).toBeVisible();
    // While building there is nothing to press.
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();
    await expectReadyAfterPoll();
  });

  it.each([
    { language: "en", output: ["[apt]", "", "E: Unable to locate package nope"] },
    { language: "ja", output: [] },
  ])(
    "opens the persisted build failure in $language with output $output",
    async ({ language, output }) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const detail = "Build step 'apt' failed with exit code 100.";
      Object.assign(routes, {
        "GET /-/guildbotics/api/intelligences/agent-environment": json(
          200,
          status({
            snapshot: { state: "failed", name: "guildbotics-abc", detail, output },
          }),
        ),
      });
      renderCard();

      expect(
        await screen.findByText(tr("setup.intelligence.environment.snapshotStates.failed")),
      ).toBeVisible();
      const diagnostics = screen.getByText((value) => value.startsWith(detail));
      const disclosure = screen.getByText(tr("setup.intelligence.environment.buildFailureDetails"));
      expect(diagnostics).not.toBeVisible();

      const user = userEvent.setup();
      await user.click(disclosure);
      expect(diagnostics).toBeVisible();
      expect(diagnostics.textContent).toBe([detail, ...output].join("\n"));
      await user.click(disclosure);
      expect(diagnostics).not.toBeVisible();
      expect(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.build") }),
      ).toBeEnabled();
    },
  );

  it("keeps failure details closed when an open build log becomes a failure", async () => {
    const detail = "Environment build exceeded 30 minutes.";
    const snapshot = {
      name: "guildbotics-abc",
      detail: "",
      output: ["Starting build"],
    };
    Object.assign(routes, {
      "GET /-/guildbotics/api/intelligences/agent-environment": [
        json(200, status({ snapshot: { ...snapshot, state: "building" } })),
        json(200, status({ snapshot: { ...snapshot, state: "failed", detail } })),
      ],
    });
    renderCard();

    const user = userEvent.setup();
    await user.click(await screen.findByText(t("setup.intelligence.environment.buildOutput")));
    expect(screen.getByText("Starting build")).toBeVisible();
    await user.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.refresh") }),
    );

    const disclosure = await screen.findByText(
      t("setup.intelligence.environment.buildFailureDetails"),
    );
    const diagnostics = screen.getByText((value) => value.startsWith(detail));
    expect(diagnostics).not.toBeVisible();
    await user.click(disclosure);
    expect(diagnostics).toBeVisible();
  });

  it("explains an unavailable runtime instead of offering a build", async () => {
    routes[environment] = json(
      200,
      status({
        runtime: {
          available: false,
          reason: "The microsandbox runtime is not installed.",
          version: "",
          home: "",
        },
        snapshot: { state: "missing", name: "guildbotics-abc", detail: "", output: [] },
      }),
    );
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.environment.runtimeUnavailable")),
    ).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.runtimeHelp"))).toBeVisible();
    expect(
      screen.queryByText("The microsandbox runtime is not installed."),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();
  });

  it.each(["en", "ja"])("opens internal values and localizes failures in %s", async (language) => {
    await i18n.changeLanguage(language);
    const tr = i18n.getFixedT(language);
    const user = userEvent.setup();
    const data = status();
    routes[environment] = json(200, {
      ...data,
      dns: { ...data.dns, problem: "Raw DNS issue" },
      tools: [
        {
          ...data.tools[0],
          credentials: "locked",
          credentials_saved: false,
          problem: "Raw login issue",
        },
      ],
      snapshot: { ...data.snapshot, state: "missing" },
    });
    routes[build] = json(500, { code: "build_failed", message: "Raw build issue" });
    renderCard();

    for (const [label, value] of [
      ["runtimeHome", data.runtime.home],
      ["snapshotName", data.snapshot.name],
    ]) {
      const valueText = await screen.findByText(value);
      expect(valueText).not.toBeVisible();
      const disclosure = screen.getByText(tr(`setup.intelligence.environment.${label}`));
      await user.click(disclosure);
      expect(valueText).toBeVisible();
      await user.click(disclosure);
      expect(valueText).not.toBeVisible();
    }
    expect(screen.getByText(tr("setup.intelligence.environment.dnsError"))).toBeVisible();
    expect(screen.queryByText("Raw DNS issue")).not.toBeInTheDocument();
    expect(
      await screen.findByText(
        tr("setup.intelligence.environment.toolCredentialsLocked", { machine: "studio" }),
      ),
    ).toBeVisible();
    expect(screen.queryByText("Raw login issue")).not.toBeInTheDocument();
    await user.click(
      screen.getByRole("button", { name: tr("setup.intelligence.environment.build") }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      tr("setup.intelligence.environment.buildError"),
    );
    expect(screen.queryByText("Raw build issue")).not.toBeInTheDocument();
  });

  it("brings the row an alert asked for into view once the status is loaded", async () => {
    routes[environment] = json(200, status());
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    renderCard("agent-environment-tool-claude");

    await screen.findByText("Claude Code");
    await waitFor(() => expect(scrollIntoView).toHaveBeenCalled());
    expect(document.getElementById("agent-environment-tool-claude")).not.toBeNull();
  });
});
