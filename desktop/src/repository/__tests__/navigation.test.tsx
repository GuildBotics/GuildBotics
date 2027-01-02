import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { applyChange } from "../query/events";
import { fakeApi, json, renderApp, SESSION } from "../test/fakeApi";
import { choose, pickFromMenu } from "../test/mantine";
import { narrowScreen } from "../test/media";
import { workspaceInitials } from "../components/Sidebar";
import { card } from "./fixtures";

const page = (items: unknown[]) => json(200, { items, next_cursor: null });
const workspace = (name: string) => ({ name, lanes: ["new"] });

function setup(empty = false, configured = false, extra: Parameters<typeof fakeApi>[0] = {}) {
  const routes: Parameters<typeof fakeApi>[0] = {
    "GET /api/v1/session": json(200, SESSION),
    "GET /-/guildbotics/api/config/status": json(200, {
      project_file_exists: configured,
      branvil_available: true,
    }),
    "GET /api/v1/workspaces": page(empty ? [] : [workspace("acme"), workspace("beta")]),
    "GET /api/v1/admin/diagnostics": json(200, {}),
    "GET /api/v1/members": page([]),
    "GET /api/v1/repos": page([]),
    "GET /api/v1/repos/acme/demo/tickets/1": json(200, card("1", "new")),
    "POST /-/guildbotics/api/workspace/storage": json(200, { workspace_name: "gamma" }),
  };
  for (const name of ["acme", "beta", "gamma"]) {
    routes[`GET /api/v1/workspaces/${name}`] = json(200, workspace(name));
    routes[`GET /api/v1/workspaces/${name}/board/cards`] = page([]);
    routes[`GET /api/v1/workspaces/${name}/owner-pulls`] = json(200, { items: [] });
  }
  return fakeApi({ ...routes, ...extra });
}

async function expectStart(name: string) {
  await waitFor(() => expect(window.location.pathname).toBe(`/workspaces/${name}/task-flow`));
  const nav = await screen.findByRole("navigation", { name: "Main" });
  await within(nav).findByRole("link", { name: "Ticket management", current: "page" });
}

describe("workspace navigation", () => {
  it("waits for the new workspace configuration before accepting a description", async () => {
    let release!: (value: ReturnType<typeof json>) => void;
    const config = new Promise<ReturnType<typeof json>>((resolve) => {
      release = resolve;
    });
    const fake = setup(false, false, { "GET /-/guildbotics/api/config/status": () => config });
    renderApp("/workspaces/acme/setup");
    await waitFor(() =>
      expect(fake.calls("GET", "/-/guildbotics/api/config/status")).toHaveLength(1),
    );
    expect(screen.queryByLabelText("Project description")).not.toBeInTheDocument();
    release(json(200, { workspace: "/acme", workspace_name: "acme", project_file_exists: false }));
    expect(await screen.findByLabelText("Project description")).toBeVisible();
  });

  it.each(["workspaces", "config"])(
    "waits for %s before offering first setup",
    async (resource) => {
      let failed = true;
      setup(true, false, {
        "GET /-/guildbotics/api/config/status": () =>
          failed && resource === "config"
            ? json(503, {})
            : json(200, { workspace: null, project_file_exists: false, branvil_available: true }),
        "GET /api/v1/workspaces": () =>
          failed && resource === "workspaces" ? json(503, {}) : page([]),
      });
      renderApp("/setup");
      const retry = await screen.findByRole("button", { name: "Retry" });
      expect(screen.queryByRole("button", { name: "New workspace" })).not.toBeInTheDocument();
      expect(screen.queryByLabelText("Project description")).not.toBeInTheDocument();
      failed = false;
      await userEvent.click(retry);
      expect(await screen.findByRole("button", { name: "New workspace" })).toBeVisible();
    },
  );

  it("creates a workspace before accepting input in first setup", async () => {
    const fake = setup(true, false, {
      "GET /-/guildbotics/api/config/status": json(200, {
        project_file_exists: false,
        branvil_available: true,
        workspace: null,
      }),
    });
    const user = userEvent.setup();
    renderApp("/setup");
    await screen.findByRole("heading", { name: "First setup" });
    expect(screen.queryByLabelText("Project description")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Next" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "New workspace" }));
    const dialog = await screen.findByRole("dialog", { name: "New workspace" });
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "gamma");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/gamma/setup"));
    expect(fake.calls("POST", "/-/guildbotics/api/workspace/storage")).toMatchObject([
      { body: { action: "create", name: "gamma" } },
    ]);
  });

  it.each(["home", "switch", "create from sidebar", "create from home"] as const)(
    "opens the task flow for %s",
    async (entry) => {
      const fake = setup(entry === "create from home");
      window.localStorage.setItem("branvil.workspace", "beta");
      const user = userEvent.setup();
      const historyLength = window.history.length;
      renderApp(
        entry === "home" || entry === "create from home"
          ? "/workspaces"
          : entry === "switch"
            ? "/workspaces/acme/task-flow"
            : "/settings/repositories/notifications",
      );

      if (entry === "switch") {
        await choose(user, "Workspace", "beta");
      } else if (entry.startsWith("create")) {
        if (entry === "create from sidebar") await choose(user, "Workspace", "+ New workspace…");
        else await user.click(await screen.findByRole("button", { name: "New workspace" }));
        const dialog = await screen.findByRole("dialog", { name: "New workspace" });
        await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "gamma");
        await user.click(within(dialog).getByRole("button", { name: "Create" }));
        await waitFor(() =>
          expect(fake.calls("POST", "/-/guildbotics/api/workspace/storage")).toHaveLength(1),
        );
      }
      const target = entry.startsWith("create") ? "gamma" : "beta";
      await expectStart(target);
      expect(window.localStorage.getItem("branvil.workspace")).toBe(target);
      if (entry === "home") expect(window.history.length).toBe(historyLength);
    },
  );

  it.each([
    [
      "task flow",
      "/workspaces/acme/task-flow",
      "/workspaces/beta/task-flow",
      "Ticket management",
      "Ticket management",
    ],
    [
      "pull requests",
      "/workspaces/acme/pulls",
      "/workspaces/beta/pulls",
      "Repositories",
      "Repositories",
    ],
    [
      "settings",
      "/settings/repositories/notifications",
      "/workspaces/beta/settings/repositories/notifications",
      "Notifications",
      "Notifications",
    ],
    [
      "repository settings",
      "/workspaces/acme/repos/demo/settings",
      "/workspaces/beta/settings/repositories",
      "Repositories",
      "Repositories",
    ],
    [
      "ticket",
      "/workspaces/acme/repos/demo/tickets/1",
      "/workspaces/beta/task-flow",
      "Ticket management",
      "Ticket management",
    ],
    [
      "repository",
      "/workspaces/acme/repos/demo",
      "/workspaces/beta/pulls",
      "Repositories",
      "Repositories",
    ],
    [
      "pull request",
      "/workspaces/acme/repos/demo/pulls/1",
      "/workspaces/beta/task-flow",
      "Ticket management",
      "Repositories",
    ],
    [
      "commit",
      "/workspaces/acme/repos/demo/commits/abc123",
      "/workspaces/beta/task-flow",
      "Ticket management",
      "Repositories",
    ],
    [
      "job",
      "/workspaces/acme/repos/demo/jobs/att_1",
      "/workspaces/beta/task-flow",
      "Ticket management",
      "Repositories",
    ],
  ])(
    "shows the current location and switches from %s to the expected page",
    async (_, from, to, active, current) => {
      setup();
      // Global settings use the remembered workspace.
      window.localStorage.setItem("branvil.workspace", "acme");
      renderApp(from);
      const name = from.includes("/settings") ? "Settings sections" : "Main";
      const before = await screen.findByRole("navigation", { name });
      if (current) await within(before).findByRole("link", { name: current, current: "page" });
      expect(
        within(before)
          .queryAllByRole("link", { current: "page" })
          .map((link) => link.textContent.trim()),
      ).toEqual(current ? [current] : []);
      await choose(userEvent.setup(), "Workspace", "beta");
      await waitFor(() => expect(window.location.pathname).toBe(to));
      const nav = screen.getByRole("navigation", { name });
      expect(
        await within(nav).findByRole("link", { name: active, current: "page" }),
      ).toHaveAttribute("aria-current", "page");
      expect(window.localStorage.getItem("branvil.workspace")).toBe("beta");
    },
  );

  it("links to the task flow, timeline, repositories, notes, and settings", async () => {
    setup();
    renderApp("/workspaces/acme/task-flow");
    const nav = await screen.findByRole("navigation", { name: "Main" });
    const flow = within(nav).getByRole("link", { name: "Ticket management" });
    expect(flow).toHaveAttribute("href", "/workspaces/acme/task-flow");
    expect(flow).toHaveAttribute("aria-current", "page");
    expect(await screen.findByText("No tickets to show.")).toBeInTheDocument();
    // The timeline sits beside the task flow: one shows order, the other time.
    expect(within(nav).getByRole("link", { name: "Timeline" })).toHaveAttribute(
      "href",
      "/workspaces/acme/timeline",
    );
    expect(within(nav).getByRole("link", { name: "Repositories" })).toHaveAttribute(
      "href",
      "/workspaces/acme/pulls",
    );
    expect(within(nav).getByRole("link", { name: "Notes" })).toHaveAttribute(
      "href",
      "/workspaces/acme/notes",
    );
    expect(
      within(nav)
        .getAllByRole("link")
        .map((link) => link.textContent.trim()),
    ).toEqual([
      "Notifications",
      "Members",
      "Machines",
      "Ticket management",
      "Timeline",
      "Repositories",
      "Notes",
      "Automation",
      "Logs",
      "Settings",
    ]);
  });
});

it("switches workspaces within settings even when storage cannot save the selection", async () => {
  setup();
  const save = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("Storage disabled");
  });
  try {
    renderApp("/settings/repositories/notifications");
    await choose(userEvent.setup(), "Workspace", "beta");
    await waitFor(() =>
      expect(window.location.pathname).toBe("/workspaces/beta/settings/repositories/notifications"),
    );
    expect(screen.getByRole("combobox", { name: "Workspace" })).toHaveValue("beta");
  } finally {
    save.mockRestore();
  }
});

it.each(["/acme/-/relations", "/acme/-/board"])(
  "shows the removed URL %s as not found without redirecting",
  async (path) => {
    const fake = setup();
    renderApp(path);
    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
    expect(window.location.pathname).toBe(path);
    expect(fake.calls("GET", "/api/v1/workspaces/acme/board/cards")).toHaveLength(0);
  },
);

describe("shared navigation", () => {
  it.each([
    ["/", "/members"],
    ["/members", "/members"],
    ["/service", "/service"],
    ["/overview", "/service"],
    ["/commands", "/commands"],
    ["/diagnostics", "/diagnostics"],
    ["/setup?section=members&tab=patrol#focus", "/setup?section=members&tab=patrol#focus"],
    ["/settings/repositories/notifications", "/settings/repositories/notifications"],
  ])("opens %s in the remembered workspace after the list loads", async (entry, target) => {
    let release!: (value: ReturnType<typeof json>) => void;
    const list = new Promise<ReturnType<typeof json>>((resolve) => {
      release = resolve;
    });
    const fake = fakeApi({
      "GET /-/guildbotics/api/config/status": json(200, {
        branvil_available: true,
        project_file_exists: true,
        workspace_name: "acme",
      }),
      "GET /api/v1/workspaces": () => list,
    });
    window.localStorage.setItem("branvil.workspace", "beta");
    renderApp(entry);
    await waitFor(() => expect(fake.calls("GET", "/api/v1/workspaces")).toHaveLength(1));
    expect(window.location.pathname + window.location.search + window.location.hash).toBe(entry);
    expect(fake.calls("GET", "/-/guildbotics/api/team")).toHaveLength(0);
    const main = screen.getByRole("complementary");
    expect(within(main).queryByRole("link", { name: "Ticket management" })).not.toBeInTheDocument();
    release(page([workspace("acme"), workspace("beta")]));
    await waitFor(() =>
      expect(window.location.pathname + window.location.search + window.location.hash).toBe(
        "/workspaces/beta" + target,
      ),
    );
    if (entry.startsWith("/setup") || entry.startsWith("/settings/")) {
      await screen.findByRole("navigation", { name: "Settings sections" });
      expect(screen.queryByRole("navigation", { name: "Main" })).toBeNull();
      expect(await screen.findByRole("combobox", { name: "Workspace" })).toHaveValue("beta");
      await waitFor(() => expect(fake.calls("GET", "/-/guildbotics/api/team")).toHaveLength(1));
      expect(
        fake.calls("GET", "/-/guildbotics/api/team")[0]?.headers["X-GuildBotics-Workspace"],
      ).toBe("beta");
    }
  });

  it("keeps the remembered workspace until a failed list can be retried", async () => {
    fakeApi({
      "GET /-/guildbotics/api/config/status": json(200, {
        branvil_available: true,
        project_file_exists: true,
        workspace_name: "acme",
      }),
      "GET /api/v1/workspaces": [
        json(503, {}),
        json(503, {}),
        json(503, {}),
        page([workspace("acme"), workspace("beta")]),
      ],
    });
    window.localStorage.setItem("branvil.workspace", "beta");
    renderApp("/setup");
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(window.location.pathname).toBe("/setup");
    expect(window.localStorage.getItem("branvil.workspace")).toBe("beta");
    await userEvent.click(retry);
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/beta/setup"));
  });

  it("shows the same Machines icon in the main and settings sidebars", async () => {
    setup(false, true);
    renderApp("/workspaces/acme/task-flow");
    const main = within(await screen.findByRole("navigation", { name: "Main" }));
    const icon = main.getByRole("link", { name: "Machines" }).querySelector("svg");
    expect(icon).toBeVisible();
    await userEvent.click(main.getByRole("link", { name: "Settings" }));
    const settings = within(await screen.findByRole("navigation", { name: "Settings sections" }));
    const machines = await settings.findByRole("link", { name: "Machines" });
    expect(machines.querySelector("svg")?.innerHTML).toBe(icon?.innerHTML);
  });

  it("returns from multiple settings sections to the original diagnostics tab", async () => {
    setup(false, true);
    const path = "/workspaces/acme/diagnostics?tab=memory";
    renderApp(path);
    await userEvent.click(await screen.findByRole("link", { name: "Settings" }));
    const sidebar = within(await screen.findByRole("complementary"));
    for (const name of ["Integrations", "Workspace"]) {
      await userEvent.click(await sidebar.findByRole("link", { name }));
      expect(sidebar.getAllByRole("link", { current: "page" })).toHaveLength(1);
      expect(screen.getByRole("heading", { level: 2, name })).toBeVisible();
    }
    await userEvent.click(sidebar.getByRole("link", { name: "Back" }));
    expect(window.location.pathname + window.location.search).toBe(path);
    expect(await screen.findByRole("link", { name: "Logs", current: "page" })).toBeVisible();
  });

  it("returns to Service in the workspace selected while in settings", async () => {
    setup(false, true);
    const user = userEvent.setup();
    renderApp("/workspaces/acme/diagnostics?tab=memory");
    await user.click(await screen.findByRole("link", { name: "Settings" }));
    await choose(user, "Workspace", "beta");
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/beta/setup"));
    await user.click(screen.getByRole("link", { name: "Back" }));
    expect(window.location.pathname + window.location.search).toBe("/workspaces/beta/service");
    expect(await screen.findByRole("link", { name: "Automation", current: "page" })).toBeVisible();
  });

  it("keeps the settings section and drops the previous workspace's member editor state", async () => {
    setup();
    renderApp("/workspaces/acme/setup?section=members&tab=patrol&person_id=alice");
    await waitFor(() => expect(screen.getByRole("combobox", { name: "Workspace" })).toBeEnabled());
    await choose(userEvent.setup(), "Workspace", "beta");
    await waitFor(() => {
      expect(window.location.pathname).toBe("/workspaces/beta/setup");
      expect(window.location.search).toBe("?section=members");
    });
  });

  it("shows the workspace from a deep link and uses it throughout the sidebar", async () => {
    setup();
    window.localStorage.setItem("branvil.workspace", "beta");
    renderApp("/workspaces/acme/repos/demo/tickets/1");
    expect(await screen.findByRole("combobox", { name: "Workspace" })).toHaveValue("acme");
    const nav = screen.getByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "Logs" })).toHaveAttribute(
      "href",
      "/workspaces/acme/diagnostics",
    );
    expect(within(nav).getByRole("link", { name: "Settings" })).toHaveAttribute(
      "href",
      "/workspaces/acme/setup",
    );
    await userEvent.click(within(nav).getByRole("link", { name: "Repositories" }));
    expect(screen.getByRole("navigation", { name: "Main" })).toBe(nav);
    expect(window.location.pathname).toBe("/workspaces/acme/pulls");
  });

  it("marks a list failure and enables the selected workspace after retry", async () => {
    fakeApi({
      "GET /api/v1/workspaces": [
        json(503, {}),
        json(503, {}),
        json(503, {}),
        page([workspace("acme"), workspace("beta")]),
      ],
    });
    renderApp("/workspaces/beta/pulls");
    const select = await screen.findByRole("combobox", { name: "Workspace" });
    expect(select).toHaveValue("beta");
    expect(select).toBeDisabled();
    expect(await screen.findByText("Could not load workspaces.")).toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(select).toBeEnabled());
    expect(select).toHaveValue("beta");
    expect(screen.queryByText("Could not load workspaces.")).not.toBeInTheDocument();
  });

  it("persists the sidebar language in the shared preference", async () => {
    setup(true);
    renderApp("/workspaces");
    await screen.findByRole("navigation", { name: "Main" });
    await choose(userEvent.setup(), "Display language", "日本語");
    expect(localStorage.getItem("guildbotics.appLanguage")).toBe("ja");
    expect(screen.getByRole("navigation", { name: "メイン" })).toBeVisible();
  });
});

it.each([
  ["demo", "DE"],
  ["GuildBotics", "GB"],
  ["my-team", "MT"],
  ["acme_web.app", "AW"],
  ["x", "X"],
  ["開発チーム", "開発"],
  ["", ""],
])("names the workspace %j by the initials %j on the icon rail", (name, initials) => {
  expect(workspaceInitials(name)).toBe(initials);
});

it("marks the entries that need a look on every screen until the reason is gone", async () => {
  let waiting = 2;
  const cards = [card("1", "new")];
  setup(false, false, {
    "GET /api/v1/workspaces/acme/board/cards": () => page(cards),
    "GET /api/v1/workspaces/acme/owner-pulls": () =>
      json(200, {
        items: [
          { repository: "acme/demo", count: waiting },
          { repository: "acme/web", count: 0 },
        ],
      }),
  });
  const user = userEvent.setup();
  const { client } = renderApp("/workspaces/acme/timeline");
  const nav = within(await screen.findByRole("navigation", { name: "Main" }));
  const repositories = await nav.findByRole("link", {
    name: /^Repositories ?Pull requests waiting for you: 2$/,
  });
  await nav.findByRole("link", { name: /^Ticket management ?1 unseen$/ });
  await user.hover(repositories);
  expect(await screen.findByRole("tooltip")).toHaveTextContent(
    /^Pull requests waiting for you: 2$/,
  );

  cards.push(card("2", "new"));
  act(() => applyChange({ kind: "ticket", path: "acme/demo", id: "2" }, client));
  await nav.findByRole("link", { name: /^Ticket management ?2 unseen$/ });

  // Opening the page is not handling what waits there; the rail names the reason too.
  await user.click(repositories);
  await waitFor(() => expect(window.location.pathname).toBe("/workspaces/acme/pulls"));
  await user.click(screen.getByRole("button", { name: "Collapse the menu" }));
  expect(within(repositories).getByRole("img")).toBeVisible();
  await user.hover(repositories);
  await waitFor(() =>
    expect(screen.getByRole("tooltip")).toHaveTextContent(
      "RepositoriesPull requests waiting for you: 2",
    ),
  );

  waiting = 0;
  act(() => applyChange({ kind: "pull", path: "acme/demo", id: "3" }, client));
  await waitFor(() => expect(repositories).toHaveAccessibleName("Repositories"));
  expect(within(repositories).queryByRole("img")).not.toBeInTheDocument();
});

describe("collapsible sidebar", () => {
  it("collapses to icons on a wide screen, remembers it, and keeps every control usable", async () => {
    setup();
    const user = userEvent.setup();
    const view = renderApp("/workspaces/acme/task-flow");
    await expectStart("acme");
    await user.click(screen.getByRole("button", { name: "Collapse the menu", expanded: true }));
    expect(window.localStorage.getItem("guildbotics.sidebar")).toBe("collapsed");
    expect(screen.getByRole("button", { name: "Expand the menu", expanded: false })).toBeVisible();
    expect(screen.queryByRole("combobox", { name: "Workspace" })).not.toBeInTheDocument();
    const nav = screen.getByRole("navigation", { name: "Main" });
    const link = within(nav).getByRole("link", { name: "Repositories" });
    await user.hover(link);
    expect(await screen.findByRole("tooltip", { name: "Repositories" })).toBeVisible();

    expect(screen.getByRole("button", { name: "Workspace: acme" })).toHaveTextContent("AC");
    await pickFromMenu(user, "Workspace: acme", "beta");
    await expectStart("beta");
    await pickFromMenu(user, "Display language", "日本語");
    expect(localStorage.getItem("guildbotics.appLanguage")).toBe("ja");
    expect(await screen.findByRole("button", { name: "メニューを開く" })).toBeVisible();

    view.unmount();
    renderApp("/workspaces/beta/task-flow", "ja");
    await user.click(await screen.findByRole("button", { name: "メニューを開く" }));
    expect(window.localStorage.getItem("guildbotics.sidebar")).toBe("expanded");
    expect(await screen.findByRole("combobox", { name: "ワークスペース" })).toHaveValue("beta");
  });

  it("stays a rail on a narrow screen and opens the menu over an inert page until the next move", async () => {
    const restore = narrowScreen();
    try {
      setup();
      window.localStorage.setItem("guildbotics.sidebar", "expanded");
      const user = userEvent.setup();
      renderApp("/workspaces/acme/task-flow");
      await expectStart("acme");
      const expand = () => screen.getByRole("button", { name: "Expand the menu", expanded: false });
      const page = () => document.querySelector(".workspace") as HTMLElement;
      expect(screen.queryByRole("combobox", { name: "Workspace" })).not.toBeInTheDocument();
      expect(page()).not.toHaveAttribute("inert");

      await user.click(expand());
      expect(await screen.findByRole("combobox", { name: "Workspace" })).toHaveValue("acme");
      expect(page()).toHaveAttribute("inert");
      const nav = screen.getByRole("navigation", { name: "Main" });
      await user.click(within(nav).getByRole("link", { name: "Repositories" }));
      await waitFor(() => expect(window.location.pathname).toBe("/workspaces/acme/pulls"));
      expect(expand()).toBeVisible();
      expect(screen.queryByRole("combobox", { name: "Workspace" })).not.toBeInTheDocument();
      expect(page()).not.toHaveAttribute("inert");

      // Escape in a dialog opened from the menu closes the dialog only.
      await user.click(expand());
      await choose(user, "Workspace", "+ New workspace…");
      const dialog = await screen.findByRole("dialog", { name: "New workspace" });
      within(dialog).getByRole("button", { name: "Cancel" }).focus();
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      expect(
        screen.getByRole("button", { name: "Collapse the menu", expanded: true }),
      ).toBeVisible();

      // Escape in the menu closes it and returns to the button that opens it.
      within(screen.getByRole("navigation", { name: "Main" }))
        .getByRole("link", { name: "Ticket management" })
        .focus();
      await user.keyboard("{Escape}");
      expect(expand()).toHaveFocus();
      expect(page()).not.toHaveAttribute("inert");
      expect(window.localStorage.getItem("guildbotics.sidebar")).toBe("expanded");
    } finally {
      restore();
    }
  });
});

it("waits for a workspace before showing empty repository settings", async () => {
  let failed = true;
  fakeApi({
    "GET /api/v1/workspaces": () => (failed ? json(503, {}) : page([workspace("acme")])),
    "GET /api/v1/repos": page([]),
  });
  renderApp("/settings/repositories");
  await screen.findByText("Could not load workspaces.");
  expect(screen.queryByText(/A workspace holds repositories/)).not.toBeInTheDocument();
  failed = false;
  await userEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() =>
    expect(window.location.pathname).toBe("/workspaces/acme/settings/repositories"),
  );
});
