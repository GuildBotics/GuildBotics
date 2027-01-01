import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { CliAgentUsageResponse, RuntimeActiveWork, TraceRecord } from "../api/client";
import { fakeApi, json } from "../test/http";
import { card } from "../repository/__tests__/fixtures";
import { runtimeStatus } from "../test/factories";
import { renderWithProviders } from "../test/render";
import { MemberCell } from "./MemberCell";
import { MemberStatusPage } from "./MemberStatus";
import {
  assignedTickets,
  elapsedMinutes,
  memberWork,
  visibleTickets,
  workTargetsTicket,
} from "./status";
import i18n from "../i18n";

const prefix = "/-/guildbotics/api";
const toolRoutes = {
  ["GET " + prefix + "/config/intelligences"]: json(200, {
    cli_agent_mapping: { default: "cli_agents/codex/default.yml" },
  }),
  ["GET " + prefix + "/intelligences/agent-environment"]: json(200, {
    tools: [{ name: "codex", label: "Codex", usage_supported: true }],
  }),
};

const longModel = "model-with-a-name-that-does-not-fit-in-the-member-column".repeat(8);
const old = "2026-12-02T12:00:00Z";
const run = (
  id: string,
  person_id: string,
  target?: RuntimeActiveWork["target"],
): RuntimeActiveWork => ({
  id,
  source: "routine",
  person_id,
  started_at: new Date(Date.now() - 120_000).toISOString(),
  command: "workflows/example",
  target,
});
const assignee = (name: string) => ({ name, assigned_at: old });
const pull = (number: number, title: string, state: "open" | "closed" = "open") => ({
  url: `/workspaces/acme/repos/demo/pulls/${number}`,
  label: `!${number}`,
  title,
  state,
  merged: false,
  updated_at: old,
});

function renderMemberUsage(usage: CliAgentUsageResponse, agent = "codex") {
  fakeApi({
    ["GET " + prefix + "/config/intelligences"]: json(200, {
      cli_agent_mapping: { default: `cli_agents/${agent}/default.yml` },
    }),
    ["GET " + prefix + "/intelligences/agent-environment"]: json(200, {
      tools: [{ name: agent, label: agent, usage_supported: true }],
    }),
    "GET /api/v1/members": json(200, {
      items: [{ name: "runner-123", kind: "runner", display_name: "Studio" }],
      next_cursor: null,
    }),
    ["GET " + prefix + "/machines"]: json(200, {
      hub: { runner: "hub-runner", name: "Office" },
      machines: [{ runner: "runner-123", name: "Laptop" }],
    }),
    [`GET ${prefix}/intelligences/cli-agents/${agent}/usage`]: json(200, usage),
  });
  return renderWithProviders(
    <MemberCell
      member={{
        person_id: "sample",
        name: "Sample",
        person_type: "agent",
        is_active: true,
      }}
    >
      {null}
    </MemberCell>,
  );
}

describe("member status", () => {
  it("keeps active agents in bounded rows with accessible execution, member details and ticket overflow", async () => {
    const active = card("42", "in_progress", {
      title: "Add member status",
      assignee: assignee("aiko"),
      pull_requests: [pull(1, "Show active work"), pull(2, "Closed change", "closed")],
    });
    const followup = card("43", "in_progress", {
      title: "Investigate usage",
      assignee: assignee("aiko"),
      pull_requests: [pull(7, "Working on usage"), pull(10, "Another open PR")],
    });
    const alsoLinked = card("46", "in_progress", {
      title: "Document the usage report",
      assignee: assignee("aiko"),
      pull_requests: [pull(7, "Working on usage")],
    });
    const owned = card("44", "in_progress", {
      title: "Confirm layout",
      assignee: assignee("owner"),
    });
    const reviewed = card("45", "in_progress", {
      assignee: assignee("reviewer"),
      pull_requests: [pull(8, "Review the UI")],
    });
    const agents = ["aiko", "yuki", "reviewer", "chat", "manual", "mention", "human", "disabled"];
    const team = {
      project: { language_code: "en" },
      members: agents.map((id) => ({
        person_id: id,
        name: id,
        is_active: id !== "disabled",
        person_type: id === "human" ? "human" : "agent",
      })),
      default_person_id: "aiko",
    };
    const { pathname } = new URL(active.url);
    const memberStatus = {
      active_works: [
        {
          ...run("t1", "aiko", {
            kind: "ticket",
            url: pathname,
            label: "#42",
            title: active.title,
          }),
          stoppable: true,
        },
        {
          ...run("t7", "aiko", {
            kind: "pull_request",
            authored: true,
            url: pull(7, "").url,
            label: "!7",
            title: "Working on usage",
          }),
          started_at: new Date(Date.now() - 300_000).toISOString(),
          waiting_for_capacity: true,
        },
        run("t2", "reviewer", {
          kind: "pull_request",
          authored: false,
          url: pull(8, "").url,
          label: "!8",
          title: "Review the UI",
        }),
        run("t3", "chat", { kind: "chat", channel: "C01", thread: "T01" }),
        run("t4", "manual"),
        run("t5", "mention", {
          kind: "ticket",
          url: "/workspaces/acme/repos/demo/tickets/12",
          label: "#12",
          title: "Answer a question",
        }),
        run("t6", "human"),
        run("t8", "disabled"),
      ],
      member_routines: [{ person_id: "yuki", last_routine_at: old }],
      rate_limits: { aiko: { retry_after_at: "" }, yuki: { retry_after_at: old } },
    };
    let paused = false;
    let stopping = true;
    const traceOutput = "Full diff: " + "+ added line\n".repeat(200);
    const routes: Parameters<typeof fakeApi>[0] = {
      ...toolRoutes,
      ["GET " + prefix + "/team"]: json(200, team),
      ["GET " + prefix + "/scheduler/status"]: json(200, runtimeStatus()),
      ["GET " + prefix + "/members/status"]: () =>
        json(
          200,
          paused
            ? {
                ...memberStatus,
                rate_limits: stopping ? memberStatus.rate_limits : {},
                active_works: stopping
                  ? memberStatus.active_works
                  : memberStatus.active_works.slice(1),
                paused_works: [{ ...memberStatus.active_works[0], paused: true }],
              }
            : memberStatus,
        ),
      ["POST " + prefix + "/members/runs/t1/stop"]: () => {
        paused = true;
        return json(200, { id: "t1" });
      },
      ["POST " + prefix + "/members/runs/t1/resume"]: () => {
        paused = false;
        return json(200, { id: "t1" });
      },
      ["GET " + prefix + "/intelligences/cli-agents/last-turns"]: json(200, [
        { person_id: "aiko", agent: "codex", model: longModel, effort: "high" },
      ]),
      "GET /api/v1/repos/acme/demo/tickets/12/pulls": json(200, {
        items: [pull(9, "Related to the question")],
        next_cursor: null,
      }),
      "GET /api/v1/workspaces/acme/board/cards": json(200, {
        items: [
          { ...active, interactive_ancestor: followup },
          followup,
          owned,
          reviewed,
          alsoLinked,
          ...["47", "48", "49", "50", "51"].map((key) =>
            card(key, "in_progress", { assignee: assignee("aiko") }),
          ),
        ],
        next_cursor: null,
      }),
    };
    for (const work of memberStatus.active_works) {
      routes["GET " + prefix + "/diagnostics/traces/" + work.id] = json(200, {
        trace_id: work.id,
        summary: null,
        records: [
          {
            command: work.id === "t4" ? "workflows/example" : "repository/pr_inspect",
            presentation: { label_fallback: "", message: traceOutput },
          } as TraceRecord,
        ],
      });
    }
    const api = fakeApi(routes);
    const { queryClient } = renderWithProviders(<MemberStatusPage workspace="acme" />, {
      router: "memory",
      initialPath: "/workspaces/acme/members",
    });
    const table = await screen.findByRole("table");
    expect(
      within(table)
        .getAllByRole("columnheader")
        .map((node) => node.textContent),
    ).toEqual(["Member", "Running now", "Other in-progress tickets"]);
    await within(table).findByRole("rowheader", { name: "aiko" });
    const row = (name: string | RegExp) =>
      within(table).getByRole("rowheader", { name }).closest<HTMLElement>(".list-row")!;
    const columns = (name: string | RegExp) => within(row(name)).getAllByRole("cell");
    const [running, assigned] = columns(/^aiko/);
    expect(within(running).getByRole("link", { name: /#42 Add member status/ })).toBeVisible();
    expect(within(running).getByRole("link", { name: "!1 Show active work" })).toBeVisible();
    expect(within(running).getByText("Interactive via #43")).toBeVisible();
    expect(within(assigned).queryByRole("link", { name: /#42 Add member status/ })).toBeNull();
    expect(within(assigned).queryByRole("link", { name: "!1 Show active work" })).toBeNull();
    expect(within(assigned).queryByRole("link", { name: /#43 Investigate usage/ })).toBeNull();
    expect(
      within(assigned).getByRole("link", { name: /#46 Document the usage report/ }),
    ).toBeVisible();
    expect(within(row(/^aiko/)).queryByText("Closed change")).toBeNull();
    expect(within(running).getAllByRole("img", { name: "Running now" })).toHaveLength(1);
    const diagnostics = await within(running).findByRole("link", {
      name: "repository/pr_inspect 2 min",
    });
    expect(diagnostics).toHaveAttribute(
      "href",
      "/workspaces/acme/diagnostics?tab=executions&trace_id=t1",
    );
    expect(table).not.toHaveTextContent("Full diff:");
    expect(await within(row(/^aiko/)).findByText(longModel, { exact: false })).toHaveAttribute(
      "data-truncate",
      "end",
    );
    expect(within(row(/^yuki/)).getByText(/^Rate limited .+/)).toBeVisible();
    expect(within(row(/^aiko/)).getByText("Rate limited")).toHaveClass("mantine-Badge-label");
    expect(within(running).getByRole("link", { name: /!7 Working on usage/ })).toBeVisible();
    expect(within(running).getByRole("link", { name: /#43 Investigate usage/ })).toBeVisible();
    expect(within(running).getByText("Waiting for capacity")).toBeVisible();
    const member = within(row(/^aiko/)).getByRole("button", { name: "aiko" });
    member.focus();
    await userEvent.keyboard("{Enter}");
    const details = document.getElementById(member.getAttribute("aria-controls")!)!;
    expect(within(details).getByText(longModel, { exact: false })).toBeVisible();
    // The row above already names the member.
    expect(within(details).queryByText("aiko")).toBeNull();
    expect(within(details).queryByRole("link", { name: /!7 Working on usage/ })).toBeNull();
    // Opening adds the details under the row and leaves the row's summary as it was,
    // so the rate-limit badge stays in the row only.
    expect(within(row(/^aiko/)).getByText(longModel, { exact: false })).toHaveAttribute(
      "data-truncate",
      "end",
    );
    expect(within(row(/^aiko/)).getByText("Rate limited")).toBeVisible();
    expect(within(details).queryByText("Rate limited")).toBeNull();
    expect(within(assigned).getByRole("link", { name: "3 more tickets" })).toHaveAttribute(
      "href",
      "/workspaces/acme/task-flow?assignee=aiko&lane=in_progress",
    );
    expect(within(assigned).queryByText("Title of 50")).toBeNull();
    expect(columns(/^yuki/)[0]).toHaveTextContent("Idle · Last patrol");
    const [reviewing, reviewerTickets] = columns(/^reviewer/);
    expect(reviewing).toHaveTextContent("!8 Review the UI");
    expect(reviewing).not.toHaveTextContent("#45");
    expect(within(reviewerTickets).queryByRole("img", { name: "Running now" })).toBeNull();
    expect(columns(/^chat/)[0]).toHaveTextContent("Chat thread C01 / T01");
    expect(within(columns(/^manual/)[0]).getAllByText("workflows/example")).toHaveLength(1);
    expect(
      await within(columns(/^mention/)[0]).findByText("!9 Related to the question"),
    ).toBeVisible();
    expect(within(table).queryByRole("rowheader", { name: /human|disabled/ })).toBeNull();
    expect(table).not.toHaveTextContent("Confirm layout");
    expect(
      api
        .calls("GET", "/api/v1/workspaces/acme/board/cards")
        .map(({ search }) => Object.fromEntries(new URLSearchParams(search))),
    ).toContainEqual({ state: "open", lane: "in_progress", comments: "none", limit: "100" });
    await userEvent.click(within(running).getByRole("button", { name: "Pause" }));
    expect(member).toHaveAttribute("aria-expanded", "true");
    const dialog = await screen.findByRole("dialog");
    expect(api.calls("POST", prefix + "/members/runs/t1/stop")).toHaveLength(0);
    await userEvent.click(within(dialog).getByRole("button", { name: "Pause" }));
    expect(await within(running).findByText("Stopping")).toBeVisible();
    expect(within(running).queryByRole("button", { name: "Resume" })).toBeNull();
    stopping = false;
    await queryClient.invalidateQueries({ queryKey: ["member-status"] });
    expect(await within(running).findByText("Paused")).toBeVisible();
    expect(within(table).queryByText(/^Rate limited/)).toBeNull();
    expect(api.calls("POST", prefix + "/members/runs/t1/stop")).toHaveLength(1);
    await userEvent.click(within(running).getByRole("button", { name: "Resume" }));
    expect(await within(running).findByRole("button", { name: "Pause" })).toBeVisible();
    expect(api.calls("POST", prefix + "/members/runs/t1/resume")).toHaveLength(1);
  });

  it("replaces queued mentions with the running thread and keeps other waits below work", async () => {
    const target = { kind: "chat", channel: "C01", thread: "T01" } as const;
    const work = run("chat", "rui", target);
    let running = false;
    const wait = {
      person_id: "rui",
      owner: "Mika Example",
      channel: "C01",
      thread: "T01",
      paused: false,
    };
    fakeApi({
      ...toolRoutes,
      ["GET " + prefix + "/team"]: json(200, {
        members: [{ person_id: "rui", name: "Rui", person_type: "agent", is_active: true }],
      }),
      ["GET " + prefix + "/scheduler/status"]: json(200, runtimeStatus()),
      ["GET " + prefix + "/diagnostics/traces/chat"]: json(200, { records: [] }),
      ["GET " + prefix + "/members/status"]: () =>
        json(200, {
          active_works: running ? [work] : [],
          thread_waits: running
            ? ["T02", "T03", "T04"].map((thread) => ({ ...wait, thread, paused: true }))
            : [wait],
          member_routines: [],
          rate_limits: {},
        }),
    });
    const { queryClient } = renderWithProviders(<MemberStatusPage />, {
      router: "memory",
      initialPath: "/workspaces/acme/members",
    });
    const row = (await screen.findByRole("rowheader", { name: "Rui" })).closest<HTMLElement>(
      ".list-row",
    )!;
    expect(row).toHaveTextContent("Chat thread C01 / T01");
    expect(within(row).getByText("Waiting for Mika Example to finish")).toBeVisible();
    expect(within(row).queryByRole("img", { name: "Running now" })).toBeNull();
    running = true;
    await queryClient.invalidateQueries({ queryKey: ["member-status"] });
    expect(await within(row).findByRole("link", { name: "Chat thread C01 / T01" })).toBeVisible();
    expect(row).not.toHaveTextContent("to finish");
    expect(row).toHaveTextContent(/T01.*T02.*Waiting for Mika Example to resume.*2 more/);
    expect(row).not.toHaveTextContent("T03");
  });

  it("shows an initial Claude request without the fallback link", async () => {
    renderMemberUsage(
      {
        usage: null,
        check: null,
        refreshing: true,
        machines: [{ machine: "runner-123", state: "ready", reason: "checking", usage: null }],
      },
      "claude",
    );
    await userEvent.click(screen.getByRole("button", { name: "Sample" }));
    expect(await screen.findAllByText(/Studio · Checking usage…/)).toHaveLength(2);
    expect(screen.queryByText(/claude.ai/)).toBeNull();
  });

  it("keeps the Claude machine visible while its selection needs saving again", async () => {
    renderMemberUsage(
      {
        usage: null,
        check: null,
        refreshing: false,
        machines: [{ machine: "hub-runner", state: "", reason: "outdated", usage: null }],
      },
      "claude",
    );
    await userEvent.click(screen.getByRole("button", { name: "Sample" }));
    expect(
      await screen.findAllByText(/Office · Stopped until you save the selection again/),
    ).toHaveLength(2);
    expect(screen.queryByText(/Usage reading is off/)).toBeNull();
  });

  it.each(["ja", "en"])("distinguishes disabled Claude usage in %s", async (language) => {
    await i18n.changeLanguage(language);
    try {
      renderMemberUsage(
        {
          usage: null,
          check: null,
          refreshing: false,
          machines: [],
        },
        "claude",
      );
      await userEvent.click(screen.getByRole("button", { name: "Sample" }));
      expect(
        await screen.findAllByText(language === "ja" ? /読み取りは無効/ : /Usage reading is off/),
      ).toHaveLength(1);
      expect(screen.queryByRole("meter")).toBeNull();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it.each([
    ["only one reading", null, [61]],
    ["same reset", "2027-01-03T05:00:00Z", [61, 61]],
    ["different resets", "2027-01-04T05:00:00Z", [17, 61]],
    ["unknown reset", "", [17, 61]],
  ] as const)("shows Claude usage per machine with %s", async (_, reset, expected) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-31T00:00:00Z"));
    const sample = (used_percent: number, checked_at: string, resets_at: string) => ({
      agent: "claude",
      checked_at,
      limit_reached: false,
      windows: [{ window: "week", label: "", window_minutes: 10080, used_percent, resets_at }],
    });
    const { queryClient } = renderMemberUsage(
      {
        check: null,
        refreshing: false,
        usage: null,
        machines: [
          {
            machine: "hub-runner",
            state: "ready",
            reason: reset === null || reset === "" ? "readFailed" : undefined,
            usage: reset === null ? null : sample(expected[0], "2026-12-30T16:00:00Z", reset),
          },
          {
            machine: "runner-123",
            state: "ready",
            usage: sample(61, "2026-12-30T17:00:00Z", "2027-01-03T05:00:00Z"),
          },
        ],
      },
      "claude",
    );
    await screen.findByText(/Studio · As of/);
    await userEvent.click(screen.getByRole("button", { name: "Sample" }));
    for (const row of screen.getAllByRole("row").slice(0, 2)) {
      expect(row).toHaveTextContent("Studio");
      expect(row).toHaveTextContent("Office");
      if (reset === "") expect(row).toHaveTextContent(/Office · As of .+ · Could not read usage/);
      if (reset === null) expect(row).toHaveTextContent(/Office · Could not read usage/);
      expect(row).not.toHaveTextContent(/runner-|claude.ai/);
      expect(
        within(row)
          .getAllByRole("meter")
          .map((m) => Number(m.getAttribute("aria-valuenow"))),
      ).toEqual(expected);
    }
    const week = screen.getAllByRole("meter", { name: "1w 61%" }).at(-1)!.closest("tr")!;
    expect(week).toHaveTextContent("50%");
    expect(week).toHaveTextContent("11 pt over pace");
    expect(week.querySelector("time")).toHaveAttribute("datetime", "2027-01-03T05:00:00Z");

    if (reset === "2027-01-04T05:00:00Z") {
      vi.setSystemTime(new Date("2027-01-03T05:00:00Z"));
      await queryClient.invalidateQueries({ queryKey: ["cli-agent-usage"] });
      await waitFor(() => expect(screen.queryAllByText(/Studio · As of/)).toHaveLength(0));
      expect(screen.getAllByRole("meter", { name: "1w 17%" })).toHaveLength(2);
      vi.setSystemTime(new Date("2027-01-04T06:00:00Z"));
      fakeApi({ [`GET ${prefix}/intelligences/cli-agents/claude/usage`]: json(503, {}) });
      await queryClient.invalidateQueries({ queryKey: ["cli-agent-usage"] });
      expect(await screen.findAllByText(/Could not read usage/)).toHaveLength(4);
      expect(screen.queryByRole("meter")).toBeNull();
    }
  });

  it("shows the highest usage in the row and every period in member details", async () => {
    const windows = [
      ["short", "", 300, 20],
      ["weekly", "", 10080, 70],
      ["model", "Fable", 10080, 100],
    ] as const;
    renderMemberUsage({
      check: null,
      refreshing: false,
      usage: {
        agent: "fixture",
        checked_at: old,
        limit_reached: true,
        windows: windows.map(([window, label, window_minutes, used_percent]) => ({
          window,
          label,
          window_minutes,
          used_percent,
          resets_at: "2026-12-08T12:00:00Z",
        })),
      },
    });
    const row = within(screen.getByRole("row"));
    expect(await row.findAllByRole("meter")).toHaveLength(1);
    expect(row.getByRole("meter", { name: "1w Fable 100%" })).toHaveAttribute("tabindex", "0");
    expect(row.queryByText(/^Rate limited/)).toBeNull();
    // Keyboard focus on the row's meter shows its details, as hovering does.
    await userEvent.tab();
    await userEvent.tab();
    expect(row.getByRole("meter")).toHaveFocus();
    expect(await screen.findByRole("tooltip")).toHaveTextContent(/^1w Fable · Used 100%/);
    await userEvent.click(row.getByRole("button", { name: "Sample" }));
    const details = within(screen.getAllByRole("row")[1]);
    expect(details.getAllByRole("meter").map((meter) => meter.getAttribute("aria-label"))).toEqual([
      "5h 20%",
      "1w 70%",
      "1w Fable 100%",
    ]);
    // One table line per period, its figures in their own columns.
    const usage = within(details.getByRole("table", { name: "Usage" }));
    expect(usage.getAllByRole("columnheader").map((cell) => cell.textContent)).toEqual([
      "Period",
      "Used",
      "Elapsed",
      "Pace",
      "Resets",
    ]);
    expect(usage.getAllByRole("rowheader").map((cell) => cell.textContent)).toEqual([
      "5h",
      "1w",
      "1w Fable",
    ]);
    expect(usage.getAllByRole("row")[3]).toHaveTextContent("100%");
    // The row keeps its single summary meter.
    expect(row.getAllByRole("meter")).toHaveLength(1);
    expect(screen.queryByText(/^Rate limited/)).toBeNull();
  });

  const resetUsage = {
    check: null,
    refreshing: false,
    usage: {
      agent: "codex",
      checked_at: old,
      limit_reached: false,
      windows: [],
      reset_credits: {
        available_count: 4,
        credits: [
          {
            id: "first",
            reset_type: "codex_rate_limits",
            title: "Plan credit",
            expires_at: "2026-12-02T13:00:00Z",
          },
          {
            id: "second",
            reset_type: "codex_rate_limits",
            title: null,
            expires_at: "2027-01-10T13:00:00Z",
          },
          {
            id: "third",
            reset_type: "unknown",
            title: null,
            expires_at: null,
          },
        ],
      },
    },
  } satisfies CliAgentUsageResponse;

  it("summarizes available resets in the row and shows the ordered details on expansion", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(old));
    renderMemberUsage(resetUsage);
    const row = within(screen.getByRole("row"));
    expect(await row.findByText("4 usage limit resets")).toBeVisible();
    expect(row.queryByText("Plan credit")).toBeNull();
    await userEvent.click(row.getByRole("button", { name: "Sample" }));

    const items = screen.getAllByRole("listitem");
    const [early, later, noExpiry] = items;
    expect(items).toHaveLength(3);
    expect(early).toHaveTextContent(/^Expires .+ · Plan credit$/);
    expect(early.querySelector("time")).toHaveAttribute("datetime", "2026-12-02T13:00:00Z");
    expect(later).toHaveTextContent(/^Expires .+ · Codex usage limit reset$/);
    expect(later.querySelector("time")).toHaveAttribute("datetime", "2027-01-10T13:00:00Z");
    expect(noExpiry).toHaveTextContent("No expiration · Usage limit reset");
    expect(screen.getByText("1 more")).toBeVisible();
    expect(row.getByText("4 usage limit resets")).toBeVisible();
    expect(early.className).toBe(later.className);
    expect(screen.queryByRole("button", { name: /reset|redeem/i })).toBeNull();
  });

  it("keeps the count visible when no individual reset details were returned", async () => {
    renderMemberUsage({
      ...resetUsage,
      usage: { ...resetUsage.usage, reset_credits: { available_count: 3, credits: [] } },
    });
    expect(await screen.findByText("3 usage limit resets")).toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "Sample" }));
    expect(screen.getByRole("heading", { name: "Usage limit resets" })).toBeVisible();
    expect(screen.getByText("3 more")).toBeVisible();
    expect(screen.queryByRole("listitem")).toBeNull();
  });

  it.each([
    ["a reading without reset data", { ...resetUsage.usage, reset_credits: null }, null],
    [
      "no available resets",
      { ...resetUsage.usage, reset_credits: { available_count: 0, credits: [] } },
      null,
    ],
    ["a non-Codex reading", { ...resetUsage.usage, agent: "claude" }, null],
    ["a missing reading", null, null],
    [
      "a failed refresh with a previous reading",
      resetUsage.usage,
      { status: "failed", checked_at: old, trace_id: "sample" },
    ],
  ] satisfies [string, CliAgentUsageResponse["usage"], CliAgentUsageResponse["check"]][])(
    "omits resets for %s",
    async (_label, usage, check) => {
      renderMemberUsage({ ...resetUsage, usage, check });
      await userEvent.click(screen.getByRole("button", { name: "Sample" }));
      expect(screen.queryByText(/usage limit reset/i)).toBeNull();
      expect(screen.queryByText("Plan credit")).toBeNull();
    },
  );

  it("reserves a line for overflow only when the tickets and open PRs exceed five lines", () => {
    const linked = card("1", "in_progress", { pull_requests: [pull(1, "Linked")] });
    const closed = card("2", "in_progress", { pull_requests: [pull(2, "Closed", "closed")] });
    const rest = ["3", "4", "5"].map((key) => card(key, "in_progress"));
    expect(visibleTickets([linked, closed, ...rest.slice(0, 2)])).toHaveLength(4);
    expect(visibleTickets([linked, closed, ...rest])).toEqual([linked, closed, rest[0]]);
  });

  it("matches authored work only through the same open PR URL", () => {
    const change = pull(7, "Show usage");
    const candidate = card("42", "in_progress", { pull_requests: [change] });
    const target = {
      kind: "pull_request",
      authored: true,
      url: change.url,
      label: null,
      title: null,
    } as const;
    const matches = (target: RuntimeActiveWork["target"], ticket = candidate) =>
      workTargetsTicket(run("own", "aiko", target), ticket);
    expect(matches(target)).toBe(true);
    expect(matches({ ...target, authored: false })).toBe(false);
    expect(matches({ ...target, url: target.url.replace("/demo/", "/other/") })).toBe(false);
    expect(matches(target, { ...candidate, pull_requests: [{ ...change, state: "closed" }] })).toBe(
      false,
    );
  });

  it("matches the member and full ticket identity, even when numbers repeat", () => {
    const active = card("42", "in_progress", { assignee: assignee("AIKO") });
    const unrelated = card("42", "in_progress", {
      assignee: assignee("aiko"),
      repository: "acme/other",
    });
    const done = card("43", "done", { assignee: assignee("aiko"), state: "closed" });
    const open = card("44", "ready", { assignee: assignee("aiko") });
    const work = run("t1", "aiko", {
      kind: "ticket",
      url: new URL(active.url).pathname,
      label: null,
      title: null,
    });
    expect(assignedTickets([active, unrelated, done, open], "aiko")).toEqual([active, unrelated]);
    expect(memberWork([work, run("t2", "yuki")], "aiko")).toEqual([work]);
    expect(workTargetsTicket(work, active)).toBe(true);
    expect(workTargetsTicket(work, unrelated)).toBe(false);
    expect(elapsedMinutes(old, Date.parse(old) - 1000)).toBe(0);
    expect(elapsedMinutes(old, Date.parse("2026-12-02T12:05:59Z"))).toBe(5);
  });
});
