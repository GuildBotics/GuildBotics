import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  getMemberStatus,
  getMemberPullRequests,
  getSchedulerStatus,
  getTeam,
  getTraceDetail,
  type CliAgentUsageResponse,
  type RuntimeActiveWork,
  type TraceRecord,
} from "../api/client";
import { useMemberCliAgentUsage } from "../cliAgent";
import { tickets, workspaces } from "../repository/api/endpoints";
import { card } from "../repository/__tests__/fixtures";
import { runtimeStatus, runtimeUnit } from "../test/factories";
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
import "../i18n";

vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  getMemberStatus: vi.fn(),
  getMemberPullRequests: vi.fn(),
  getSchedulerStatus: vi.fn(async () => runtimeStatus()),
  getTeam: vi.fn(),
  getTraceDetail: vi.fn(),
}));
vi.mock("../cliAgent", () => ({
  useMemberCliAgentLabel: () => "Codex",
  useMemberCliAgentLastTurn: () => ({ model: longModel, effort: "high" }),
  useMemberCliAgentUsage: vi.fn(() => null),
}));
vi.mock("../repository/api/endpoints", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../repository/api/endpoints")>();
  return {
    ...actual,
    workspaces: { ...actual.workspaces, cards: vi.fn() },
    tickets: { ...actual.tickets, pulls: vi.fn() },
  };
});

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

function renderMemberUsage(usage: CliAgentUsageResponse) {
  vi.mocked(useMemberCliAgentUsage).mockReturnValue(usage);
  renderWithProviders(
    <MemberCell
      member={{
        person_id: "sample",
        name: "Sample",
        person_type: "agent",
        roles: [],
        is_active: true,
      }}
      otherWork={[]}
    >
      {null}
    </MemberCell>,
  );
}

describe("member status", () => {
  it("shows the running service's PR quota and exposes a failed count in member details", async () => {
    vi.mocked(getSchedulerStatus).mockResolvedValueOnce(
      runtimeStatus({ scheduler: runtimeUnit("scheduler", { state: "running", running: true }) }),
    );
    vi.mocked(getMemberPullRequests).mockResolvedValueOnce({
      aiko: { count: 2, limit: 2, deferred: true },
      yuki: { count: 1, limit: 2, deferred: false },
      kenji: { error: "Code host unavailable" },
    });
    vi.mocked(getTeam).mockResolvedValueOnce({
      project: { name: "demo", language_code: "en", language_name: "English" },
      members: ["aiko", "yuki", "kenji"].map((id) => ({
        person_id: id,
        name: id,
        is_active: true,
        roles: [],
        person_type: "agent",
      })),
      default_person_id: "aiko",
    });
    vi.mocked(getMemberStatus).mockResolvedValueOnce({
      active_works: [],
      member_routines: [],
      rate_limits: {},
    });
    const user = userEvent.setup();
    renderWithProviders(<MemberStatusPage />);

    for (const [name, count, state] of [
      ["aiko", "2 / 2 open PRs", "New tickets paused"],
      ["yuki", "1 / 2 open PRs", "New tickets allowed"],
    ]) {
      const header = await screen.findByRole("rowheader", { name });
      const quota = within(header.closest('[role="row"]') as HTMLElement);
      expect(await quota.findByText(count)).toBeInTheDocument();
      expect(quota.getByText(state)).toBeInTheDocument();
    }
    const header = screen.getByRole("rowheader", { name: "kenji" });
    const row = within(header.closest('[role="row"]') as HTMLElement);
    expect(row.getByText("PR count unavailable")).toBeInTheDocument();
    await user.click(row.getByRole("button", { name: "kenji" }));
    expect(screen.getByText(/Code host unavailable/)).toBeInTheDocument();
  });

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
    const owned = card("44", "in_progress", {
      title: "Confirm layout",
      assignee: assignee("owner"),
    });
    const reviewed = card("45", "in_progress", {
      assignee: assignee("reviewer"),
      pull_requests: [pull(8, "Review the UI")],
    });
    const agents = ["aiko", "yuki", "reviewer", "chat", "manual", "mention", "human", "disabled"];
    vi.mocked(getTeam).mockResolvedValue({
      project: { name: "demo", language_code: "en", language_name: "English" },
      members: agents.map((id) => ({
        person_id: id,
        name: id,
        is_active: id !== "disabled",
        roles: [],
        person_type: id === "human" ? "human" : "agent",
      })),
      default_person_id: "aiko",
    });
    const { pathname } = new URL(active.url);
    vi.mocked(getMemberStatus).mockResolvedValue({
      active_works: [
        run("t1", "aiko", { kind: "ticket", url: pathname, label: "#42", title: active.title }),
        {
          ...run("t7", "aiko", {
            kind: "pull_request",
            authored: true,
            url: pull(7, "").url,
            label: "!7",
            title: "Working on usage",
          }),
          started_at: new Date(Date.now() - 300_000).toISOString(),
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
      member_routines: [{ person_id: "yuki", last_routine_at: old, next_routine_at: "" }],
      rate_limits: { aiko: { retry_after_at: "", retry_after_text: "shortly" } },
    });
    const traceOutput = "Full diff: " + "+ added line\n".repeat(200);
    vi.mocked(getTraceDetail).mockImplementation(async (id) => ({
      trace_id: id,
      summary: null,
      records: [
        {
          command: id === "t4" ? "workflows/example" : "repository/pr_inspect",
          presentation: { label_fallback: "", message: traceOutput },
        } as TraceRecord,
      ],
    }));
    vi.mocked(tickets.pulls).mockResolvedValue({
      items: [pull(9, "Related to the question")],
      complete: true,
    });
    vi.mocked(workspaces.cards).mockResolvedValue({
      items: [
        { ...active, interactive_ancestor: followup },
        followup,
        owned,
        reviewed,
        ...["46", "47", "48", "49"].map((key) =>
          card(key, "in_progress", { assignee: assignee("aiko") }),
        ),
      ],
      complete: true,
    });
    renderWithProviders(<MemberStatusPage workspace="acme" />, {
      router: "memory",
      initialPath: "/workspaces/acme/members",
    });
    const table = await screen.findByRole("table");
    expect(
      within(table)
        .getAllByRole("columnheader")
        .map((node) => node.textContent),
    ).toEqual(["Member", "Running now", "Other in-progress tickets", "Open PRs"]);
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
    expect(within(assigned).getByRole("link", { name: /#43 Investigate usage/ })).toBeVisible();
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
    expect(within(row(/^aiko/)).getByText(longModel, { exact: false })).toHaveAttribute(
      "data-truncate",
      "end",
    );
    expect(within(row(/^aiko/)).getByText("Rate limited shortly")).toHaveClass(
      "mantine-Badge-label",
    );
    const member = within(row(/^aiko/)).getByRole("button", { name: "aiko" });
    member.focus();
    await userEvent.keyboard("{Enter}");
    const details = document.getElementById(member.getAttribute("aria-controls")!)!;
    expect(within(details).getByText(longModel, { exact: false })).toBeVisible();
    expect(within(details).getByRole("link", { name: "!7 Working on usage" })).toBeVisible();
    expect(within(assigned).getByRole("link", { name: "2 more tickets" })).toHaveAttribute(
      "href",
      "/workspaces/acme/task-flow?assignee=aiko&lane=in_progress",
    );
    expect(within(assigned).queryByText("Title of 48")).toBeNull();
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
    expect(workspaces.cards).toHaveBeenCalledWith("acme", "open", "in_progress");
  });

  it("shows the highest usage in the row and every period in member details", async () => {
    const windows = [
      ["short", "", 300, 20],
      ["weekly", "", 10080, 70],
      ["model", "Fable", 10080, 100],
    ] as const;
    try {
      renderMemberUsage({
        agent: "fixture",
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
      expect(row.getAllByRole("meter")).toHaveLength(1);
      expect(row.getByRole("meter", { name: "1w Fable 100%" })).toHaveAttribute("tabindex", "0");
      expect(row.getByText(/^Rate limited/)).toHaveClass("mantine-Badge-label");
      await userEvent.click(row.getByRole("button", { name: "Sample" }));
      const details = within(screen.getAllByRole("row")[1]);
      expect(
        details.getAllByRole("meter").map((meter) => meter.getAttribute("aria-label")),
      ).toEqual(["5h 20%", "1w 70%", "1w Fable 100%"]);
    } finally {
      vi.mocked(useMemberCliAgentUsage).mockReturnValue(null);
    }
  });

  const resetUsage = {
    agent: "codex",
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
            description: "Granted with the plan",
            expires_at: "2026-12-02T13:00:00Z",
          },
          {
            id: "second",
            reset_type: "codex_rate_limits",
            title: null,
            description: null,
            expires_at: "2027-01-10T13:00:00Z",
          },
          {
            id: "third",
            reset_type: "unknown",
            title: null,
            description: null,
            expires_at: null,
          },
        ],
      },
    },
  } satisfies CliAgentUsageResponse;

  it("summarizes available resets in the row and shows the ordered details on expansion", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date(old));
    try {
      renderMemberUsage(resetUsage);
      const row = within(screen.getByRole("row"));
      expect(row.getByText("4 usage limit resets")).toBeVisible();
      expect(row.queryByText("Plan credit")).toBeNull();
      await userEvent.click(row.getByRole("button", { name: "Sample" }));

      const items = screen.getAllByRole("listitem");
      const [early, later, noExpiry] = items;
      expect(items).toHaveLength(3);
      expect(early).toHaveTextContent("Plan creditGranted with the planExpires");
      expect(early.querySelector("time")).toHaveAttribute("datetime", "2026-12-02T13:00:00Z");
      expect(later).toHaveTextContent("Codex usage limit resetExpires");
      expect(later.querySelector("time")).toHaveAttribute("datetime", "2027-01-10T13:00:00Z");
      expect(noExpiry).toHaveTextContent("Usage limit resetNo expiration");
      expect(screen.getByText("1 more")).toBeVisible();
      expect(early.className).toBe(later.className);
      expect(early.querySelector("time")?.parentElement?.className).toBe(
        later.querySelector("time")?.parentElement?.className,
      );
      expect(screen.queryByRole("button", { name: /reset|redeem/i })).toBeNull();
    } finally {
      vi.useRealTimers();
      vi.mocked(useMemberCliAgentUsage).mockReturnValue(null);
    }
  });

  it("keeps the count visible when no individual reset details were returned", async () => {
    try {
      renderMemberUsage({
        ...resetUsage,
        usage: { ...resetUsage.usage, reset_credits: { available_count: 3, credits: [] } },
      });
      expect(screen.getByText("3 usage limit resets")).toBeVisible();
      await userEvent.click(screen.getByRole("button", { name: "Sample" }));
      expect(screen.getByRole("heading", { name: "Usage limit resets" })).toBeVisible();
      expect(screen.getByText("3 more")).toBeVisible();
      expect(screen.queryByRole("listitem")).toBeNull();
    } finally {
      vi.mocked(useMemberCliAgentUsage).mockReturnValue(null);
    }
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
      try {
        renderMemberUsage({ ...resetUsage, agent: usage?.agent ?? "codex", usage, check });
        await userEvent.click(screen.getByRole("button", { name: "Sample" }));
        expect(screen.queryByText(/usage limit reset/i)).toBeNull();
        expect(screen.queryByText("Plan credit")).toBeNull();
      } finally {
        vi.mocked(useMemberCliAgentUsage).mockReturnValue(null);
      }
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
