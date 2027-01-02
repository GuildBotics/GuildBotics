import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { installChangeSource, TestChangeSource } from "../../test/changeSource";
import type { Notice } from "../api/types";
import { fakeApi, json, renderApp, SESSION } from "../test/fakeApi";

const page = (items: unknown[], next_cursor: string | null = null) =>
  json(200, { items, next_cursor });
const notice = (id: number, patch: Partial<Notice> = {}): Notice => ({
  id,
  hub: false,
  kind: "question",
  title: `Notice ${id}`,
  url: "",
  body: "",
  created_at: new Date(Date.UTC(2026, 9, 20, 0, id)).toISOString(),
  ...patch,
});

beforeEach(installChangeSource);
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

/** The notices of a server where the owner has seen those up to `seen`, two to a page. */
function serve(notices: Notice[], seen = 0) {
  const fake = fakeApi({
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": page([{ name: "acme", lanes: ["new"] }]),
    "GET /api/v1/workspaces/acme": json(200, { name: "acme", lanes: ["new"] }),
    "GET /api/v1/workspaces/acme/board/cards": page([]),
    "GET /api/v1/workspaces/acme/owner-pulls": json(200, { items: [] }),
    "GET /api/v1/admin/diagnostics": json(200, {}),
    "GET /api/v1/members": page([]),
    "GET /api/v1/repos": page([]),
    "GET /api/v1/workspaces/acme/notices": (req) => {
      const start = Number(new URLSearchParams(req.search).get("cursor"));
      const end = start + 2;
      return page(notices.slice(start, end), end < notices.length ? String(end) : null);
    },
    "GET /api/v1/workspaces/acme/notices/unseen": () =>
      json(200, {
        count: notices.filter((n) => n.id > seen).length,
        seen,
        hub_seen: seen,
      }),
    "PUT /api/v1/workspaces/acme/notices/seen": (req) => {
      seen = (req.body as { through: number }).through;
      return { status: 204 };
    },
  });
  return {
    marked: () =>
      fake
        .calls("PUT", "/api/v1/workspaces/acme/notices/seen")
        .map((call) => (call.body as { through: number }).through),
    arrive: (added: Notice) => {
      notices.unshift(added);
      act(() =>
        TestChangeSource.current!.change({ kind: "notice", path: added.hub ? "" : "acme" }),
      );
    },
  };
}

const titles = () =>
  within(screen.getByRole("table", { name: "Notifications" }))
    .getAllByText(/^Notice \d+$/)
    .map((title) => title.textContent);
const row = (title: string) => screen.findByRole("row", { name: new RegExp(title + "\\b") });
const entry = () =>
  within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", {
    name: /Notifications/,
  });
const open = async () => {
  renderApp("/workspaces/acme/notifications");
  await screen.findByRole("table", { name: "Notifications" });
  act(() => TestChangeSource.current!.open());
};

it("lists the newest first, and opens the whole text with its links under the row", async () => {
  const user = userEvent.setup();
  const run = "/workspaces/acme/diagnostics?tab=executions&trace_id=run-1";
  serve(
    [
      notice(3, {
        url: window.location.origin + run,
        body: "First line\nSee https://example.com/a, then retry.",
      }),
      notice(2, { hub: true }),
      notice(1, { url: `${window.location.origin}/workspaces/acme/repos/demo/tickets/7` }),
    ],
    3,
  );
  await open();
  expect(titles()).toEqual(["Notice 3", "Notice 2"]);
  await user.click(screen.getByRole("button", { name: "Load more notifications" }));
  await waitFor(() => expect(titles()).toEqual(["Notice 3", "Notice 2", "Notice 1"]));
  expect(screen.queryByRole("button", { name: "Load more notifications" })).toBeNull();

  const mark = screen.getByRole("button", { name: "Whole text of “Notice 3”" });
  await user.click(screen.getByText("Notice 3"));
  expect(mark).toHaveAttribute("aria-expanded", "true");
  expect(window.location.pathname).toBe("/workspaces/acme/notifications");
  expect(screen.getByRole("link", { name: window.location.origin + run })).toHaveAttribute(
    "href",
    run,
  );
  const link = screen.getByRole("link", { name: "https://example.com/a" });
  expect(link).toHaveAttribute("href", "https://example.com/a");
  expect(link.parentElement!.textContent).toBe(
    `Notice 3\n${window.location.origin}${run}\nFirst line\nSee https://example.com/a, then retry.`,
  );
  await user.click(screen.getByText("Notice 3", { selector: ".list-line" }));
  expect(mark).toHaveAttribute("aria-expanded", "false");
  expect(screen.queryByRole("link", { name: "https://example.com/a" })).toBeNull();
});

it("names the kind, and shortens the time by how long ago it was", async () => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(2027, 0, 2, 17, 0) });
  const user = userEvent.setup();
  const at = (...day: [number, number, number, number, number]) => ({
    created_at: new Date(...day).toISOString(),
  });
  serve([
    notice(6, { kind: "merge_ready", ...at(2027, 0, 2, 14, 32) }),
    notice(5, { kind: "hub_update", hub: true, ...at(2027, 0, 1, 23, 59) }),
    notice(4, { kind: "", ...at(2026, 11, 31, 9, 0) }),
    notice(3, at(2026, 0, 3, 9, 0)),
    notice(2, at(2026, 0, 2, 18, 0)),
    notice(1, at(2025, 0, 2, 9, 0)),
  ]);
  await open();
  for (const count of [4, 6]) {
    await user.click(screen.getByRole("button", { name: "Load more notifications" }));
    await waitFor(() => expect(titles()).toHaveLength(count));
  }
  const cells = (title: string) =>
    within(screen.getByRole("row", { name: new RegExp(title) }))
      .getAllByRole("cell")
      .map((cell) => cell.textContent);
  expect([6, 5, 4, 3, 2, 1].map((id) => cells(`Notice ${id}`).slice(1))).toEqual([
    ["Ready to merge", "Notice 6", "2:32 PM"],
    ["Hub update", "Notice 5", "yesterday"],
    ["", "Notice 4", "12/31"],
    ["Question", "Notice 3", "1/3"],
    ["Question", "Notice 2", "1 year ago"],
    ["Question", "Notice 1", "2 years ago"],
  ]);
  await user.click(screen.getByText("Notice 2"));
  expect(screen.getByText("1/2/2026, 6:00:00 PM")).toBeInTheDocument();
});

it("marks the entry on another screen, and keeps the dots of the rows until the screen is left", async () => {
  const user = userEvent.setup();
  const server = serve([notice(2), notice(1)], 1);
  renderApp("/workspaces/acme/task-flow");
  expect(
    await within(await screen.findByRole("navigation", { name: "Main" })).findByRole("img", {
      name: "1 unseen",
    }),
  ).toBeInTheDocument();
  act(() => TestChangeSource.current!.open());
  server.arrive(notice(3, { hub: true }));
  expect(await within(entry()).findByRole("img", { name: "2 unseen" })).toBeInTheDocument();
  expect(server.marked()).toEqual([]);

  await user.click(entry());
  for (const title of ["Notice 3", "Notice 2"])
    expect(within(await row(title)).getByRole("img", { name: "Unseen" })).toBeInTheDocument();
  await waitFor(() => expect(within(entry()).queryByRole("img")).toBeNull());
  expect(server.marked()).toEqual([3]);

  // One that arrives on the open screen is first, with a dot, and seen at once.
  server.arrive(notice(4));
  expect(within(await row("Notice 4")).getByRole("img", { name: "Unseen" })).toBeInTheDocument();
  expect(titles()[0]).toBe("Notice 4");
  await waitFor(() => expect(server.marked().at(-1)).toBe(4));
  expect(within(await row("Notice 3")).getByRole("img", { name: "Unseen" })).toBeInTheDocument();
  // So do the older ones loaded later: only what was seen on opening has none.
  await user.click(screen.getByRole("button", { name: "Load more notifications" }));
  expect(within(await row("Notice 2")).getByRole("img", { name: "Unseen" })).toBeInTheDocument();
  expect(within(await row("Notice 1")).queryByRole("img")).toBeNull();

  await waitFor(() => expect(within(entry()).queryByRole("img")).toBeNull());
  await user.click(screen.getByRole("link", { name: "Ticket management" }));
  await user.click(entry());
  expect(within(await row("Notice 4")).queryByRole("img")).toBeNull();
});

it("leaves what arrives behind another window unseen until the screen is in front", async () => {
  const server = serve([notice(1)], 1);
  await open();
  const visibility = vi.spyOn(document, "visibilityState", "get");
  const show = (state: DocumentVisibilityState) => {
    visibility.mockReturnValue(state);
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
  };
  show("hidden");
  server.arrive(notice(2));
  await row("Notice 2");
  expect(await within(entry()).findByRole("img", { name: "1 unseen" })).toBeInTheDocument();
  expect(server.marked()).toEqual([]);
  show("visible");
  await waitFor(() => expect(within(entry()).queryByRole("img")).toBeNull());
  expect(server.marked()).toEqual([2]);
  expect(within(await row("Notice 2")).getByRole("img", { name: "Unseen" })).toBeInTheDocument();
});

it("says that there are none", async () => {
  serve([]);
  await open();
  expect(screen.getByText("No notifications yet.")).toBeInTheDocument();
});
