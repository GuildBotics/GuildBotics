import { unavailable } from "./retry";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { ticketRef, type Card, type TicketRef } from "../api/types";
import { apiError, fakeApi, json, type Recorded, renderApp, SESSION } from "../test/fakeApi";
import { fill } from "../../test/fill";
import { choose, pickFromMenu } from "../test/mantine";
import { narrowScreen } from "../test/media";
import { applyChange } from "../query/events";
import { card } from "./fixtures";

const WORKSPACE = { name: "acme", lanes: ["new", "ready", "in_progress", "done"] };

const MEMBERS = {
  items: [
    { name: "owner", display_name: "Owner", kind: "owner", accounts: [], reviewers: [] },
    { name: "aiko", display_name: "Aiko", kind: "agent", accounts: [], reviewers: [] },
  ],
  next_cursor: null,
};

const url = (key: string) => `${window.location.origin}/workspaces/acme/repos/demo/tickets/${key}`;
const ref = (key: string, state: TicketRef["state"] = "open"): TicketRef => ({
  url: url(key),
  repository: "acme/demo",
  key,
  title: `Title of ${key}`,
  state,
});

/**
 * #1 is the parent of #2 and #3, #2 waits for #4, #5 has no relation.
 * Collapsed, #1 stands for #2: the line from #4 is dotted.
 */
const CARDS: Card[] = [
  card("1", "new", { children: [ref("2"), ref("3")] }),
  card("4", "new", { blocks: [ref("2")] }),
  card("2", "ready", { parent: ref("1"), blocked_by: [ref("4")] }),
  card("3", "ready", { parent: ref("1") }),
  card("5", "done"),
];

const SEEN = "/api/v1/workspaces/acme/board/seen";

type Routes = Parameters<typeof fakeApi>[0];

function routes(
  cards: { open: Card[]; all?: Card[] } = { open: CARDS },
  extra: Routes = {},
): Routes {
  const seen = new Set<string>();
  return {
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": json(200, { items: [WORKSPACE], next_cursor: null }),
    "GET /api/v1/workspaces/acme": json(200, WORKSPACE),
    "GET /api/v1/members": json(200, MEMBERS),
    "GET /api/v1/admin/diagnostics": json(200, {}),
    "GET /api/v1/repos": json(200, { items: [], next_cursor: null }),
    "GET /api/v1/workspaces/acme/board/cards": (req) =>
      json(200, {
        items: (req.search.includes("state=all") ? (cards.all ?? cards.open) : cards.open).map(
          (c) => (seen.has(ticketRef(c)) ? { ...c, seen: true } : c),
        ),
        next_cursor: null,
      }),
    [`PUT ${SEEN}`]: (req) => {
      for (const ref of (req.body as { tickets: string[] }).tickets) seen.add(ref);
      return json(204, null);
    },
    ...extra,
  };
}

const freshPanel = () => screen.getByRole("complementary", { name: /^New tickets/ });
const freshRow = (key: string) =>
  within(freshPanel())
    .getByRole("link", { name: new RegExp("Title of " + key) })
    .closest("li")!;
const toggleFresh = async (user: ReturnType<typeof userEvent.setup>) =>
  user.click(await screen.findByRole("button", { name: /^New \d/ }));

const article = (key: string) =>
  screen.getByRole("article", { name: new RegExp(`^acme/demo#${key} `) });
const anchor = (key: string) => article(key).closest("[data-ticket]") as HTMLElement;
/** What is dragged: the card's own box (an open parent's frame holds its children too). */
const draggable = (key: string) => article(key).closest(".rel-card") as HTMLElement;
/** A line behind the cards (with its "×" when solid), and its copy in front of them. */
const edge = (from: string, to: string) =>
  document.querySelector<SVGGElement>(
    `.rel-lines g[data-from="acme/demo#${from}"][data-to="acme/demo#${to}"]`,
  );
const inFront = (from: string, to: string) =>
  document.querySelector(`.rel-front g[data-from="acme/demo#${from}"][data-to="acme/demo#${to}"]`);
const dataTransfer = () => ({ setData: () => {}, getData: () => "", effectAllowed: "" });

async function shown() {
  renderApp("/workspaces/acme/task-flow");
  return screen.findByRole("article", { name: /^acme\/demo#1 / });
}

/** Waits until the figure can be changed again: everything an edit writes was sent. */
const settled = (key: string) =>
  waitFor(() =>
    expect(within(article(key)).getByRole("button", { name: /^Progress of/ })).toBeEnabled(),
  );

/** Opens #1, showing #2 and #3 in its frame. */
async function openParent(user: ReturnType<typeof userEvent.setup>) {
  await user.click(within(article("1")).getByRole("button", { expanded: false }));
  await screen.findByRole("article", { name: /^acme\/demo#2 / });
}

describe("relations", () => {
  it("is reached from the sidebar and lays out parents, their collapsed dependencies, and tickets without relations", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(routes());
    renderApp("/workspaces/acme/service");
    await user.click(await screen.findByRole("link", { name: "Ticket management" }));
    await screen.findByRole("article", { name: /^acme\/demo#1 / });
    expect(window.location.pathname).toBe("/workspaces/acme/task-flow");
    expect(screen.getByRole("link", { name: "Ticket management" })).toHaveAttribute(
      "aria-current",
      "page",
    );

    // #2 and #3 are inside the collapsed #1; #4's dependency of #2 is drawn to #1, dotted.
    expect(screen.queryByRole("article", { name: /^acme\/demo#2 / })).not.toBeInTheDocument();
    expect(edge("4", "1")).toHaveClass("dashed");
    // A dotted line has no "×": which child's dependency it is, is not one.
    expect(
      within(edge("4", "1") as unknown as HTMLElement).queryByRole("button"),
    ).not.toBeInTheDocument();
    expect(
      fake
        .calls("GET", "/api/v1/workspaces/acme/board/cards")
        .every((r) => r.search.includes("state=open") && r.search.includes("comments=none")),
    ).toBe(true);

    // #5 has no relation but is not new: a card of its own in the figure. #1 and #4 are related, so not among the new tickets.
    expect(article("5")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "New 0" })).toBeInTheDocument();
  });

  it("opens a ticket in a drawer over the figure, at the figure's URL", async () => {
    fakeApi(
      routes(undefined, {
        "GET /api/v1/repos/acme/demo": json(200, {
          path: "acme/demo",
          default_branch: "main",
          clone_url: "",
          url: "",
          protected_branches: [],
          labels: [],
          upstream: null,
          revision: 1,
        }),
        "GET /api/v1/repos/acme/demo/tickets/5": json(200, CARDS[4]),
        "GET /api/v1/repos/acme/demo/tickets/5/comments": json(200, {
          items: [],
          next_cursor: null,
        }),
        "GET /api/v1/repos/acme/demo/tickets/5/pulls": json(200, { items: [], next_cursor: null }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/task-flow");
    await user.click(await screen.findByRole("link", { name: "Title of 5" }));
    const drawer = await screen.findByRole("dialog", { name: "Ticket" });
    expect(await within(drawer).findByRole("heading", { level: 2 })).toHaveTextContent(
      "#5 Title of 5",
    );
    expect(window.location.pathname).toBe("/workspaces/acme/task-flow");
  });

  it("opens a parent into a frame with a toggle that says so, and remembers it", async () => {
    const user = userEvent.setup();
    fakeApi(routes());
    await shown();
    const toggle = within(article("1")).getByRole("button", { name: /^Open child tickets/ });
    // An icon-only action: borderless, unlike the card's text controls.
    expect(toggle).toHaveClass("mantine-ActionIcon-root");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    // First in the card, before the key. A parent does not count its children on the card.
    expect(toggle.parentElement?.firstElementChild).toBe(toggle);
    expect(toggle.nextElementSibling).toHaveTextContent(/^demo#1$/);
    expect(within(article("1")).queryByText(/Children/)).not.toBeInTheDocument();
    // A parent has the colour of its header; a ticket without children does not.
    expect(article("1")).toHaveClass("parent");
    expect(article("4")).not.toHaveClass("parent");
    await user.hover(toggle);
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Open child tickets");

    await user.click(toggle);
    expect(await screen.findByRole("article", { name: /^acme\/demo#2 / })).toBeInTheDocument();
    // The same button, still focused: opening does not rebuild the card.
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(toggle).toHaveAccessibleName("Close child tickets · acme/demo#1");
    expect(toggle).toHaveFocus();
    expect(article("1")).toHaveClass("parent");
    // The frame is #1's anchor; the line from #4 now reaches #2 itself, solid.
    expect(anchor("1")).toHaveClass("rel-frame");
    expect(anchor("2").parentElement?.closest("[data-ticket]")).toBe(anchor("1"));
    expect(edge("4", "2")).not.toHaveClass("dashed");
    expect(
      within(edge("4", "2") as unknown as HTMLElement).getByRole("button"),
    ).toBeInTheDocument();
    expect(edge("4", "1")).toBeNull();
    expect(JSON.parse(window.localStorage.getItem("branvil.relations.open.acme") ?? "[]")).toEqual([
      "acme/demo#1",
    ]);
  });

  it("copies a ticket's URL from its menu", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    fakeApi(routes());
    await shown();
    await user.click(within(article("4")).getByRole("button", { name: "Actions of acme/demo#4" }));
    const menu = await screen.findByRole("menu");
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((i) => i.textContent),
    ).toEqual([
      "Add parent ticket",
      "Add child ticket",
      "Add next ticket",
      "Interactive",
      "Copy URL",
    ]);
    const write = vi.spyOn(navigator.clipboard, "writeText");
    // Freeze the clock while checking the exact delay from a successful copy.
    vi.setTimerTickMode("manual");
    await act(async () => {
      fireEvent.click(within(menu).getByRole("menuitem", { name: "Copy URL" }));
    });
    expect(write).toHaveBeenCalledWith(url("4"));
    expect(within(menu).getByRole("menuitem", { name: "Copied" })).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(1_499));
    expect(screen.getByRole("menu")).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  });

  it("makes a dropped card a child with the relation alone: the server makes new tickets ready", async () => {
    const fake = fakeApi(
      routes(undefined, {
        "PATCH /api/v1/repos/acme/demo/tickets/4": json(200, CARDS[1]),
      }),
    );
    await shown();
    fireEvent.dragStart(draggable("4"), { dataTransfer: dataTransfer() });
    fireEvent.dragOver(article("1"));
    expect(anchor("1")).toHaveClass("drop-target");
    fireEvent.drop(article("1"));

    const writes = () =>
      fake.requests
        .filter((r) => r.method !== "GET")
        .map((r) => [r.method, r.path.replace("/api/v1/repos/acme/demo/tickets/", ""), r.body]);
    await waitFor(() => expect(writes()).toHaveLength(1));
    await settled("4");
    expect(writes()).toEqual([["PATCH", "4", { parent: url("1") }]]);
  });

  it("moves a child to the same parent number in a different repository", async () => {
    const path = "/api/v1/repos/acme/demo/tickets/2";
    const web = card("1", "ready", { repository: "acme/web" });
    const fake = fakeApi(
      routes({ open: [...CARDS, web] }, { [`PATCH ${path}`]: json(200, CARDS[2]) }),
    );
    await shown();
    await openParent(userEvent.setup());
    fireEvent.dragStart(draggable("2"), { dataTransfer: dataTransfer() });
    fireEvent.drop(screen.getByRole("article", { name: "acme/web#1 Title of 1" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", path).map((r) => r.body)).toEqual([
        { parent: `${window.location.origin}/workspaces/acme/repos/web/tickets/1` },
      ]),
    );
  });

  it("leaves the parent unchanged on self, the current parent or empty space without a parent", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(routes());
    await shown();
    await openParent(user);
    fireEvent.dragStart(draggable("2"), { dataTransfer: dataTransfer() });
    fireEvent.dragOver(anchor("1"));
    expect(anchor("1")).not.toHaveClass("drop-target");
    fireEvent.drop(anchor("1"));
    fireEvent.dragStart(draggable("2"), { dataTransfer: dataTransfer() });
    fireEvent.drop(article("2"));
    fireEvent.dragStart(draggable("5"), { dataTransfer: dataTransfer() });
    await act(async () => {
      fireEvent.drop(document.querySelector(".relations-canvas") as HTMLElement);
    });
    expect(fake.requests.some((r) => r.method === "PATCH")).toBe(false);
  });

  it("makes a related new ticket dropped on the background ready: only one without relations is new", async () => {
    const fake = fakeApi(
      routes(undefined, { "PUT /api/v1/repos/acme/demo/tickets/4/board": json(200, CARDS[1]) }),
    );
    await shown();
    fireEvent.dragStart(draggable("4"), { dataTransfer: dataTransfer() });
    fireEvent.drop(document.querySelector(".relations-canvas") as HTMLElement);
    await waitFor(() =>
      expect(
        fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/4/board").map((r) => r.body),
      ).toEqual([{ lane: "ready" }]),
    );
  });

  it("shows a successful move in the figure alone, with no notice or Undo by the card", async () => {
    const open = [card("4", "ready"), card("5", "ready")];
    let moved = false;
    const fake = fakeApi(
      routes(
        { open },
        {
          "GET /api/v1/workspaces/acme/board/cards": () =>
            json(200, {
              items: moved ? [open[1], { ...open[0], lane: "in_progress" }] : open,
              next_cursor: null,
            }),
          "PUT /api/v1/repos/acme/demo/tickets/4/board": (request) => {
            moved = (request.body as { lane: string }).lane === "in_progress";
            return json(200, { ...open[0], lane: moved ? "in_progress" : "ready" });
          },
        },
      ),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/task-flow");
    await screen.findByRole("article", { name: /^acme\/demo#4 / });
    const lane = () => within(article("4")).getByRole("button", { name: /^Progress of/ });
    expect(lane()).not.toHaveClass("in-progress");
    await user.click(lane());
    await user.click(screen.getByRole("menuitem", { name: "In progress" }));
    // Settled: the figure shows the new lane, and its controls are usable again.
    await waitFor(() =>
      expect(
        within(article("4")).getByRole("button", {
          name: /^Progress of acme\/demo#4: In progress/,
        }),
      ).toBeEnabled(),
    );
    expect(lane()).toHaveClass("in-progress");
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/4/board").map((r) => r.body)).toEqual(
      [{ lane: "in_progress" }],
    );
    expect(within(anchor("4")).queryByRole("status")).not.toBeInTheDocument();
    expect(document.querySelector(".rel-feedback")).toBeNull();
    expect(screen.queryByText(/moved to/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Undo" })).not.toBeInTheDocument();
  });

  it("moves a closed not-planned ticket out of Done with the board's write alone", async () => {
    const original = card("1", "done", {
      state: "closed",
      state_reason: "not_planned",
      children: [ref("2")],
    });
    const child = card("2", "ready", { parent: ref("1", "closed") });
    const fake = fakeApi(
      routes(
        { open: [child], all: [original, child] },
        {
          "PUT /api/v1/repos/acme/demo/tickets/1/board": json(200, {
            ...original,
            lane: "ready",
            state: "open",
            state_reason: null,
          }),
        },
      ),
    );
    const user = userEvent.setup();
    await shown();
    await user.click(within(article("1")).getByRole("button", { name: /^Progress of/ }));
    await user.click(screen.getByRole("menuitem", { name: "Ready" }));
    await waitFor(() =>
      expect(
        fake.requests
          .filter(({ method }) => method === "PUT" || method === "PATCH")
          .map(({ method, body }) => [method, body]),
      ).toEqual([["PUT", { lane: "ready" }]]),
    );
  });

  it("offers New in the progress menu only for a ticket without relations, and says why the move is refused", async () => {
    const user = userEvent.setup();
    fakeApi(
      routes(
        { open: [card("1", "ready", { children: [ref("2")] }), card("5", "ready")] },
        {
          "PUT /api/v1/repos/acme/demo/tickets/5/board": apiError(409, "ticket_related", "related"),
        },
      ),
    );
    await shown();
    const offered = async (key: string) => {
      await user.click(within(article(key)).getByRole("button", { name: /^Progress of/ }));
      return (await screen.findAllByRole("menuitem")).map((item) => item.textContent);
    };
    expect(await offered("1")).toEqual(["Ready", "In progress", "Done"]);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
    expect(await offered("5")).toEqual(["New", "Ready", "In progress", "Done"]);
    // #5 was related meanwhile.
    await user.click(screen.getByRole("menuitem", { name: "New" }));
    expect(await within(anchor("5")).findByRole("alert")).toHaveTextContent(
      "It can be moved to New once it has no parent, children or dependencies.",
    );
  });

  it("colours a parent as one while none of its children is shown, with nothing to open", async () => {
    // #7's only child #6 is closed and closed tickets are not shown.
    fakeApi(
      routes({
        open: [card("7", "ready", { children: [ref("6", "closed")] }), card("5", "ready")],
      }),
    );
    renderApp("/workspaces/acme/task-flow");
    await screen.findByText("Title of 7");
    expect(article("7")).toHaveClass("parent");
    expect(
      within(article("7")).queryByRole("button", { name: /^Open child tickets/ }),
    ).not.toBeInTheDocument();
    expect(article("5")).not.toHaveClass("parent");
  });

  it("counts relations to tickets it does not show: such a ticket is not in the new tickets panel, nor can it be dropped there", async () => {
    const user = userEvent.setup();
    // #8 (new) waits for the closed #9 and #7 (ready) has the closed child #6, neither shown; #5 has no relation.
    const open = [
      card("7", "ready", { children: [ref("6", "closed")] }),
      card("8", "new", { blocked_by: [ref("9", "closed")] }),
      card("5", "new"),
    ];
    fakeApi(routes({ open }));
    renderApp("/workspaces/acme/task-flow");
    await screen.findByRole("button", { name: "New 1" });
    await toggleFresh(user);
    const frame = freshPanel();
    expect(freshRow("5")).toBeInTheDocument();
    expect(frame).not.toContainElement(article("8"));
    fireEvent.dragStart(draggable("7"), { dataTransfer: dataTransfer() });
    fireEvent.dragOver(frame);
    expect(frame).not.toHaveClass("drop-target");
  });

  it("takes a child out of its parent when it is dropped on the background", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(
      routes(undefined, { "PATCH /api/v1/repos/acme/demo/tickets/2": json(200, CARDS[2]) }),
    );
    await shown();
    await openParent(user);
    fireEvent.dragStart(draggable("2"), { dataTransfer: dataTransfer() });
    const background = document.querySelector(".relations-canvas") as HTMLElement;
    fireEvent.dragOver(background);
    expect(background).toHaveClass("drop-target");
    fireEvent.drop(background);
    await waitFor(() =>
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/2")[0]?.body).toEqual({
        parent: null,
      }),
    );
  });

  it("draws a dependency from a card's handle: the card it is dropped on waits for it, with that write alone", async () => {
    const fake = fakeApi(
      routes(undefined, {
        "PATCH /api/v1/repos/acme/demo/tickets/1": json(200, CARDS[0]),
      }),
    );
    await shown();
    fireEvent.pointerDown(
      within(article("4")).getByTitle("Drag to another card: it waits for acme/demo#4"),
      { button: 0 },
    );
    fireEvent.pointerMove(article("1"));
    expect(await screen.findByText("acme/demo#1 waits for acme/demo#4")).toBeInTheDocument();
    fireEvent.pointerUp(article("1"));

    const writes = () => fake.requests.filter((r) => r.method !== "GET");
    await waitFor(() => expect(writes()).toHaveLength(1));
    await settled("1");
    expect(writes().map((r) => [r.method, r.path, r.body])).toEqual([
      ["PATCH", "/api/v1/repos/acme/demo/tickets/1", { add_blocked_by: [url("4")] }],
    ]);
    expect(screen.queryByText("acme/demo#1 waits for acme/demo#4")).not.toBeInTheDocument();
  });

  it("makes an open parent's card the header of its frame, where its lines start", async () => {
    const user = userEvent.setup();
    // #1 has the child #2 and blocks #9.
    fakeApi(
      routes({
        open: [
          card("1", "new", { children: [ref("2")], blocks: [ref("9")] }),
          card("2", "new", { parent: ref("1") }),
          card("9", "ready", { blocked_by: [ref("1")] }),
        ],
      }),
    );
    // jsdom lays nothing out: the frame is 600×400, its header 600×80 at its top, #9 to the right.
    const box = (left: number, top: number, width: number, height: number) =>
      DOMRect.fromRect({ x: left, y: top, width, height });
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      const ref = this.closest("[data-ticket]")?.getAttribute("data-ticket");
      if (ref === "acme/demo#1")
        return this.matches(".rel-frame") ? box(0, 0, 600, 400) : box(0, 0, 600, 80);
      if (ref === "acme/demo#9") return box(700, 100, 260, 80);
      return box(0, 0, 0, 0);
    });
    await shown();
    await openParent(user);
    expect(article("1").closest(".rel-card")?.parentElement).toBe(anchor("1"));
    expect(anchor("1").firstElementChild).toBe(article("1").closest(".rel-card"));
    // From the header's right edge, at its middle; not from the middle of the frame.
    await waitFor(() =>
      expect(edge("1", "9")?.querySelector("path")?.getAttribute("d")).toMatch(/^M 600 40 /),
    );
  });

  it("pushes a ticket down level with the topmost ticket it waits for, never up", async () => {
    // #9 waits for #1 and #2; #8 waits for #1 and stands below it already.
    fakeApi(
      routes({
        open: [
          card("1", "ready", { blocks: [ref("9"), ref("8")] }),
          card("2", "ready", { blocks: [ref("9")] }),
          card("9", "ready", { blocked_by: [ref("1"), ref("2")] }),
          card("8", "ready", { blocked_by: [ref("1")] }),
        ],
      }),
    );
    // jsdom lays nothing out: each card where its column puts it, moved down by its margin.
    const natural: Record<string, [number, number, number]> = {
      "acme/demo#1": [0, 300, 80],
      "acme/demo#2": [0, 400, 80],
      "acme/demo#9": [400, 0, 120],
      "acme/demo#8": [400, 600, 80],
    };
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      const el = this.closest<HTMLElement>("[data-ticket]");
      const [left, top, height] = natural[el?.dataset["ticket"] ?? ""] ?? [0, 0, 0];
      return DOMRect.fromRect({
        x: left,
        y: top + (parseFloat(el?.style.marginTop ?? "") || 0),
        width: 260,
        height,
      });
    });
    await shown();
    // #9's middle meets #1's (340), not #2's: 340 - 60 = 280.
    await waitFor(() => expect(anchor("9").style.marginTop).toBe("280px"));
    expect(edge("1", "9")?.querySelector("path")?.getAttribute("d")).toMatch(
      /^M 260 340 .* 400 340$/,
    );
    expect(anchor("8").style.marginTop).toBe("");
  });

  it("offers no line onto the card's own frame or a card inside it", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(routes());
    await shown();
    await openParent(user);
    fireEvent.pointerDown(
      within(article("1")).getByTitle("Drag to another card: it waits for acme/demo#1"),
      { button: 0 },
    );
    fireEvent.pointerMove(article("3"));
    expect(screen.queryByText(/waits for acme\/demo#1$/)).not.toBeInTheDocument();
    fireEvent.pointerUp(article("3"));
    fireEvent.pointerDown(
      within(article("2")).getByTitle("Drag to another card: it waits for acme/demo#2"),
      { button: 0 },
    );
    fireEvent.pointerUp(anchor("1"));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(fake.requests.some((r) => r.method === "PATCH")).toBe(false);
  });

  it("does not add the same dependency twice", async () => {
    const fake = fakeApi(routes());
    await shown();
    await openParent(userEvent.setup());
    fireEvent.pointerDown(
      within(article("4")).getByTitle("Drag to another card: it waits for acme/demo#4"),
      { button: 0 },
    );
    fireEvent.pointerMove(article("2"));
    expect(screen.queryByText("acme/demo#2 waits for acme/demo#4")).not.toBeInTheDocument();
    await act(async () => {
      fireEvent.pointerUp(article("2"));
    });
    expect(fake.requests.some((r) => r.method === "PATCH")).toBe(false);
  });

  it("draws the lines behind the cards and a hovered or focused one again in front of them", async () => {
    const user = userEvent.setup();
    fakeApi(routes());
    await shown();
    await openParent(user);
    expect(inFront("4", "2")).not.toHaveClass("front");
    await user.hover(edge("4", "2") as SVGGElement);
    expect(inFront("4", "2")).toHaveClass("front");
    await user.unhover(edge("4", "2") as SVGGElement);
    expect(inFront("4", "2")).not.toHaveClass("front");
    // The keyboard reaches a line through its "×".
    within(edge("4", "2") as unknown as HTMLElement)
      .getByRole("button")
      .focus();
    await waitFor(() => expect(inFront("4", "2")).toHaveClass("front"));
  });

  it("removes a dependency with the line's ×", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(
      routes(undefined, { "PATCH /api/v1/repos/acme/demo/tickets/2": json(200, CARDS[2]) }),
    );
    await shown();
    await openParent(user);
    await user.click(
      screen.getByRole("button", {
        name: "Remove the dependency: acme/demo#2 waits for acme/demo#4",
      }),
    );
    await waitFor(() =>
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/2").map((r) => r.body)).toEqual([
        { remove_blocked_by: [url("4")] },
      ]),
    );
  });

  it("shows the service's refusal as the ticket page does and leaves the figure as it was", async () => {
    const fake = fakeApi(
      routes(undefined, {
        "PATCH /api/v1/repos/acme/demo/tickets/1": apiError(
          400,
          "invalid",
          "Tickets would wait on each other forever.",
        ),
      }),
    );
    await shown();
    fireEvent.dragStart(draggable("1"), { dataTransfer: dataTransfer() });
    fireEvent.drop(article("4"));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Tickets would wait on each other forever.",
    );
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/1")).toHaveLength(1);
    expect(edge("4", "1")).toHaveClass("dashed");
  });

  it("changes a card's lane and assignee in place, with the board's refusal", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(
      routes(undefined, {
        "PUT /api/v1/repos/acme/demo/tickets/4/board": [
          apiError(409, "blocked", "blocked"),
          json(200, CARDS[1]),
        ],
        "PUT /api/v1/repos/acme/demo/tickets/4/assignee": json(200, CARDS[1]),
      }),
    );
    await shown();
    const lane = within(article("4")).getByRole("button", {
      name: "Progress of acme/demo#4: New — click to change",
    });
    expect(lane).toHaveClass("card-control");
    await pickFromMenu(
      user,
      lane.getAttribute("aria-label") as string,
      "In progress",
      article("4"),
    );
    // The refusal stands by the card that was not moved.
    expect(await within(anchor("4")).findByRole("alert")).toHaveTextContent(
      "Could not move acme/demo#4; it is back where it was. It can be moved to In progress once every ticket it is blocked by is closed.",
    );
    await pickFromMenu(
      user,
      "Progress of acme/demo#4: New — click to change",
      "Ready",
      article("4"),
    );
    await waitFor(() =>
      expect(
        fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/4/board").map((r) => r.body),
      ).toEqual([{ lane: "in_progress" }, { lane: "ready" }]),
    );
    // Once it is made, the refusal is gone and nothing takes its place.
    await waitFor(() =>
      expect(
        within(article("4")).getByRole("button", { name: /^Progress of acme\/demo#4/ }),
      ).toBeEnabled(),
    );
    expect(within(anchor("4")).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(anchor("4")).queryByRole("status")).not.toBeInTheDocument();

    // The lane it is in is no move.
    await pickFromMenu(user, "Progress of acme/demo#4: New — click to change", "New", article("4"));
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/4/board")).toHaveLength(2);

    await pickFromMenu(user, /^Assignee of acme\/demo#4: /, "Aiko", article("4"));
    await waitFor(() =>
      expect(fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/4/assignee")[0]?.body).toEqual({
        name: "aiko",
      }),
    );
  });

  it("hides unrelated tickets, keeps what the matches wait for or what waits for them faintly, shows no matches, and restores the figure after clearing the filter", async () => {
    const user = userEvent.setup();
    fakeApi(routes());
    await shown();
    await fill(user, screen.getByRole("textbox", { name: "Text" }), "Title of 4");
    // #2, which waits for #4, stays faint in its parent #1, which opens; #3 and #5 go.
    expect(screen.getAllByRole("article")).toEqual([article("4"), article("1"), article("2")]);
    expect(article("4")).not.toHaveClass("dim");
    expect(article("2")).toHaveClass("dim");
    expect(within(article("2")).getByText("Outside filter")).toBeVisible();
    expect(within(article("4")).queryByText("Outside filter")).not.toBeInTheDocument();
    expect(edge("4", "2")).not.toBeNull();
    const input = screen.getByRole("textbox", { name: "Text" });
    await user.type(input, " absent");
    expect(screen.queryByRole("article")).not.toBeInTheDocument();
    expect(screen.getByText("No tickets to show.")).toBeInTheDocument();
    await user.clear(input);
    expect(article("1")).toBeInTheDocument();
    expect(article("5")).toBeInTheDocument();
    expect(edge("4", "1")).toHaveClass("dashed");
  });

  it("opens a text-matched parent and shows its nonmatching children faintly", async () => {
    const user = userEvent.setup();
    fakeApi(routes());
    await shown();
    const input = screen.getByRole("textbox", { name: "Text" });
    await fill(user, input, "Title of 1");
    expect(screen.getAllByRole("article")).toEqual([article("1"), article("2"), article("3")]);
    expect(article("1")).not.toHaveClass("dim");
    expect(article("2")).toHaveClass("dim");
    expect(article("3")).toHaveClass("dim");

    await user.click(within(article("1")).getByRole("button", { name: /^Close child tickets/ }));
    expect(screen.getAllByRole("article")).toEqual([article("1")]);
    await user.click(within(article("1")).getByRole("button", { name: /^Open child tickets/ }));
    expect(article("2")).toHaveClass("dim");
    await user.clear(input);
    expect(within(article("1")).getByRole("button", { expanded: false })).toBeInTheDocument();
  });

  it.each([false, true])(
    "reveals a matching grandchild, permits folding, and restores saved expansion (%s)",
    async (savedOpen) => {
      const user = userEvent.setup();
      const saved = JSON.stringify(savedOpen ? ["acme/demo#1"] : []);
      window.localStorage.setItem("branvil.relations.open.acme", saved);
      fakeApi(
        routes({
          open: [
            ...CARDS.map((c) => (c.key === "2" ? { ...c, children: [ref("6")] } : c)),
            card("6", "ready", { parent: ref("2") }),
          ],
        }),
      );
      await shown();
      const input = screen.getByRole("textbox", { name: "Text" });
      await fill(user, input, "Title of 6");
      expect(screen.getAllByRole("article")).toEqual([article("1"), article("2"), article("6")]);
      expect(article("1")).toHaveClass("dim");
      expect(article("2")).toHaveClass("dim");
      expect(article("6")).not.toHaveClass("dim");
      expect(anchor("6").parentElement?.closest("[data-ticket]")).toBe(anchor("2"));
      await user.click(within(article("2")).getByRole("button", { name: /^Close child tickets/ }));
      expect(screen.queryByRole("article", { name: /^acme\/demo#6 / })).not.toBeInTheDocument();
      await user.click(within(article("2")).getByRole("button", { name: /^Open child tickets/ }));
      expect(article("6")).toBeInTheDocument();
      expect(window.localStorage.getItem("branvil.relations.open.acme")).toBe(saved);
      await user.clear(input);
      expect(within(article("1")).getByRole("button", { expanded: savedOpen })).toBeInTheDocument();
      expect(screen.queryByRole("article", { name: /^acme\/demo#6 / })).not.toBeInTheDocument();
      expect(article("4")).toBeInTheDocument();
      expect(article("5")).toBeInTheDocument();
    },
  );

  it("keeps interactive starts visible through filters and seeing new tickets until work changes", async () => {
    const user = userEvent.setup();
    const open = [
      card("1", "ready", { interactive: true, children: [ref("2")] }),
      card("2", "new", {
        parent: ref("1"),
        interactive_ancestor: ref("1"),
        awaiting_start: true,
        blocks: [ref("3")],
      }),
      card("3", "in_progress", { blocked_by: [ref("2")] }),
      card("4", "ready", { interactive: true }),
      card("5", "new"),
    ];
    fakeApi(routes({ open }));
    const { client } = renderApp("/workspaces/acme/task-flow");
    const entry = await screen.findByRole("link", {
      name: /^Ticket management ?1 unseen, 1 awaiting start$/,
    });
    expect(within(entry).getByRole("img")).toHaveAccessibleName("1 unseen, 1 awaiting start");
    const mode = screen.getByRole("combobox", { name: "Mode" });
    expect(mode).toHaveAccessibleDescription("1 awaiting start");
    expect(mode.closest(".mantine-Indicator-root")).toHaveAttribute("title", "1 awaiting start");
    expect(screen.getByRole("button", { name: "New 1" })).toHaveAccessibleDescription("1 unseen");
    await toggleFresh(user);
    await waitFor(() =>
      expect(entry).toHaveAccessibleName(/^Ticket management ?1 awaiting start$/),
    );
    await toggleFresh(user);
    expect(screen.queryByRole("article", { name: /Title of 2/ })).not.toBeInTheDocument();
    await choose(user, "Mode", "Non-interactive only");
    expect(mode).toHaveAccessibleDescription("1 awaiting start");
    await choose(user, "Mode", "Awaiting start");
    expect(within(article("2")).getByText("Awaiting start")).toBeVisible();
    expect(article("1")).toHaveClass("dim");
    expect(article("3")).toHaveClass("dim");
    expect(screen.queryByText("Title of 4")).not.toBeInTheDocument();
    open[2] = card("3", "ready", { blocked_by: [ref("2")] });
    open[1] = { ...open[1]!, awaiting_start: false };
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "3" }, client));
    await waitFor(() => expect(entry).toHaveAccessibleName("Ticket management"));
    expect(mode).toHaveAccessibleDescription("");
    expect(screen.queryByRole("article")).not.toBeInTheDocument();
  });

  it("marks arrivals until the panel closes and remembers displayed tickets across visits", async () => {
    const user = userEvent.setup();
    const open = [...CARDS, card("6", "new")];
    fakeApi(routes({ open }));
    const { client, unmount } = renderApp("/workspaces/acme/task-flow");
    const button = await screen.findByRole("button", { name: "New 1" });
    expect(button).toHaveAccessibleDescription("1 unseen");
    expect(button.closest(".mantine-Indicator-root")).toHaveAttribute("title", "1 unseen");
    const entry = within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", {
      name: /^Ticket management/,
    });
    expect(entry).toHaveAccessibleName(/^Ticket management ?1 unseen$/);
    const arrive = (id: string) => {
      open.push(card(id, "new"));
      act(() => applyChange({ kind: "ticket", path: "acme/demo", id }, client));
    };
    arrive("7");
    await waitFor(() => expect(button).toHaveAccessibleDescription("2 unseen"));
    expect(entry).toHaveAccessibleName(/^Ticket management ?2 unseen$/);
    await user.click(button);
    await waitFor(() => expect(entry).toHaveAccessibleName("Ticket management"));
    const dots = () => within(freshPanel()).queryAllByRole("img", { name: "Unseen" });
    expect(dots()).toHaveLength(2);
    expect(dots()[0]).toHaveAttribute("title", "Unseen");
    expect(button).toHaveAccessibleDescription("");
    arrive("8");
    await waitFor(() => expect(dots()).toHaveLength(3));
    await waitFor(() => expect(button).toHaveAccessibleDescription(""));
    await user.click(button);
    await user.click(button);
    expect(dots()).toHaveLength(0);
    unmount();
    open.push(card("9", "new"));
    await shown();
    expect(screen.getByRole("button", { name: "New 4" })).toHaveAccessibleDescription("1 unseen");
    await toggleFresh(user);
    expect(dots()).toHaveLength(1);
    expect(freshRow("9")).toContainElement(dots()[0]!);
  });

  it("lists the new tickets last created or commented on first, and tells the comments of a row", async () => {
    const edited = { updated_at: "2026-10-30T10:00:00.000Z" };
    fakeApi(
      routes({
        open: [
          ...CARDS,
          card("7", "new", { created_at: "2026-10-15T10:00:00.000Z", ...edited }),
          card("6", "new", { created_at: "2026-10-16T10:00:00.000Z" }),
          card("8", "new", {
            created_at: "2026-10-01T10:00:00.000Z",
            labels: ["Flaky"],
            comment_summary: { count: 3, last_at: "2026-10-20T10:00:00.000Z" },
          }),
        ],
      }),
    );
    await shown();
    await toggleFresh(userEvent.setup());
    const rows = within(freshPanel()).getAllByRole("listitem");
    expect(rows).toEqual([freshRow("8"), freshRow("6"), freshRow("7")]);
    expect(freshRow("8")).toHaveTextContent(/acme\/demo#8 Flaky.*Comments: 3 · Last 10\/20\/2026/);
    for (const key of ["6", "7"]) expect(freshRow(key)).not.toHaveTextContent("Comments");
  });

  it("clears the dots once the new tickets were seen on another screen", async () => {
    const open = [...CARDS, card("6", "new")];
    const fake = fakeApi(routes({ open }));
    const { client } = renderApp("/workspaces/acme/task-flow");
    const button = await screen.findByRole("button", { name: "New 1" });
    expect(button).toHaveAccessibleDescription("1 unseen");
    const entry = screen.getByRole("link", { name: /^Ticket management ?1 unseen$/ });
    open[open.length - 1] = card("6", "new", { seen: true });
    const reads = () => fake.calls("GET", "/api/v1/workspaces/acme/board/cards").length;
    const initial = reads();
    act(() => applyChange({ kind: "board", path: "beta" }, client));
    expect(reads()).toBe(initial);
    act(() => applyChange({ kind: "board", path: "ACME" }, client));
    await waitFor(() => expect(button).toHaveAccessibleDescription(""));
    expect(entry).toHaveAccessibleName("Ticket management");
  });

  it("leaves tickets that arrive behind another window unseen until the screen is in front again", async () => {
    const visibility = vi.spyOn(document, "visibilityState", "get");
    const show = (state: DocumentVisibilityState) => {
      visibility.mockReturnValue(state);
      fireEvent(document, new Event("visibilitychange"));
    };
    const open = [...CARDS];
    const fake = fakeApi(routes({ open }));
    const { client } = renderApp("/workspaces/acme/task-flow");
    await toggleFresh(userEvent.setup());
    show("hidden");
    open.push(card("6", "new"));
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "6" }, client));
    const button = await screen.findByRole("button", { name: "New 1" });
    expect(freshRow("6")).toBeInTheDocument();
    expect(button).toHaveAccessibleDescription("1 unseen");
    expect(fake.calls("PUT", SEEN)).toHaveLength(0);
    show("visible");
    await waitFor(() => expect(button).toHaveAccessibleDescription(""));
    expect(fake.calls("PUT", SEEN).map((r) => r.body)).toEqual([{ tickets: ["acme/demo#6"] }]);
    expect(within(freshRow("6")).getByRole("img", { name: "Unseen" })).toBeVisible();
  });

  it("keeps a ticket unseen when recording it fails, and records it when it is displayed again", async () => {
    const user = userEvent.setup();
    const cards = { open: [...CARDS, card("6", "new")] };
    const working = routes(cards);
    let failed = true;
    const fake = fakeApi({
      ...working,
      [`PUT ${SEEN}`]: (req) =>
        failed
          ? apiError(500, "internal", "The ticket could not be written.")
          : (working[`PUT ${SEEN}`] as (r: Recorded) => ReturnType<typeof json>)(req),
    });
    const { client } = renderApp("/workspaces/acme/task-flow");
    const button = await screen.findByRole("button", { name: "New 1" });
    await user.click(button);
    await waitFor(() => expect(fake.calls("PUT", SEEN)).toHaveLength(1));
    // Reading the cards again does not repeat the write.
    await act(() => client.invalidateQueries({ queryKey: ["board"] }));
    expect(button).toHaveAccessibleDescription("1 unseen");
    expect(fake.calls("PUT", SEEN)).toHaveLength(1);
    failed = false;
    await user.click(button);
    await user.click(button);
    await waitFor(() => expect(button).toHaveAccessibleDescription(""));
    expect(fake.calls("PUT", SEEN)).toHaveLength(2);
  });

  it("keeps hidden tickets unseen until they appear in the panel", async () => {
    const user = userEvent.setup();
    fakeApi(routes({ open: [...CARDS, card("6", "new"), card("7", "new")] }));
    await shown();
    const input = screen.getByRole("textbox", { name: "Text" });
    await fill(user, input, "Title of 6");
    const button = screen.getByRole("button", { name: "New 1" });
    expect(button).toHaveAccessibleDescription("2 unseen");
    await user.click(button);
    await waitFor(() => expect(button).toHaveAccessibleDescription("1 unseen"));
    await user.click(button);
    await user.clear(input);
    await user.click(button);
    expect(within(freshRow("6")).queryByRole("img", { name: "Unseen" })).toBeNull();
    expect(within(freshRow("7")).getByRole("img", { name: "Unseen" })).toBeVisible();
    await waitFor(() => expect(button).toHaveAccessibleDescription(""));
  });

  it("filters the panel without changing the chosen visibility even with no matches", async () => {
    const user = userEvent.setup();
    fakeApi(routes({ open: [...CARDS, card("6", "new"), card("7", "new")] }));
    await shown();
    const input = screen.getByRole("textbox", { name: "Text" });
    await fill(user, input, "none");
    expect(screen.getByRole("button", { name: "New 0", expanded: false })).toBeInTheDocument();
    await toggleFresh(user);
    expect(within(freshPanel()).getByText("No new tickets.")).toBeVisible();
    await user.clear(input);
    await fill(user, input, "Title of 6");
    expect(freshRow("6")).toBeVisible();
    expect(within(freshPanel()).getAllByRole("link")).toHaveLength(1);
    await user.clear(input);
    expect(freshRow("7")).toBeVisible();
  });

  it("reveals descendants for assignee and label filters, with all filters combined", async () => {
    const user = userEvent.setup();
    fakeApi(
      routes({
        open: CARDS.map((c) =>
          c.key === "2"
            ? {
                ...c,
                assignee: { name: "owner", assigned_at: "2026-10-14T10:00:00Z" },
                labels: ["bug"],
              }
            : c,
        ),
      }),
    );
    await shown();
    await choose(user, "Assignee", "Owner");
    // #4, which #2 waits for, stays faint beside it.
    expect(screen.getAllByRole("article")).toEqual([article("4"), article("1"), article("2")]);
    expect(article("4")).toHaveClass("dim");
    await choose(user, "Label", "bug");
    expect(article("2")).toBeInTheDocument();
    await fill(user, screen.getByRole("textbox", { name: "Text" }), "Title of 3");
    expect(screen.queryByRole("article")).not.toBeInTheDocument();
  });

  it("filters by several assignees and by interactive tickets, and keeps a selected ticket's relations faintly whatever the filter", async () => {
    const user = userEvent.setup();
    const assigned = (name: string) => ({ name, assigned_at: "2026-10-14T10:00:00Z" });
    fakeApi(
      routes({
        open: CARDS.map((c) =>
          c.key === "2"
            ? { ...c, assignee: assigned("owner") }
            : c.key === "5"
              ? { ...c, assignee: assigned("aiko"), interactive: true }
              : c,
        ),
      }),
    );
    await shown();
    await choose(user, "Assignee", "Owner");
    // The list stays open for another assignee.
    await user.click(await screen.findByRole("option", { name: "Aiko" }));
    expect(screen.getAllByRole("article")).toEqual([
      article("4"),
      article("5"),
      article("1"),
      article("2"),
    ]);
    // #3 matches neither, but is a child of the selected #1: it is shown, faint.
    expect(screen.queryByRole("article", { name: /^acme\/demo#3 / })).not.toBeInTheDocument();
    await user.click(article("1"));
    expect(await screen.findByRole("article", { name: /^acme\/demo#3 / })).toHaveClass("dim");
    await user.click(document.querySelector(".relations-content") as HTMLElement);
    expect(screen.queryByRole("article", { name: /^acme\/demo#3 / })).not.toBeInTheDocument();

    await choose(user, "Mode", "Interactive only");
    expect(screen.getAllByRole("article")).toEqual([article("5")]);
    await choose(user, "Mode", "Non-interactive only");
    expect(screen.getAllByRole("article")).toEqual([article("4"), article("1"), article("2")]);
  });

  it("filters by each status between assignee and label and keeps matching descendants visible", async () => {
    const user = userEvent.setup();
    const open = [...CARDS, card("6", "in_progress", { labels: ["bug"] })];
    fakeApi(routes({ open, all: [...open, card("7", "done", { state: "closed" })] }));
    await shown();

    const filters = screen.getByRole("search");
    expect(within(filters).getAllByRole("combobox")).toEqual([
      within(filters).getByRole("combobox", { name: "Assignee" }),
      within(filters).getByRole("combobox", { name: "Progress" }),
      within(filters).getByRole("combobox", { name: "Label" }),
      within(filters).getByRole("combobox", { name: "Mode" }),
    ]);
    await choose(user, "Progress", "New");
    expect(screen.getAllByRole("article")).toEqual([article("4"), article("1"), article("2")]);
    expect(article("2")).toHaveClass("dim");
    await choose(user, "Progress", "Ready");
    expect(screen.getAllByRole("article")).toEqual([
      article("4"),
      article("1"),
      article("2"),
      article("3"),
    ]);
    expect(article("1")).toHaveClass("dim");
    expect(article("4")).toHaveClass("dim");

    await choose(user, "Progress", "Done");
    await screen.findByRole("article", { name: /^acme\/demo#7 / });
    expect(screen.getAllByRole("article")).toEqual([article("5"), article("7")]);
    const includeClosed = screen.getByRole("checkbox", { name: "Include closed tickets" });
    expect(includeClosed).toBeChecked();
    expect(includeClosed).toBeDisabled();

    await choose(user, "Progress", "In progress");
    expect(screen.getAllByRole("article")).toEqual([article("6")]);
    expect(includeClosed).not.toBeChecked();
    expect(includeClosed).toBeEnabled();
    await choose(user, "Label", "bug");
    expect(screen.getAllByRole("article")).toEqual([article("6")]);
    await choose(user, "Progress", "Ready");
    expect(screen.queryByRole("article")).not.toBeInTheDocument();
    await choose(user, "Progress", "Progress: Any");
    expect(screen.getAllByRole("article")).toEqual([article("6")]);
  });

  it("filters by repository when the workspace has more than one", async () => {
    const user = userEvent.setup();
    const repos = [
      ...["acme/demo", "acme/other", "beta/x"].map((path) => ({ path, labels: [] })),
      { path: "acme/old", labels: [], archived: true },
    ];
    fakeApi(
      routes(
        { open: [...CARDS, card("9", "ready", { repository: "acme/other" })] },
        { "GET /api/v1/repos": json(200, { items: repos, next_cursor: null }) },
      ),
    );
    await shown();
    const filters = screen.getByRole("search");
    await user.click(within(filters).getByRole("combobox", { name: "Repository" }));
    // Only the repositories of the workspace are offered, archived ones left out.
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual([
      "Repository: Any",
      "acme/demo",
      "acme/other",
    ]);
    await user.click(screen.getByRole("option", { name: "acme/other" }));
    expect(screen.getAllByRole("article")).toEqual([
      screen.getByRole("article", { name: /^acme\/other#9 / }),
    ]);
    await choose(user, "Repository", "acme/demo", filters);
    expect(screen.queryByRole("article", { name: /^acme\/other#9 / })).not.toBeInTheDocument();
    expect(article("5")).toBeInTheDocument();
  });

  it("offers no repository filter for a workspace with one repository", async () => {
    fakeApi(
      routes(undefined, {
        "GET /api/v1/repos": json(200, {
          items: [
            { path: "acme/demo", labels: [] },
            { path: "acme/old", labels: [], archived: true },
          ],
          next_cursor: null,
        }),
      }),
    );
    await shown();
    expect(
      within(screen.getByRole("search")).queryByRole("combobox", { name: "Repository" }),
    ).not.toBeInTheDocument();
  });

  it("keeps the filters stable while a ticket arrives", async () => {
    const path = "/api/v1/workspaces/acme/board/cards";
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    let initial = true;
    const fake = fakeApi(
      routes(undefined, {
        [`GET ${path}`]: async () => {
          if (!initial) await held;
          return json(200, {
            items: initial ? CARDS : [...CARDS, card("6", "ready")],
            next_cursor: null,
          });
        },
      }),
    );
    const { client } = renderApp("/workspaces/acme/task-flow");
    const first = await screen.findByRole("article", { name: /^acme\/demo#1 / });
    initial = false;
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "6" }, client));
    await waitFor(() => expect(fake.calls("GET", path)).toHaveLength(2));
    expect(first).toBeVisible();
    expect(screen.getByRole("search")).not.toHaveTextContent("Refreshing…");
    release();
    expect(await screen.findByRole("article", { name: /^acme\/demo#6 / })).toBeVisible();
  });

  it("shows a failure to read the closed tickets it needs, offers to retry, and relates nothing until they are read", async () => {
    const user = userEvent.setup();
    // #8's parent #7 is closed: the closed tickets are needed, and their first reads fail.
    const open = [card("8", "ready", { parent: ref("7", "closed") })];
    const all = [card("7", "done", { state: "closed", children: [ref("8")] }), ...open];
    let failing = true;
    const fake = fakeApi(
      routes(undefined, {
        "GET /api/v1/workspaces/acme/board/cards": (req) =>
          !req.search.includes("state=all")
            ? json(200, { items: open, next_cursor: null })
            : failing
              ? apiError(500, "internal", "The board could not be read.")
              : json(200, { items: all, next_cursor: null }),
      }),
    );
    renderApp("/workspaces/acme/task-flow");
    // Meanwhile the open tickets are shown (#8 without its parent, so without relations), and nothing can be dragged.
    await screen.findByRole("article", { name: /^acme\/demo#8 / });
    expect(draggable("8")).toHaveAttribute("draggable", "false");
    // After the query's own retries, the failure is shown with a retry.
    const closedReads = () =>
      fake
        .calls("GET", "/api/v1/workspaces/acme/board/cards")
        .filter((r) => r.search.includes("state=all"));
    expect(await screen.findByRole("alert")).toHaveTextContent("The board could not be read.");
    expect(closedReads()).toHaveLength(3);
    expect(draggable("8")).toHaveAttribute("draggable", "false");

    failing = false;
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("article", { name: /^acme\/demo#7 / })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(draggable("7")).toHaveAttribute("draggable", "true");
    expect(closedReads()).toHaveLength(4);
  });

  it("reads closed tickets for a closed parent of an open one, and hides the others until asked", async () => {
    const user = userEvent.setup();
    // #7 is closed with an open child #8; #9 is closed and blocks #8.
    const open = [
      card("8", "ready", { parent: ref("7", "closed"), blocked_by: [ref("9", "closed")] }),
    ];
    const all = [
      card("7", "done", { state: "closed", children: [ref("8")] }),
      card("9", "done", { state: "closed", blocks: [ref("8")] }),
      ...open,
    ];
    const fake = fakeApi(routes({ open, all }));
    renderApp("/workspaces/acme/task-flow");
    expect(await screen.findByRole("article", { name: /^acme\/demo#7 / })).toBeInTheDocument();
    expect(
      fake
        .calls("GET", "/api/v1/workspaces/acme/board/cards")
        .some((r) => r.search.includes("state=all")),
    ).toBe(true);
    expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument();
    expect(edge("9", "7")).toBeNull();

    await user.click(screen.getByRole("checkbox", { name: "Include closed tickets" }));
    expect(await screen.findByRole("article", { name: /^acme\/demo#9 / })).toBeInTheDocument();
    expect(window.localStorage.getItem("branvil.relations.includeClosed")).toBe("true");
    expect(window.localStorage.getItem("branvil.board.includeClosed")).toBeNull();
  });
});

describe("relations: the selected ticket", () => {
  // #8 waits for the closed #9 and has the closed child #6; #4 is closed and unrelated; #5 is open and unrelated.
  const open = [
    card("8", "ready", { blocked_by: [ref("9", "closed")], children: [ref("6", "closed")] }),
    card("5", "ready"),
  ];
  const all = [
    card("9", "done", { state: "closed", blocks: [ref("8")] }),
    card("6", "done", { state: "closed", parent: ref("8") }),
    card("4", "done", { state: "closed" }),
    ...open,
  ];
  const drawerRoutes: Routes = {
    "GET /api/v1/repos/acme/demo": json(200, {
      path: "acme/demo",
      default_branch: "main",
      clone_url: "",
      url: "",
      protected_branches: [],
      labels: [],
      upstream: null,
      revision: 1,
    }),
    "GET /api/v1/repos/acme/demo/tickets/9": json(200, all[0]),
    "GET /api/v1/repos/acme/demo/tickets/9/comments": json(200, { items: [], next_cursor: null }),
    "GET /api/v1/repos/acme/demo/tickets/9/pulls": json(200, { items: [], next_cursor: null }),
  };
  const isSelected = (key: string) => draggable(key).getAttribute("aria-current") === "true";
  const allReads = (fake: ReturnType<typeof fakeApi>) =>
    fake
      .calls("GET", "/api/v1/workspaces/acme/board/cards")
      .filter((r) => r.search.includes("state=all"));
  const background = () => document.querySelector(".relations-content") as HTMLElement;

  it("selects a card with a click, marks its closed direct relations, and lets it go on the background", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(routes({ open, all }));
    renderApp("/workspaces/acme/task-flow");
    await screen.findByRole("article", { name: /^acme\/demo#8 / });
    expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument();
    expect(allReads(fake)).toHaveLength(0);
    expect(isSelected("8")).toBe(false);

    await user.click(article("8"));
    expect(isSelected("8")).toBe(true);
    expect(draggable("8")).toHaveClass("selected");
    // Its closed blocker and child are read and marked Closed; an unrelated closed ticket is not.
    expect(
      within(await screen.findByRole("article", { name: /^acme\/demo#9 / })).getByText("Closed", {
        exact: true,
      }),
    ).toBeInTheDocument();
    expect(article("9")).toHaveClass("dim");
    expect(article("8")).not.toHaveClass("dim");
    expect(article("5")).not.toHaveClass("dim");
    expect(allReads(fake).length).toBeGreaterThan(0);
    expect(edge("9", "8")).not.toBeNull();
    expect(screen.queryByRole("article", { name: /^acme\/demo#4 / })).not.toBeInTheDocument();
    expect(within(article("8")).queryByText("Closed", { exact: true })).not.toBeInTheDocument();
    // Its frame opens by itself, so its closed child is seen with the click alone.
    expect(
      within(await screen.findByRole("article", { name: /^acme\/demo#6 / })).getByText("Closed", {
        exact: true,
      }),
    ).toBeInTheDocument();

    await user.click(background());
    expect(isSelected("8")).toBe(false);
    await waitFor(() =>
      expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument(),
    );
  });

  it("keeps a selected card in sight in its closed parent's frame, opening the frame only while it is selected", async () => {
    const user = userEvent.setup();
    // #3 waits for the closed #2, whose parent #1 is closed too.
    const open = [card("3", "ready", { blocked_by: [ref("2", "closed")] })];
    const all = [
      card("1", "done", { state: "closed", children: [ref("2", "closed")] }),
      card("2", "done", { state: "closed", parent: ref("1", "closed"), blocks: [ref("3")] }),
      ...open,
    ];
    fakeApi(routes({ open, all }));
    renderApp("/workspaces/acme/task-flow");
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#3 / }));
    // #2 stands in the frame of its closed parent #1, which opens, though #1 is not related to #3.
    expect(anchor("1")).toContainElement(
      await screen.findByRole("article", { name: /^acme\/demo#2 / }),
    );
    await user.click(article("2"));
    // Selected, #2 stays in sight in #1's frame, which stays open.
    expect(isSelected("2")).toBe(true);
    expect(anchor("1")).toContainElement(article("2"));
    // A frame closed by hand stays closed during the selection; nothing is kept in the browser.
    await user.click(within(article("1")).getByRole("button", { name: /^Close child tickets/ }));
    expect(screen.queryByRole("article", { name: /^acme\/demo#2 / })).not.toBeInTheDocument();
    expect(window.localStorage.getItem("branvil.relations.open.acme")).toBeNull();
  });

  it("keeps what was opened or closed by hand while filtering when a click selects nothing, and drops what was during a selection once it ends", async () => {
    const user = userEvent.setup();
    fakeApi(routes());
    await shown();
    // Filtering opens #1 around the match #2; closed by hand, it stays closed on a click on the background.
    await user.type(screen.getByRole("textbox", { name: "Text" }), "Title of 2");
    await screen.findByRole("article", { name: /^acme\/demo#2 / });
    await user.click(within(article("1")).getByRole("button", { name: /^Close child tickets/ }));
    await user.click(background());
    expect(screen.queryByRole("article", { name: /^acme\/demo#2 / })).not.toBeInTheDocument();
    await user.clear(screen.getByRole("textbox", { name: "Text" }));

    // #1 kept open; closed by hand while #4 (which #2 waits for) is selected, it is open again once let go.
    await openParent(user);
    await user.click(article("4"));
    await user.click(within(article("1")).getByRole("button", { name: /^Close child tickets/ }));
    expect(screen.queryByRole("article", { name: /^acme\/demo#2 / })).not.toBeInTheDocument();
    await user.click(background());
    expect(await screen.findByRole("article", { name: /^acme\/demo#2 / })).toBeInTheDocument();
  });

  it("keeps the selected card, or the one let go, where it was on the screen while the figure is laid out again, until the viewer scrolls", async () => {
    // jsdom does no layout: #8's card stands further right and down while #9 is shown, and further still with #4.
    const shownNow = (key: string) => document.querySelector(`[data-ticket="acme/demo#${key}"]`);
    const rect = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      if (this.closest("[data-ticket]")?.getAttribute("data-ticket") !== "acme/demo#8")
        return new DOMRect(0, 0, 260, 100);
      if (shownNow("4")) return new DOMRect(600, 120, 260, 100);
      return shownNow("9") ? new DOMRect(300, 120, 260, 100) : new DOMRect(0, 0, 260, 100);
    });
    const user = userEvent.setup();
    fakeApi(routes({ open, all }));
    renderApp("/workspaces/acme/task-flow");
    await screen.findByRole("article", { name: /^acme\/demo#8 / });
    const scroll = document.querySelector(".relations-scroll") as HTMLElement;
    const at = { left: 0, top: 0 };
    Object.defineProperty(scroll, "scrollLeft", {
      get: () => at.left,
      set: (v: number) => (at.left = Math.max(0, v)),
    });
    Object.defineProperty(scroll, "scrollTop", {
      get: () => at.top,
      set: (v: number) => (at.top = Math.max(0, v)),
    });

    await user.click(article("8"));
    await screen.findByRole("article", { name: /^acme\/demo#9 / });
    await waitFor(() => expect(at).toEqual({ left: 300, top: 120 }));
    // The figure can scroll that far even where the cards around end short of it.
    const content = document.querySelector(".relations-content") as HTMLElement;
    expect(content.style.minWidth).toBe("max(100%, 300px)");
    expect(content.style.minHeight).toBe("max(100%, 120px)");
    // Let go: #9 leaves, #8 goes back, and so does the figure.
    await user.click(background());
    await waitFor(() =>
      expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument(),
    );
    expect(at).toEqual({ left: 0, top: 0 });

    // Once the viewer scrolls, the figure no longer follows the card.
    await user.click(article("8"));
    await waitFor(() => expect(at).toEqual({ left: 300, top: 120 }));
    fireEvent.wheel(scroll);
    await user.click(screen.getByRole("checkbox", { name: "Include closed tickets" }));
    await screen.findByRole("article", { name: /^acme\/demo#4 / });
    expect(at).toEqual({ left: 300, top: 120 });
    rect.mockRestore();
  });

  it("keeps a selection when all tickets fail to be read again, and shows its relations once retried", async () => {
    const user = userEvent.setup();
    const made = card("12", "ready", { blocked_by: [ref("4", "closed")] });
    let lists = { open, all };
    let failing = false;
    fakeApi(
      routes(undefined, {
        "GET /api/v1/workspaces/acme/board/cards": (req) =>
          req.search.includes("state=all") && failing
            ? apiError(400, "invalid", "refused")
            : json(200, {
                items: req.search.includes("state=all") ? lists.all : lists.open,
                next_cursor: null,
              }),
      }),
    );
    const { client } = renderApp("/workspaces/acme/task-flow");
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#8 / }));
    await screen.findByRole("article", { name: /^acme\/demo#9 / });
    await user.click(background());
    lists = {
      open: [...open, made],
      all: [...all.map((c) => (c.key === "4" ? { ...c, blocks: [ref("12")] } : c)), made],
    };
    failing = true;
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "12" }, client));
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#12 / }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    // Until they are read, the open ones stay shown: #12 with them, still selected.
    expect(isSelected("12")).toBe(true);
    failing = false;
    await user.click(retry);
    expect(
      within(await screen.findByRole("article", { name: /^acme\/demo#4 / })).getByText("Closed", {
        exact: true,
      }),
    ).toBeInTheDocument();
    expect(isSelected("12")).toBe(true);
  });

  it("keeps showing a selected ticket closed meanwhile, reading the closed tickets for it", async () => {
    const user = userEvent.setup();
    let lists = { open, all };
    fakeApi(
      routes(undefined, {
        "GET /api/v1/workspaces/acme/board/cards": (req) =>
          json(200, {
            items: req.search.includes("state=all") ? lists.all : lists.open,
            next_cursor: null,
          }),
      }),
    );
    const { client } = renderApp("/workspaces/acme/task-flow");
    // #5 has no relation: nothing closed is read for it.
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#5 / }));
    const closed5 = { ...(open[1] as Card), state: "closed" as const, lane: "done" as const };
    lists = {
      open: open.filter((c) => c.key !== "5"),
      all: [...all.filter((c) => c.key !== "5"), closed5],
    };
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "5" }, client));
    await waitFor(() =>
      expect(within(article("5")).getByText("Closed", { exact: true })).toBeInTheDocument(),
    );
    expect(isSelected("5")).toBe(true);
  });

  it("reads and shows closed relations only on selection while filtering", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(routes({ open, all }));
    renderApp("/workspaces/acme/task-flow");
    await screen.findByRole("article", { name: /^acme\/demo#8 / });
    expect(allReads(fake)).toHaveLength(0);
    await fill(user, screen.getByRole("textbox", { name: "Text" }), "Title of 8");
    expect(allReads(fake)).toHaveLength(0);
    expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument();
    await user.click(article("8"));
    expect(await screen.findByRole("article", { name: /^acme\/demo#9 / })).toHaveClass("dim");
    expect(allReads(fake).length).toBeGreaterThan(0);
    expect(edge("9", "8")).not.toBeNull();
    await user.click(background());
    expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument();
    expect(screen.queryByRole("article", { name: /^acme\/demo#5 / })).not.toBeInTheDocument();
  });

  it("reads no closed tickets for a selected ticket once it is deleted", async () => {
    const user = userEvent.setup();
    let deleted = false;
    const without8 = (cards: Card[]) => (deleted ? cards.filter((c) => c.key !== "8") : cards);
    const fake = fakeApi(
      routes(undefined, {
        "GET /api/v1/workspaces/acme/board/cards": (req) =>
          json(200, {
            items: without8(req.search.includes("state=all") ? all : open),
            next_cursor: null,
          }),
      }),
    );
    const { client } = renderApp("/workspaces/acme/task-flow");
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#8 / }));
    await screen.findByRole("article", { name: /^acme\/demo#9 / });
    deleted = true;
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "8" }, client));
    await waitFor(() =>
      expect(screen.queryByRole("article", { name: /^acme\/demo#8 / })).not.toBeInTheDocument(),
    );
    const reads = allReads(fake).length;
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "5" }, client));
    await waitFor(() =>
      expect(fake.calls("GET", "/api/v1/workspaces/acme/board/cards").at(-1)?.search).toContain(
        "state=open",
      ),
    );
    expect(allReads(fake)).toHaveLength(reads);
    expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument();
  });

  it("keeps a ticket made since the closed tickets were last read selected, shown, and reads them again", async () => {
    const user = userEvent.setup();
    // #12 is made later, waiting for the closed #4.
    const made = card("12", "ready", { blocked_by: [ref("4", "closed")] });
    let lists = { open, all };
    /** Holds the next read of all tickets until released. */
    let held: Promise<void> | null = null;
    let release = () => {};
    const fake = fakeApi(
      routes(undefined, {
        "GET /api/v1/workspaces/acme/board/cards": async (req) => {
          const items = req.search.includes("state=all") ? lists.all : lists.open;
          if (req.search.includes("state=all") && held) await held;
          return json(200, { items, next_cursor: null });
        },
      }),
    );
    const { client } = renderApp("/workspaces/acme/task-flow");
    // The closed tickets are read once for #8, then no longer shown.
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#8 / }));
    await screen.findByRole("article", { name: /^acme\/demo#9 / });
    await user.click(background());
    lists = {
      open: [...open, made],
      all: [...all.map((c) => (c.key === "4" ? { ...c, blocks: [ref("12")] } : c)), made],
    };
    held = new Promise((resolve) => (release = resolve));
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "12" }, client));
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#12 / }));
    // While all tickets are read again, the open ones are shown as read since: the older list lacking
    // #12 neither hides nor lets go of it, and its closed relation #4 comes once they are read.
    await waitFor(() => expect(allReads(fake)).toHaveLength(2));
    expect(isSelected("12")).toBe(true);
    expect(screen.queryByRole("article", { name: /^acme\/demo#4 / })).not.toBeInTheDocument();
    // Closed meanwhile, #12 is in neither the open tickets nor the older list: not taken for deleted.
    const closed = { ...made, state: "closed" as const, lane: "done" as const };
    lists = { open, all: [...lists.all.filter((c) => c.key !== "12"), closed] };
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "12" }, client));
    await waitFor(() =>
      expect(screen.queryByRole("article", { name: /^acme\/demo#12 / })).not.toBeInTheDocument(),
    );
    release();
    expect(
      within(await screen.findByRole("article", { name: /^acme\/demo#12 / })).getByText("Closed", {
        exact: true,
      }),
    ).toBeInTheDocument();
    expect(isSelected("12")).toBe(true);
    expect(edge("4", "12")).not.toBeNull();
  });

  it("keeps the selection while a ticket is opened in the drawer, and lets it go with Escape or a second click", async () => {
    const user = userEvent.setup();
    fakeApi(routes({ open, all }, drawerRoutes));
    renderApp("/workspaces/acme/task-flow");
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#8 / }));
    await screen.findByRole("article", { name: /^acme\/demo#9 / });

    // A card's controls do what they do, and select nothing.
    await user.click(within(article("5")).getByRole("button", { name: /^Assignee/ }));
    expect(isSelected("8")).toBe(true);
    expect(isSelected("5")).toBe(false);
    await user.keyboard("{Escape}");

    // Reading the closed blocker in the drawer keeps #8 selected, so #9 stays in the figure.
    await user.click(screen.getByRole("link", { name: "Title of 9" }));
    await screen.findByRole("dialog", { name: "Ticket" });
    expect(isSelected("8")).toBe(true);
    // Escape closes the drawer first; the selection stays.
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(isSelected("8")).toBe(true);
    await user.keyboard("{Escape}");
    expect(isSelected("8")).toBe(false);

    // Selecting the closed #9 keeps it shown with what it is related to; a second click lets it go.
    await user.click(article("8"));
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#9 / }));
    expect(isSelected("9")).toBe(true);
    expect(article("8")).toBeInTheDocument();
    await user.click(article("9"));
    await waitFor(() =>
      expect(screen.queryByRole("article", { name: /^acme\/demo#9 / })).not.toBeInTheDocument(),
    );
  });
});

describe("relations: order and new tickets", () => {
  // #6 and #8 are new and not related, so in the new tickets panel; #7 (ready) is not related either.
  const OTHERS: Card[] = [...CARDS, card("6", "new"), card("8", "new"), card("7", "ready")];
  const REPO = {
    path: "acme/demo",
    default_branch: "main",
    clone_url: "",
    url: "",
    protected_branches: [],
    labels: [],
    upstream: null,
    revision: 1,
  };
  const withRepo = (extra: Routes = {}) =>
    routes(
      { open: OTHERS },
      { "GET /api/v1/repos": json(200, { items: [REPO], next_cursor: null }), ...extra },
    );

  /** Lays a 260×100 box at the top of the viewport under each anchor (jsdom does no layout). */
  const layOut = (...keys: string[]) => {
    for (const key of keys)
      for (const el of [
        anchor(key),
        anchor(key).querySelector(":scope > .rel-card") as HTMLElement,
      ])
        el.getBoundingClientRect = () => new DOMRect(0, 0, 260, 100);
  };

  /** A drag event at a height (jsdom's events built by fireEvent.dragOver carry no coordinates). */
  const dragAt = (type: "dragover" | "drop", el: HTMLElement, clientY: number) =>
    fireEvent(el, new MouseEvent(type, { bubbles: true, cancelable: true, clientY }));

  async function others(user: ReturnType<typeof userEvent.setup>) {
    await shown();
    await toggleFresh(user);
  }

  it("counts unrelated new tickets while closed and shows them only in the panel", async () => {
    const user = userEvent.setup();
    fakeApi(withRepo());
    await shown();
    expect(screen.getByRole("button", { name: "New 2", expanded: false })).toBeVisible();
    await toggleFresh(user);
    expect(
      within(freshPanel())
        .getAllByRole("link")
        .map((link) => link.textContent),
    ).toEqual([expect.stringContaining("#6"), expect.stringContaining("#8")]);
    expect(screen.queryByRole("article", { name: /#(6|8) / })).toBeNull();
    await user.click(within(freshPanel()).getByRole("button", { name: "Close new tickets" }));
    expect(screen.getByRole("button", { name: "New 2", expanded: false })).toBeVisible();
  });

  it("makes a new ticket dragged from the panel onto the background ready, and offers no drop on the panel itself", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(
      withRepo({ "PUT /api/v1/repos/acme/demo/tickets/6/board": json(200, {}) }),
    );
    await others(user);
    fireEvent.dragStart(freshRow("6"), { dataTransfer: dataTransfer() });
    fireEvent.dragOver(freshPanel());
    expect(freshPanel()).not.toHaveClass("drop-target");
    const background = document.querySelector(".relations-canvas") as HTMLElement;
    fireEvent.dragOver(background);
    expect(background).toHaveClass("drop-target");
    fireEvent.drop(background);
    await waitFor(() =>
      expect(
        fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/6/board").map((r) => r.body),
      ).toEqual([{ lane: "ready" }]),
    );
  });

  it("makes a ticket without relations dropped onto the panel new, but takes no ticket with relations", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(
      withRepo({ "PUT /api/v1/repos/acme/demo/tickets/7/board": json(200, {}) }),
    );
    await others(user);
    await openParent(user);
    // #4 (new) and #2 (ready) are related.
    for (const key of ["4", "2"]) {
      fireEvent.dragStart(draggable(key), { dataTransfer: dataTransfer() });
      fireEvent.dragOver(freshPanel());
      expect(freshPanel()).not.toHaveClass("drop-target");
      fireEvent.dragEnd(draggable(key));
    }

    fireEvent.dragStart(draggable("7"), { dataTransfer: dataTransfer() });
    fireEvent.dragOver(freshPanel());
    expect(freshPanel()).toHaveClass("drop-target");
    fireEvent.drop(freshPanel());
    await waitFor(() =>
      expect(
        fake.calls("PUT", "/api/v1/repos/acme/demo/tickets/7/board").map((r) => r.body),
      ).toEqual([{ lane: "new" }]),
    );
  });

  it.each([
    { key: "7", y: 10, mark: "insert-before", before: "acme/demo#7", parent: null },
    { key: "2", y: 90, mark: "insert-after", before: "acme/demo#3", parent: "1" },
    { key: "7", y: 50, mark: "drop-target", before: null, parent: "7" },
  ])("drops a panel row on #$key at $mark", async ({ key, y, mark, before, parent }) => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/tickets/6";
    const fake = fakeApi(
      withRepo({
        ["PUT " + path + "/board"]: json(200, {}),
        ["PATCH " + path]: json(200, {}),
      }),
    );
    await others(user);
    if (key === "2") await openParent(user);
    layOut(key);
    fireEvent.dragStart(freshRow("6"), { dataTransfer: dataTransfer() });
    dragAt("dragover", article(key), y);
    expect(anchor(key)).toHaveClass(mark);
    dragAt("drop", article(key), y);
    // The relation alone makes it ready; only a place in the lane is written besides.
    const writes = [
      ...(parent ? [["PATCH", path, { parent: url(parent) }]] : []),
      ...(before ? [["PUT", path + "/board", { lane: "ready", before }]] : []),
    ];
    const sent = () =>
      fake.requests
        .filter((r) => r.method !== "GET" && r.path !== SEEN)
        .map((r) => [r.method, r.path, r.body]);
    await waitFor(() => expect(sent()).toHaveLength(writes.length));
    await settled("7");
    expect(sent()).toEqual(writes);
  });

  it("moves a panel row to the top of Ready without a visible anchor", async () => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/tickets/6/board";
    const fake = fakeApi(routes({ open: [card("6", "new")] }, { ["PUT " + path]: json(200, {}) }));
    renderApp("/workspaces/acme/task-flow");
    await toggleFresh(user);
    await user.click(screen.getByRole("button", { name: "Move to top of Ready" }));
    await waitFor(() => expect(fake.calls("PUT", path)[0]?.body).toEqual({ lane: "ready" }));
  });

  it("reorders siblings within their lane", async () => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/tickets/3/board";
    const fake = fakeApi(withRepo({ ["PUT " + path]: json(200, {}) }));
    await shown();
    await openParent(user);
    layOut("2");
    const column = anchor("2").parentElement!;
    column.style.rowGap = "16px";
    anchor("2").getBoundingClientRect = () => new DOMRect(0, 116, 260, 100);
    fireEvent.dragStart(draggable("3"), { dataTransfer: dataTransfer() });
    dragAt("dragover", column, 224);
    expect(anchor("2")).not.toHaveClass("insert-after");
    dragAt("dragover", article("2"), 120);
    expect(anchor("2")).toHaveClass("insert-before");
    dragAt("dragover", column, 108);
    expect(anchor("2")).toHaveClass("insert-before");
    dragAt("drop", column, 108);
    await waitFor(() =>
      expect(fake.calls("PUT", path)[0]?.body).toEqual({ lane: "ready", before: "acme/demo#2" }),
    );
  });

  it("keeps distant column space as background and accepts only nearby gaps", async () => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/tickets/6/board";
    const fake = fakeApi(withRepo({ ["PUT " + path]: json(200, {}) }));
    await others(user);
    const column = anchor("7").parentElement!;
    column.style.rowGap = "16px";
    anchor("7").getBoundingClientRect = () => new DOMRect(0, 420, 260, 100);
    fireEvent.dragStart(freshRow("6"), { dataTransfer: dataTransfer() });
    dragAt("dragover", column, 410);
    expect(anchor("7")).toHaveClass("insert-before");
    dragAt("dragover", column, 530);
    expect(anchor("7")).toHaveClass("insert-after");
    dragAt("dragover", column, 50);
    expect(column.closest(".relations-canvas")).toHaveClass("drop-target");
    dragAt("drop", column, 50);
    await waitFor(() => expect(fake.calls("PUT", path)[0]?.body).toEqual({ lane: "ready" }));
  });

  it.each([50, 528])("uses the enclosing parent outside a nested gap at %i", async (y) => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/tickets/6";
    const fake = fakeApi(
      withRepo({
        ["PATCH " + path]: json(200, {}),
        ["PUT " + path + "/board"]: json(200, {}),
      }),
    );
    await others(user);
    await openParent(user);
    const column = anchor("2").parentElement!;
    column.style.rowGap = "16px";
    anchor("2").getBoundingClientRect = () => new DOMRect(0, 420, 260, 100);
    anchor("3").getBoundingClientRect = () => new DOMRect(0, 536, 260, 100);
    fireEvent.dragStart(freshRow("6"), { dataTransfer: dataTransfer() });
    dragAt("drop", column, y);
    await waitFor(() =>
      expect(fake.calls("PATCH", path).map((r) => r.body)).toEqual([{ parent: url("1") }]),
    );
    await settled("7");
    expect(fake.calls("PUT", path + "/board").map((r) => r.body)).toEqual(
      y === 50 ? [] : [{ lane: "ready", before: "acme/demo#3" }],
    );
  });

  it("still names the allowed lanes when reordering a figure card", async () => {
    fakeApi(withRepo());
    await shown();
    layOut("4");
    const column = anchor("4").parentElement!;
    column.style.rowGap = "16px";
    fireEvent.dragStart(draggable("7"), { dataTransfer: dataTransfer() });
    dragAt("dragover", article("4"), 90);
    dragAt("dragover", column, 108);
    expect(anchor("4")).toHaveClass("insert-after", "refused");
    expect(within(anchor("4")).getByRole("status")).toHaveTextContent(
      "Only New or Done tickets can go here",
    );
  });

  it("points to the panel when only unrelated new tickets match", async () => {
    const user = userEvent.setup();
    fakeApi(routes({ open: [card("6", "new")] }));
    renderApp("/workspaces/acme/task-flow");
    await screen.findByRole("button", { name: "New 1", expanded: false });
    expect(screen.getByText("Open New at the top right to see new tickets.")).toBeVisible();
    await toggleFresh(user);
    expect(freshRow("6")).toBeVisible();
    expect(screen.getByText("New tickets are listed in the panel on the right.")).toBeVisible();
  });

  it("refuses a gap among another lane's tickets, says which lanes go there, and keeps saying it after the drag", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(withRepo());
    await others(user);
    layOut("4");
    const ready = freshRow("6");
    fireEvent.dragStart(ready, { dataTransfer: dataTransfer() });
    const over = dragAt("dragover", article("4"), 90);
    expect(over).toBe(true); // not prevented: no drop here
    expect(anchor("4")).toHaveClass("insert-after", "refused");
    expect(within(anchor("4")).getByRole("status")).toHaveTextContent("Drop next to a Ready card");
    fireEvent.dragEnd(ready);
    expect(within(anchor("4")).getByRole("status")).toHaveTextContent("Drop next to a Ready card");
    expect(fake.requests.some((r) => r.method === "PUT" && r.path !== SEEN)).toBe(false);
  });

  it("opens on an empty board and stays open after the first creation", async () => {
    const user = userEvent.setup();
    let created = false;
    const fake = fakeApi(
      withRepo({
        "GET /api/v1/workspaces/acme/board/cards": () =>
          json(200, { items: created ? [card("9", "new")] : [], next_cursor: null }),
        "POST /api/v1/repos/acme/demo/tickets": () => {
          created = true;
          return json(201, card("9", "new"));
        },
      }),
    );
    renderApp("/workspaces/acme/task-flow");
    await user.click(await screen.findByRole("button", { name: "Add ticket" }));
    const dialog = await screen.findByRole("dialog");
    await fill(user, within(dialog).getByRole("textbox", { name: "Title" }), "A new one");
    await user.click(within(dialog).getByRole("button", { name: "Create ticket" }));
    await screen.findByRole("button", { name: "New 1", expanded: true });
    expect(fake.calls("POST", "/api/v1/repos/acme/demo/tickets")[0]?.body).toEqual({
      title: "A new one",
      body: "",
      labels: [],
      lane: "new",
    });
    expect(freshRow("9")).toBeInTheDocument();
  });

  // The shared creation callback reveals a top-level or related ticket.
  it.each([
    { item: "Add ticket", on: "6" },
    { item: "Add parent ticket", on: "2" },
    { item: "Add child ticket", on: "2" },
  ])(
    "clears all filters after successful $item on #$on and reveals the new ticket",
    async ({ item, on }) => {
      const user = userEvent.setup();
      const seed = OTHERS.map((c) =>
        c.key === on
          ? {
              ...c,
              assignee: { name: "owner", assigned_at: "2026-10-14T10:00:00Z" },
              labels: ["bug"],
            }
          : c,
      );
      const source = seed.find((c) => c.key === on)!;
      const made = card("9", item === "Add ticket" ? "new" : "ready");
      const parent = item === "Add parent ticket";
      const child = item === "Add child ticket";
      const after = [
        ...seed.map((c) => {
          if (c.key === on)
            return {
              ...c,
              ...(parent
                ? { parent: ref("9") }
                : child
                  ? { children: [...c.children, ref("9")] }
                  : {}),
            };
          if (parent && c.key === source.parent?.key)
            return { ...c, children: [...c.children.filter((r) => r.key !== on), ref("9")] };
          return c;
        }),
        {
          ...made,
          parent: parent ? source.parent : child ? ref(on) : null,
          children: parent ? [ref(on)] : [],
        },
      ];
      let created = false;
      let related = false;
      const scroll = vi.spyOn(Element.prototype, "scrollIntoView");
      fakeApi(
        withRepo({
          "GET /api/v1/workspaces/acme/board/cards": () =>
            json(200, {
              items: created ? (related ? after : [...seed, made]) : seed,
              next_cursor: null,
            }),
          "POST /api/v1/repos/acme/demo/tickets": () => {
            created = true;
            return json(201, made);
          },
          "PATCH /api/v1/repos/acme/demo/tickets/9": () => {
            if (!parent) related = true;
            return json(200, made);
          },
          [`PATCH /api/v1/repos/acme/demo/tickets/${on}`]: () => {
            related = true;
            return json(200, source);
          },
        }),
      );
      await shown();
      await choose(user, "Assignee", "Owner");
      await choose(user, "Label", "bug");
      await fill(user, screen.getByRole("textbox", { name: "Text" }), `Title of ${on}`);
      if (item === "Add ticket") {
        await toggleFresh(user);
        await user.click(screen.getByRole("button", { name: item }));
      } else await pickFromMenu(user, `Actions of acme/demo#${on}`, item, article(on));
      const dialog = await screen.findByRole("dialog");
      await fill(user, within(dialog).getByRole("textbox", { name: "Title" }), "Different title");
      await user.click(within(dialog).getByRole("button", { name: "Create ticket" }));

      expect(
        await screen.findByRole(item === "Add ticket" ? "link" : "article", {
          name: /acme\/demo#9/,
        }),
      ).toBeInTheDocument();
      expect(screen.getByRole("textbox", { name: "Text" })).toHaveValue("");
      expect(screen.getByRole("combobox", { name: "Assignee" })).toHaveAttribute(
        "placeholder",
        "Assignee: Any",
      );
      expect(screen.getByRole("combobox", { name: "Label" })).toHaveValue("Label: Any");
      // The reveal is consumed once at its final location, not left pending until filters change.
      await waitFor(() =>
        expect(
          scroll.mock.instances.filter(
            (el) => (el as Element).getAttribute("data-ticket") === "acme/demo#9",
          ),
        ).toHaveLength(1),
      );
      if (parent || child)
        expect(anchor("9").parentElement?.closest("[data-ticket]")).toBe(
          anchor(parent ? source.parent!.key : on),
        );
      await fill(user, screen.getByRole("textbox", { name: "Text" }), "no match");
      await user.clear(screen.getByRole("textbox", { name: "Text" }));
      expect(
        scroll.mock.instances.filter(
          (el) => (el as Element).getAttribute("data-ticket") === "acme/demo#9",
        ),
      ).toHaveLength(1);
    },
  );

  it("keeps filters and saved expansion when creation is cancelled or fails", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(
      withRepo({
        "POST /api/v1/repos/acme/demo/tickets": apiError(409, "conflict", "Creation refused."),
      }),
    );
    await shown();
    await fill(user, screen.getByRole("textbox", { name: "Text" }), "Title of 2");
    await pickFromMenu(user, "Actions of acme/demo#2", "Add child ticket", article("2"));
    let dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("textbox", { name: "Text" })).toHaveValue("Title of 2");
    expect(fake.calls("POST", "/api/v1/repos/acme/demo/tickets")).toHaveLength(0);
    await pickFromMenu(user, "Actions of acme/demo#2", "Add child ticket", article("2"));
    dialog = await screen.findByRole("dialog");
    await fill(user, within(dialog).getByRole("textbox", { name: "Title" }), "Different title");
    await user.click(within(dialog).getByRole("button", { name: "Create ticket" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("Creation refused.");
    expect(screen.getByRole("textbox", { name: "Text" })).toHaveValue("Title of 2");
    expect(window.localStorage.getItem("branvil.relations.open.acme")).toBeNull();
  });

  it.each([false, true])(
    "reveals a new child at its parent after the cards are read, with no notice (retry: %s)",
    async (retry) => {
      const user = userEvent.setup();
      const made = card("9", "ready");
      let stage: "before" | "created" | "related" = "before";
      let readingRelated = false;
      let failRead = retry;
      // Each ticket scrolled to, with the frame it stood in then.
      const revealed: [string | null, string | null][] = [];
      vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
        const ticket = this.getAttribute("data-ticket");
        if (ticket)
          revealed.push([
            ticket,
            this.parentElement?.closest("[data-ticket]")?.getAttribute("data-ticket") ?? null,
          ]);
      });
      let releaseRead!: () => void;
      const relatedRead = new Promise<void>((resolve) => {
        releaseRead = resolve;
      });
      const cardsNow = () =>
        stage === "before"
          ? OTHERS
          : stage === "created"
            ? [...OTHERS, made]
            : [
                ...OTHERS.map((c) =>
                  c.key === "1" ? { ...c, children: [...c.children, ref("9")] } : c,
                ),
                { ...made, parent: ref("1") },
              ];
      fakeApi(
        withRepo({
          // The cards with the relation take a while to come: the page renders meanwhile.
          "GET /api/v1/workspaces/acme/board/cards": async () => {
            const items = cardsNow();
            if (stage === "related") {
              readingRelated = true;
              await relatedRead;
              if (failRead) return apiError(503, "unavailable", "Cards unavailable.");
            }
            return json(200, { items, next_cursor: null });
          },
          "POST /api/v1/repos/acme/demo/tickets": () => {
            stage = "created";
            return json(201, made);
          },
          // The cards read after the creation, with #9 on its own, are shown before the relation is written.
          "PATCH /api/v1/repos/acme/demo/tickets/9": async () => {
            await waitFor(() =>
              expect(document.querySelector('[data-ticket="acme/demo#9"]')).not.toBeNull(),
            );
            stage = "related";
            return json(200, {});
          },
        }),
      );
      await others(user);
      await pickFromMenu(user, "Actions of acme/demo#1", "Add child ticket", article("1"));
      const dialog = await screen.findByRole("dialog");
      await fill(user, within(dialog).getByRole("textbox", { name: "Title" }), "Related");
      await user.click(within(dialog).getByRole("button", { name: "Create ticket" }));
      await waitFor(() => expect(readingRelated).toBe(true));
      expect(revealed).toEqual([]);
      await act(async () => releaseRead());
      if (retry) {
        const retryButton = await screen.findByRole("button", { name: "Retry" });
        expect(revealed).toEqual([]);
        failRead = false;
        await user.click(retryButton);
      }
      await waitFor(() => expect(revealed).toEqual([["acme/demo#9", "acme/demo#1"]]));
      expect(anchor("9").parentElement?.closest("[data-ticket]")).toBe(anchor("1"));
      expect(document.querySelector(".rel-feedback")).toBeNull();
    },
  );

  it("shows a new ticket on its own when its relation is refused", async () => {
    const user = userEvent.setup();
    const made = card("9", "ready");
    let created = false;
    const fake = fakeApi(
      withRepo({
        "GET /api/v1/workspaces/acme/board/cards": () =>
          json(200, { items: created ? [...OTHERS, made] : OTHERS, next_cursor: null }),
        "POST /api/v1/repos/acme/demo/tickets": () => {
          created = true;
          return json(201, made);
        },
        "PATCH /api/v1/repos/acme/demo/tickets/9": apiError(409, "conflict", "Refused."),
      }),
    );
    await shown();
    await fill(user, screen.getByRole("textbox", { name: "Text" }), "Title of 4");
    await pickFromMenu(user, "Actions of acme/demo#4", "Add child ticket", article("4"));
    const dialog = await screen.findByRole("dialog");
    await fill(user, within(dialog).getByRole("textbox", { name: "Title" }), "Related");
    await user.click(within(dialog).getByRole("button", { name: "Create ticket" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Refused.");
    expect(await screen.findByRole("article", { name: /^acme\/demo#9 / })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Text" })).toHaveValue("");
    // Nothing is moved after the refused relation.
    expect(fake.requests.some((r) => r.method === "PUT")).toBe(false);
  });

  it.each([
    {
      item: "Add parent ticket",
      on: "2",
      note: "Made as the parent of acme/demo#2, between it and its parent acme/demo#1.",
      writes: [
        ["PATCH", "9", { parent: url("1") }],
        ["PATCH", "2", { parent: url("9") }],
      ],
    },
    {
      item: "Add parent ticket",
      on: "4",
      note: "Made as the parent of acme/demo#4.",
      writes: [["PATCH", "4", { parent: url("9") }]],
    },
    {
      item: "Add child ticket",
      on: "4",
      note: "Made as a child of acme/demo#4.",
      writes: [["PATCH", "9", { parent: url("4") }]],
    },
    {
      item: "Add next ticket",
      on: "4",
      note: "Made as the next ticket after acme/demo#4: it waits for acme/demo#4.",
      writes: [["PATCH", "9", { add_blocked_by: [url("4")] }]],
    },
  ])(
    "$item on #$on makes the new ticket ready and related to it, in order",
    async ({ item, on, note, writes }) => {
      const user = userEvent.setup();
      const fake = fakeApi(
        withRepo({
          "POST /api/v1/repos/acme/demo/tickets": json(201, card("9", "ready")),
          "PATCH /api/v1/repos/acme/demo/tickets/9": json(200, {}),
          "PATCH /api/v1/repos/acme/demo/tickets/2": json(200, {}),
          "PATCH /api/v1/repos/acme/demo/tickets/4": json(200, {}),
        }),
      );
      await shown();
      if (on === "2") await openParent(user);
      await pickFromMenu(user, `Actions of acme/demo#${on}`, item, article(on));
      const dialog = await screen.findByRole("dialog");
      expect(dialog).toHaveTextContent(note);
      await user.click(within(dialog).getByRole("combobox", { name: "Progress" }));
      expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual([
        "Ready",
        "In progress",
      ]);
      await user.click(screen.getByRole("option", { name: "Ready" }));
      await fill(user, within(dialog).getByRole("textbox", { name: "Title" }), "Related");
      await user.click(within(dialog).getByRole("button", { name: "Create ticket" }));
      const sent = () =>
        fake.requests
          .filter((r) => r.method === "PATCH" || r.method === "PUT")
          .map((r) => [r.method, r.path.replace("/api/v1/repos/acme/demo/tickets/", ""), r.body]);
      await waitFor(() => expect(sent()).toHaveLength(writes.length));
      await settled(on);
      expect(sent()).toEqual(writes);
      expect(fake.calls("POST", "/api/v1/repos/acme/demo/tickets")[0]?.body).toMatchObject({
        lane: "ready",
      });
    },
  );
});

it("keeps the selection when Escape closes the menu opened over the task flow on a narrow screen", async () => {
  const restore = narrowScreen();
  try {
    const user = userEvent.setup();
    fakeApi(routes());
    renderApp("/workspaces/acme/task-flow");
    const selected = () => draggable("5").getAttribute("aria-current") === "true";
    await user.click(await screen.findByRole("article", { name: /^acme\/demo#5 / }));
    expect(selected()).toBe(true);
    await user.click(screen.getByRole("button", { name: "Expand the menu" }));
    within(screen.getByRole("navigation", { name: "Main" }))
      .getByRole("link", { name: "Repositories" })
      .focus();
    await user.keyboard("{Escape}");
    expect(screen.getByRole("button", { name: "Expand the menu" })).toHaveFocus();
    expect(selected()).toBe(true);
    // The button's tooltip, shown as it takes the focus back, is dismissed next;
    // then Escape is the task flow's again.
    expect(screen.getByRole("tooltip", { name: "Expand the menu" })).toBeVisible();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("tooltip")).not.toBeInTheDocument());
    expect(selected()).toBe(true);
    await user.keyboard("{Escape}");
    expect(selected()).toBe(false);
  } finally {
    restore();
  }
});

it("retries unavailable assignees on the task flow for a non-owner", async () => {
  const read = unavailable(MEMBERS);
  fakeApi(
    routes(undefined, {
      "GET /api/v1/session": json(200, { ...SESSION, me: MEMBERS.items[1] }),
      "GET /api/v1/members": read.reply,
    }),
  );
  await shown();
  await read.retry();
  await userEvent.click(await screen.findByRole("combobox", { name: "Assignee" }));
  expect(await screen.findByRole("option", { name: "Aiko" })).toBeVisible();
});
