import { screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { getMemberStatus, getTeam, getTraceDetail, type RuntimeActiveWork } from "../api/client";
import { session, tickets, workspaces } from "../repository/api/endpoints";
import { card } from "../repository/__tests__/fixtures";
import { renderWithProviders } from "../test/render";
import { MemberStatusPage } from "./MemberStatus";
import { assignedTickets, elapsedMinutes, memberWork, workTargetsTicket } from "./status";
import "../i18n";

vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  getMemberStatus: vi.fn(),
  getTeam: vi.fn(),
  getTraceDetail: vi.fn(),
}));
vi.mock("../cliAgent", () => ({
  useMemberCliAgentLabel: () => "Codex",
  useMemberCliAgentLastTurn: () => ({ model: "gpt-6.2", effort: "high" }),
  useMemberCliAgentUsage: () => null,
}));
vi.mock("../repository/api/endpoints", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../repository/api/endpoints")>();
  return {
    ...actual,
    workspaces: { ...actual.workspaces, cards: vi.fn() },
    session: { get: vi.fn() },
    tickets: { ...actual.tickets, pulls: vi.fn() },
  };
});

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

describe("member status", () => {
  it("shows running targets, linked open PRs, inherited interaction and owner assignments", async () => {
    const active = card("42", "in_progress", {
      title: "Add member status",
      assignee: assignee("aiko"),
      pull_requests: [pull(1, "Show active work"), pull(2, "Closed change", "closed")],
    });
    const followup = card("43", "in_progress", {
      title: "Investigate usage",
      assignee: assignee("aiko"),
      interactive_ancestor: active,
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
    const agents = ["aiko", "yuki", "reviewer", "chat", "manual", "mention", "human"];
    vi.mocked(getTeam).mockResolvedValue({
      project: { name: "demo", language_code: "en", language_name: "English" },
      members: agents.map((id) => ({
        person_id: id,
        name: id,
        is_active: true,
        roles: [],
        person_type: id === "human" ? "human" : "agent",
      })),
      default_person_id: "aiko",
    });
    const { pathname } = new URL(active.url);
    vi.mocked(getMemberStatus).mockResolvedValue({
      active_works: [
        run("t1", "aiko", { kind: "ticket", url: pathname, label: "#42", title: active.title }),
        run("t7", "aiko", {
          kind: "pull_request",
          authored: true,
          url: pull(7, "").url,
          label: "!7",
          title: "Working on usage",
        }),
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
      ],
      member_routines: [{ person_id: "yuki", last_routine_at: old, next_routine_at: "" }],
      rate_limits: { aiko: { retry_after_at: "", retry_after_text: "shortly" } },
    });
    vi.mocked(getTraceDetail).mockRejectedValue(new Error("Trace not yet recorded"));
    vi.mocked(tickets.pulls).mockResolvedValue({
      items: [pull(9, "Related to the question")],
      complete: true,
    });
    vi.mocked(workspaces.cards).mockResolvedValue({
      items: [active, followup, owned, reviewed],
      complete: true,
    });
    vi.mocked(session.get).mockResolvedValue({
      me: { name: "owner", kind: "owner", display_name: "Owner", accounts: [], reviewers: [] },
      csrf: "",
    });

    renderWithProviders(<MemberStatusPage workspace="acme" />, {
      router: "memory",
      initialPath: "/workspaces/acme/members",
    });
    expect(document.title).toBe("Member status");
    const table = await screen.findByRole("table");
    expect(
      within(table)
        .getAllByRole("columnheader")
        .map((node) => node.textContent),
    ).toEqual(["Member", "Running now", "In-progress tickets"]);
    const columns = (name: string | RegExp) =>
      within(within(table).getByRole("rowheader", { name }).closest("tr")!).getAllByRole("cell");
    expect(within(table).getByRole("rowheader", { name: /^aiko/ })).toHaveTextContent(
      "Rate limited shortly",
    );
    const [running, assigned] = columns(/^aiko/);
    for (const cell of [running, assigned]) {
      expect(within(cell).getAllByRole("img", { name: "Running now" })).toHaveLength(2);
      expect(within(cell).getByRole("link", { name: "#43 Investigate usage" })).toBeVisible();
      expect(within(cell).getByRole("link", { name: "!7 Working on usage" })).toBeVisible();
      expect(within(cell).getByRole("link", { name: "#42 Add member status" })).toBeVisible();
      expect(within(cell).getByRole("link", { name: "!1 Show active work" })).toBeVisible();
      expect(within(cell).queryByText("Closed change")).toBeNull();
    }
    const diagnostics = within(running).getAllByRole("link", { name: /2 min/ });
    expect(diagnostics.map((link) => link.getAttribute("href"))).toEqual(
      expect.arrayContaining([
        "/workspaces/acme/diagnostics?tab=executions&trace_id=t1",
        "/workspaces/acme/diagnostics?tab=executions&trace_id=t7",
      ]),
    );
    expect(within(assigned).getByText("Interactive")).toBeVisible();
    expect(columns(/^yuki/)[0]).toHaveTextContent("Idle · Last patrol");
    expect(within(running).queryByText("Another open PR")).toBeNull();
    const [reviewing, reviewerTickets] = columns(/^reviewer/);
    expect(reviewing).toHaveTextContent("!8 Review the UI");
    expect(reviewing).not.toHaveTextContent("#45");
    expect(within(reviewerTickets).queryByRole("img", { name: "Running now" })).toBeNull();
    expect(columns(/^chat/)[0]).toHaveTextContent("Chat thread C01 / T01");
    expect(columns(/^manual/)[0]).toHaveTextContent("workflows/example");
    expect(
      await within(columns(/^mention/)[0]).findByText("!9 Related to the question"),
    ).toBeVisible();
    const [humanRunning, humanTickets] = columns(/^human/);
    expect(humanRunning).toBeEmptyDOMElement();
    expect(humanTickets).toHaveTextContent("#44 Confirm layout");
    expect(workspaces.cards).toHaveBeenCalledWith("acme", "open", "in_progress");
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
