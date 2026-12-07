import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fill } from "./test/fill";

import { App } from "./App";
import {
  getConfigStatus,
  getGlobalRecords,
  getMemoryEvents,
  getProjectConfig,
  getRuntimeDebug,
  getTeam,
  getTraceDetail,
  getTraces,
  troubleshoot,
  getTranscriptSettings,
  runScenarioDiagnostics,
  updateTranscriptSettings,
  updateRuntimeDebug,
  type DiagnosticCheck,
  type MemoryEvent,
  type ScenarioDiagnosticsResponse,
  type TraceSummary,
  type TranscriptSettingsStatus,
} from "./api/client";
import i18n from "./i18n";
import { members } from "./repository/api/endpoints";
import { fakeApi, json } from "./repository/test/fakeApi";
import { makeTraceRecord } from "./test/factories";
import { configStatus, projectConfig, runtimeStatus } from "./test/factories";
import { renderWithProviders } from "./test/render";
import "./i18n";

const t = i18n.getFixedT("en");

// jsdom lacks scrollIntoView, which Mantine's Combobox calls when opening.
if (!Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = vi.fn();
}

vi.mock("./setup/SetupPage", () => ({ SetupPage: () => <div>Setup Mock</div> }));

vi.mock("./repository/api/endpoints", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./repository/api/endpoints")>();
  return { ...actual, members: { ...actual.members, list: vi.fn() } };
});

vi.mock("./api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api/client")>();
  return {
    ...actual,
    getRunFiles: vi.fn(async () => ({ files: [] })),
    getConfigStatus: vi.fn(),
    getTeam: vi.fn(),
    getProjectConfig: vi.fn(),
    getSchedulerStatus: vi.fn(async () => runtimeStatus()),
    getCommandOptions: vi.fn(async () => ({ options: [] })),
    getRoutineCommandOptions: vi.fn(async () => ({ options: [] })),
    getTranscriptSettings: vi.fn(),
    getMemoryEvents: vi.fn(),
    updateTranscriptSettings: vi.fn(),
    getRuntimeDebug: vi.fn(async () => ({
      enabled: false,
      log_level: "INFO",
      agno_debug: false,
    })),
    updateRuntimeDebug: vi.fn(async (body: { enabled: boolean }) => ({
      enabled: body.enabled,
      log_level: body.enabled ? "DEBUG" : "INFO",
      agno_debug: body.enabled,
    })),
    verify: vi.fn(),
    runScenarioDiagnostics: vi.fn(),
    getTraces: vi.fn(),
    getTraceDetail: vi.fn(),
    getGlobalRecords: vi.fn(),
    troubleshoot: vi.fn(),
  };
});

beforeEach(() => {
  vi.mocked(members.list).mockResolvedValue({
    items: [
      {
        name: "runner-local",
        display_name: "Build desktop",
        kind: "runner",
        accounts: [],
        reviewers: [],
      },
    ],
    complete: true,
  });
  vi.mocked(getConfigStatus).mockReset().mockResolvedValue(configStatus());
  vi.mocked(getTeam)
    .mockReset()
    .mockResolvedValue({
      project: { language_code: "en" },
      members: [
        {
          person_id: "alice",
          name: "Alice",
          person_type: "agent",
          is_active: true,
        },
        {
          person_id: "bob",
          name: "Bob",
          person_type: "agent",
          is_active: false,
        },
        {
          person_id: "hana",
          name: "Hana",
          person_type: "human",
          is_active: false,
        },
      ],
      default_person_id: "alice",
    });
  vi.mocked(getProjectConfig).mockReset().mockResolvedValue(projectConfig());
  vi.mocked(getTranscriptSettings).mockReset().mockResolvedValue(transcriptSettings());
  vi.mocked(getRuntimeDebug).mockReset().mockResolvedValue({
    enabled: false,
    log_level: "INFO",
    agno_debug: false,
  });
  vi.mocked(getMemoryEvents)
    .mockReset()
    .mockResolvedValue({
      events: [
        memoryEvent({
          title: "Retry note",
          summary: "Refresh before retry.",
          body_preview: "Retry after refreshing the token.",
        }),
      ],
    });
  vi.mocked(updateTranscriptSettings)
    .mockReset()
    .mockResolvedValue(transcriptSettings({ detail: "full" }));
  vi.mocked(updateRuntimeDebug)
    .mockReset()
    .mockImplementation(async (body) => ({
      enabled: body.enabled,
      log_level: body.enabled ? "DEBUG" : "INFO",
      agno_debug: body.enabled,
    }));
  vi.mocked(runScenarioDiagnostics).mockReset().mockResolvedValue(scenarioResponse());
  vi.mocked(getTraces).mockReset().mockResolvedValue({ traces: [] });
  vi.mocked(getTraceDetail).mockReset().mockResolvedValue({ summary: null, records: [] });
  vi.mocked(getGlobalRecords).mockReset().mockResolvedValue({ summary: null, records: [] });
  vi.mocked(troubleshoot)
    .mockReset()
    .mockResolvedValue({
      trace_id: "turn-1",
      message: "The GitHub token expired at 00:00:02.",
      trace_ids: ["trace-1"],
    });
});

describe("Diagnostics settings tab", () => {
  it("updates retention and displays storage usage", async () => {
    const user = userEvent.setup();
    vi.mocked(getTranscriptSettings).mockResolvedValue(
      transcriptSettings({
        total_size_bytes: 2048,
        index_size_bytes: 512,
        memory_size_bytes: 256,
      }),
    );
    renderApp();
    await openTab(user, t("diagnostics.tabs.settings"));

    expect(await screen.findByText("2.0 KiB")).toBeInTheDocument();
    expect(screen.getByText("512 B (rebuild threshold: 8.0 MiB)")).toBeInTheDocument();
    expect(screen.getByText("256 B / 8.0 MiB")).toBeInTheDocument();
    const retention = await screen.findByLabelText(t("diagnostics.transcripts.retentionDays"));
    await user.clear(retention);
    await fill(user, retention, "14");
    await user.tab();
    expect(updateTranscriptSettings).not.toHaveBeenCalled();
    const save = screen.getByRole("button", { name: t("diagnostics.transcripts.save") });
    expect(save).toHaveAttribute("data-variant", "filled");
    await user.click(save);

    await waitFor(() => expect(updateTranscriptSettings).toHaveBeenCalled());
    const calls = vi.mocked(updateTranscriptSettings).mock.calls;
    expect(calls[calls.length - 1]?.[0]).toEqual({
      detail: "standard",
      retention_days: 14,
    });
  });

  it("explains the selected transcript detail level", async () => {
    const user = userEvent.setup();
    renderApp();
    await openTab(user, t("diagnostics.tabs.settings"));

    expect(
      await screen.findByText(t("diagnostics.transcripts.standardDescription")),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: t("diagnostics.transcripts.detail") }));
    await user.click(screen.getByRole("option", { name: t("diagnostics.transcripts.full") }));

    expect(
      await screen.findByText(t("diagnostics.transcripts.fullDescription")),
    ).toBeInTheDocument();
    expect(updateTranscriptSettings).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: t("diagnostics.transcripts.save") }));
    expect(vi.mocked(updateTranscriptSettings).mock.calls[0]?.[0]).toEqual({
      detail: "full",
      retention_days: 30,
    });
  });

  it("uses the display language for the memory tab and debug state", async () => {
    const user = userEvent.setup();
    await i18n.changeLanguage("ja");
    const { unmount } = renderApp("/diagnostics?tab=settings");
    try {
      expect(await screen.findByRole("tab", { name: "メモリ" })).toBeVisible();
      expect(await screen.findByText("ログレベル 情報・Agno のデバッグ 無効")).toBeVisible();
      await user.click(screen.getByRole("tab", { name: "メモリ" }));
      expect(await screen.findByRole("button", { name: /記録.*個人.*Retry note/ })).toBeVisible();
    } finally {
      unmount();
      await i18n.changeLanguage("en");
    }
  });

  it("updates runtime debug", async () => {
    const user = userEvent.setup();
    renderApp();
    await openTab(user, t("diagnostics.tabs.settings"));

    const setting = await screen.findByRole("switch", {
      name: t("diagnostics.runtimeDebug.title"),
    });
    await waitFor(() => expect(setting).toBeEnabled());
    vi.mocked(getRuntimeDebug).mockResolvedValue({
      enabled: true,
      log_level: "DEBUG",
      agno_debug: true,
    });
    await user.click(setting);
    await waitFor(() => expect(updateRuntimeDebug).toHaveBeenCalledWith({ enabled: true }));
    await waitFor(() => expect(setting).toBeChecked());
    expect(
      await screen.findByText(
        t("diagnostics.runtimeDebug.status", {
          logLevel: t("diagnostics.logLevels.debug"),
          agnoDebug: t("diagnostics.runtimeDebug.on"),
        }),
      ),
    ).toBeVisible();
  });
});

describe("Diagnostics memory tab", () => {
  it.each(["memory", "executions"] as const)(
    "links memory sources in %s while keeping raw chat coordinates in developer details",
    async (tab) => {
      const ticket = "/workspaces/acme/repos/demo/tickets/42";
      const pull = "https://example.test/acme/demo/pull/7#review";
      const thread = "https://chat.example.test/archives/C123/p123";
      const anotherThread = "https://chat.example.test/archives/C234/p234";
      const source = [
        { type: "ticket", url: ticket },
        { type: "pr", url: pull },
        { type: "thread", url: thread, channel_id: "C123" },
        { type: "thread", url: anotherThread, channel_id: "C234" },
        { type: "thread", channel_id: "C456", thread_ts: "123.456" },
        { type: "ticket", url: ticket },
      ];
      const actual = await vi.importActual<typeof import("./api/client")>("./api/client");
      vi.mocked(getMemoryEvents).mockImplementation(actual.getMemoryEvents);
      vi.mocked(getTraceDetail).mockImplementation(actual.getTraceDetail);
      fakeApi({
        "GET /-/guildbotics/api/diagnostics/memory-events": json(200, {
          events: [memoryEvent({ title: "Deployment note", source })],
        }),
        "GET /-/guildbotics/api/diagnostics/traces/trace-1": json(200, {
          summary: executionSummary("trace-1"),
          records: [
            makeTraceRecord({
              kind: "memory",
              type: "memory.record",
              message: "Recorded deployment note",
              payload: { source },
            }),
          ],
        }),
      });
      const user = userEvent.setup();
      renderApp(`/diagnostics?tab=${tab}&trace_id=trace-1`);
      if (tab === "executions") {
        await user.click(await screen.findByRole("button", { name: /Recorded deployment note/ }));
      }
      const detail =
        tab === "executions"
          ? within(await screen.findByRole("dialog"))
          : within(await screen.findByRole("tabpanel", { name: t("diagnostics.tabs.memory") }));

      const sources = await detail.findByRole("group", {
        name: t("diagnostics.memory.fields.source"),
      });
      const anchors = within(sources).getAllByRole("link");
      expect(anchors.map((link) => link.getAttribute("href"))).toEqual([
        ticket,
        pull,
        thread,
        anotherThread,
      ]);
      for (const link of anchors) {
        expect(link).toBeVisible();
        expect(link).toHaveClass("reference-badge");
      }
      expect(anchors.map((link) => link.textContent)).toEqual([
        "acme/demo #42",
        "Pull request example.test/acme/demo/pull/7",
        "Chat thread",
        "Chat thread (2)",
      ]);

      const rawSource = detail.getByText(/"channel_id": "C456"/);
      expect(rawSource).not.toBeVisible();
      await user.click(detail.getByText(t("diagnostics.executions.developer.title")));
      expect(rawSource).not.toBeVisible();
      await user.click(
        detail.getByText(
          t(tab === "memory" ? "diagnostics.memory.rawSource" : "diagnostics.executions.payload"),
        ),
      );
      expect(rawSource).toBeVisible();
    },
  );

  it("lists memory events and applies visible filters", async () => {
    const user = userEvent.setup();
    renderApp();

    await openTab(user, t("diagnostics.tabs.memory"));

    expect((await screen.findAllByText("Retry note")).length).toBeGreaterThan(0);
    expect(
      screen.getByText(t("diagnostics.memory.displayedValue", { count: 1, limit: 500 })),
    ).toBeInTheDocument();
    expect(screen.getAllByText("Refresh before retry.").length).toBeGreaterThan(0);
    expect(screen.getByText("Retry after refreshing the token.")).toBeInTheDocument();

    const row = screen.getByRole("button", { name: /Retry note/ });
    expect(within(row).getByRole("img", { name: "Alice (alice)" })).toBeVisible();
    expect(within(row).queryByText("alice")).not.toBeInTheDocument();
    expect(row).toHaveAttribute("aria-pressed", "true");
    expect(within(row).getByText("Record").closest(".mantine-Badge-root")).toHaveStyle(
      "--badge-color: neutral",
    );

    const developer = screen.getByText(t("diagnostics.executions.developer.title"));
    for (const id of ["doc-1", "trace-1", "run-1", "task-1"]) {
      expect(screen.getByText(id, { exact: true })).not.toBeVisible();
    }
    await user.click(developer);
    for (const id of ["doc-1", "trace-1", "run-1", "task-1"]) {
      expect(screen.getByText(id, { exact: true })).toBeVisible();
    }
    await user.click(developer);
    expect(screen.getByText("doc-1", { exact: true })).not.toBeVisible();

    const memoryToolbar = screen.getByRole("search", { name: t("diagnostics.memory.history") });
    await user.click(
      within(memoryToolbar as HTMLElement).getByRole("combobox", {
        name: t("diagnostics.memory.person"),
      }),
    );
    expect(await screen.findByRole("option", { name: "Alice" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Bob" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Hana" })).not.toBeInTheDocument();

    // Close member dropdown by choosing Alice
    await user.click(screen.getByRole("option", { name: "Alice" }));

    await user.click(
      within(memoryToolbar as HTMLElement).getByRole("combobox", {
        name: t("diagnostics.memory.action"),
      }),
    );
    await user.click(
      await screen.findByRole("option", { name: t("diagnostics.memory.actions.touch") }),
    );

    await waitFor(() => {
      const calls = vi.mocked(getMemoryEvents).mock.calls;
      expect(calls[calls.length - 1]?.[0]).toMatchObject({
        action: "touch",
      });
    });

    await fill(user, screen.getByLabelText(t("diagnostics.memory.search")), "retry");
    await user.keyboard("{Enter}");

    await waitFor(() => {
      const calls = vi.mocked(getMemoryEvents).mock.calls;
      expect(calls[calls.length - 1]?.[0]).toMatchObject({
        action: "touch",
        query: "retry",
      });
    });

    await user.click(screen.getByRole("button", { name: t("diagnostics.memory.searchClear") }));

    await waitFor(() => {
      const calls = vi.mocked(getMemoryEvents).mock.calls;
      expect(calls[calls.length - 1]?.[0]).toMatchObject({
        action: "touch",
        query: undefined,
      });
    });
  });

  it("sorts memory events by timestamp descending", async () => {
    const user = userEvent.setup();
    vi.mocked(getMemoryEvents).mockResolvedValue({
      events: [
        memoryEvent({
          timestamp: "2026-06-21T09:30:00+09:00",
          title: "Offset older",
          doc_id: "doc-older",
        }),
        memoryEvent({
          timestamp: "2026-06-21T01:00:00Z",
          title: "UTC newer",
          doc_id: "doc-newer",
        }),
      ],
    });

    renderApp();
    await openTab(user, t("diagnostics.tabs.memory"));

    await screen.findAllByText("UTC newer");
    const rows = screen.getAllByRole("button", { name: /UTC newer|Offset older/ });
    expect(rows[0]).toHaveTextContent("UTC newer");
    expect(rows[1]).toHaveTextContent("Offset older");
  });

  it("opens a focused memory event from diagnostics query parameters", async () => {
    vi.mocked(getMemoryEvents).mockResolvedValue({
      events: [
        memoryEvent({
          timestamp: "2026-01-02T00:00:00Z",
          title: "Other memory",
          doc_id: "other-doc",
          trace_id: "other-trace",
        }),
        memoryEvent({
          timestamp: "2026-01-01T00:00:00Z",
          action: "touch",
          person_id: "bob",
          title: "Focused memory",
          doc_id: "doc-2",
          trace_id: "trace-2",
          body_preview: "Focused body",
        }),
      ],
    });

    renderApp(
      "/diagnostics?tab=memory&doc_id=doc-2&memory_trace_id=trace-2&timestamp=2026-01-01T00%3A00%3A00Z&action=touch&person_id=bob",
    );

    expect(await screen.findByRole("tab", { name: t("diagnostics.tabs.memory") })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await waitFor(() => {
      const calls = vi.mocked(getMemoryEvents).mock.calls;
      expect(calls[calls.length - 1]?.[0]).toMatchObject({
        personId: "bob",
        action: "touch",
        docId: "doc-2",
        traceId: "trace-2",
      });
    });
    expect(await screen.findByRole("heading", { name: "Focused memory" })).toBeInTheDocument();
    expect(screen.getByText("Focused body")).toBeInTheDocument();
  });
});

describe("Diagnostics executions tab", () => {
  it("shows the execution place on the trace cards when recorded", async () => {
    const user = userEvent.setup();
    const traces = [
      executionSummary("hub", { runner: "hub-runner", status: "running" }),
      executionSummary("remote", { runner: "runner-local" }),
      executionSummary("waiting", { status: "running" }),
    ];
    vi.mocked(getTraces).mockResolvedValue({ traces });
    vi.mocked(getTraceDetail).mockImplementation(async (id) => ({
      trace_id: id,
      summary: traces.find((trace) => trace.trace_id === id) ?? null,
      records: [],
    }));

    renderApp("/diagnostics?tab=executions");
    for (const [id, label] of [
      ["hub", "Hub"],
      ["remote", "Runner Build desktop"],
      ["waiting", null],
    ] as const) {
      const card = await screen.findByRole("button", { name: new RegExp(`Task ${id}`) });
      if (label) {
        expect(await within(card.parentElement!).findByText(label, { exact: true })).toBeVisible();
      } else {
        expect(within(card.parentElement!).queryByText(/^(Hub$|Runner )/)).not.toBeInTheDocument();
      }
      await user.click(card);
      await screen.findByRole("heading", { name: `Task ${id}` });
      const summaryLabel = { exact: true, selector: ".exec-summary span" };
      if (label) {
        expect(await screen.findByText(label, summaryLabel)).toBeVisible();
      } else {
        expect(screen.queryByText(/^(Hub$|Runner )/, summaryLabel)).not.toBeInTheDocument();
      }
    }
  });

  it.each([
    ["ticket", "#544", "https://github.com/o/r/issues/544"],
    ["pull_request", "!44", "https://example.test/pulls/44"],
  ])("shows a %s reference in the list and detail", async (kind, reference, url) => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-544",
          source: "routine",
          person_id: "alice",
          command: "workflows/ticket_driven_workflow",
          workflow: "",
          title: "診断ログの実行タイトルに作業対象を表示する",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:03Z",
          status: "running",
          event_count: 1,
          log_count: 0,
          error_count: 0,
          span_count: 0,
          attributes: {
            "target.kind": kind,
            "target.label": reference,
            "target.url": url,
          },
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [],
    });

    renderApp("/diagnostics?tab=executions");
    await openTab(user, t("diagnostics.tabs.executions"));

    expect(
      await screen.findByText("診断ログの実行タイトルに作業対象を表示する"),
    ).toBeInTheDocument();
    expect(screen.getByText("workflows/ticket_driven_workflow")).toBeInTheDocument();
    expect(screen.getByText(reference)).toBeInTheDocument();
    const row = screen.getByRole("button", { name: /診断ログの実行タイトルに作業対象を表示する/ });
    expect(within(row.parentElement!).getByRole("img", { name: "Alice (alice)" })).toBeVisible();
    const listLink = screen.getByRole("link", { name: reference });
    expect(listLink.closest("button")).toBeNull();
    await user.click(row);
    const references = await screen.findAllByRole("link", { name: reference });
    expect(references).toHaveLength(2);
    for (const target of references) {
      expect(target).toHaveAttribute("href", url);
      expect(target).toHaveClass("reference-badge");
    }
    expect(screen.getByLabelText(t("diagnostics.executions.search"))).toHaveValue("");
    expect(vi.mocked(getTraces).mock.calls.at(-1)?.[0]?.attrValue).toBeUndefined();
  });

  it("shows a fetch failure in the executions list", async () => {
    vi.mocked(getTraces).mockRejectedValue(new Error("Trace store unavailable"));
    renderApp();

    expect(await screen.findByText(/Trace store unavailable/)).toBeInTheDocument();
    expect(screen.queryByText(t("diagnostics.executions.empty"))).not.toBeInTheDocument();
  });

  it("lists traces and shows the selected trace timeline", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-1",
          source: "manual",
          person_id: "alice",
          command: "workflows/demo",
          workflow: "",
          title: "",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:03Z",
          status: "success",
          event_count: 2,
          log_count: 1,
          error_count: 0,
          span_count: 0,
          attributes: {},
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [
        makeTraceRecord({
          kind: "event",
          type: "command.started",
          message: "command started",
          timestamp: "2026-06-12T00:00:01Z",
          presentation: {
            label_key: "diagnostics.executions.eventTypes.command_started",
            label_fallback: "command.started",
            message_key: "",
            message: "workflows/demo",
            message_params: {},
            tone: "success",
            effort: "",
          },
        }),
        makeTraceRecord({
          kind: "log",
          level: "INFO",
          message: "working on it",
          timestamp: "2026-06-12T00:00:02Z",
        }),
      ],
    });

    renderApp("/diagnostics?tab=executions&memory_trace_id=stale-trace");
    await openTab(user, t("diagnostics.tabs.executions"));

    const traceButton = await screen.findByText("workflows/demo");
    expect(
      screen.getByText(t("diagnostics.executions.displayedValue", { count: 1, limit: 200 })),
    ).toBeInTheDocument();
    await user.click(traceButton);

    expect(await screen.findByText("working on it")).toBeInTheDocument();
    expect(vi.mocked(getTraceDetail)).toHaveBeenCalledWith("trace-1");

    const executions = within(
      screen.getByRole("tabpanel", { name: t("diagnostics.tabs.executions") }),
    );
    const developer = executions.getByText(t("diagnostics.executions.developer.title"));
    const traceId = executions.getByText("trace-1", { exact: true });
    const copyLabel = t("diagnostics.executions.copy");
    expect(traceId).not.toBeVisible();
    expect(executions.getByLabelText(copyLabel)).not.toBeVisible();
    await user.click(developer);
    expect(traceId).toBeVisible();
    await user.click(screen.getByRole("button", { name: copyLabel }));
    expect(await navigator.clipboard.readText()).toBe("trace-1");
    expect(screen.getByText(/2\.0s/)).toBeInTheDocument();

    // The timeline is newest-first: the later log appears before the earlier
    // started event so live updates surface at the top without scrolling.
    const live = screen.getByText("working on it");
    const started = screen.getByRole("button", { name: /Started.*workflows\/demo/ });
    expect(live.compareDocumentPosition(started) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(
      screen.queryByRole("link", { name: t("diagnostics.tabs.memory") }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: t("diagnostics.tabs.memory") }));
    await waitFor(() => {
      const calls = vi.mocked(getMemoryEvents).mock.calls;
      expect(calls[calls.length - 1]?.[0]).toMatchObject({ traceId: undefined });
    });
  });

  it("shows the effort level only on records that stated one", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-1",
          source: "manual",
          person_id: "alice",
          command: "workflows/demo",
          workflow: "",
          title: "",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:03Z",
          status: "success",
          event_count: 1,
          log_count: 0,
          error_count: 0,
          span_count: 0,
          attributes: {},
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [
        makeTraceRecord({
          kind: "io",
          type: "llm.request",
          message: "prompt",
          timestamp: "2026-06-12T00:00:01Z",
          presentation: {
            label_key: "",
            label_fallback: "llm.request",
            message_key: "",
            message: "prompt",
            message_params: {},
            tone: "info",
            effort: "high",
          },
        }),
        makeTraceRecord({
          kind: "event",
          type: "command.started",
          message: "command started",
          timestamp: "2026-06-12T00:00:00Z",
          presentation: {
            label_key: "",
            label_fallback: "command.started",
            message_key: "",
            message: "workflows/demo",
            message_params: {},
            tone: "success",
            effort: "",
          },
        }),
      ],
    });

    renderApp("/diagnostics?tab=executions");
    await openTab(user, t("diagnostics.tabs.executions"));
    await user.click(await screen.findByText("workflows/demo"));

    const high = t("diagnostics.executions.effortLevels.high");
    const request = await screen.findByRole("button", { name: new RegExp(`${high}.*prompt`) });
    expect(within(request).getByText(high, { exact: true })).toBeVisible();
    const event = screen.getByRole("button", { name: /command.started.*workflows\/demo/ });
    expect(within(event).queryByText(high, { exact: true })).not.toBeInTheDocument();
  });

  it("keeps memory records visible when the transcript has expired", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-1",
          source: "manual",
          person_id: "alice",
          command: "workflows/demo",
          workflow: "",
          title: "",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:03Z",
          status: "success",
          event_count: 2,
          log_count: 0,
          error_count: 0,
          span_count: 0,
          attributes: {},
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      transcript_available: false,
      records: [
        makeTraceRecord({
          kind: "memory",
          type: "memory.record",
          message: "retained memory audit",
          timestamp: "2026-06-12T00:00:02Z",
        }),
      ],
    });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));
    await user.click(await screen.findByText("workflows/demo"));

    expect(
      await screen.findByText(t("diagnostics.executions.transcriptDeleted")),
    ).toBeInTheDocument();
    expect(screen.getByText("retained memory audit")).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: t("diagnostics.tabs.memory") }));

    expect(screen.getByRole("tab", { name: t("diagnostics.tabs.memory") })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await waitFor(() => {
      const calls = vi.mocked(getMemoryEvents).mock.calls;
      expect(calls[calls.length - 1]?.[0]).toMatchObject({ traceId: "trace-1" });
    });
  });

  it("opens a combined execution timeline from trace_ids query parameters", async () => {
    vi.mocked(getTraceDetail).mockImplementation(async (traceId: string) => ({
      trace_id: traceId,
      summary: executionSummary(traceId, {
        runner: traceId === "trace-a" ? "hub-runner" : "runner-local",
      }),
      records: [
        makeTraceRecord({
          trace_id: traceId,
          kind: "event",
          type: traceId === "trace-a" ? "first.record" : "second.record",
          timestamp: traceId === "trace-a" ? "2026-06-12T00:00:01Z" : "2026-06-12T00:00:03Z",
        }),
      ],
    }));

    renderApp("/diagnostics?tab=executions&trace_ids=trace-a%2Ctrace-b%2Ctrace-c");

    expect(
      (await screen.findAllByText(t("diagnostics.executions.compositeTitle"))).length,
    ).toBeGreaterThan(0);
    expect((await screen.findAllByText("second.record")).length).toBeGreaterThan(0);
    expect(screen.getAllByText("first.record").length).toBeGreaterThan(0);
    const summaryLabel = { exact: true, selector: ".exec-summary span" };
    expect(await screen.findByText("Hub", summaryLabel)).toBeVisible();
    expect(screen.getAllByText("Runner Build desktop", summaryLabel)).toHaveLength(1);
    await waitFor(() => {
      expect(vi.mocked(getTraceDetail)).toHaveBeenCalledWith("trace-a");
      expect(vi.mocked(getTraceDetail)).toHaveBeenCalledWith("trace-b");
      expect(vi.mocked(getTraceDetail)).toHaveBeenCalledWith("trace-c");
    });
  });

  it("filters the timeline to logs only", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-1",
          source: "routine",
          person_id: "alice",
          command: "workflows/demo",
          workflow: "",
          title: "",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:03Z",
          status: "failed",
          event_count: 1,
          log_count: 1,
          error_count: 1,
          span_count: 0,
          attributes: {},
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [
        makeTraceRecord({
          kind: "event",
          type: "command.failed",
          message: "",
          payload: { code: "command_error", message: "ticket lookup failed" },
          timestamp: "2026-06-12T00:00:01Z",
        }),
        makeTraceRecord({
          kind: "log",
          level: "ERROR",
          message: "boom happened",
          timestamp: "2026-06-12T00:00:02Z",
        }),
      ],
    });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));
    await user.click(await screen.findByText("workflows/demo"));
    expect(await screen.findByText("boom happened")).toBeInTheDocument();
    // The failed event surfaces its payload reason on the timeline.
    expect(screen.getByText("ticket lookup failed")).toBeInTheDocument();

    // A selected trace offers the full record filter set, including the
    // trace-only filters hidden in the Global view.
    expect(
      screen.getByRole("radio", { name: t("diagnostics.executions.recordFilters.ai") }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("radio", { name: t("diagnostics.executions.recordFilters.memory") }),
    ).toBeInTheDocument();

    await user.click(screen.getByText(t("diagnostics.executions.recordFilters.log")));

    expect(screen.getByText("boom happened")).toBeInTheDocument();
    expect(screen.queryByText("ticket lookup failed")).not.toBeInTheDocument();
  });

  it("identifies a member who is no longer in the roster", async () => {
    const user = userEvent.setup();
    const formerMember = "previous-agent";
    vi.mocked(getTraces).mockResolvedValue({
      traces: [executionSummary("trace-1", { person_id: formerMember, title: "Archived run" })],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [makeTraceRecord({ person_id: formerMember, message: "Archived record" })],
    });
    vi.mocked(getMemoryEvents).mockResolvedValue({
      events: [memoryEvent({ person_id: formerMember, title: "Archived note" })],
    });

    renderApp();
    const run = await screen.findByRole("button", { name: /Archived run/ });
    expect(within(run.parentElement!).getByRole("img", { name: formerMember })).toBeVisible();
    await user.click(run);
    expect(
      within(screen.getByRole("tabpanel", { name: t("diagnostics.tabs.executions") })).getAllByText(
        formerMember,
      ),
    ).toHaveLength(1);
    await user.click(await screen.findByRole("button", { name: /Archived record/ }));
    const drawer = screen.getByRole("dialog");
    await user.click(within(drawer).getByText(t("diagnostics.executions.developer.title")));
    expect(within(drawer).getByText(formerMember)).toBeVisible();

    await user.keyboard("{Escape}");
    await openTab(user, t("diagnostics.tabs.memory"));
    const note = await screen.findByRole("button", { name: /Archived note/ });
    expect(within(note).getByRole("img", { name: formerMember })).toBeVisible();
    expect(
      within(screen.getByRole("tabpanel", { name: t("diagnostics.tabs.memory") })).getAllByText(
        formerMember,
      ),
    ).toHaveLength(1);
  });

  it("shows the full record message and filters scopes by record name", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    const longMessage =
      "This is a long AI CLI tool log message that must be readable in the detail drawer even when the timeline row truncates it.";
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-1",
          source: "manual",
          person_id: "alice",
          command: "workflows/demo",
          workflow: "",
          title: "",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:02.123900Z",
          status: "failed",
          event_count: 1,
          log_count: 2,
          error_count: 1,
          span_count: 2,
          attributes: {},
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [
        makeTraceRecord({
          kind: "log",
          level: "INFO",
          message: "different span log",
          span_id: "span-other",
          timestamp: "2026-06-12T00:00:01Z",
        }),
        makeTraceRecord({
          kind: "log",
          level: "ERROR",
          message: longMessage,
          source: "manual",
          span_id: "span-cli",
          parent_id: "span-parent",
          call_id: "call-1",
          timestamp: "2026-06-12T00:00:02.123100Z",
        }),
        makeTraceRecord({
          message: "Later in the same step",
          span_id: "span-cli",
          call_id: "call-1",
          timestamp: "2026-06-12T00:00:02.123900Z",
        }),
        makeTraceRecord({
          message: "Child step",
          span_id: "span-child",
          parent_id: "span-cli",
          timestamp: "2026-06-12T00:00:04Z",
        }),
        makeTraceRecord({
          message: "Same call in another step",
          span_id: "span-other",
          call_id: "call-1",
          timestamp: "2026-06-12T00:00:05Z",
        }),
      ],
    });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));
    await user.click(await screen.findByText("workflows/demo"));
    await user.click(await screen.findByText(longMessage));

    await waitFor(() => expect(screen.getAllByText(longMessage).length).toBeGreaterThan(1));
    expect(screen.getAllByText(t("diagnostics.executions.sources.manual")).length).toBeGreaterThan(
      0,
    );
    expect(
      within(screen.getByRole("dialog")).getByText(t("diagnostics.executions.developer.title")),
    ).toBeVisible();

    await user.click(screen.getByRole("button", { name: t("diagnostics.executions.copyMessage") }));
    expect(writeText).toHaveBeenCalledWith(longMessage);

    expect(within(screen.getByRole("dialog")).queryByRole("combobox")).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    const scope = screen.getByRole("combobox", {
      name: t("diagnostics.executions.recordScope.label"),
    });
    const clear = () =>
      user.click(
        screen.getByRole("button", { name: t("diagnostics.executions.recordScope.clear") }),
      );

    await user.click(scope);
    await user.type(scope, "This is a long");
    await user.click(screen.getByRole("option", { name: /^Step · Error · This is a long/ }));
    expect((scope as HTMLInputElement).value).toMatch(/^Step · Error · This is a long/);
    expect(screen.getByText(longMessage)).toBeInTheDocument();
    expect(screen.getByText("Later in the same step")).toBeInTheDocument();
    expect(screen.queryByText("different span log")).not.toBeInTheDocument();
    expect(screen.queryByText("Child step")).not.toBeInTheDocument();
    await clear();

    await user.click(scope);
    await user.click(
      screen.getByRole("option", { name: /^Step and children · Error · This is a long/ }),
    );
    expect(screen.getByText("Child step")).toBeInTheDocument();
    expect(screen.queryByText("Same call in another step")).not.toBeInTheDocument();
    await clear();

    await user.click(scope);
    await user.type(scope, "call-1");
    await user.click(screen.getByRole("option", { name: /^Call · Error · This is a long/ }));
    expect(screen.getByText("Same call in another step")).toBeInTheDocument();
    expect(screen.queryByText("Child step")).not.toBeInTheDocument();
    await clear();
    expect(screen.getByText("different span log")).toBeInTheDocument();
  });

  it("looks up a ticket number from the unified search field with an exact attribute filter", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({ traces: [] });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));

    const field = await screen.findByLabelText(t("diagnostics.executions.search"));
    await user.type(field, "42{Enter}");

    // The list refetches scoped to the exact target.label attribute (not q).
    await waitFor(() =>
      expect(
        vi
          .mocked(getTraces)
          .mock.calls.some(
            (call) => call[0]?.attrKey === "target.label" && call[0]?.attrValue === "#42",
          ),
      ).toBe(true),
    );
    const clearTarget = screen.getByRole("button", {
      name: t("diagnostics.executions.clearTarget", { target: "#42" }),
    });
    await user.click(clearTarget);
    expect(field).toHaveValue("");
    expect(vi.mocked(getTraces).mock.calls.at(-1)?.[0]?.attrValue).toBeUndefined();
  });

  it("shows source filters as execution launch methods", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({ traces: [] });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));

    const sourceSelect = document.querySelector(
      `input[aria-label="${t("diagnostics.executions.source")}"]`,
    )!;
    await user.click(sourceSelect);

    expect(
      await screen.findByRole("option", { name: t("diagnostics.executions.sources.manual") }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: t("diagnostics.executions.sources.interactive") }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: t("diagnostics.executions.sources.routine") }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: t("diagnostics.executions.sources.scheduled") }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: t("diagnostics.executions.sources.event_listener") }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: t("diagnostics.executions.sources.diagnostics") }),
    ).toBeInTheDocument();
  });

  it("filters the trace list by the interactive source", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({ traces: [] });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));
    const sourceSelect = document.querySelector(
      `input[aria-label="${t("diagnostics.executions.source")}"]`,
    )!;
    await user.click(sourceSelect);
    await user.click(
      await screen.findByRole("option", { name: t("diagnostics.executions.sources.interactive") }),
    );

    await waitFor(() =>
      expect(
        vi.mocked(getTraces).mock.calls.some((call) => call[0]?.source === "interactive"),
      ).toBe(true),
    );
  });

  it("clears the unified search input and active filters", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({ traces: [] });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));

    const field = await screen.findByLabelText(t("diagnostics.executions.search"));
    await user.type(field, "#42 timeout{Enter}");

    await waitFor(() =>
      expect(
        vi.mocked(getTraces).mock.calls.some((call) => {
          const params = call[0];
          return (
            params?.attrKey === "target.label" &&
            params.attrValue === "#42" &&
            params.query === "timeout"
          );
        }),
      ).toBe(true),
    );

    await user.click(screen.getByRole("button", { name: t("diagnostics.executions.searchClear") }));

    expect(field).toHaveValue("");
    await waitFor(() =>
      expect(
        vi.mocked(getTraces).mock.calls.some((call) => {
          const params = call[0];
          return !params?.attrKey && !params?.attrValue && !params?.query;
        }),
      ).toBe(true),
    );
  });

  it("renders a trace with empty timestamps without crashing", async () => {
    const user = userEvent.setup();
    // A prompt-only trace has empty started_at/updated_at; formatting these must
    // not throw (which previously blanked the whole screen).
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "p1",
          source: "",
          person_id: "",
          command: "",
          workflow: "",
          title: "",
          started_at: "",
          updated_at: "",
          status: "info",
          event_count: 0,
          log_count: 0,
          error_count: 0,
          span_count: 0,
          attributes: {},
        },
      ],
    });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));

    expect(await screen.findByText(t("diagnostics.executions.untitled"))).toBeInTheDocument();
  });

  it("shows unscoped service events and global logs in the Global view", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({ traces: [] });
    vi.mocked(getGlobalRecords).mockResolvedValue({
      summary: null,
      records: [
        makeTraceRecord({
          kind: "event",
          type: "scheduler.running",
          source: "scheduler",
          trace_id: null,
          timestamp: "2026-06-12T00:00:01Z",
          presentation: {
            label_key: "diagnostics.executions.eventTypes.scheduler",
            label_fallback: "scheduler.running",
            message_key: "diagnostics.executions.messages.scheduler_running",
            message: "scheduler.running",
            message_params: {},
            tone: "success",
            effort: "",
          },
        }),
        makeTraceRecord({
          kind: "log",
          level: "INFO",
          message: "application started",
          trace_id: null,
          timestamp: "2026-06-12T00:00:02Z",
        }),
      ],
    });

    renderApp();
    await openTab(user, t("diagnostics.tabs.executions"));
    // The Global view is selected by default, so its records load without the
    // user having to click the pinned Global entry.

    expect(await screen.findByText("application started")).toBeInTheDocument();
    expect(
      screen.getAllByText(t("diagnostics.executions.eventTypes.scheduler")).length,
    ).toBeGreaterThan(0);
    expect(
      screen.getByText(t("diagnostics.executions.messages.scheduler_running")),
    ).toBeInTheDocument();
    expect(vi.mocked(getGlobalRecords)).toHaveBeenCalled();

    // Unscoped records are only events and logs, so the trace-only record
    // filters (AI / memory) are not offered in the Global view.
    expect(
      screen.getByRole("radio", { name: t("diagnostics.executions.recordFilters.log") }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("radio", { name: t("diagnostics.executions.recordFilters.ai") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("radio", { name: t("diagnostics.executions.recordFilters.memory") }),
    ).not.toBeInTheDocument();

    // The Global entry belongs only to the "all" source filter: narrowing to a
    // specific source hides it, and the selection it held goes with it.
    await user.click(screen.getByText(t("diagnostics.executions.sources.manual")));
    expect(screen.queryByText(t("diagnostics.executions.global.title"))).not.toBeInTheDocument();
    expect(await screen.findByText(t("diagnostics.executions.selectHint"))).toBeInTheDocument();
  });

  it("keeps a URL-selected execution when the source filter narrows", async () => {
    const user = userEvent.setup();
    vi.mocked(getTraces).mockResolvedValue({
      traces: [
        {
          trace_id: "trace-1",
          source: "manual",
          person_id: "alice",
          command: "workflows/demo",
          workflow: "",
          title: "",
          started_at: "2026-06-12T00:00:01Z",
          updated_at: "2026-06-12T00:00:03Z",
          status: "success",
          event_count: 1,
          log_count: 0,
          error_count: 0,
          span_count: 0,
          attributes: {},
        },
      ],
    });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [makeTraceRecord({ message: "started", timestamp: "2026-06-12T00:00:01Z" })],
    });

    // The URL owns the selection, so narrowing the filters must not drop a
    // trace the user explicitly navigated to.
    renderApp("/diagnostics?tab=executions&trace_id=trace-1");
    // The URL alone selects it: no click needed before narrowing the filter.
    await waitFor(() => expect(vi.mocked(getTraceDetail)).toHaveBeenCalledWith("trace-1"));
    await user.click(
      document.querySelector(`input[aria-label="${t("diagnostics.executions.source")}"]`)!,
    );
    await user.click(
      await screen.findByRole("option", { name: t("diagnostics.executions.sources.manual") }),
    );

    // Only a Global selection is tied to the "all" filter; an explicitly
    // chosen execution survives the narrowing.
    await waitFor(() =>
      expect(screen.queryByText(t("diagnostics.executions.global.title"))).not.toBeInTheDocument(),
    );
    expect(screen.queryByText(t("diagnostics.executions.selectHint"))).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "workflows/demo" })).toBeVisible();
  });
});

async function openTab(user: ReturnType<typeof userEvent.setup>, name: string) {
  await screen.findByRole("heading", { name: t("diagnostics.title") });
  await user.click(screen.getByRole("tab", { name }));
}

function renderApp(initialPath = "/diagnostics") {
  return renderWithProviders(<App />, { router: "memory", initialPath });
}

function executionSummary(traceId: string, overrides: Partial<TraceSummary> = {}): TraceSummary {
  return {
    trace_id: traceId,
    source: "routine",
    person_id: "alice",
    command: "workflows/demo",
    workflow: "",
    title: `Task ${traceId}`,
    started_at: "2026-06-12T00:00:01Z",
    updated_at: "2026-06-12T00:00:03Z",
    status: "success",
    event_count: 1,
    log_count: 0,
    error_count: 0,
    span_count: 0,
    attributes: {},
    ...overrides,
  };
}

function transcriptSettings(
  overrides: Partial<TranscriptSettingsStatus> = {},
): TranscriptSettingsStatus {
  return {
    detail: "standard",
    retention_days: 30,
    total_size_bytes: 0,
    index_size_bytes: 0,
    index_rewrite_threshold_bytes: 8 * 1024 * 1024,
    memory_size_bytes: 0,
    memory_max_size_bytes: 8 * 1024 * 1024,
    ...overrides,
  };
}

function memoryEvent(overrides: Partial<MemoryEvent> = {}): MemoryEvent {
  return {
    timestamp: "2026-01-01T00:00:00Z",
    action: "record",
    person_id: "alice",
    scope: "personal",
    doc_id: "doc-1",
    path: "documents/personal/alice/doc-1",
    title: "Memory note",
    summary: "Memory summary",
    kind: "note",
    trace_id: "trace-1",
    run_id: "run-1",
    task_run_id: "task-1",
    source: [{ type: "ticket", url: "https://example.test/issues/1" }],
    changed_fields: [],
    query_keywords: [],
    result_count: null,
    duration_ms: null,
    body_preview: "Memory body",
    ...overrides,
  };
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

describe("Diagnostics troubleshooting assistant", () => {
  const failedTrace = {
    trace_id: "trace-1",
    source: "routine",
    person_id: "alice",
    command: "workflows/demo",
    workflow: "",
    title: "",
    started_at: "2026-06-12T00:00:01Z",
    updated_at: "2026-06-12T00:00:03Z",
    status: "failed" as const,
    event_count: 2,
    log_count: 1,
    error_count: 1,
    span_count: 0,
    attributes: {},
  };

  beforeEach(() => {
    vi.mocked(getTraces).mockResolvedValue({ traces: [failedTrace] });
    vi.mocked(getTraceDetail).mockResolvedValue({
      summary: null,
      records: [
        makeTraceRecord({
          kind: "log",
          level: "error",
          message: "gh: authentication required",
          timestamp: "2026-06-12T00:00:02Z",
        }),
      ],
    });
  });

  async function openAssistant(
    user: ReturnType<typeof userEvent.setup>,
    path = "/diagnostics?tab=executions",
  ) {
    renderApp(path);
    await user.click(
      await screen.findByRole("button", { name: t("diagnostics.troubleshooting.open") }),
    );
    return screen.findByRole("region", { name: t("diagnostics.troubleshooting.title") });
  }

  it("opens from the diagnostics header and answers a question", async () => {
    const user = userEvent.setup();
    const panel = await openAssistant(user, "/diagnostics?tab=executions&trace_id=trace-1");

    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why did this fail?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    await waitFor(() =>
      expect(vi.mocked(troubleshoot)).toHaveBeenCalledWith(
        expect.objectContaining({
          message: "why did this fail?",
          person: "alice",
          focus: expect.objectContaining({ view: "global", trace_id: "" }),
        }),
      ),
    );
    expect(
      await within(panel).findByText("The GitHub token expired at 00:00:02."),
    ).toBeInTheDocument();
    expect(within(panel).queryByText(/turn-1/)).not.toBeInTheDocument();
  });

  it("asks about a successful execution with the same visible action as the page header", async () => {
    vi.mocked(getTraces).mockResolvedValue({
      traces: [{ ...failedTrace, status: "success", error_count: 0 }],
    });
    const actual = await vi.importActual<typeof import("./api/client")>("./api/client");
    vi.mocked(troubleshoot).mockImplementation(actual.troubleshoot);
    const endpoint = "/-/guildbotics/api/diagnostics/troubleshoot";
    const api = fakeApi({
      [`POST ${endpoint}`]: json(200, {
        trace_id: "turn-1",
        message: "The execution succeeded.",
        trace_ids: [],
      }),
    });
    const user = userEvent.setup();
    renderApp("/diagnostics?tab=executions&trace_id=trace-1");

    const button = await screen.findByRole("button", {
      name: t("diagnostics.troubleshooting.openForTrace"),
    });
    const pageButton = screen.getByRole("button", { name: t("diagnostics.troubleshooting.open") });
    expect(button).toHaveTextContent(pageButton.textContent!);
    expect(button).toHaveAttribute("data-variant", pageButton.getAttribute("data-variant"));
    expect(button).toHaveAttribute("data-size", pageButton.getAttribute("data-size"));
    await user.click(button);

    const panel = await screen.findByRole("region", {
      name: t("diagnostics.troubleshooting.title"),
    });
    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "What ran?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    expect(await within(panel).findByText("The execution succeeded.")).toBeVisible();
    expect(api.calls("POST", endpoint)).toMatchObject([
      { body: { focus: { view: "trace", trace_id: "trace-1" } } },
    ]);
  });

  it("links every cited trace back into the executions view", async () => {
    const user = userEvent.setup();
    const panel = await openAssistant(user);

    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    const link = await within(panel).findByRole("link", { name: "workflows/demo" });
    expect(link).toHaveAttribute("href", "/diagnostics?tab=executions&trace_id=trace-1&assist=1");
  });

  it("names the member the assistant runs as", async () => {
    const user = userEvent.setup();
    await openAssistant(user);

    expect(
      screen.getByRole("button", {
        name: t("diagnostics.troubleshooting.runner", { person: "Alice" }),
      }),
    ).toBeInTheDocument();
  });

  it("switches the member used by the troubleshooting assistant", async () => {
    vi.mocked(getTeam).mockResolvedValue({
      project: { language_code: "en" },
      members: [
        {
          person_id: "alice",
          name: "Alice",
          person_type: "agent",
          is_active: true,
        },
        {
          person_id: "bob",
          name: "Bob",
          person_type: "agent",
          is_active: true,
        },
      ],
      default_person_id: "alice",
    });
    const user = userEvent.setup();
    await openAssistant(user);

    await user.click(
      screen.getByRole("button", {
        name: t("diagnostics.troubleshooting.runner", { person: "Alice" }),
      }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Bob" }));
    const nextPanel = await screen.findByRole("region", {
      name: t("diagnostics.troubleshooting.title"),
    });
    await fill(
      user,
      within(nextPanel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why did this fail?",
    );
    await user.click(
      within(nextPanel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    await waitFor(() =>
      expect(vi.mocked(troubleshoot)).toHaveBeenCalledWith(
        expect.objectContaining({ person: "bob" }),
      ),
    );
  });

  it("scrolls to a troubleshooting response", async () => {
    const scrollIntoView = vi.spyOn(Element.prototype, "scrollIntoView");
    const user = userEvent.setup();
    const panel = await openAssistant(user);
    scrollIntoView.mockClear();

    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    await within(panel).findByText("The GitHub token expired at 00:00:02.");
    expect(scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "end" });
    scrollIntoView.mockRestore();
  });

  it("discloses that diagnostics leave the machine", async () => {
    localStorage.clear();
    const user = userEvent.setup();
    const panel = await openAssistant(user);

    expect(
      within(panel).getByText(t("diagnostics.troubleshooting.privacyTitle")),
    ).toBeInTheDocument();

    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.privacyDismiss") }),
    );

    expect(
      within(panel).queryByText(t("diagnostics.troubleshooting.privacyTitle")),
    ).not.toBeInTheDocument();
  });

  it("closes when the record detail takes over the right panel", async () => {
    const user = userEvent.setup();
    const panel = await openAssistant(user);
    await user.click(await screen.findByRole("button", { name: /trace-1|workflows\/demo/ }));

    await user.click(await screen.findByRole("button", { name: /gh: authentication required/ }));

    // One right-edge panel at a time, so the two drawers never fight over it.
    await waitFor(() => expect(panel).not.toBeInTheDocument());
    expect(
      await screen.findByRole("button", { name: t("diagnostics.troubleshooting.openForRecord") }),
    ).toBeInTheDocument();
  });

  it("switches the shown execution when a citation is clicked", async () => {
    vi.mocked(getTraces).mockResolvedValue({
      traces: [failedTrace, { ...failedTrace, trace_id: "trace-2", command: "git/push" }],
    });
    vi.mocked(troubleshoot).mockResolvedValue({
      trace_id: "turn-1",
      message: "See the earlier push.",
      trace_ids: ["trace-2"],
    });
    const user = userEvent.setup();
    const panel = await openAssistant(user);

    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );
    await user.click(await within(panel).findByRole("link", { name: "git/push" }));

    // A citation is only useful if it actually moves the view to that execution.
    await waitFor(() => expect(vi.mocked(getTraceDetail)).toHaveBeenCalledWith("trace-2"));
    // The drawer stays open across the move; only the conversation restarts,
    // because the new execution is a new investigation.
    expect(
      await screen.findByRole("region", { name: t("diagnostics.troubleshooting.title") }),
    ).toBeInTheDocument();
    expect(
      within(
        screen.getByRole("region", { name: t("diagnostics.troubleshooting.title") }),
      ).getByText(t("diagnostics.troubleshooting.empty")),
    ).toBeInTheDocument();
  });

  it("keeps the record the user asked about in the focus", async () => {
    const user = userEvent.setup();
    renderApp("/diagnostics?tab=executions");
    await user.click(await screen.findByRole("button", { name: /workflows\/demo/ }));
    await user.click(await screen.findByRole("button", { name: /gh: authentication required/ }));
    await user.click(
      await screen.findByRole("button", {
        name: t("diagnostics.troubleshooting.openForRecord"),
      }),
    );

    const panel = await screen.findByRole("region", {
      name: t("diagnostics.troubleshooting.title"),
    });
    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "what is this?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    // An execution holds many records; the question has to say which one.
    await waitFor(() =>
      expect(vi.mocked(troubleshoot)).toHaveBeenCalledWith(
        expect.objectContaining({
          focus: expect.objectContaining({
            record_message: "gh: authentication required",
            record_timestamp: "2026-06-12T00:00:02Z",
          }),
        }),
      ),
    );
  });

  it("shows the failure when a turn cannot be answered", async () => {
    vi.mocked(troubleshoot).mockRejectedValue(new Error("assistant is unavailable"));
    const user = userEvent.setup();
    const panel = await openAssistant(user);

    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );

    const alert = await within(panel).findByRole("alert", {
      name: t("diagnostics.troubleshooting.errorTitle"),
    });
    expect(alert).toHaveStyle("--alert-color: danger");
    expect(within(alert).getByText("assistant is unavailable")).toBeVisible();
  });

  it("leaves a failure behind when the user moves to another execution", async () => {
    vi.mocked(getTraces).mockResolvedValue({
      traces: [failedTrace, { ...failedTrace, trace_id: "trace-2", command: "git/push" }],
    });
    vi.mocked(troubleshoot).mockRejectedValue(new Error("assistant is unavailable"));
    const user = userEvent.setup();
    const panel = await openAssistant(user);

    await fill(
      user,
      within(panel).getByLabelText(t("diagnostics.troubleshooting.inputLabel")),
      "why?",
    );
    await user.click(
      within(panel).getByRole("button", { name: t("diagnostics.troubleshooting.send") }),
    );
    const alert = await within(panel).findByRole("alert", {
      name: t("diagnostics.troubleshooting.errorTitle"),
    });
    expect(alert).toHaveStyle("--alert-color: danger");
    expect(within(alert).getByText("assistant is unavailable")).toBeVisible();

    await user.click(await screen.findByRole("button", { name: /git\/push/ }));

    // The error belonged to the previous execution's turn.
    const next = await screen.findByRole("region", {
      name: t("diagnostics.troubleshooting.title"),
    });
    await waitFor(() =>
      expect(within(next).queryByText("assistant is unavailable")).not.toBeInTheDocument(),
    );
  });
});
