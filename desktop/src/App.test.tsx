import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { TFunction } from "i18next";
import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  App,
  commandTraceRefetchInterval,
  isStopTimeoutPending,
  matchesRecordFilter,
  matchesRecordScopeFilter,
  parseTraceSearch,
  parseTicketQuery,
  recordAttributeRows,
  traceSubtitle,
  traceTitle,
  isTerminalTraceStatus,
  traceStatusColor,
  traceDuration,
  systemAlertCopy,
  systemAlertSetupTarget,
} from "./App";
import type { RuntimeUnitStatus, SystemAlert, SystemAlertsResponse } from "./api/client";
import i18n from "./i18n";
import { LOST_AFTER_MS } from "./repository/query/events";
import "./i18n";
import {
  configStatus,
  makeTraceRecord,
  projectConfig,
  runtimeStatus,
  runtimeUnit,
} from "./test/factories";
import { EntryPage } from "./session/EntryPage";
import { fakeApi, json } from "./test/http";
import { installChangeSource, TestChangeSource } from "./test/changeSource";
import { renderWithProviders } from "./test/render";

function t(): TFunction {
  return i18n.getFixedT("en") as TFunction;
}

const config = "GET /-/guildbotics/api/config/status";
const team = "GET /-/guildbotics/api/team";
const alerts = "GET /-/guildbotics/api/system-alerts";
const dismissAlert = "POST /-/guildbotics/api/system-alerts/dismiss";
const verify = "POST /-/guildbotics/api/verify";
const scenario = "POST /-/guildbotics/api/diagnostics/scenario";
const teamResponse = {
  project: { name: "Demo", language_code: "en", language_name: "English" },
  members: [{ person_id: "alice", name: "Alice", is_active: true }],
  default_person_id: "alice",
};
const diagnostics = { ok: true, active_members: ["alice"], checks: [], warnings: [], errors: [] };
let routes: Parameters<typeof fakeApi>[0];
let http: ReturnType<typeof fakeApi>;

function requests(route: string) {
  const [method, path] = route.split(" ");
  return http.calls(method, path);
}

beforeEach(() => {
  routes = {
    [config]: json(200, configStatus()),
    [team]: json(200, teamResponse),
    [alerts]: json(200, { alerts: [] }),
    [dismissAlert]: json(200, { alerts: [] }),
    [verify]: json(200, { ...diagnostics, config: {} }),
    [scenario]: json(200, diagnostics),
    "GET /-/guildbotics/api/health": json(200, { machine_name: "studio" }),
    "GET /-/guildbotics/api/config/project": json(200, projectConfig()),
    "GET /-/guildbotics/api/scheduler/status": json(200, runtimeStatus()),
    "GET /-/guildbotics/api/commands/options": json(200, { options: [] }),
    "GET /-/guildbotics/api/commands/routine-options": json(200, { options: [] }),
    "GET /-/guildbotics/api/members/status": json(200, {
      active_works: [],
      member_routines: [],
      rate_limits: {},
    }),
    "GET /-/guildbotics/api/config/providers": json(200, [
      { name: "slack", title: "Slack", kinds: ["chat_service"], avatar: true },
    ]),
  };
  http = fakeApi(routes);
});

describe("App", () => {
  it("refetches after a workspace change and shows a warning until the stream reconnects", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    installChangeSource();
    renderApp(true);
    await waitFor(() => expect(requests(config)).not.toHaveLength(0));
    await waitFor(() => expect(TestChangeSource.current).toBeDefined());
    const stream = TestChangeSource.current!;
    act(() => stream.open());

    const workspaceReads = requests(config).length;
    act(() => stream.change({ kind: "workspace.changed", path: "workspace" }));
    await waitFor(() => expect(requests(config).length).toBeGreaterThan(workspaceReads));

    act(() => stream.disconnect());
    await act(() => vi.advanceTimersByTimeAsync(LOST_AFTER_MS + 1));
    const warning = /^The connection to the server is lost/;
    const band = await screen.findByRole("alert", { name: warning });
    expect(band).toBeVisible();
    expect(within(band).queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
    const offlineReads = requests(config).length;
    act(() => stream.open());
    await waitFor(() => expect(screen.queryByRole("alert", { name: warning })).toBeNull());
    await waitFor(() => expect(requests(config).length).toBeGreaterThan(offlineReads));
  });

  it("keeps local settings available when the code host is disabled", async () => {
    const initial = configStatus();
    routes[config] = json(200, {
      ...initial,
      project_file_exists: false,
      branvil_available: false,
    });
    window.location.hash = "#/setup";
    renderApp();
    expect(await screen.findByRole("link", { name: t()("setup.status.back") })).toBeVisible();
    await waitFor(() => expect(screen.queryByRole("combobox", { name: "Workspace" })).toBeNull());
    expect(screen.queryByRole("link", { name: "Ticket management" })).not.toBeInTheDocument();
  });

  it("renders the shared workspace and input-store refusal once", async () => {
    const status = configStatus();
    routes[config] = json(200, {
      ...status,
      workspace_problem: "Registry is invalid",
      input_store_problem: "Registry is invalid",
    });
    window.location.hash = "#/service";
    renderApp();
    const band = await screen.findByRole("alert", {
      name: t()("systemAlerts.workspaceProblemTitle"),
    });
    expect(band).toHaveAccessibleDescription(t()("systemAlerts.workspaceProblem"));
    expect(within(band).queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("alert", { name: t()("systemAlerts.inputStoreProblemTitle") }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText("Registry is invalid")).not.toBeInTheDocument();
  });
  it("clears a recovered input-store alert without changing workspace", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const status = configStatus();
    routes[config] = json(200, {
      ...status,
      input_store_problem: "Input folder is unavailable",
    });
    window.location.hash = "#/service";
    renderApp();
    expect(await screen.findByText(t()("systemAlerts.inputStoreProblem"))).toBeInTheDocument();
    routes[config] = json(200, status);
    const reads = requests(config).length;
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    expect(requests(config).length).toBeGreaterThan(reads);
    await waitFor(() =>
      expect(screen.queryByText(t()("systemAlerts.inputStoreProblem"))).not.toBeInTheDocument(),
    );
  });
  it("shows the refused workspace reason while leaving setup accessible", async () => {
    routes[config] = json(200, {
      cwd: "/exchange",
      workspace: null,
      config_dir: null,
      project_file_exists: false,
      storage_dir: null,
      workspace_problem: "Workspace registry needs repair",
    });
    window.location.hash = "#/service";
    renderApp();
    expect(await screen.findByText(t()("systemAlerts.workspaceProblem"))).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Settings/ })).toBeInTheDocument();
  });
  it.each([
    ["/members", "Members"],
    ["/timeline", "Timeline"],
    ["/service", "Automation"],
    ["/commands", "Commands"],
    ["/diagnostics", "Logs"],
    ["/setup", "Workspace"],
    ["/workspaces/acme/task-flow", "Ticket management"],
    ["/workspaces/acme/repos/demo", "Repositories"],
    ["/workspaces/acme/repos/demo/pulls/42", "Pull requests"],
    ["/workspaces/acme/repos/demo/tickets/42", "Ticket management"],
    ["/workspaces/acme/releases", "Releases"],
    ["/workspaces/acme/repos/demo/settings", "Repositories"],
    ["/workspaces/acme/missing", "Page not found"],
  ])("sets the browser title for %s", async (path, title) => {
    window.location.hash = `#${path}`;
    renderApp();
    await waitFor(() => expect(document.title).toBe(title));
  });

  it("hides member-status navigation before initial setup", async () => {
    routes[config] = json(200, {
      cwd: "/workspace",
      workspace: "/workspace",
      config_dir: "/workspace/.guildbotics/config",
      project_file_exists: false,
      storage_dir: "/workspace/.guildbotics",
    });
    window.location.hash = "#/service";
    renderApp();

    await screen.findByRole("heading", { name: "Automation" });
    expect(screen.queryByRole("link", { name: /Activity/ })).not.toBeInTheDocument();
  });

  it("shows a system alert on every page with resolution actions", async () => {
    const alertResponse: SystemAlertsResponse = {
      alerts: [
        {
          id: "credential:slack:alice",
          code: "credential",
          severity: "critical",
          dismissible: true,
          occurrence_count: 1,
          person_id: "alice",
          command: "",
          trace_id: "run/example",
          provider: "slack",
          actions: ["diagnostics", "setup", "trace"],
        },
      ],
    };
    routes[alerts] = json(200, alertResponse);
    let finishTeam!: () => void;
    routes[team] = () =>
      new Promise((resolve) => {
        finishTeam = () => resolve(json(200, teamResponse));
      });
    window.location.hash = "#/service";

    renderApp();

    const band = await screen.findByRole("alert", {
      name: "Slack credentials for alice could not be verified.",
    });
    expect(band).toBeVisible();
    const setup = within(band).getByRole("link", { name: "Open setup" });
    const setupTarget = "#/setup?section=members&person_id=alice&tab=slack";
    expect(setup).toHaveAttribute("href", setupTarget);
    finishTeam();
    routes[team] = json(200, teamResponse);
    await waitFor(() =>
      expect(band).toHaveAccessibleName("Slack credentials for Alice could not be verified."),
    );
    expect(band).toBeVisible();
    expect(setup).toHaveAttribute("href", setupTarget);
    expect(within(band).getByRole("link", { name: "Open execution" })).toHaveAttribute(
      "href",
      "#/diagnostics?tab=executions&trace_id=run%2Fexample",
    );
    const run = screen.getByRole("button", { name: "Run diagnostics" });
    let finishDiagnostics!: () => void;
    routes[scenario] = () =>
      new Promise((resolve) => {
        finishDiagnostics = () => resolve(json(200, { ...diagnostics, ok: false }));
      });
    fireEvent.click(run);
    expect(
      await within(screen.getByRole("region", { name: "System health alerts" })).findByText(
        "Loading…",
      ),
    ).toBeInTheDocument();
    expect(run).toBeDisabled();
    finishDiagnostics();
    routes[scenario] = json(200, diagnostics);
    const diagnosticFailure = t()("systemAlerts.actions.diagnosticsFailed");
    expect(await screen.findByText(diagnosticFailure)).toBeInTheDocument();
    const verified = routes[verify];
    routes[verify] = () => {
      routes[verify] = verified;
      return json(503, { code: "unavailable", message: "verification transport error" });
    };
    fireEvent.click(run);
    await waitFor(() => expect(requests(verify)).toHaveLength(2));
    expect(await screen.findByText(diagnosticFailure)).toBeInTheDocument();
    expect(screen.queryByText("verification transport error")).not.toBeInTheDocument();
    fireEvent.click(run);
    expect(
      await screen.findByText(t()("systemAlerts.actions.diagnosticsComplete")),
    ).toBeInTheDocument();

    const dismiss = within(band).getByRole("button", { name: "Close" });
    routes[dismissAlert] = () => {
      routes[dismissAlert] = json(200, { alerts: [] });
      return json(500, { code: "unavailable", message: "raw dismiss failure" });
    };
    fireEvent.click(dismiss);
    expect(await screen.findByText(t()("systemAlerts.actions.dismissFailed"))).toBeInTheDocument();
    expect(screen.queryByText("raw dismiss failure")).not.toBeInTheDocument();
    fireEvent.click(dismiss);
    await waitFor(() => {
      expect(requests(dismissAlert).at(-1)?.body).toEqual({ alert_id: "credential:slack:alice" });
      expect(band).not.toBeInTheDocument();
    });
    routes[alerts] = json(200, { alerts: [] });
  });

  it("shows why unreadable alert state prevents dismissal alongside other alerts", async () => {
    const reason = "Cannot read system-alerts.json (invalid JSON)";
    routes[alerts] = json(200, {
      alerts: [
        {
          id: "state",
          code: "alert_state_unreadable",
          reason,
          dismissible: false,
          severity: "critical",
          actions: [],
        },
        {
          id: "scheduler",
          code: "scheduler_failed",
          dismissible: false,
          severity: "critical",
          actions: ["service"],
        },
      ],
    });
    renderApp();
    const band = within(await screen.findByRole("region", { name: "System health alerts" }));
    expect(band.getByText(reason)).toBeVisible();
    expect(band.getByRole("link")).toBeVisible();
    expect(band.queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
  });

  it("does not offer dismissal for a current environment problem", async () => {
    routes[alerts] = json(200, {
      alerts: [
        {
          id: "agent-environment:tool:codex",
          code: "agent_environment_tool_unavailable",
          severity: "warning",
          dismissible: false,
          occurrence_count: 1,
          person_id: "",
          command: "codex",
          trace_id: "",
          provider: "",
          reason: "Login required",
          actions: ["setup"],
        },
      ],
    });
    renderApp();
    const band = await screen.findByRole("region", { name: "System health alerts" });
    expect(within(band).queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
    expect(within(band).getByRole("link", { name: "Open setup" })).toBeInTheDocument();
    routes[alerts] = json(200, { alerts: [] });
  });

  it("renders reception failure alerts in both languages", () => {
    for (const [language, expected] of [
      ["en", "Chat reception stopped because of an unexpected error."],
      ["ja", "想定外エラーによりチャットの受信が停止しました。"],
    ]) {
      expect(
        systemAlertCopy(
          i18n.getFixedT(language) as TFunction,
          {
            id: "runtime:events",
            code: "events_failed",
            severity: "critical",
            dismissible: true,
            occurrence_count: 1,
            person_id: "",
            command: "",
            trace_id: "",
            provider: "",
            actions: ["service", "diagnostics"],
          },
          "studio",
        ).title,
      ).toBe(expected);
    }
  });

  it("links an environment alert to the row that is the problem", () => {
    const base = {
      severity: "warning" as const,
      opened_at: "",
      updated_at: "",
      dismissible: true,
      occurrence_count: 1,
      trace_id: "",
      provider: "",
      reason: "x",
      actions: ["setup" as const],
    };
    // Every environment repair target lives on the dedicated environment page.
    const device = (
      setting: "runtime" | "declaration" | "image" | "snapshot" | "building" | "filesystem",
    ) =>
      systemAlertSetupTarget({
        ...base,
        id: "agent-environment:device",
        code: "agent_environment_unavailable",
        person_id: "",
        command: "",
        setting,
      });
    expect(device("runtime")).toBe("/setup?section=environment&focus=agent-environment-runtime");
    expect(device("image")).toBe("/setup?section=environment&focus=agent-environment-image-status");
    expect(device("snapshot")).toBe("/setup?section=environment&focus=agent-environment-snapshot");
    expect(device("building")).toBe("/setup?section=environment&focus=agent-environment-snapshot");
    expect(device("declaration")).toBe(
      "/setup?section=environment&focus=agent-environment-declaration",
    );
    // Turns run on an image the declaration did not name: the image row.
    expect(
      systemAlertSetupTarget({
        ...base,
        id: "agent-environment:image",
        code: "agent_environment_image_differs",
        person_id: "",
        command: "",
        setting: "image_differs",
      }),
    ).toBe("/setup?section=environment&focus=agent-environment-image-status");
    // One tool: its own row in the card.
    expect(
      systemAlertSetupTarget({
        ...base,
        id: "agent-environment:tool:codex",
        code: "agent_environment_tool_unavailable",
        person_id: "",
        command: "codex",
        setting: "tool",
      }),
    ).toBe("/setup?section=environment&focus=agent-environment-tool-codex");
  });

  it("tells the person what to do about a device alert, by the part that is wrong", () => {
    const device = (
      setting: "runtime" | "declaration" | "image" | "snapshot" | "building" | "filesystem",
      code: SystemAlert["code"] = "agent_environment_unavailable",
    ) =>
      systemAlertCopy(
        t(),
        {
          id: "agent-environment:device",
          code,
          severity: "warning",
          dismissible: true,
          occurrence_count: 1,
          person_id: "",
          command: "",
          trace_id: "",
          provider: "",
          reason: "why",
          setting,
          actions: ["setup"],
        },
        "studio",
      );
    // The device is the server's machine, which the sentences name.
    const said = t()("systemAlerts.codes.agent_environment_unavailable", {
      reason: "why",
      machine: "studio",
    });
    expect(said).toContain("studio");
    const fix = (part: string) => ({
      title: said,
      detail: t()(`systemAlerts.environmentFix.${part}`, { machine: "studio" }),
    });
    expect(device("snapshot")).toEqual(fix("snapshot"));
    expect(device("runtime")).toEqual(fix("runtime"));
    expect(device("declaration")).toEqual(fix("declaration"));
    expect(device("image")).toEqual(fix("image"));
    expect(device("building")).toEqual(fix("building"));
    // With the other tools at work, only some are said to be missing.
    expect(device("snapshot", "agent_environment_partial")).toEqual({
      ...fix("snapshot"),
      title: t()("systemAlerts.codes.agent_environment_partial", { machine: "studio" }),
    });
  });

  it.each([
    ["credential_llm", "openai"],
    ["credential_jev", ""],
  ] as const)(
    "tells why the provider refused the %s key, and opens the intelligence settings",
    (code, provider) => {
      const alert = (reason: string) => ({
        id: `inference:${code === "credential_llm" ? "llm" : "jev"}:${provider}`,
        code,
        severity: "critical" as const,
        opened_at: "",
        updated_at: "",
        dismissible: true,
        occurrence_count: 1,
        person_id: "",
        command: provider,
        trace_id: "",
        provider: "",
        reason,
        actions: ["setup" as const],
      });
      const said = t()(`systemAlerts.codes.${code}`, { command: provider });
      expect(systemAlertCopy(t(), alert("credit"), "studio")).toEqual({
        title: said,
        detail: t()("systemAlerts.keyRefusals.credit"),
      });
      expect(systemAlertCopy(t(), alert("authentication"), "studio")).toEqual({
        title: said,
        detail: t()("systemAlerts.keyRefusals.authentication"),
      });
      // A key found missing by verification says nothing more.
      expect(systemAlertCopy(t(), alert(""), "studio")).toEqual({ title: said });
      expect(systemAlertSetupTarget(alert("credit"))).toBe("/setup?section=intelligence");
    },
  );

  describe("credential alerts", () => {
    const credentialAlert = (provider: string, personId: string) => ({
      id: `credential:${provider}:${personId}`,
      code: "credential" as const,
      severity: "critical" as const,
      opened_at: "2026-07-11T10:00:00+09:00",
      updated_at: "2026-07-11T10:00:00+09:00",
      dismissible: true,
      occurrence_count: 1,
      person_id: personId,
      command: "",
      trace_id: "",
      provider,
      actions: ["diagnostics" as const, "setup" as const],
    });
    const providers = [
      {
        name: "github",
        title: "GitHub",
        kinds: ["code_hosting_service" as const, "ticket_service" as const],
        avatar: true,
      },
    ];

    it("names the provider by its title, or by its name when it is not offered", () => {
      expect(
        systemAlertCopy(t(), credentialAlert("github", "alice"), "studio", providers, "Alice")
          .title,
      ).toBe(t()("systemAlerts.codes.credential", { provider: "GitHub", person: "Alice" }));
      expect(
        systemAlertCopy(t(), credentialAlert("gitlab", "alice"), "studio", providers, "Alice")
          .title,
      ).toBe(t()("systemAlerts.codes.credential", { provider: "gitlab", person: "Alice" }));
    });

    it("names a missing token and links to the affected member account", () => {
      const alert = { ...credentialAlert("slack", "alice"), code: "credential_missing" as const };
      expect(systemAlertCopy(t(), alert, "studio")).toEqual({
        title: "No slack token is configured for alice.",
        detail: t()("systemAlerts.details.credential_missing"),
      });
      expect(systemAlertSetupTarget(alert)).toBe(
        "/setup?section=members&person_id=alice&tab=slack",
      );
      expect(systemAlertCopy(t(), { ...alert, person_id: "" }, "studio").title).toBe(
        "No slack token is configured for an unknown member.",
      );
    });

    it("tells how to let the person of the Hub ask in the chat", () => {
      const alert = { ...credentialAlert("", ""), code: "requester_several" as const };
      expect(systemAlertCopy(t(), alert, "studio")).toEqual({
        title: t()("systemAlerts.codes.requester_several"),
        detail: t()("systemAlerts.details.requester_several"),
      });
      expect(systemAlertSetupTarget(alert)).toBe("/setup?section=members");
    });

    it("links to the affected member's account with the provider", () => {
      expect(systemAlertSetupTarget(credentialAlert("github", "alice"))).toBe(
        "/setup?section=members&person_id=alice&tab=github",
      );
      expect(systemAlertSetupTarget(credentialAlert("slack", "alice"))).toBe(
        "/setup?section=members&person_id=alice&tab=slack",
      );
      // A credential alert of no member: the setup page itself.
      expect(systemAlertSetupTarget(credentialAlert("github", ""))).toBe("/setup");
    });
  });
});

describe("commandTraceRefetchInterval", () => {
  it("polls only while the selected command is running", () => {
    expect(commandTraceRefetchInterval("running")).toBe(1000);
    expect(commandTraceRefetchInterval("success")).toBe(false);
    expect(commandTraceRefetchInterval("failed")).toBe(false);
    expect(commandTraceRefetchInterval(undefined)).toBe(false);
  });
});

describe("matchesRecordFilter", () => {
  it("passes everything for all", () => {
    expect(matchesRecordFilter(makeTraceRecord({ kind: "event" }), "all")).toBe(true);
  });

  it("matches error logs and failed events for the error filter", () => {
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log", level: "ERROR" }), "error")).toBe(
      true,
    );
    expect(
      matchesRecordFilter(makeTraceRecord({ kind: "event", type: "command.failed" }), "error"),
    ).toBe(true);
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log", level: "INFO" }), "error")).toBe(
      false,
    );
  });

  it("matches llm and cli_agent I/O records for the ai filter", () => {
    expect(matchesRecordFilter(makeTraceRecord({ kind: "io", type: "llm.request" }), "ai")).toBe(
      true,
    );
    expect(
      matchesRecordFilter(makeTraceRecord({ kind: "io", type: "cli_agent.response" }), "ai"),
    ).toBe(true);
  });

  it("matches records tagged with an agent span for the ai filter", () => {
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log", span: "cli_agent" }), "ai")).toBe(
      true,
    );
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log", span: "llm" }), "ai")).toBe(true);
    // Agent activity events (agent_runtime.*) carry the cli_agent span and
    // belong to the ai filter alongside the request/response transcripts.
    expect(
      matchesRecordFilter(
        makeTraceRecord({ kind: "event", type: "agent_runtime.assistant", span: "cli_agent" }),
        "ai",
      ),
    ).toBe(true);
    // A record outside any agent span is not pulled into the ai filter.
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log", span: "" }), "ai")).toBe(false);
    expect(
      matchesRecordFilter(makeTraceRecord({ kind: "event", type: "command.started" }), "ai"),
    ).toBe(false);
  });

  it("matches by kind for event and log filters", () => {
    expect(matchesRecordFilter(makeTraceRecord({ kind: "event" }), "event")).toBe(true);
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log" }), "log")).toBe(true);
    expect(matchesRecordFilter(makeTraceRecord({ kind: "event" }), "log")).toBe(false);
  });

  it("keeps ai-grouped records out of the event and log filters", () => {
    expect(
      matchesRecordFilter(
        makeTraceRecord({ kind: "event", type: "agent_runtime.turn", span: "cli_agent" }),
        "event",
      ),
    ).toBe(false);
    expect(matchesRecordFilter(makeTraceRecord({ kind: "log", span: "llm" }), "log")).toBe(false);
  });
});

describe("matchesRecordScopeFilter", () => {
  it("matches an exact span", () => {
    expect(
      matchesRecordScopeFilter(makeTraceRecord({ span_id: "s1" }), {
        kind: "span",
        value: "s1",
      }),
    ).toBe(true);
    expect(
      matchesRecordScopeFilter(makeTraceRecord({ span_id: "s2" }), {
        kind: "span",
        value: "s1",
      }),
    ).toBe(false);
  });

  it("matches a call id", () => {
    expect(
      matchesRecordScopeFilter(makeTraceRecord({ call_id: "c1" }), {
        kind: "call",
        value: "c1",
      }),
    ).toBe(true);
  });

  it("matches a span and its direct children for subtree filters", () => {
    const filter = { kind: "subtree" as const, value: "parent" };
    expect(matchesRecordScopeFilter(makeTraceRecord({ span_id: "parent" }), filter)).toBe(true);
    expect(matchesRecordScopeFilter(makeTraceRecord({ parent_id: "parent" }), filter)).toBe(true);
    expect(matchesRecordScopeFilter(makeTraceRecord({ span_id: "other" }), filter)).toBe(false);
  });
});

describe("parseTicketQuery", () => {
  it("matches a GitHub issue/PR URL exactly on target.url", () => {
    expect(parseTicketQuery("https://github.com/owner/repo/issues/42")).toEqual({
      key: "target.url",
      value: "https://github.com/owner/repo/issues/42",
      label: "https://github.com/owner/repo/issues/42",
    });
  });

  it.each([
    "https://tracker.example/work?project=A&id=T-1",
    "https://tracker.example/work#T-1",
    "local://tickets/acme/team/demo/T-1?view=details#entry",
  ])("preserves the complete target URL %s for exact matching", (url) => {
    expect(parseTicketQuery(`  ${url}  `)).toEqual({
      key: "target.url",
      value: url,
      label: url,
    });
  });

  it("filters local target URLs and opaque labels without reading their kind", () => {
    const url = "local://tickets/acme/team/demo/T-1";
    expect(parseTicketQuery(url)).toEqual({ key: "target.url", value: url, label: url });
    for (const reference of ["T-1", "!3"]) {
      expect(parseTicketQuery(reference)).toEqual({
        key: "target.label",
        value: reference,
        label: reference,
      });
    }
  });

  it("matches a number / #number / owner/repo#number / ticket:n on the #n target.label", () => {
    for (const input of ["42", "#42", "owner/repo#42", "ticket:42"]) {
      expect(parseTicketQuery(input)).toEqual({
        key: "target.label",
        value: "#42",
        label: "#42",
      });
    }
  });

  it("returns null for empty or non-ticket input", () => {
    expect(parseTicketQuery("")).toBeNull();
    expect(parseTicketQuery("   ")).toBeNull();
    expect(parseTicketQuery("not a ticket")).toBeNull();
  });
});

describe("parseTraceSearch", () => {
  it("keeps ordinary text as a fuzzy query", () => {
    expect(parseTraceSearch("timeout failed")).toEqual({
      query: "timeout failed",
      attrFilter: null,
    });
  });

  it("splits an explicit ticket token from the fuzzy query", () => {
    expect(parseTraceSearch("#42 timeout failed")).toEqual({
      query: "timeout failed",
      attrFilter: { key: "target.label", value: "#42", label: "#42" },
    });
  });

  it("keeps a bare number as a ticket lookup only when it is the whole input", () => {
    expect(parseTraceSearch("42")).toEqual({
      query: "",
      attrFilter: { key: "target.label", value: "#42", label: "#42" },
    });
    expect(parseTraceSearch("42 timeout")).toEqual({
      query: "42 timeout",
      attrFilter: null,
    });
  });
});

describe("traceStatusColor", () => {
  it("maps statuses to colors", () => {
    expect(traceStatusColor("success")).toBe("success");
    expect(traceStatusColor("failed")).toBe("danger");
    expect(traceStatusColor("info")).toBe("neutral");
  });

  it("distinguishes workflow completion layers from provider success", () => {
    expect(traceStatusColor("retry_scheduled")).toBe("warning");
    expect(traceStatusColor("abandoned")).toBe("danger");
    expect(traceStatusColor("incomplete")).toBe("danger");
    // A run that ended to await its PR's checks is neither failed nor done.
    expect(traceStatusColor("awaiting_checks")).toBe("warning");
  });
});

describe("isTerminalTraceStatus", () => {
  it("treats retry_scheduled, abandoned, and incomplete as terminal for count display", () => {
    expect(isTerminalTraceStatus("success")).toBe(true);
    expect(isTerminalTraceStatus("failed")).toBe(true);
    expect(isTerminalTraceStatus("retry_scheduled")).toBe(true);
    expect(isTerminalTraceStatus("abandoned")).toBe(true);
    expect(isTerminalTraceStatus("incomplete")).toBe(true);
    expect(isTerminalTraceStatus("awaiting_checks")).toBe(true);
    expect(isTerminalTraceStatus("interrupted")).toBe(true);
    expect(isTerminalTraceStatus("running")).toBe(false);
    expect(isTerminalTraceStatus("info")).toBe(false);
  });
});

describe("traceDuration", () => {
  it("formats sub-second durations in milliseconds", () => {
    expect(
      traceDuration(t(), {
        started_at: "2026-06-12T00:00:00.000Z",
        updated_at: "2026-06-12T00:00:00.250Z",
      }),
    ).toBe("250ms");
  });

  it("formats durations of a second or more in seconds", () => {
    expect(
      traceDuration(t(), {
        started_at: "2026-06-12T00:00:00.000Z",
        updated_at: "2026-06-12T00:00:02.500Z",
      }),
    ).toBe("2.5s");
  });

  it("returns a dash for missing or invalid timestamps", () => {
    expect(traceDuration(t(), { started_at: "", updated_at: "" })).toBe("—");
  });
});

describe("recordAttributeRows", () => {
  it("labels known diagnostic attributes for display", () => {
    expect(
      recordAttributeRows(t(), {
        "target.label": "#42",
        "target.kind": "ticket",
        unknown: "kept in raw json only",
      }),
    ).toEqual([
      ["Ticket / PR", "#42"],
      ["Target type", "ticket"],
    ]);
  });
});

describe("isStopTimeoutPending", () => {
  function unit(overrides: Partial<RuntimeUnitStatus>): RuntimeUnitStatus {
    return { ...runtimeUnit(), ...overrides };
  }

  it("is true when a failed unit is still running due to stop timeout", () => {
    expect(
      isStopTimeoutPending(
        unit({ running: true, state: "failed", error: "worker did not stop before timeout" }),
      ),
    ).toBe(true);
  });

  it("is false when not running, not failed, or error unrelated", () => {
    expect(isStopTimeoutPending(undefined)).toBe(false);
    expect(
      isStopTimeoutPending(
        unit({ running: false, state: "failed", error: "did not stop before timeout" }),
      ),
    ).toBe(false);
    expect(
      isStopTimeoutPending(
        unit({ running: true, state: "running", error: "did not stop before timeout" }),
      ),
    ).toBe(false);
    expect(isStopTimeoutPending(unit({ running: true, state: "failed", error: "other" }))).toBe(
      false,
    );
  });
});

function renderApp(withSession = false) {
  return renderWithProviders(
    withSession ? (
      <EntryPage>
        <App />
      </EntryPage>
    ) : (
      <App />
    ),
    { router: "hash" },
  );
}

describe("traceTitle / traceSubtitle", () => {
  const base = {
    trace_id: "trace-1",
    source: "routine",
    person_id: "alice",
    workflow: "",
    started_at: "",
    updated_at: "",
    status: "running",
    event_count: 0,
    log_count: 0,
    error_count: 0,
    span_count: 0,
    attributes: {},
  };

  it("shows the backend title and drops the command to a subtitle", () => {
    const trace = { ...base, title: "Show the work target", command: "workflows/demo" };
    expect(traceTitle(trace)).toBe("Show the work target");
    expect(traceSubtitle(trace)).toBe("workflows/demo");
  });

  it("falls back to the command without a subtitle", () => {
    expect(traceTitle({ ...base, title: "", command: "workflows/demo" })).toBe("workflows/demo");
    expect(traceSubtitle({ ...base, title: "", command: "workflows/demo" })).toBe("");
    expect(traceTitle({ ...base, title: "", command: "" })).toBe("");
    expect(traceSubtitle({ ...base, title: "workflows/demo", command: "workflows/demo" })).toBe("");
  });
});
