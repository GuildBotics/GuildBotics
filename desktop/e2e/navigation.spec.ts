import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect } from "@playwright/test";
import { ownerApi, readStackContext, test } from "./stack-context";

test("uses one sidebar and session when changing screens and workspaces", async ({
  page,
}, testInfo) => {
  await page.goto("/workspaces/acme/task-flow");
  const sidebar = page.getByRole("complementary");
  const nav = sidebar.getByRole("navigation", { name: "Main" });
  const workspace = sidebar.getByRole("combobox", { name: "Workspace" });
  const language = sidebar.getByRole("combobox", { name: "Display language" });
  await expect(workspace).toHaveValue("acme");
  await expect(nav.getByRole("link")).toHaveText([
    "Member status",
    "Task flow",
    "Timeline",
    "Pull requests",
    "Releases",
    "Service",
    "Edit Command",
    "Diagnostics",
    "Settings",
  ]);

  await language.click();
  await page.getByRole("option", { name: "日本語" }).click();
  await sidebar.getByRole("link", { name: "コマンド編集" }).click();
  await expect(page).toHaveURL(/\/workspaces\/acme\/commands$/);
  await expect(sidebar.getByRole("combobox", { name: "表示言語" })).toHaveValue("日本語");
  await expect(page.locator("html")).toHaveAttribute("lang", "ja");
  await sidebar.getByRole("link", { name: "メンバー状況" }).click();
  await expect(page.getByRole("heading", { name: "メンバー状況" })).toBeVisible();
  await expect(page).toHaveTitle("メンバー状況");
  await sidebar.getByRole("combobox", { name: "表示言語" }).click();
  await page.getByRole("option", { name: "English" }).click();

  await workspace.click();
  await page.getByRole("option", { name: "+ New workspace…" }).click();
  const dialog = page.getByRole("dialog", { name: "New workspace" });
  await dialog.getByRole("textbox", { name: "Name" }).fill("navigation-test");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/task-flow$/);
  await expect(workspace).toHaveValue("navigation-test");
  await nav.getByRole("link", { name: "Pull requests" }).click();
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/pulls$/);
  // A workspace without repositories says so on its releases page.
  await nav.getByRole("link", { name: "Releases" }).click();
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/releases$/);
  await expect(
    page.getByText("The workspace navigation-test has no repositories yet."),
  ).toBeVisible();
  await page.reload();
  await expect(workspace).toHaveValue("navigation-test");
  await expect(nav.getByRole("link", { name: "Settings" })).toHaveAttribute(
    "href",
    "/workspaces/navigation-test/setup",
  );

  const request = page.waitForRequest(
    (req) => new URL(req.url()).pathname === "/-/guildbotics/api/config/status",
  );
  await nav.getByRole("link", { name: "Edit Command" }).click();
  // The same workspace may already be cached after the deep link; force a reload.
  await page.reload();
  expect((await request).headers()["x-guildbotics-workspace"]).toBe("navigation-test");
  const ctx = readStackContext(testInfo.project.name);
  const status = await ownerApi(ctx, "/config/status");
  expect((await status.json()).workspace_name).toBe("acme");

  await page.goto("/setup?section=verification");
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/setup\?section=verification$/);
  await expect(workspace).toHaveValue("navigation-test");
  await expect(nav.getByRole("link", { name: "Settings" })).toHaveAttribute("aria-current", "page");
  await workspace.click();
  await page.getByRole("option", { name: "acme", exact: true }).click();
  await expect(page).toHaveURL(/\/workspaces\/acme\/setup\?section=verification$/);
});

test("opens the repository list and editor in the same settings layout", async ({ page }) => {
  await page.goto("/workspaces/acme/setup");
  const menu = page.getByRole("navigation", { name: "Settings sections" });
  const project = menu.getByRole("link", { name: "Workspace", exact: true });
  const repos = menu.getByRole("link", { name: "Repositories" });
  await expect(project).toHaveAttribute("aria-current", "page");
  await expect(menu.getByRole("link")).toHaveText([
    "Workspace",
    "Repositories",
    "LLM / AI CLI tools",
    "Agent execution environment",
    "Integrations",
    "Members",
    "CI",
    "Notifications",
    "This machine",
    "Verification",
  ]);
  const originalMenu = await menu.elementHandle();
  await repos.click();
  await expect(repos).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("list", { name: "Repositories" })).toContainText("acme/demo");
  expect(await originalMenu?.evaluate((node) => node.isConnected)).toBe(true);

  await page.goto("/workspaces/acme/repos/demo/settings");
  await expect(repos).toHaveAttribute("aria-current", "page");
  await expect(page.getByRole("tab", { name: "CI", exact: true })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await project.click();
  await expect(project).toHaveAttribute("aria-current", "page");
  await expect(page).toHaveURL(/\/workspaces\/acme\/setup\?section=project$/);
});

test("opens each member screen directly and manages CI images with the agent environment", async ({
  page,
}) => {
  await page.goto("/workspaces/acme/setup");
  const menu = page.getByRole("navigation", { name: "Settings sections" });
  const section = (name: string) => menu.getByRole("link", { name, exact: true });

  await section("Members").click();
  await expect(page.getByRole("list", { name: "Members", exact: true })).toBeVisible();

  await section("CI").click();
  await expect(page.getByRole("region", { name: "Network" })).toContainText("acme/demo");
  await expect(page.getByRole("region", { name: "Images" })).toHaveCount(0);
  await page.getByRole("link", { name: "Manage images in Agent execution environment" }).click();
  await expect(page).toHaveURL(
    /\/workspaces\/acme\/setup\?section=environment#agent-environment-image$/,
  );
  await expect(section("Agent execution environment")).toHaveAttribute("aria-current", "page");
  const images = page.getByRole("region", { name: "Images" });
  await expect(images).toHaveCount(1);
  await expect(images.getByText("Base image")).toBeVisible();
  await expect(images.getByRole("button", { name: "Add image" })).toBeVisible();

  await section("Notifications").click();
  await expect(page.getByRole("heading", { name: "Notifications" })).toBeVisible();
  await expect(page.getByText("Webhook URL", { exact: true })).toBeVisible();
});

test("chooses the landing page using the viewed workspace's configuration", async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem("branvil.workspace", "acme"));
  await page.route("**/-/guildbotics/api/config/status", async (route) => {
    if (route.request().headers()["x-guildbotics-workspace"]) {
      await route.continue();
      return;
    }
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), project_file_exists: false, workspace_name: "other" },
    });
  });
  const status = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/-/guildbotics/api/members/status",
  );
  await page.goto("/");
  await expect(page).toHaveURL(/\/workspaces\/acme\/members$/);
  await expect(page).toHaveTitle("Member status");
  expect((await status).ok()).toBe(true);
  await expect(
    page.getByRole("table").getByRole("rowheader", { name: /Local Agent/ }),
  ).toBeVisible();
});

test("renders current work and assigned tickets in the same member table", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const base = "/workspaces/acme/repos/demo";
  const ticket = (key: string, title: string, person: string, extra = {}) => ({
    key,
    title,
    url: `${base}/tickets/${key}`,
    state: "open",
    lane: "in_progress",
    assignee: { name: person },
    pull_requests: [],
    ...extra,
  });
  const started = "2026-12-02T08:00:00Z";
  await page.clock.install({ time: new Date("2026-12-02T08:12:00Z") });
  await page.route("**/-/guildbotics/api/team", async (route) => {
    const response = await route.fetch();
    const team = await response.json();
    await route.fulfill({
      response,
      json: {
        ...team,
        members: [
          {
            person_id: "local-agent",
            name: "Aiko Takahashi",
            person_type: "agent",
            is_active: true,
            roles: [],
          },
          {
            person_id: "yuki",
            name: "Yuki Nakamura",
            person_type: "agent",
            is_active: true,
            roles: [],
          },
          {
            person_id: "human",
            name: "Workspace owner",
            person_type: "human",
            is_active: true,
            roles: [],
          },
        ],
      },
    });
  });
  const owner = (await (await page.request.get("/api/v1/session")).json()).me.name;
  const change = {
    url: `${base}/pulls/16`,
    label: "!16",
    title: "Show active work and assigned tickets",
    state: "open",
  };
  const active = ticket("42", "Add the member status table", "local-agent", {
    pull_requests: [change],
  });
  await page.route("**/board/cards?*", (route) =>
    route.fulfill({
      json: {
        items: [
          active,
          ticket("43", "Confirm that the latest usage reading is visible", "local-agent"),
          ticket("44", "Review the deployment procedure", "yuki", { interactive_ancestor: active }),
          ticket("45", "Review the release notes", owner),
        ],
        next_cursor: null,
      },
    }),
  );
  await page.route("**/-/guildbotics/api/members/status", (route) =>
    route.fulfill({
      json: {
        active_works: [
          {
            id: "active-run",
            source: "routine",
            person_id: "local-agent",
            started_at: started,
            command: "workflows/ticket_driven_workflow",
            target: { kind: "pull_request", authored: true, ...change },
          },
        ],
        member_routines: [{ person_id: "yuki", last_routine_at: "2026-12-02T08:06:00Z" }],
        rate_limits: {},
      },
    }),
  );
  await page.route("**/diagnostics/traces/active-run", (route) =>
    route.fulfill({
      json: {
        records: [{ presentation: { message: "Running the tests", tone: "neutral" } }],
      },
    }),
  );
  await page.route("**/config/intelligences?person_id=*", (route) => {
    const person = new URL(route.request().url()).searchParams.get("person_id");
    const tool = person === "local-agent" ? "codex" : "claude";
    return route.fulfill({
      json: { cli_agent_mapping: { default: `cli_agents/${tool}/default.yml` } },
    });
  });
  await page.route("**/intelligences/agent-environment", (route) =>
    route.fulfill({
      json: {
        tools: [
          { name: "codex", label: "Codex", usage_supported: true },
          { name: "claude", label: "Claude Code", usage_supported: false },
        ],
      },
    }),
  );
  await page.route("**/intelligences/cli-agents/last-turns", (route) =>
    route.fulfill({
      json: [{ person_id: "local-agent", agent: "codex", model: "gpt-6.2", effort: "high" }],
    }),
  );
  await page.route("**/intelligences/cli-agents/codex/usage", (route) =>
    route.fulfill({
      json: {
        refreshing: false,
        check: null,
        usage: {
          agent: "codex",
          limit_reached: false,
          checked_at: started,
          windows: [
            {
              window: "short",
              window_minutes: 300,
              label: "",
              used_percent: 9,
              resets_at: "2026-12-02T12:00:00Z",
            },
            {
              window: "weekly",
              window_minutes: 10080,
              label: "",
              used_percent: 18,
              resets_at: "2026-12-08T13:00:00Z",
            },
          ],
        },
      },
    }),
  );
  await page.goto("/workspaces/acme/members");
  const table = page.getByRole("table");
  const aiko = table.getByRole("row").filter({ hasText: "Aiko Takahashi" });
  await expect(aiko.getByRole("link", { name: "#42 Add the member status table" })).toHaveCount(2);
  await expect(
    aiko.getByRole("link", { name: "!16 Show active work and assigned tickets" }),
  ).toHaveCount(2);
  await expect(aiko.getByRole("link", { name: "Running the tests 12 min" })).toHaveAttribute(
    "href",
    "/workspaces/acme/diagnostics?tab=executions&trace_id=active-run",
  );
  await expect(
    aiko.getByRole("cell").last().getByRole("img", { name: "Running now" }),
  ).toBeVisible();
  await expect(aiko.getByRole("cell").last()).toContainText("#43 Confirm");
  await expect(aiko.getByRole("meter", { name: "5h 9%" })).toBeVisible();
  const yuki = table.getByRole("row").filter({ hasText: "Yuki Nakamura" });
  await expect(yuki.getByRole("cell").first()).toContainText("Idle · Last patrol");
  await expect(yuki.getByRole("cell").last()).toContainText("Interactive");
  const human = table
    .getByRole("row")
    .filter({ has: page.getByRole("rowheader", { name: /Workspace owner/ }) });
  await expect(human.getByRole("cell").first()).toBeEmpty();
  await expect(human.getByRole("cell").last()).toContainText("#45 Review the release notes");
  const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (directory) {
    mkdirSync(directory, { recursive: true });
    await page.screenshot({
      path: join(directory, "member-status.png"),
      animations: "disabled",
      style:
        '[aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
    });
  }
});
