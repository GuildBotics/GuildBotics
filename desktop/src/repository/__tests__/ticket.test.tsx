import { unavailable } from "./retry";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { dictionaries } from "../test/words";
import { apiError, fakeApi, json, renderApp, SESSION } from "../test/fakeApi";
import { fill } from "../../test/fill";
import { choose, pickFromMenu } from "../test/mantine";
import { applyChange } from "../query/events";
import { ticketNamed } from "../views/ticket/Relations";
import { card } from "./fixtures";

const TICKET = "/api/v1/repos/acme/demo/tickets/1";
const at = "2026-10-14T10:00:00.000Z";
const REPO = {
  path: "acme/demo",
  default_branch: "main",
  clone_url: "",
  url: "",
  protected_branches: [],
  labels: ["bug", "docs"],
  upstream: null,
  revision: 1,
};
const EMPTY = json(200, { items: [], next_cursor: null });

/** The routes every ticket page reads, with `extra` over them. */
function ticketRoutes(extra: Record<string, Parameters<typeof fakeApi>[0][string]>) {
  return {
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": json(200, {
      items: [{ name: "acme", lanes: [] }],
      next_cursor: null,
    }),
    "GET /api/v1/admin/diagnostics": json(200, {}),
    "GET /api/v1/repos/acme/demo": json(200, REPO),
    "GET /api/v1/members": EMPTY,
    [`GET ${TICKET}/comments`]: EMPTY,
    [`GET ${TICKET}/pulls`]: EMPTY,
    ...extra,
  };
}

describe("ticket view", () => {
  it.each([true, false])("shows repair badge only for repair tickets (%s)", async (repair) => {
    fakeApi(ticketRoutes({ [`GET ${TICKET}`]: json(200, card("1", "ready", { repair })) }));
    renderApp("/workspaces/acme/repos/demo/tickets/1", "ja");
    await screen.findByText("Title of 1");
    expect(screen.queryByText("修復") !== null).toBe(repair);
  });
  it("refreshes ticket details and linked PRs only on relevant changes", async () => {
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: [
          json(200, card("1", "ready")),
          json(200, card("1", "ready", { title: "New title" })),
        ],
        [`GET ${TICKET}/pulls`]: [
          EMPTY,
          EMPTY,
          json(200, {
            items: [
              {
                url: `${window.location.origin}/workspaces/acme/repos/web/pulls/3`,
                label: "!3",
                title: "Fix login",
                state: "open",
                merged: false,
              },
            ],
            next_cursor: null,
          }),
        ],
      }),
    );
    const { client } = renderApp("/workspaces/acme/repos/demo/tickets/1");
    await screen.findByText("Title of 1");
    act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "2" }, client));
    act(() => applyChange({ kind: "repo", path: "acme/demo" }, client));
    expect(fake.calls("GET", TICKET)).toHaveLength(1);
    act(() => applyChange({ kind: "ticket", path: "ACME/Demo", id: "1" }, client));
    await screen.findByText("New title");
    expect(fake.calls("GET", `${TICKET}/comments`)).toHaveLength(2);
    act(() => applyChange({ kind: "pull", path: "acme/web", id: "3" }, client));
    expect(await screen.findByText("acme/web !3 Fix login")).toBeVisible();
    expect(fake.calls("GET", TICKET)).toHaveLength(2);
  });

  it("shows the system avatar for the author of a repair ticket", async () => {
    fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "ready", { author: "branvil", repair: true })),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const author = await screen.findByText("GuildBotics", { exact: true });
    expect(author.closest(".post-head")?.querySelector("svg.lucide-anvil")).toBeInTheDocument();
    expect(screen.queryByText(/branvil/i)).not.toBeInTheDocument();
  });

  it.each(["en", "ja"] as const)(
    "links and copies comments, scrolling after loading and on fragment/history navigation (%s)",
    async (language) => {
      const comments = ["cmt_1", "cmt_2"].map((id) => ({
        id,
        author: "comment-agent",
        body: id,
        meta: null,
        created_at: at,
        url: "",
        reactions: [],
      }));
      let answer!: (value: ReturnType<typeof json>) => void;
      fakeApi(
        ticketRoutes({
          [`GET ${TICKET}`]: json(200, card("1", "new")),
          [`GET ${TICKET}/comments`]: () =>
            new Promise((resolve) => {
              answer = resolve;
            }),
        }),
      );
      const scroll = vi.spyOn(Element.prototype, "scrollIntoView");
      const user = userEvent.setup();
      const page = "/workspaces/acme/repos/demo/tickets/1";
      renderApp(`${page}#cmt_2`, language);
      await waitFor(() => expect(answer).toBeTypeOf("function"));
      await act(async () => answer(json(200, { items: comments, next_cursor: null })));
      const target = (await screen.findByText("cmt_2")).closest("article")!;
      await waitFor(() => expect(scroll.mock.contexts).toContain(target));
      expect(target).toHaveAttribute("data-target", "true");
      const link = within(target).getByTitle(dictionaries[language]["comment.link"]);
      expect(link).toHaveAttribute("href", `${page}#cmt_2`);
      await user.click(
        within(target).getByRole("button", { name: dictionaries[language]["comment.copyUrl"] }),
      );
      expect(await navigator.clipboard.readText()).toBe(`${window.location.origin}${page}#cmt_2`);
      // Clicking the current fragment again still takes the reader back to it.
      scroll.mockClear();
      await user.click(link);
      expect(scroll.mock.contexts).toContain(target);
      await user.click(
        within(screen.getByText("cmt_1").closest("article")!).getByTitle(
          dictionaries[language]["comment.link"],
        ),
      );
      const first = screen.getByText("cmt_1").closest("article")!;
      expect(scroll.mock.contexts).toContain(first);
      expect(first).toHaveAttribute("data-target", "true");
      expect(target).not.toHaveAttribute("data-target");
      scroll.mockClear();
      act(() => window.history.back());
      await waitFor(() => expect(scroll.mock.contexts).toContain(target));
      scroll.mockClear();
      act(() => {
        window.location.hash = "cmt_1";
        window.dispatchEvent(new HashChangeEvent("hashchange"));
      });
      await waitFor(() => expect(scroll.mock.contexts).toContain(first));
    },
  );

  it("edits a comment, keeps a failed draft, cancels, and confirms permanent deletion", async () => {
    const comment = {
      id: "cmt_1",
      author: "comment-agent",
      body: "Original comment",
      meta: { routing: "suppress" },
      created_at: at,
      url: "",
      reactions: [],
    };
    let comments = [comment];
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`GET ${TICKET}/comments`]: () => json(200, { items: comments, next_cursor: null }),
        [`PATCH ${TICKET}/comments/cmt_1`]: [
          apiError(400, "invalid", "Cannot save."),
          (req) => {
            comments = [{ ...comment, body: (req.body as { body: string }).body }];
            return json(200, comments[0]);
          },
        ],
        [`DELETE ${TICKET}/comments/cmt_1`]: [
          apiError(403, "forbidden", "Cannot delete."),
          () => {
            comments = [];
            return json(204, null);
          },
        ],
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    await user.click(await screen.findByRole("button", { name: "Edit comment" }));
    const body = screen.getByRole("textbox", { name: "Comment body" });
    await user.clear(body);
    await user.type(body, "   ");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    await user.clear(body);
    await fill(user, body, "Edited comment");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Cannot save.");
    expect(body).toHaveValue("Edited comment");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Edited comment")).toBeInTheDocument();
    expect(fake.calls("PATCH", `${TICKET}/comments/cmt_1`)[1]?.body).toEqual({
      body: "Edited comment",
    });
    expect(screen.getByText("Status notice")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit comment" }));
    await user.type(screen.getByRole("textbox", { name: "Comment body" }), " discarded");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByText("Edited comment")).toBeInTheDocument();
    expect(fake.calls("PATCH", `${TICKET}/comments/cmt_1`)).toHaveLength(2);
    await user.click(screen.getByRole("button", { name: "Delete comment" }));
    expect(fake.calls("DELETE", `${TICKET}/comments/cmt_1`)).toHaveLength(0);
    expect(await screen.findByRole("dialog", { name: "Delete comment" })).toHaveTextContent(
      "Delete this comment? This cannot be undone.",
    );
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Cancel" }),
    );
    await user.click(screen.getByRole("button", { name: "Delete comment" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Delete comment" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("Cannot delete.");
    expect(screen.getByText("Edited comment")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete comment" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Delete comment" }),
    );
    await waitFor(() => expect(screen.queryByText("Edited comment")).not.toBeInTheDocument());
  });

  it("offers comment changes only to the author or owner", async () => {
    fakeApi(
      ticketRoutes({
        "GET /api/v1/session": json(200, {
          ...SESSION,
          me: { ...SESSION.me, name: "comment-agent", kind: "agent" },
        }),
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`GET ${TICKET}/comments`]: json(200, {
          items: ["COMMENT-AGENT", "other-agent"].map((author) => ({
            id: author,
            author,
            body: `${author}'s comment`,
            meta: null,
            created_at: at,
            url: "",
            reactions: [],
          })),
          next_cursor: null,
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const mine = (await screen.findByText("COMMENT-AGENT's comment")).closest("article")!;
    const other = screen.getByText("other-agent's comment").closest("article")!;
    expect(within(mine).getByRole("button", { name: "Edit comment" })).toBeInTheDocument();
    expect(within(mine).getByRole("button", { name: "Delete comment" })).toBeInTheDocument();
    expect(within(other).queryByRole("button", { name: "Edit comment" })).not.toBeInTheDocument();
    expect(within(other).queryByRole("button", { name: "Delete comment" })).not.toBeInTheDocument();
  });

  it("chooses one assignee from the avatar menu, replacing the current one, and clears it", async () => {
    const fake = fakeApi(
      ticketRoutes({
        "GET /api/v1/members": json(200, {
          items: [
            { name: "aiko", display_name: "Aiko", kind: "agent", accounts: [], reviewers: [] },
            { name: "mia", display_name: "Mia", kind: "agent", accounts: [], reviewers: [] },
            { name: "ci", display_name: "", kind: "runner", accounts: [], reviewers: [] },
          ],
          next_cursor: null,
        }),
        [`GET ${TICKET}`]: [
          json(200, card("1", "new", { assignee: { name: "aiko" } })),
          json(200, card("1", "new", { assignee: { name: "mia" } })),
          json(200, card("1", "new")),
        ],
        [`PUT ${TICKET}/assignee`]: json(200, {}),
        [`DELETE ${TICKET}/assignee`]: json(200, {}),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    expect(
      await screen.findByRole("button", { name: "Assignee: Aiko — click to change" }),
    ).toBeInTheDocument();
    // Within its repository a ticket reads #1 and its own page has no copy button.
    expect(screen.getByRole("heading", { level: 2 })).toHaveTextContent("#1 Title of 1");
    expect(
      within(document.querySelector(".page-crumb") as HTMLElement).getByRole("link", {
        name: "Ticket management",
      }),
    ).toHaveAttribute("href", "/workspaces/acme/task-flow");
    expect(screen.queryByRole("button", { name: "Copy the ticket's URL" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Assignee: Aiko — click to change" }));
    // Runners take no tickets.
    expect(screen.queryByRole("menuitem", { name: "ci" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("menuitem", { name: "Mia" }));
    await waitFor(() => expect(fake.calls("PUT", `${TICKET}/assignee`)).toHaveLength(1));
    expect(fake.calls("PUT", `${TICKET}/assignee`)[0]?.body).toEqual({ name: "mia" });

    await pickFromMenu(user, "Assignee: Mia — click to change", "No one");
    await waitFor(() => expect(fake.calls("DELETE", `${TICKET}/assignee`)).toHaveLength(1));
    expect(
      await screen.findByRole("button", { name: "Assignee: No one — click to change" }),
    ).toBeInTheDocument();
  });

  it("shows reactions as emoji, names them on hover, and takes back only the signed-in member's own", async () => {
    const comment = {
      id: "cmt_1",
      author: "ken",
      body: "Looks good",
      meta: null,
      created_at: at,
      url: "",
    };
    const reactions = [
      { author: "aiko", reaction: "ack" },
      { author: "ken", reaction: "ack" },
      { author: "owner", reaction: "agree" },
    ];
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`GET ${TICKET}/comments`]: json(200, {
          items: [{ ...comment, reactions }],
          next_cursor: null,
        }),
        [`POST ${TICKET}/reactions`]: json(200, {}),
        [`DELETE ${TICKET}/reactions`]: json(204, null),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const ack = await screen.findByRole("button", { name: "Ack (2)" });
    const agree = screen.getByRole("button", { name: "Agree (1)" });
    expect(ack).toHaveTextContent("✅ 2");
    expect(ack).toHaveAttribute("aria-pressed", "false");
    expect(agree).toHaveAttribute("aria-pressed", "true");
    await user.hover(ack);
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Ack: aiko, ken");
    await user.unhover(ack);
    await user.hover(screen.getByRole("button", { name: "Add a reaction" }));
    expect(await screen.findByRole("tooltip", { name: "Add a reaction" })).toBeInTheDocument();

    // Someone else's reaction is joined; one's own is taken back.
    await user.click(ack);
    await user.click(agree);
    await waitFor(() => expect(fake.calls("DELETE", `${TICKET}/reactions`)).toHaveLength(1));
    expect(fake.calls("POST", `${TICKET}/reactions`)[0]?.body).toEqual({
      target_id: "cmt_1",
      reaction: "ack",
    });
    expect(fake.calls("DELETE", `${TICKET}/reactions`)[0]?.body).toEqual({
      target_id: "cmt_1",
      reaction: "agree",
    });

    // The menu offers every emoji by name, and choosing one's own again takes it back too.
    await user.click(screen.getByRole("button", { name: "Add a reaction" }));
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((i) => [i.getAttribute("aria-label"), i.textContent])).toEqual([
      ["Ack", "✅"],
      ["Agree", "👍"],
      ["Celebrate", "🎉"],
      ["Support", "❤️"],
    ]);
    await user.click(screen.getByRole("menuitem", { name: "Agree" }));
    await waitFor(() => expect(fake.calls("DELETE", `${TICKET}/reactions`)).toHaveLength(2));
    await user.click(screen.getByRole("button", { name: "Add a reaction" }));
    await user.click(await screen.findByRole("menuitem", { name: "Celebrate" }));
    await waitFor(() => expect(fake.calls("POST", `${TICKET}/reactions`)).toHaveLength(2));
    expect(fake.calls("POST", `${TICKET}/reactions`)[1]?.body).toEqual({
      target_id: "cmt_1",
      reaction: "celebrate",
    });
  });

  it("moves a ticket between the four lanes of its workspace's board, which it is never off", async () => {
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: [
          json(200, card("1", "new")),
          json(200, card("1", "ready")),
          json(200, card("1", "done")),
        ],
        [`PUT ${TICKET}/board`]: json(200, {}),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const select = await screen.findByRole("combobox", { name: "Progress" });
    expect(select).toHaveValue("New");

    await user.click(select);
    const options = await screen.findAllByRole("option");
    expect(options.map((o) => o.textContent)).toEqual(["New", "Ready", "In progress", "Done"]);
    await user.click(screen.getByRole("option", { name: "Ready" }));
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Progress" })).toHaveValue("Ready"),
    );
    await choose(user, "Progress", "Done");
    await waitFor(() => expect(fake.calls("PUT", `${TICKET}/board`)).toHaveLength(2));
    expect(fake.calls("PUT", `${TICKET}/board`).map((c) => c.body)).toEqual([
      { lane: "ready" },
      { lane: "done" },
    ]);
  });

  describe("repository", () => {
    const OTHER = { ...REPO, path: "acme/other", labels: ["bug"] };
    const MOVED = "/api/v1/repos/acme/other/tickets/7";
    const moved = card("7", "new", { repository: "acme/other", labels: ["bug"], revision: 3 });
    /** The workspace's repositories, another workspace's, and the moved ticket's reads. */
    const routes = (extra: Parameters<typeof ticketRoutes>[0]) =>
      ticketRoutes({
        "GET /api/v1/repos": json(200, {
          items: [
            REPO,
            OTHER,
            { ...REPO, path: "acme/old", archived: true },
            { ...REPO, path: "beta/x" },
          ],
          next_cursor: null,
        }),
        "GET /api/v1/repos/acme/other": json(200, OTHER),
        [`GET ${MOVED}`]: json(200, moved),
        [`GET ${MOVED}/comments`]: EMPTY,
        [`GET ${MOVED}/pulls`]: EMPTY,
        ...extra,
      });

    it("moves the ticket to another repository of its workspace once confirmed, and shows it at its new address", async () => {
      const fake = fakeApi(
        routes({
          [`GET ${TICKET}`]: json(200, card("1", "new", { labels: ["bug", "docs"], revision: 2 })),
          [`PUT ${TICKET}/repository`]: json(200, { ticket: moved, removed_labels: ["docs"] }),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/tickets/1");
      const select = await screen.findByRole("combobox", { name: "Repository" });
      expect(select).toHaveValue("acme/demo");
      expect(select.closest(".page-meta")).toBeInTheDocument();
      for (const value of screen.queryAllByText("acme/demo", { exact: true })) {
        expect(value).not.toBeVisible();
      }
      await user.click(select);
      expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual([
        "acme/demo",
        "acme/other",
      ]);
      await user.click(screen.getByRole("option", { name: "acme/other" }));
      const en = dictionaries.en;
      expect(await screen.findByRole("dialog", { name: "Move ticket" })).toHaveTextContent(
        `${en["ticket.moveConfirm"].replace("{{key}}", "#1").replaceAll("{{repository}}", "acme/other")} ${en["ticket.moveDropsLabels"].replace("{{repository}}", "acme/other").replace("{{labels}}", "docs")}`,
      );
      await user.click(
        within(await screen.findByRole("dialog")).getByRole("button", { name: "Cancel" }),
      );
      // Declined, it stays.
      expect(fake.calls("PUT", `${TICKET}/repository`)).toEqual([]);
      expect(select).toHaveValue("acme/demo");
      await choose(user, "Repository", "acme/other");
      await user.click(
        within(await screen.findByRole("dialog")).getByRole("button", { name: "Move ticket" }),
      );
      await waitFor(() =>
        expect(window.location.pathname).toBe("/workspaces/acme/repos/other/tickets/7"),
      );
      expect(fake.calls("PUT", `${TICKET}/repository`).map((c) => c.body)).toEqual([
        { repository: "acme/other", revision: 2 },
      ]);
      await waitFor(() =>
        expect(screen.getByRole("combobox", { name: "Repository" })).toHaveValue("acme/other"),
      );
    });

    it("shows the repository as a value when there is nowhere to move the ticket", async () => {
      fakeApi(
        ticketRoutes({
          [`GET ${TICKET}`]: json(200, card("1", "new")),
          "GET /api/v1/repos": json(200, { items: [REPO], next_cursor: null }),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/tickets/1");
      expect(
        (await screen.findByText("acme/demo", { exact: true })).closest(".page-meta"),
      ).toBeInTheDocument();
      expect(screen.queryByRole("combobox", { name: "Repository" })).not.toBeInTheDocument();
    });

    it("shows a ticket opened at the address it moved from at its new address", async () => {
      fakeApi(
        routes({
          [`GET ${TICKET}`]: json(200, moved),
          [`GET ${MOVED}`]: json(200, { ...moved, title: "Ticket at its new address" }),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/tickets/1");
      expect(await screen.findByText("Ticket at its new address")).toBeInTheDocument();
      expect(window.location.pathname).toBe("/workspaces/acme/repos/other/tickets/7");
      expect(screen.getByText("#7")).toBeInTheDocument();
    });

    it.each(["move_upstream_issue", "move_closing_pull", "move_repair"] as const)(
      "says why the ticket is not moved: %s",
      async (code) => {
        fakeApi(
          routes({
            [`GET ${TICKET}`]: json(200, card("1", "new")),
            [`PUT ${TICKET}/repository`]: apiError(409, code, "Ticket 1 cannot be moved."),
          }),
        );
        const user = userEvent.setup();
        renderApp("/workspaces/acme/repos/demo/tickets/1");
        await choose(user, "Repository", "acme/other");
        await user.click(
          within(await screen.findByRole("dialog")).getByRole("button", { name: "Move ticket" }),
        );
        expect(await screen.findByText(dictionaries.en[`ticket.${code}`])).toBeInTheDocument();
        expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/tickets/1");
      },
    );

    it("says, in the shown language, that an archived repository takes no ticket", async () => {
      fakeApi(
        routes({
          [`GET ${TICKET}`]: json(200, card("1", "new")),
          [`PUT ${TICKET}/repository`]: apiError(
            409,
            "repo_archived",
            "Repository acme/other is archived; unarchive it in its settings to change it.",
          ),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/tickets/1", "ja");
      await choose(user, "リポジトリ", "acme/other");
      await user.click(
        within(await screen.findByRole("dialog")).getByRole("button", { name: "チケットを移動" }),
      );
      expect(await screen.findByText(dictionaries.ja["common.repoArchived"])).toBeInTheDocument();
    });

    it("offers no choice for a ticket of an archived repository", async () => {
      fakeApi(
        ticketRoutes({
          "GET /api/v1/repos": json(200, {
            items: [{ ...REPO, archived: true }, OTHER],
            next_cursor: null,
          }),
          [`GET ${TICKET}`]: json(200, card("1", "new")),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/tickets/1");
      await screen.findByRole("combobox", { name: "Progress" });
      expect(screen.queryByRole("combobox", { name: "Repository" })).not.toBeInTheDocument();
    });

    it("offers no choice in a workspace with one repository", async () => {
      fakeApi(
        ticketRoutes({
          "GET /api/v1/repos": json(200, {
            items: [REPO, { ...REPO, path: "beta/x" }],
            next_cursor: null,
          }),
          [`GET ${TICKET}`]: json(200, card("1", "new")),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/tickets/1");
      await screen.findByRole("combobox", { name: "Progress" });
      expect(screen.queryByRole("combobox", { name: "Repository" })).not.toBeInTheDocument();
    });
  });

  it("edits the title and the body in place, each with the revision it was read at", async () => {
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new", { body: "Old body", revision: 4 })),
        [`PATCH ${TICKET}`]: [
          json(200, {
            ticket: card("1", "new", { title: "New title", body: "Old body", revision: 5 }),
            state_changed: false,
          }),
          apiError(409, "conflict", "Changed."),
        ],
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");

    await user.click(await screen.findByRole("heading", { name: "#1 Title of 1" }));
    const title = screen.getByRole("textbox", { name: "Title" });
    await user.clear(title);
    await user.type(title, "New title{Enter}");
    await waitFor(() => expect(fake.calls("PATCH", TICKET)).toHaveLength(1));
    expect(fake.calls("PATCH", TICKET)[0]?.body).toEqual({ title: "New title", revision: 4 });

    await user.click(screen.getByRole("button", { name: "Edit the body" }));
    const body = screen.getByRole("textbox", { name: "Description" });
    expect(body).toHaveValue("Old body");
    await user.clear(body);
    await fill(user, body, "New body");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(fake.calls("PATCH", TICKET)).toHaveLength(2));
    expect(fake.calls("PATCH", TICKET)[1]?.body).toEqual({ body: "New body", revision: 4 });
    // A change by someone else meanwhile is refused and said; the text stays to be redone.
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The ticket was changed by someone else",
    );
    expect(screen.getByRole("textbox", { name: "Description" })).toHaveValue("New body");
  });

  it.each(["title", "body"] as const)(
    "saves the edited %s after changing a label on the same ticket",
    async (field) => {
      let current = card("1", "new", { body: "Old body", revision: 4 });
      const fake = fakeApi(
        ticketRoutes({
          [`GET ${TICKET}`]: () => json(200, current),
          [`PATCH ${TICKET}`]: (req) => {
            const patch = req.body as {
              revision?: number;
              title?: string;
              body?: string;
              add_labels?: string[];
            };
            if (patch.revision !== undefined && patch.revision !== current.revision)
              return apiError(409, "conflict", "Changed.");
            current = {
              ...current,
              [field]: patch[field] ?? current[field],
              labels: patch.add_labels ?? current.labels,
              revision: current.revision + 1,
            };
            return json(200, { ticket: current });
          },
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/tickets/1");
      await user.click(
        field === "title"
          ? await screen.findByRole("heading", { name: "#1 Title of 1" })
          : await screen.findByRole("button", { name: "Edit the body" }),
      );
      const draft = screen.getByRole("textbox", {
        name: field === "title" ? "Title" : "Description",
      });
      await user.clear(draft);
      await fill(user, draft, "My draft");
      const label = within(screen.getByRole("group", { name: "Labels" })).getByRole("checkbox", {
        name: "bug",
      });
      await user.click(label);
      await waitFor(() => expect(label).toBeChecked());
      await user.click(screen.getByRole("button", { name: "Save" }));
      if (field === "title") await screen.findByRole("heading", { name: "#1 My draft" });
      else await screen.findByText("My draft", { selector: "p" });
      expect(
        fake
          .calls("PATCH", TICKET)
          .slice(1)
          .map((call) => call.body),
      ).toEqual([
        { [field]: "My draft", revision: 4 },
        { [field]: "My draft", revision: 5 },
      ]);
    },
  );

  it("preserves the draft when another writer changed the body", async () => {
    const original = card("1", "new", { body: "Old body", revision: 4 });
    const latest = { ...original, body: "Other draft", revision: 5 };
    let current = original;
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: () => json(200, current),
        [`PATCH ${TICKET}`]: apiError(409, "conflict", "Changed."),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    await user.click(await screen.findByRole("button", { name: "Edit the body" }));
    const draft = screen.getByRole("textbox", { name: "Description" });
    await user.clear(draft);
    await fill(user, draft, "My draft");
    current = latest;
    await user.click(screen.getByRole("button", { name: "Save" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The ticket was changed by someone else",
    );
    expect(draft).toHaveValue("My draft");
    expect(fake.calls("PATCH", TICKET).map((call) => call.body)).toEqual([
      { body: "My draft", revision: 4 },
    ]);
  });

  it("closes as completed, or as not planned from the close menu, and reopens", async () => {
    const open = card("1", "new");
    const completed = card("1", "done", { state: "closed", state_reason: "completed" });
    const notPlanned = card("1", "done", { state: "closed", state_reason: "not_planned" });
    const outcomes = [completed, open, notPlanned, open];
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: [open, ...outcomes].map((ticket) => json(200, ticket)),
        [`PATCH ${TICKET}`]: outcomes.map((ticket) => json(200, { ticket, state_changed: true })),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    await user.click(await screen.findByRole("button", { name: "Close" }));
    await user.click(await screen.findByRole("button", { name: "Reopen" }));
    await pickFromMenu(user, "Close with a reason", "Close as not planned");
    await user.click(await screen.findByRole("button", { name: "Reopen" }));
    await waitFor(() => expect(fake.calls("PATCH", TICKET)).toHaveLength(4));
    expect(fake.calls("PATCH", TICKET).map((c) => c.body)).toEqual([
      { state: "closed", state_reason: "completed" },
      { state: "open", state_reason: null },
      { state: "closed", state_reason: "not_planned" },
      { state: "open", state_reason: null },
    ]);
  });

  it("keeps ticket update failures beside the control that submitted them", async () => {
    const ticket = card("1", "ready");
    fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, ticket),
        [`PATCH ${TICKET}`]: [
          apiError(400, "invalid", "Label rejected."),
          apiError(400, "invalid", "Interactive rejected."),
        ],
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const settings = await screen.findByRole("region", { name: "Ticket settings" });
    expect(
      screen
        .getAllByRole("link", { name: "Ticket management" })
        .some((link) => link.getAttribute("href") === "/workspaces/acme/task-flow"),
    ).toBe(true);
    expect(
      await within(screen.getByRole("region", { name: "Comments" })).findByText("No comments yet."),
    ).toBeVisible();
    const labels = within(settings).getByRole("group", { name: "Labels" });
    await user.click(within(labels).getByRole("checkbox", { name: "bug" }));
    expect(await within(labels).findByRole("alert")).toHaveTextContent("Label rejected.");
    const interactive = within(settings).getByRole("switch", { name: /^Interactive/ });
    await user.click(interactive);
    const failure = await within(settings).findByRole("alert");
    expect(failure).toHaveTextContent("Interactive rejected.");
    expect(interactive.closest(".mantine-Stack-root")).toContainElement(failure);
    expect(screen.getAllByRole("alert")).toEqual([failure]);
  });

  it("keeps a failed label entry available for retry", async () => {
    let labels = ["bug"];
    const shown = () => card("1", "new", { labels });
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: () => json(200, shown()),
        [`PATCH ${TICKET}`]: [
          apiError(400, "invalid", "Label rejected."),
          () => {
            labels = ["bug", "UI"];
            return json(200, { ticket: shown(), state_changed: false });
          },
        ],
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const group = within(await screen.findByRole("group", { name: "Labels" }));
    await user.click(group.getByRole("button", { name: "+ New label" }));
    const input = group.getByRole("textbox", { name: "Label name" });
    await user.type(input, "UI{Enter}");
    expect(await group.findByRole("alert")).toHaveTextContent("Label rejected.");
    expect(input).toHaveValue("UI");
    await user.click(group.getByRole("button", { name: "Create and select" }));
    expect(await group.findByRole("checkbox", { name: "UI" })).toBeChecked();
    expect(group.getByRole("checkbox", { name: "bug" })).toBeChecked();
    expect(fake.calls("PATCH", TICKET)[1]?.body).toEqual({
      add_labels: ["UI"],
      define_labels: ["UI"],
    });
  });

  it("toggles the repository's labels on the ticket", async () => {
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new", { labels: ["bug"] })),
        [`PATCH ${TICKET}`]: json(200, { ticket: card("1", "new"), state_changed: false }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const labels = await screen.findByRole("group", { name: "Labels" });
    expect(within(labels).getByRole("checkbox", { name: "bug" })).toBeChecked();
    await user.click(within(labels).getByRole("checkbox", { name: "docs" }));
    await user.click(within(labels).getByRole("checkbox", { name: "bug" }));
    await waitFor(() => expect(fake.calls("PATCH", TICKET)).toHaveLength(2));
    expect(fake.calls("PATCH", TICKET).map((c) => c.body)).toEqual([
      { add_labels: ["docs"] },
      { remove_labels: ["bug"] },
    ]);
  });

  it.each(["en", "ja"] as const)(
    "turns interactive on and off by patching it alone (%s)",
    async (language) => {
      let interactive = false;
      const shown = () => card("1", "new", { interactive });
      const fake = fakeApi(
        ticketRoutes({
          [`GET ${TICKET}`]: () => json(200, shown()),
          [`PATCH ${TICKET}`]: (req) => {
            interactive = (req.body as { interactive: boolean }).interactive;
            return json(200, { ticket: shown(), state_changed: false });
          },
        }),
      );
      const words = dictionaries[language];
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/tickets/1", language);
      const toggle = await screen.findByRole("switch", {
        name: new RegExp(`^${words["ticket.interactive"]}`),
      });
      expect(screen.getByText(words["ticket.interactiveHelp"])).toBeInTheDocument();
      expect(toggle).not.toBeChecked();
      await user.click(toggle);
      await waitFor(() => expect(toggle).toBeChecked());
      await user.click(toggle);
      await waitFor(() => expect(toggle).not.toBeChecked());
      expect(fake.calls("PATCH", TICKET).map((c) => c.body)).toEqual([
        { interactive: true },
        { interactive: false },
      ]);
    },
  );

  it.each(["en", "ja"] as const)(
    "shows interactive as inherited from an ancestor, naming it, and does not let it be turned off (%s)",
    async (language) => {
      const ancestor = {
        ...card("9", "new", { title: "The epic" }),
        state: "open" as const,
        state_reason: null,
      };
      fakeApi(
        ticketRoutes({
          [`GET ${TICKET}`]: json(200, card("1", "new", { interactive_ancestor: ancestor })),
        }),
      );
      const words = dictionaries[language];
      renderApp("/workspaces/acme/repos/demo/tickets/1", language);
      const toggle = await screen.findByRole("switch", {
        name: new RegExp(`^${words["ticket.interactive"]}`),
      });
      expect(toggle).toBeChecked();
      expect(toggle).toBeDisabled();
      expect(screen.queryByText(words["ticket.interactiveHelp"])).not.toBeInTheDocument();
      const link = screen.getByRole("link", { name: "#9 The epic" });
      expect(link).toHaveAttribute("href", "/workspaces/acme/repos/demo/tickets/9");
      const [before, after] = words["ticket.interactiveInherited"].split("{{ticket}}");
      expect(link.parentElement).toHaveTextContent(`${before}#9 The epic${after}`);
    },
  );

  it("names the upstream issue a ticket stands for", async () => {
    const issue = "https://github.com/octo/demo/issues/7";
    const fake = fakeApi(
      ticketRoutes({
        "GET /api/v1/repos/acme/demo": json(200, {
          ...REPO,
          upstream: {
            provider: "github",
            host: "GitHub",
            repository: "octo/demo",
            url: "https://github.com/octo/demo",
            reader: { member: "aiko", chosen: false },
            following: {
              tip: null,
              checked_at: null,
              followed_at: null,
              error: null,
              stopped: null,
            },
          },
        }),
        [`GET ${TICKET}`]: [
          json(200, card("1", "new")),
          json(200, card("1", "new", { upstream_issue: issue })),
        ],
        [`PATCH ${TICKET}`]: json(200, {
          ticket: card("1", "new", { upstream_issue: issue }),
          state_changed: false,
        }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    expect(await screen.findByText("GitHub issue")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit the issue URL" }));
    await fill(user, screen.getByLabelText("Issue URL"), issue);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(fake.calls("PATCH", TICKET)).toHaveLength(1));
    expect(fake.calls("PATCH", TICKET)[0]?.body).toEqual({ upstream_issue: issue });
    expect(await screen.findByRole("link", { name: "octo/demo#7" })).toHaveAttribute("href", issue);
  });

  it("previews a title match across repositories and writes only on confirmation", async () => {
    const shown = card("1", "new");
    const other = card("2", "done", { repository: "acme/web", state: "closed" });
    const cards = "/api/v1/workspaces/acme/board/cards";
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, shown),
        [`GET ${cards}`]: json(200, { items: [card("2", "new"), other], next_cursor: null }),
        [`PATCH ${TICKET}`]: json(200, { ticket: shown, state_changed: false }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const group = within(await screen.findByRole("group", { name: "Blocked by" }));
    await user.click(group.getByRole("button", { name: "Add to Blocked by" }));
    await fill(user, group.getByRole("combobox"), "tle of");
    await user.keyboard("{Enter}");
    const candidate = await screen.findByRole("option", { name: /acme.web#2 Title of 2/ });
    expect(candidate).toHaveTextContent("Closed");
    expect(screen.getByRole("option", { name: /^#2 Title/ })).not.toHaveTextContent("Open");
    expect(fake.calls("GET", cards).some((read) => read.search.includes("state=all"))).toBe(true);
    await user.keyboard("{ArrowDown}{ArrowDown}{ArrowUp}{ArrowDown}{Enter}");
    expect(group.getByRole("link")).toHaveAttribute("href", new URL(other.url).pathname);
    expect(fake.calls("PATCH", TICKET)).toHaveLength(0);
    await user.click(group.getByRole("button", { name: "Add" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", TICKET).map((c) => c.body)).toEqual([
        { add_blocked_by: [other.url] },
      ]),
    );
  });

  it("keeps title matches selectable while the board refreshes", async () => {
    const cards = "/api/v1/workspaces/acme/board/cards";
    const page = json(200, { items: [card("2", "new")], next_cursor: null });
    let finish!: () => void;
    let refreshing = false;
    fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`GET ${cards}`]: ({ search }) =>
          search.includes("state=open") || !refreshing
            ? page
            : new Promise((resolve) => {
                finish = () => resolve(page);
              }),
      }),
    );
    const user = userEvent.setup();
    const { client } = renderApp("/workspaces/acme/repos/demo/tickets/1");
    const group = within(await screen.findByRole("group", { name: "Blocked by" }));
    await user.click(group.getByRole("button", { name: "Add to Blocked by" }));
    await fill(user, group.getByRole("combobox"), "Title");
    const match = await screen.findByRole("option", { name: /#2 Title of 2/ });
    refreshing = true;
    const refresh = client.invalidateQueries({ queryKey: ["board"] });
    await waitFor(() => expect(finish).toBeDefined());
    await user.click(match);
    expect(group.getByRole("link")).toHaveTextContent("#2 Title of 2");
    finish();
    await act(() => refresh);
  });

  it("discards late previews and distinguishes missing tickets from read failures", async () => {
    let answer!: (value: ReturnType<typeof json>) => void;
    let missing!: () => void;
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        "GET /api/v1/repos/acme/demo/tickets/2": () =>
          new Promise((resolve) => {
            answer = resolve;
          }),
        "GET /api/v1/repos/acme/demo/tickets/3": [
          json(200, card("3", "new")),
          () =>
            new Promise((resolve) => {
              missing = () => resolve(apiError(404, "not_found", "Missing"));
            }),
        ],
        "GET /api/v1/repos/acme/demo/tickets/5": apiError(503, "unavailable", "Read failed"),
      }),
    );
    const user = userEvent.setup();
    const { client } = renderApp("/workspaces/acme/repos/demo/tickets/1");
    const group = within(await screen.findByRole("group", { name: "Parent ticket" }));
    await user.click(group.getByRole("button", { name: "Add to Parent ticket" }));
    const input = group.getByRole("combobox");
    const change = (value: string) => fireEvent.change(input, { target: { value } });
    change("2");
    await waitFor(() => expect(answer).toBeDefined());
    await user.click(input);
    await user.keyboard("{Enter}");
    expect(group.getByRole("button", { name: "Add" })).toBeDisabled();
    change(card("3", "new").url);
    await group.findByRole("link", { name: "#3 Title of 3" });
    await act(async () => answer(json(200, card("2", "new"))));
    expect(group.getByRole("link")).toHaveTextContent("#3 Title of 3");
    const refresh = client.invalidateQueries({ queryKey: ["repo", "acme/demo", "ticket", "3"] });
    await waitFor(() => expect(group.getByRole("button", { name: "Add" })).toBeDisabled());
    missing();
    await act(() => refresh);
    await group.findByText("Ticket not found.");
    change("2");
    await group.findByRole("link", { name: "#2 Title of 2" });
    change("5");
    expect(group.queryByRole("link")).toBeNull();
    expect(group.getByRole("button", { name: "Add" })).toBeDisabled();
    await group.findByText("Read failed");
    await user.click(group.getByRole("button", { name: "Cancel" }));
    expect(fake.calls("PATCH", TICKET)).toHaveLength(0);
  });

  it("shows the relations from both sides and changes each on the ticket that stores it", async () => {
    const ref = (key: string, state: "open" | "closed" = "open", repository = "acme/demo") => ({
      ...card(key, "new", { repository }),
      state,
      state_reason: null,
    });
    const shown = card("1", "new", {
      parent: ref("9"),
      children: [ref("2", "closed"), ref("3")],
      blocked_by: [ref("4", "open", "acme/web")],
      blocks: [],
    });
    const done = json(200, { ticket: shown, state_changed: false });
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, shown),
        [`PATCH ${TICKET}`]: done,
        "PATCH /api/v1/repos/acme/demo/tickets/3": done,
        "GET /api/v1/workspaces/acme/board/cards": EMPTY,
        "GET /api/v1/repos/acme/demo/tickets/5": json(200, ref("5")),
        "GET /api/v1/repos/acme/web/tickets/6": json(200, ref("6", "open", "acme/web")),
        "PATCH /api/v1/repos/acme/demo/tickets/5": done,
        "PATCH /api/v1/repos/acme/web/tickets/6": done,
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const group = async (name: string) => within(await screen.findByRole("group", { name }));
    expect(
      (await group("Parent ticket")).getByRole("link", { name: "#9 Title of 9" }),
    ).toHaveAttribute("href", "/workspaces/acme/repos/demo/tickets/9");
    // A parent is set already: only taking it off is offered.
    expect(
      (await group("Parent ticket")).queryByRole("button", { name: "Add to Parent ticket" }),
    ).not.toBeInTheDocument();
    expect((await group("Child tickets")).getByText("1/2 closed")).toBeInTheDocument();
    expect(
      (await group("Blocked by")).getByRole("link", { name: "acme/web#4 Title of 4" }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "It can be moved to In progress once every ticket it is blocked by is closed.",
      ),
    ).toBeInTheDocument();
    expect((await group("Blocks")).getByText("none")).toBeInTheDocument();

    // A child names its parent: adding and removing one writes the child.
    await user.click(
      (await group("Child tickets")).getByRole("button", { name: "Add to Child tickets" }),
    );
    await fill(user, screen.getByLabelText("Ticket to add to Child tickets"), "nope");
    expect(await screen.findByText("No matching tickets")).toBeVisible();
    expect(screen.getByRole("button", { name: "Add" })).toBeDisabled();
    await user.clear(screen.getByLabelText("Ticket to add to Child tickets"));
    await fill(user, screen.getByLabelText("Ticket to add to Child tickets"), "#5");
    await screen.findByRole("link", { name: "#5 Title of 5" });
    await user.click(screen.getByRole("button", { name: "Add" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/5")).toHaveLength(1),
    );
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/5")[0]?.body).toEqual({
      parent: shown.url,
    });
    await user.click(screen.getByRole("button", { name: "Remove #3 from Child tickets" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/3")).toHaveLength(1),
    );
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo/tickets/3")[0]?.body).toEqual({
      parent: null,
    });

    // This ticket names its parent and its blockers; a ticket it blocks names it.
    await user.click(screen.getByRole("button", { name: "Remove #9 from Parent ticket" }));
    await user.click(screen.getByRole("button", { name: "Remove acme/web#4 from Blocked by" }));
    await waitFor(() => expect(fake.calls("PATCH", TICKET)).toHaveLength(2));
    expect(fake.calls("PATCH", TICKET).map((c) => c.body)).toEqual([
      { parent: null },
      { remove_blocked_by: [shown.blocked_by[0]?.url] },
    ]);
    await user.click((await group("Blocks")).getByRole("button", { name: "Add to Blocks" }));
    await fill(user, screen.getByLabelText("Ticket to add to Blocks"), "acme/web#6");
    await screen.findByRole("link", { name: "acme/web#6 Title of 6" });
    await user.click(screen.getByRole("button", { name: "Add" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", "/api/v1/repos/acme/web/tickets/6")).toHaveLength(1),
    );
    expect(fake.calls("PATCH", "/api/v1/repos/acme/web/tickets/6")[0]?.body).toEqual({
      add_blocked_by: [shown.url],
    });
  });

  it.each([
    { relations: "no relation", blocks: [], offered: ["New", "Ready", "In progress", "Done"] },
    {
      relations: "a relation",
      blocks: [
        {
          url: card("2", "ready").url,
          repository: "acme/demo",
          key: "2",
          title: "Waiting",
          state: "open" as const,
        },
      ],
      offered: ["Ready", "In progress", "Done"],
    },
  ])("offers $offered as the progress of a ticket with $relations", async ({ blocks, offered }) => {
    fakeApi(ticketRoutes({ [`GET ${TICKET}`]: json(200, card("1", "ready", { blocks })) }));
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    await user.click(await screen.findByRole("combobox", { name: "Progress" }));
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(offered);
  });

  it("says why a parent with open children is not closed as completed", async () => {
    fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`PATCH ${TICKET}`]: apiError(409, "children_open", "Ticket 1 has open child tickets."),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    await user.click(await screen.findByRole("button", { name: "Close" }));
    const failure = await screen.findByRole("alert");
    expect(failure).toHaveTextContent(
      "It can be closed as completed once every child ticket is closed.",
    );
    expect(
      screen.getByRole("button", { name: "Close" }).closest(".mantine-Stack-root"),
    ).toContainElement(failure);
  });
});

describe("naming a related ticket", () => {
  const ticket = card("1", "new");
  const base = window.location.origin;
  it("takes #number, repository#number, or a URL of this Branvil", () => {
    expect(ticketNamed(" #12 ", ticket)).toEqual({
      repo: "acme/demo",
      key: "12",
      url: `${base}/workspaces/acme/repos/demo/tickets/12`,
    });
    expect(ticketNamed("12", ticket)?.key).toBe("12");
    expect(ticketNamed("acme/web#3", ticket)).toEqual({
      repo: "acme/web",
      key: "3",
      url: `${base}/workspaces/acme/repos/web/tickets/3`,
    });
    expect(ticketNamed(`${base}/workspaces/acme/repos/web/tickets/3`, ticket)?.url).toBe(
      `${base}/workspaces/acme/repos/web/tickets/3`,
    );
  });
  it("names nothing else", () => {
    for (const text of [
      "",
      "#0",
      "#012",
      "acme/demo#",
      "https://github.com/acme/demo/issues/3",
      `${base}/workspaces/acme/repos/demo/pulls/3`,
      "acme demo#3",
    ]) {
      expect(ticketNamed(text, ticket), text).toBeNull();
    }
  });
});

describe("attaching files", () => {
  const ATTACH = "/api/v1/repos/acme/demo/attachments";
  const image = (name: string, type = "image/png") =>
    new File([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], name, { type });
  const url = (name: string) =>
    `/api/v1/repos/acme%2Fdemo/attachments/atc_${encodeURIComponent(name)}`;
  /** The stored attachment of the file the request names. */
  const stored = (req: { search: string }) => {
    const name = new URLSearchParams(req.search).get("name") ?? "";
    return json(201, {
      id: `atc_${name}`,
      name,
      media_type:
        name === "__init__.py" || name === "b.png" ? "application/octet-stream" : "image/png",
      size: 4,
      url: url(name),
      created_at: at,
    });
  };

  it("puts a pasted, a dropped, and a chosen file where the cursor is, and comments only once each is stored", async () => {
    let answer!: (value: ReturnType<typeof json>) => void;
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`POST ${ATTACH}`]: [
          (req) =>
            new Promise((resolve) => {
              answer = () => resolve(stored(req));
            }),
          stored,
        ],
        [`POST ${TICKET}/comments`]: json(201, {
          id: "cmt_1",
          author: "owner",
          body: "",
          meta: null,
          created_at: at,
          url: "",
          reactions: [],
        }),
      }),
    );
    const user = userEvent.setup();
    const { container } = renderApp("/workspaces/acme/repos/demo/tickets/1");
    const field = (await screen.findByRole("textbox", {
      name: "New comment",
    })) as HTMLTextAreaElement;
    await user.type(field, "Look: X done");

    // A pasted image replaces the selection; a placeholder holds its place while it uploads.
    field.setSelectionRange(6, 7);
    const shot = image("shot.png");
    fireEvent.paste(field, { clipboardData: { files: [shot], types: ["Files"] } });
    expect(field.value).toMatch(/^Look: !\[Uploading shot\.png…\]\(#upload-\d+\) done$/);
    expect(field.selectionStart).toBe(field.value.length - " done".length);
    expect(screen.getByRole("status")).toHaveTextContent("Uploading files…");
    expect(screen.getByRole("button", { name: "Comment" })).toBeDisabled();
    // Typing goes on meanwhile.
    await user.type(field, "!");
    await waitFor(() => expect(answer).toBeTypeOf("function"));
    await act(async () => answer(json(201, {})));
    expect(field).toHaveValue(`Look: ![shot.png](${url("shot.png")}) done!`);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    const sent = fake.calls("POST", ATTACH)[0];
    expect(sent?.body).toBe(shot);
    expect(sent?.search).toBe("?name=shot.png");
    expect(sent?.headers["Content-Type"]).toBe("image/png");
    expect(sent?.headers["Idempotency-Key"]).toBeUndefined();

    // Dropped files go in at the cursor in their order, one per line.
    field.setSelectionRange(0, 0);
    fireEvent.drop(field, {
      dataTransfer: { files: [image("a.png"), image("b.png")], types: ["Files"] },
    });
    await waitFor(() =>
      expect(field).toHaveValue(
        `![a.png](${url("a.png")})\n[b.png](${url("b.png")})Look: ![shot.png](${url("shot.png")}) done!`,
      ),
    );

    // So does a chosen one.
    const end = field.value.length - " done!".length;
    field.setSelectionRange(end, end);
    await user.upload(
      container.querySelector("input[type=file]") as HTMLInputElement,
      new File(["pass"], "__init__.py"),
    );
    await waitFor(() =>
      expect(field.value.endsWith(`)[\\_\\_init\\_\\_.py](${url("__init__.py")}) done!`)).toBe(
        true,
      ),
    );
    expect(container.querySelector("input[type=file]")).not.toHaveAttribute("accept");

    const posted = field.value;
    await user.click(screen.getByRole("button", { name: "Comment" }));
    await waitFor(() => expect(fake.calls("POST", `${TICKET}/comments`)).toHaveLength(1));
    expect(fake.calls("POST", `${TICKET}/comments`)[0]?.body).toEqual({ body: posted });
  });

  it("keeps the cursor where it is when uploads before it finish together, and drops a failed one's line", async () => {
    const answers: (() => void)[] = [];
    const held = (req: { search: string }) =>
      new Promise<ReturnType<typeof stored>>((resolve) => answers.push(() => resolve(stored(req))));
    fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new")),
        [`POST ${ATTACH}`]: [held, held, apiError(400, "invalid", "Invalid name."), stored],
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    const field = (await screen.findByRole("textbox", {
      name: "New comment",
    })) as HTMLTextAreaElement;
    await user.type(field, "Text");
    field.setSelectionRange(0, 0);
    fireEvent.drop(field, {
      dataTransfer: { files: [image("a.png"), image("b.png")], types: ["Files"] },
    });
    field.setSelectionRange(field.value.length, field.value.length);
    await waitFor(() => expect(answers).toHaveLength(2));
    await act(async () => answers.forEach((answer) => answer()));
    expect(field).toHaveValue(`![a.png](${url("a.png")})\n[b.png](${url("b.png")})Text`);
    expect(field.selectionStart).toBe(field.value.length);

    const before = field.value;
    field.setSelectionRange(0, 0);
    fireEvent.drop(field, {
      dataTransfer: { files: [image("x.svg", "image/svg+xml"), image("c.png")], types: ["Files"] },
    });
    await waitFor(() => expect(field).toHaveValue(`![c.png](${url("c.png")})${before}`));
  });

  it.each(["en", "ja"] as const)(
    "says why a file was not attached and leaves the text as it was (%s)",
    async (language) => {
      const words = dictionaries[language];
      const comment = {
        id: "cmt_1",
        author: "owner",
        body: "Before",
        meta: null,
        created_at: at,
        url: "",
        reactions: [],
      };
      const fake = fakeApi(
        ticketRoutes({
          [`GET ${TICKET}`]: json(200, card("1", "new")),
          [`GET ${TICKET}/comments`]: json(200, { items: [comment], next_cursor: null }),
          [`POST ${ATTACH}`]: [
            apiError(400, "invalid", "Invalid name."),
            apiError(413, "too_large", "Too large."),
            apiError(500, "internal", "Disk full."),
          ],
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/tickets/1", language);
      await user.click(await screen.findByRole("button", { name: words["comment.edit"] }));
      const field = screen.getByRole("textbox", {
        name: words["comment.body"],
      }) as HTMLTextAreaElement;
      for (const said of [words["attach.invalid"], words["attach.tooLarge"], "Disk full."]) {
        fireEvent.paste(field, {
          clipboardData: { files: [image("x.svg", "image/svg+xml")], types: ["Files"] },
        });
        expect(await screen.findByRole("alert")).toHaveTextContent(said);
        expect(field).toHaveValue("Before");
      }
      // A paste with text is text, even with a picture of it.
      fireEvent.paste(field, {
        clipboardData: { files: [image("cells.png")], types: ["text/plain", "Files"] },
      });
      expect(fake.calls("POST", ATTACH)).toHaveLength(3);
    },
  );

  it("writes a file name that would break the Markdown as harmless alt text, and saves the body once stored", async () => {
    const fake = fakeApi(
      ticketRoutes({
        [`GET ${TICKET}`]: json(200, card("1", "new", { body: "Body", revision: 2 })),
        [`POST ${ATTACH}`]: stored,
        [`PATCH ${TICKET}`]: json(200, { ticket: card("1", "new"), state_changed: false }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    await user.click(await screen.findByRole("button", { name: "Edit the body" }));
    const field = screen.getByRole("textbox", { name: "Description" }) as HTMLTextAreaElement;
    field.setSelectionRange(4, 4);
    const name = "a]b[c\\d\ne.png";
    fireEvent.drop(field, { dataTransfer: { files: [image(name)], types: ["Files"] } });
    await waitFor(() => expect(field).toHaveValue(`Body![a&#93;b&#91;c\\\\d e.png](${url(name)})`));
    expect(fake.calls("POST", ATTACH)[0]?.search).toBe(`?${new URLSearchParams({ name })}`);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", TICKET)[0]?.body).toEqual({
        body: `Body![a&#93;b&#91;c\\\\d e.png](${url(name)})`,
        revision: 2,
      }),
    );
  });
});

it.each(["members", "repository"])("retries unavailable %s on the ticket", async (resource) => {
  const members = resource === "members";
  const read = unavailable(members ? { items: [SESSION.me], next_cursor: null } : REPO);
  fakeApi(
    ticketRoutes({
      [`GET ${TICKET}`]: json(200, card("1", "new")),
      [members ? "GET /api/v1/members" : "GET /api/v1/repos/acme/demo"]: read.reply,
    }),
  );
  renderApp("/workspaces/acme/repos/demo/tickets/1");
  await read.retry();
  if (members) {
    await userEvent.click(await screen.findByRole("button", { name: /^Assignee:/ }));
    expect(await screen.findByRole("menuitem", { name: /^Owner/i })).toBeVisible();
  } else {
    expect(await screen.findByRole("checkbox", { name: "bug" })).toBeEnabled();
  }
});
