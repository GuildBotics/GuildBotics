import {
  expectStableExpansion,
  layoutProblems,
  expectBelowHeading,
  expectDisclosure,
  expectLayout,
  expectPinned,
} from "./layout";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, type Locator, type Page } from "@playwright/test";
import { ownerApi, readStackContext, test } from "./stack-context";

test("repository links use the same tab indicators as member settings", async ({ page }) => {
  const tabBar = (list: Locator) =>
    list.evaluate((element) => [
      getComputedStyle(element).display,
      getComputedStyle(element, "::before").borderBottom,
    ]);
  const indicator = (item: Locator) =>
    item.evaluate((element) => {
      const style = getComputedStyle(element);
      return [style.borderBottomWidth, style.borderBottomStyle, style.borderBottomColor];
    });

  await page.goto("/setup?section=members&person_id=local-agent&tab=basic");
  const memberTabs = page.getByRole("tablist").first();
  const bar = await tabBar(memberTabs);
  const selected = await indicator(memberTabs.getByRole("tab", { selected: true }));
  const idle = await indicator(memberTabs.getByRole("tab", { selected: false }).first());
  expect(selected).not.toEqual(idle);

  await page.goto("/workspaces/acme/repos/demo");
  const tabs = page.getByRole("navigation", { name: "Repositories" });
  const pulls = tabs.getByRole("link", { name: "Pull requests" });
  const releases = tabs.getByRole("link", { name: "Releases" });
  expect(await tabBar(tabs)).toEqual(bar);
  expect(await indicator(pulls)).toEqual(selected);
  expect(await indicator(releases)).toEqual(idle);
  await releases.click();
  await expect(releases).toHaveAttribute("aria-current", "page");
  expect(await indicator(releases)).toEqual(selected);
  expect(await indicator(pulls)).toEqual(idle);
});

test("a notification stays unseen in every tab until its screen is opened", async ({ page }) => {
  const entryOf = (tab: Page) =>
    tab.getByRole("navigation", { name: "Main" }).getByRole("link", { name: /^Notifications/ });
  const elsewhere = await page.context().newPage();
  for (const tab of [page, elsewhere]) {
    await tab.goto("/workspaces/acme/notes");
    await expect(entryOf(tab)).toBeVisible();
  }

  const title = `Example Hub notice ${Date.now()}`;
  const { csrf } = await (await page.request.get("/api/v1/session")).json();
  const sent = await page.request.post("/api/v1/admin/notices", {
    headers: { "X-GuildBotics-CSRF": csrf },
    data: { key: title, title, body: "First line\nSecond line", sent: false },
  });
  expect(sent.ok()).toBe(true);
  for (const tab of [page, elsewhere])
    await expect(entryOf(tab).getByRole("img", { name: /unseen$/ })).toBeVisible();

  await entryOf(page).click();
  const row = page.getByRole("row").filter({ hasText: title });
  await expect(row.getByRole("img", { name: "Unseen" })).toBeVisible();
  for (const tab of [page, elsewhere]) await expect(entryOf(tab).getByRole("img")).toHaveCount(0);
  await expect(row.getByRole("img", { name: "Unseen" })).toBeVisible();
  await page.getByRole("button", { name: `Whole text of “${title}”` }).click();
  await expect(page.getByText("First line\nSecond line")).toBeVisible();

  await page.reload();
  await expect(row).toBeVisible();
  await expect(row.getByRole("img")).toHaveCount(0);

  // A row that opens its subject leaves the dot's explanation and the mark within reach.
  // A notice that arrives with the screen open is seen at once, so leave it first.
  await page.goto("/workspaces/acme/notes");
  const create = async (data: object) => {
    const created = await page.request.post("/api/v1/repos/acme%2Fdemo/tickets", {
      headers: { "X-GuildBotics-CSRF": csrf },
      data,
    });
    expect(created.ok(), await created.text()).toBe(true);
    return (await created.json()) as { key: string; url: string };
  };
  const before = await create({ title: `Before ${title}` });
  const talk = await create({
    title: `Talk ${title}`,
    interactive: true,
    blocked_by: [before.url],
  });
  const closed = await page.request.patch(`/api/v1/repos/acme%2Fdemo/tickets/${before.key}`, {
    headers: { "X-GuildBotics-CSRF": csrf },
    data: { state: "closed", state_reason: "completed" },
  });
  expect(closed.ok(), await closed.text()).toBe(true);
  await expect(entryOf(page).getByRole("img")).toBeVisible();
  await entryOf(page).click();
  const linked = page.getByRole("row").filter({ hasText: `Talk ${title}` });
  // Playwright hovers only where the element itself receives the pointer.
  await linked.getByRole("img", { name: "Unseen" }).hover();
  await linked.getByRole("button").click();
  await expect(linked.getByRole("button")).toHaveAttribute("aria-expanded", "true");
  await linked
    .getByRole("link", { name: `Talk ${title}` })
    .first()
    .click();
  await expect(page).toHaveURL(new URL(talk.url).pathname);
});

test("uses one sidebar and session when changing screens and workspaces", async ({
  page,
}, testInfo) => {
  await page.goto("/workspaces/acme/task-flow");
  const counted = await page.request.get("/api/v1/workspaces/acme/owner-pulls");
  // The shape the menu reads; other journeys add repositories to the same workspace.
  expect((await counted.json()).items).toContainEqual({
    repository: "acme/demo",
    count: expect.any(Number),
  });
  const sidebar = page.getByRole("complementary");
  const nav = sidebar.getByRole("navigation", { name: "Main" });
  const workspace = sidebar.getByRole("combobox", { name: "Workspace" });
  const language = sidebar.getByRole("combobox", { name: "Display language" });
  await expect(workspace).toHaveValue("acme");
  await expect(nav.getByRole("heading")).toHaveText(["Status", "Development", "Operations"]);
  await expect(nav.getByRole("link")).toHaveText([
    "Notifications",
    "Members",
    "Machines",
    "Ticket management",
    "Timeline",
    "Repositories",
    "Notes",
    /^Automation(Stopped)?$/,
    "Logs",
    "Settings",
  ]);

  await nav.getByRole("link", { name: "Repositories" }).click();
  const base = "/workspaces/acme/repos/demo";
  await expect(page).toHaveURL(base);
  const tabs = page.getByRole("navigation", { name: "Repositories" });
  const releases = tabs.getByRole("link", { name: "Releases" });
  const ci = tabs.getByRole("link", { name: /CI status/ });
  const emptyCI = "No jobs ran in the last 30 days.";
  await expect(ci).toHaveAttribute("href", base + "/ci");
  await ci.click();
  await page.reload();
  await expect(ci).toHaveAttribute("aria-current", "page");
  await expect(page.getByText(emptyCI)).toBeVisible();
  await page.goBack();
  await expect(page).toHaveURL(base);
  await expect(releases).toHaveAttribute("href", base + "/releases");
  for (const [link, path, name] of [
    [ci, "/ci", /CI status/],
    [releases, "/releases", "Releases"],
  ] as const) {
    const opened = page.context().waitForEvent("page");
    await link.click({ modifiers: ["ControlOrMeta"] });
    const other = await opened;
    await expect(other).toHaveURL(base + path);
    const otherTabs = other.getByRole("navigation", { name: "Repositories" });
    await expect(otherTabs.getByRole("link", { name, exact: true })).toHaveAttribute(
      "aria-current",
      "page",
    );
    if (link === ci) await expect(other.getByText(emptyCI)).toBeVisible();
    await other.close();
    await expect(page).toHaveURL(base);
  }
  await releases.click();
  await expect(page).toHaveURL(base + "/releases");
  await page.reload();
  await expect(releases).toHaveAttribute("aria-current", "page");
  await page.goBack();
  await expect(page).toHaveURL(base);
  await expect(tabs.getByRole("link", { name: "Pull requests" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await page.goForward();
  await expect(page).toHaveURL(base + "/releases");
  await expect(releases).toHaveAttribute("aria-current", "page");
  await language.click();
  await page.getByRole("option", { name: "日本語" }).click();
  await sidebar.getByRole("link", { name: "設定" }).click();
  const environment = sidebar.getByRole("link", { name: "エージェント実行環境" });
  await environment.click();
  await expect(environment).toHaveAttribute("aria-current", "page");
  const label = environment.getByText("エージェント実行環境");
  expect(
    await label.evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      return range.getClientRects().length === 1 && el.scrollWidth <= el.clientWidth;
    }),
  ).toBe(true);
  await sidebar.getByRole("link", { name: "コマンド" }).click();
  await expect(page).toHaveURL(/\/workspaces\/acme\/commands$/);
  await expect(page).toHaveTitle("コマンド");
  await expect(sidebar.getByRole("combobox", { name: "表示言語" })).toHaveValue("日本語");
  await expect(page.locator("html")).toHaveAttribute("lang", "ja");
  await sidebar.getByRole("link", { name: "戻る" }).click();
  await sidebar.getByRole("link", { name: "メンバー" }).click();
  await expect(page.getByRole("heading", { name: "メンバー", level: 2 })).toBeVisible();
  await expect(page).toHaveTitle("メンバー");
  await sidebar.getByRole("combobox", { name: "表示言語" }).click();
  await page.getByRole("option", { name: "English" }).click();

  await workspace.click();
  await page.getByRole("option", { name: "+ New workspace…" }).click();
  const dialog = page.getByRole("dialog", { name: "New workspace" });
  await dialog.getByRole("textbox", { name: "Name" }).fill("navigation-test");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/task-flow$/);
  await expect(workspace).toHaveValue("navigation-test");
  await nav.getByRole("link", { name: "Repositories" }).click();
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/pulls$/);
  await expect(
    page.getByText("The workspace navigation-test has no repositories yet."),
  ).toBeVisible();
  await page.reload();
  await expect(workspace).toHaveValue("navigation-test");
  await expect(nav.getByRole("link", { name: "Settings" })).toHaveAttribute(
    "href",
    "/workspaces/navigation-test/setup",
  );

  await nav.getByRole("link", { name: "Settings" }).click();
  await page.getByRole("link", { name: "Commands", exact: true }).click();
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/commands$/);
  const request = page.waitForRequest(
    (req) => new URL(req.url()).pathname === "/-/guildbotics/api/config/status",
  );
  // The same workspace may already be cached after the deep link; force a reload.
  await page.reload();
  expect((await request).headers()["x-guildbotics-workspace"]).toBe("navigation-test");
  const ctx = readStackContext(testInfo.project.name);
  const status = await ownerApi(ctx, "/config/status");
  expect((await status.json()).workspace_name).toBe("acme");

  await page.goto("/setup?section=verification");
  await expect(page).toHaveURL(/\/workspaces\/navigation-test\/setup\?section=verification$/);
  await expect(workspace).toHaveValue("navigation-test");
  await expect(sidebar.getByRole("link", { name: "Verification" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await workspace.click();
  await page.getByRole("option", { name: "acme", exact: true }).click();
  await expect(page).toHaveURL(/\/workspaces\/acme\/setup\?section=verification$/);
});

test("shares the settings sidebar and saves with the narrow menu closed", async ({ page }) => {
  await page.setViewportSize({ width: 1060, height: 800 });
  await page.goto("/workspaces/acme/diagnostics?tab=memory");
  const sidebar = page.getByRole("complementary");
  const selected = sidebar.locator('[aria-current="page"]');
  await expect(selected).toHaveText("Logs");
  const appearance = () =>
    selected.evaluate((el) => {
      const style = getComputedStyle(el);
      return [style.backgroundColor, style.boxShadow, el.closest("aside")?.clientWidth];
    });
  const normal = await appearance();
  await sidebar.getByRole("link", { name: "Settings" }).click();
  await expect(selected).toHaveText("Workspace");
  expect(await appearance()).toEqual(normal);
  const description = page.getByLabel("Project description");
  await expect(description).toBeVisible();
  expect((await description.boundingBox())!.width).toBeGreaterThan(650);
  await page.setViewportSize({ width: 900, height: 800 });
  const expand = sidebar.getByRole("button", { name: "Expand the menu" });
  for (const name of ["Integrations", "Workspace"]) {
    await expand.click();
    await sidebar.getByRole("link", { name, exact: true }).click();
    await expect(expand).toBeVisible();
    await expect(selected).toHaveText(name);
  }
  await description.fill("Narrow workspace");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();
  await expand.click();
  await sidebar.getByRole("link", { name: "Back" }).click();
  await expect(page).toHaveURL("/workspaces/acme/diagnostics?tab=memory");
  await expect(expand).toBeVisible();
  await page.goto("/workspaces/acme/setup");
  await sidebar.getByRole("link", { name: "Back" }).click();
  await expect(page).toHaveURL("/workspaces/acme/service");
});

test("opens the repository list and editor in the same settings layout", async ({ page }) => {
  await page.goto("/workspaces/acme/setup");
  const menu = page.getByRole("navigation", { name: "Settings sections" });
  const project = menu.getByRole("link", { name: "Workspace", exact: true });
  const repos = menu.getByRole("link", { name: "Repositories" });
  await expect(project).toHaveAttribute("aria-current", "page");
  await expect(menu.getByRole("heading")).toHaveText(["Basics", "Agents", "Runtime", "Operations"]);
  await expect(menu.getByRole("link")).toHaveText([
    "Workspace",
    "Repositories",
    "Integrations",
    "Members",
    "Commands",
    "Machines",
    "LLM / AI CLI tools",
    "Agent execution environment",
    "Logs",
    "Verification",
    "Third-party licenses",
  ]);
  const opened = page.waitForEvent("popup");
  await menu.getByRole("link", { name: "Third-party licenses" }).click();
  const notices = await opened;
  await expect(notices.locator("body")).toContainText(
    "The source is available under the Eclipse Public License 2.0",
  );
  // No source map tells that this one is in a package.
  await expect(notices.locator("body")).toContainText(
    /fmin \S+ \(modified by @upsetjs\/venn\.js\)/,
  );
  await notices.close();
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

test("layout checks distinguish scroll containers and modal overlays from defects", async ({
  page,
}) => {
  await page.setContent(`
    <main style="width:300px; overflow:auto">
      <div style="overflow:auto"><div style="width:600px">timeline</div></div>
      <button><span>Open</span></button><span style="position:relative"><input aria-label="Title"><i></i></span>
    </main>
    <dialog><button>Close</button></dialog>
  `);
  const main = page.locator("main");
  await expectLayout(main);
  await page.addStyleTag({
    content: "main > div { width:600px } i { position:absolute; inset:0 }",
  });
  expect(await layoutProblems(main)).toEqual([
    expect.stringContaining("horizontal overflow main"),
    expect.stringContaining("blocked input Title"),
  ]);
  await page.addStyleTag({ content: "main > div { width:auto } i { display:none }" });
  await page.locator("dialog").evaluate((dialog: HTMLDialogElement) => dialog.showModal());
  await expectLayout(main);
});

test("layout checks ignore untestable centers at viewport edges but detect nearby overlays", async ({
  page,
}) => {
  await page.setViewportSize({ width: 400, height: 300 });
  await page.setContent(`
    <style>
      main { position:fixed; inset:0 }
      button { position:fixed; width:40px; height:20px; padding:0; border:0 }
    </style>
    <main>
      <button style="left:20px; top:289.75px">Bottom</button>
      <button style="left:379.75px; top:20px">Right</button>
      <button style="left:100px; top:288px">Near</button>
      <div style="position:fixed; inset:0"></div>
    </main>
  `);
  expect(await layoutProblems(page.locator("main"))).toEqual([
    expect.stringContaining("blocked button Near"),
  ]);
});

test("layout checks allow scrolling under a sticky heading but report covered controls", async ({
  page,
}) => {
  await page.setContent(`
    <main style="height:120px; overflow:auto">
      <header style="position:sticky; top:0; height:40px; background:white">
        <span style="display:inline-block; width:120px; height:40px">Heading</span>
        <button>Save</button>
        <i><b></b></i>
      </header>
      <button>Details</button>
      <div style="height:300px"></div>
    </main>
  `);
  const main = page.locator("main");
  await main.evaluate((root) => (root.scrollTop = 30));
  await expect(page.getByText("Details")).toBeInViewport({ ratio: 1 });
  expect(await layoutProblems(main)).toEqual([]);
  await page.addStyleTag({ content: "i { position:absolute; inset:0 }" });
  expect(await layoutProblems(main)).toEqual([expect.stringContaining("blocked button Save")]);
  await page.addStyleTag({
    content: "i { position:fixed } b { display:block; position:sticky; top:0; height:40px }",
  });
  expect
    .soft(await layoutProblems(main))
    .toEqual([
      expect.stringContaining("blocked button Save"),
      expect.stringContaining("blocked button Details"),
    ]);
  // A sticky section still in normal flow can genuinely overlap the next row.
  await page.addStyleTag({ content: "i { display:none } header { margin:80px 0 -30px }" });
  await main.evaluate((root) => (root.scrollTop = 30));
  expect(await layoutProblems(main)).toEqual([expect.stringContaining("blocked button Details")]);
});

for (const width of [1440, 1024]) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`AI settings layout ${width}px ${colorScheme}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 700 });
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await page.goto("/setup?section=intelligence");
      const workspace = page.locator(".workspace");
      const advanced = page.getByRole("button", { name: "Advanced settings", exact: true });
      await expect(advanced).toBeVisible();
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      await expectLayout(workspace);
      const panel = page.locator(`[id="${await advanced.getAttribute("aria-controls")}"]`);
      await expectDisclosure(advanced, panel, false);
      await advanced.click();
      await expectDisclosure(advanced, panel, true);
      const heading = page.locator(".intelligence-settings-heading");
      await expectPinned(
        workspace,
        heading,
        heading.getByRole("button", { name: "Save", exact: true }),
      );
      await expectLayout(workspace);
      await advanced.click();
      await expectDisclosure(advanced, panel, false);
    });
  }
}

test("scrolls AI settings links below the fixed save heading", async ({ page }) => {
  const expectBelowSaveHeader = (destination: Locator) =>
    expectBelowHeading(destination, page.locator(".intelligence-settings-heading"), 64);

  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/setup?section=intelligence&advanced=intelligence");
    for (const [title, target] of [
      ["Default LLM provider", "llm-api-settings"],
      ["Default AI CLI tool", "default-cli-settings"],
    ]) {
      await page.getByRole("link", { name: title, exact: true }).click();
      await expect(page).toHaveURL(new RegExp(`#${target}$`));
      await expectBelowSaveHeader(page.locator(`#${target}`).getByRole("heading", { name: title }));
    }
  }

  // Leave enough scroll range with Advanced settings closed.
  await page.setViewportSize({ width: 1024, height: 330 });
  // Observe the programmatic jump at its destination, after any smooth scrolling.
  await page.addInitScript(() => {
    const scrollIntoView = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (options) {
      scrollIntoView.call(this, {
        ...(typeof options === "object" ? options : {}),
        behavior: "instant",
      });
    };
  });
  await page.route("**/-/guildbotics/api/machines", (route) =>
    route.fulfill({
      json: {
        hub: { runner: "hub-runner", name: "Office" },
        machines: [{ runner: "runner-studio", name: "Studio", roles: ["runner"] }],
      },
    }),
  );
  await page.goto("/setup?section=environment");
  await page.getByRole("link", { name: "Find Claude Code in LLM / AI CLI tools" }).click();
  await expect(page).toHaveURL(/focus=intelligence-tool-claude$/);
  const card = page.locator("#intelligence-tool-claude");
  const tool = card.getByRole("button", { name: "Claude Code", exact: true });
  await expectBelowSaveHeader(tool);
  await card.getByRole("button", { name: "Claude Code terms" }).click();
  const terms = page.getByRole("dialog", { name: "Claude Code terms" });
  // The Hub is first, even when other runners are registered.
  const reader = terms.getByRole("switch").first();
  const studio = terms.getByRole("switch", { name: "Read usage on Studio", exact: true });
  await expect(studio).toBeDisabled();
  await expect(reader).toBeDisabled();
  await terms.getByRole("checkbox").first().check();
  await expect(reader).toBeChecked();
  await expect(studio).toBeDisabled();
  await reader.uncheck();
  await expect(terms.getByRole("checkbox").first()).toBeChecked();
  if (process.env.GUILDBOTICS_SCREENSHOT_DIR) {
    const dir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
    mkdirSync(dir, { recursive: true });
    for (const width of [1440, 1024])
      for (const colorScheme of ["light", "dark"] as const) {
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme });
        await terms.getByRole("checkbox").first().scrollIntoViewIfNeeded();
        await terms.screenshot({
          mask: [terms.locator(".mantine-Checkbox-label, .secret, .mantine-PasswordInput-input")],
          path: join(dir, `selection-${width}-${colorScheme}.png`),
          animations: "disabled",
        });
      }
    await page.setViewportSize({ width: 1024, height: 330 });
  }
  await expect(terms.getByRole("link")).toHaveCount(8);
  await expect(terms.getByRole("region", { name: "Login kept by the Hub" })).toHaveCount(0);
  await terms.getByRole("button", { name: "Close" }).click();

  await page.goto("/setup?section=project");
  // The tool status and header can be ready while the team configuration is loading.
  let releaseProject = () => {};
  const projectReady = new Promise<void>((resolve) => {
    releaseProject = resolve;
  });
  await page.route("**/config/project", async (route) => {
    await projectReady;
    await route.continue();
  });
  await page.goto("/workspaces/acme/setup?section=intelligence&focus=intelligence-tool-claude");
  try {
    await expect(page.getByRole("button", { name: "Claude Code", exact: true })).toBeVisible();
    await expect(page.locator("#intelligence-tool-claude")).toHaveCount(0);
    await expect
      .poll(() =>
        page
          .locator(".intelligence-settings-heading")
          .evaluate((header) =>
            getComputedStyle(header).getPropertyValue("--intelligence-heading-height"),
          ),
      )
      .not.toBe("");
  } finally {
    releaseProject();
  }
  await expectBelowSaveHeader(tool);
});

test("scrolls member AI settings links below the common Save header", async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 750 });
  await page.goto("/setup?section=members&person_id=local-agent&tab=intelligence");
  const inherit = page.getByRole("switch", { name: "Use team defaults" });
  await expect(inherit).toBeVisible();
  if (await inherit.isChecked()) await inherit.click();
  const advanced = page.getByRole("button", { name: "Advanced settings", exact: true });
  if ((await advanced.getAttribute("aria-expanded")) !== "true") await advanced.click();
  await expectDisclosure(
    advanced,
    page.locator(`[id="${await advanced.getAttribute("aria-controls")}"]`),
    true,
  );

  const memberEditor = page.locator(".member-editor");
  const title = "Default LLM provider";
  await memberEditor.getByRole("link", { name: title, exact: true }).click();
  const heading = memberEditor.getByRole("heading", { name: title, exact: true });
  await expectBelowHeading(heading, memberEditor.locator(".setting-editor-header"));
  await expect(memberEditor.getByRole("button", { name: "Save changes" })).toBeInViewport();
});

test("opens each member screen directly and manages CI images with the agent environment", async ({
  page,
}) => {
  await page.goto("/workspaces/acme/setup");
  const menu = page.getByRole("navigation", { name: "Settings sections" });
  const section = (name: string) => menu.getByRole("link", { name, exact: true });

  await section("Members").click();
  await expect(page.getByRole("list", { name: "Members", exact: true })).toBeVisible();

  await section("Agent execution environment").click();
  await expect(section("Agent execution environment")).toHaveAttribute("aria-current", "page");
  const images = page.getByRole("region", { name: "Images" });
  await expect(images).toHaveCount(1);
  await expect(page.getByRole("rowheader", { name: "Base image" })).toBeVisible();
  await expect(images.getByRole("button", { name: "Add image" })).toBeVisible();

  await section("Integrations").click();
  const notifications = page.getByRole("region", { name: "Notifications", exact: true });
  const service = notifications.getByRole("combobox", { name: "Service", exact: true });
  await expect(service).toHaveValue("Not used");
  await service.click();
  await page.getByRole("option", { name: "Slack", exact: true }).click();
  await page
    .getByRole("dialog", { name: "Slack terms" })
    .getByRole("button", { name: "Close" })
    .click();
  const save = notifications.getByRole("button", { name: "Save", exact: true });
  const host = `${`${"n".repeat(60)}.`.repeat(3)}example.test`;
  await notifications
    .getByLabel("Webhook URL", { exact: true })
    .fill(`https://${host}/services/e2e`);
  await save.click();
  // The URL is never shown again, so its whole host has to be readable here.
  const set = notifications.getByText(`Set (${host})`);
  await expect(set).toBeVisible();
  await page.setViewportSize({ width: 1024, height: 900 });
  expect(await set.evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  await service.click();
  await page.getByRole("option", { name: "Not used", exact: true }).click();
  // Saving now removes the URL, and the button looks like it.
  await expect(save).toHaveAttribute("style", /--button-color: var\(--color-danger-text\)/);
  await save.click();
  await expect(notifications.getByText("Saved", { exact: false })).toBeVisible();
  await page.reload();
  await expect(service).toHaveValue("Not used");
});

test("keeps environment save in view while inspecting the device", async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 750 });
  await page.goto("/workspaces/acme/setup?section=environment");
  const save = page.getByRole("button", { name: "Save", exact: true });
  await page.getByTestId("agent-environment").scrollIntoViewIfNeeded();
  await expect(save).toBeInViewport();
  await expect(page.getByRole("link", { name: "Agent execution environment" })).toBeInViewport();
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
  await expect(page).toHaveTitle("Members");
  expect((await status).ok()).toBe(true);
  await expect(
    page.getByRole("table").getByRole("rowheader", { name: /Local Agent/ }),
  ).toBeVisible();
});

const touchTest = test.extend({
  hasTouch: true,
  launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] },
});
touchTest("shows concurrent member work and opens details", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const base = "/workspaces/acme/repos/demo";
  const model = "gpt-6.2-" + "long-model-name-".repeat(10) + "preview";
  const output =
    "Synthetic diff output\n" + "+ change to a demo file\n".repeat(140) + "End of synthetic diff";
  const ticket = (key: string, title: string, person: string, extra = {}) => ({
    key,
    title,
    url: `${base}/tickets/${key}`,
    state: "open",
    lane: "in_progress",
    assignee: { name: person },
    repository: "acme/demo",
    labels: [],
    children: [],
    blocked_by: [],
    blocks: [],
    pull_requests: [],
    rank: `0|${key}`,
    body: "",
    author: "local-agent",
    updated_at: "2026-12-02T08:00:00Z",
    created_at: "2026-12-02T08:00:00Z",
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
            name: "Alex Rivera",
            person_type: "agent",
            is_active: true,
          },
          {
            person_id: "mira",
            name: "Mira Chen",
            person_type: "agent",
            is_active: true,
          },
          {
            person_id: "human",
            name: "Workspace owner",
            person_type: "human",
            is_active: true,
          },
          {
            person_id: "sam",
            name: "Sam Reed",
            person_type: "agent",
            is_active: true,
          },
          {
            person_id: "paused",
            name: "Inactive member",
            person_type: "agent",
            is_active: false,
          },
        ],
      },
    });
  });
  const change = {
    url: `${base}/pulls/16`,
    label: "!16",
    title: "Show active work and assigned tickets",
    head_sha: "a".repeat(40),
    state: "open",
    updated_at: started,
    number: 16,
    repository: "acme/demo",
    author: "local-agent",
    base: "main",
    unanswered: [],
    reviewers: [],
    review_states: [],
    merge_order: [0, 0, 0],
  };
  const active = ticket("42", "Align the member status layout", "local-agent", {
    pull_requests: [change],
  });
  const waiting = ticket("43", "Confirm that the latest usage reading is visible", "local-agent");
  await page.route("**/board/cards?*", (route) =>
    route.fulfill({
      json: {
        items: [
          active,
          waiting,
          ticket("44", "Review the deployment procedure", "mira", {
            interactive_ancestor: active,
          }),
          ticket("45", "Review the release notes", "owner"),
          ticket("46", "Check long titles across workspaces", "local-agent"),
          ticket("47", "Document the support procedure", "local-agent"),
          ticket("48", "Verify the deployment log", "local-agent"),
          ticket("49", "Update the rollout plan for the next release", "local-agent"),
          ticket("50", "Check release notes", "local-agent"),
          ticket("51", "Verify the rollback plan", "local-agent"),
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
          {
            id: "waiting-run",
            source: "routine",
            person_id: "local-agent",
            started_at: "2026-12-02T05:12:00Z",
            command: "workflows/ticket_driven_workflow",
            target: { kind: "ticket", url: waiting.url, label: "#43", title: waiting.title },
            waiting_for_capacity: true,
          },
          // Two works without a pull request line, each with its control: the most
          // a row holds within the height every closed row shares.
          ...["Draft the changelog", "Check the rollback plan"].map((command, index) => ({
            id: `sam-${index}`,
            source: "routine",
            person_id: "sam",
            started_at: started,
            command,
            stoppable: true,
          })),
        ],
        member_routines: [{ person_id: "mira", last_routine_at: "2026-12-02T08:06:00Z" }],
        rate_limits: { mira: { retry_after_at: "2026-12-28T12:00:00Z" } },
      },
    }),
  );
  // Sam's works have no records yet, so each shows its execution log link.
  await page.route(/\/diagnostics\/traces\/sam-\d$/, (route) =>
    route.fulfill({ status: 404, json: { code: "not_found", message: "Not found." } }),
  );
  await page.route("**/diagnostics/traces/active-run", (route) =>
    route.fulfill({
      json: {
        trace_id: "active-run",
        summary: {
          trace_id: "active-run",
          source: "routine",
          person_id: "local-agent",
          command: "workflows/ticket_driven_workflow",
          workflow: "",
          title: "Work on member status",
          started_at: started,
          updated_at: started,
          status: "running",
          event_count: 1,
          log_count: 0,
          error_count: 0,
          span_count: 0,
          attributes: {},
        },
        records: [
          {
            kind: "io",
            type: "command.output",
            timestamp: started,
            command: "repository/pr_inspect",
            presentation: { label_fallback: "Command output", message: output, tone: "info" },
          },
        ],
      },
    }),
  );
  await page.route("**/config/intelligences?person_id=*", (route) => {
    const person = new URL(route.request().url()).searchParams.get("person_id");
    const tool = person === "local-agent" ? "codex" : person === "mira" ? "claude" : "other";
    return route.fulfill({
      json: { cli_agent_mapping: { default: `cli_agents/${tool}/default.yml` } },
    });
  });
  await page.route("**/intelligences/agent-environment", (route) =>
    route.fulfill({
      json: {
        tools: [
          { name: "codex", label: "Codex", usage_supported: true },
          { name: "claude", label: "Claude Code", usage_supported: true },
          { name: "other", label: "Demo CLI", usage_supported: false },
        ],
      },
    }),
  );
  await page.route("**/intelligences/cli-agents/last-turns", (route) =>
    route.fulfill({
      json: [{ person_id: "local-agent", agent: "codex", model, effort: "high" }],
    }),
  );
  await page.route("**/-/guildbotics/api/machines", (route) =>
    route.fulfill({
      json: {
        hub: { runner: "hub-runner", name: "Office" },
        machines: [{ runner: "runner-studio", name: "Studio", roles: ["runner"] }],
      },
    }),
  );
  const weekly = {
    window: "weekly",
    window_minutes: 10080,
    label: "",
    used_percent: 18,
    resets_at: "2026-12-08T13:00:00Z",
  };
  await page.route("**/intelligences/cli-agents/*/usage", (route) => {
    const codex = route.request().url().endsWith("/codex/usage");
    if (!codex)
      return route.fulfill({
        json: {
          refreshing: true,
          check: null,
          usage: null,
          machines: [
            {
              machine: "hub-runner",
              state: "ready",
              usage: {
                agent: "claude",
                checked_at: started,
                limit_reached: false,
                windows: [{ ...weekly, window: "week", used_percent: 73 }],
              },
            },
            { machine: "runner-studio", state: "ready", reason: "checking", usage: null },
          ],
        },
      });
    return route.fulfill({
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
            weekly,
            { ...weekly, window: "model", label: "Fable", used_percent: 92 },
            // Providers name extra periods freely; a long name must not widen the list.
            {
              ...weekly,
              window: "model",
              label: "gpt-5.3-codex-spark-extended-reserve",
              used_percent: 4,
            },
          ],
          reset_credits: {
            available_count: 4,
            credits: [
              {
                id: "plan-credit",
                reset_type: "codex_rate_limits",
                title: "Plan reset",
                expires_at: "2026-12-02T09:00:00Z",
              },
              {
                id: "benefit-credit",
                reset_type: "codex_rate_limits",
                title: "Additional reset for the workspace subscription",
                expires_at: "2027-01-10T12:00:00Z",
              },
              {
                id: "undated-credit",
                reset_type: "codex_rate_limits",
                title: null,
                expires_at: null,
              },
            ],
          },
        },
      },
    });
  });
  await page.route("**/api/v1/repos/*/pulls?*", (route) => {
    const path = decodeURIComponent(new URL(route.request().url()).pathname);
    const items = path.endsWith("/acme/demo/pulls") ? [change] : [];
    return route.fulfill({ json: { items, next_cursor: null } });
  });
  await page.route("**/api/v1/repos/*/pulls/16/checks", (route) =>
    route.fulfill({ json: { head_sha: change.head_sha, checks: [] } }),
  );
  await page.goto("/workspaces/acme/members");
  const table = page.getByRole("table", { name: "Members" });
  const alex = table
    .getByRole("row")
    .filter({ has: page.getByRole("rowheader", { name: "Alex Rivera" }) });
  const mira = table
    .getByRole("row")
    .filter({ has: page.getByRole("rowheader", { name: "Mira Chen" }) });
  const sam = table
    .getByRole("row")
    .filter({ has: page.getByRole("rowheader", { name: "Sam Reed" }) });
  const running = alex.getByRole("cell").nth(0);
  const assigned = alex.getByRole("cell").nth(1);
  const workFor = (url: string) =>
    running.locator(".member-status-lines").filter({
      has: page.locator(`a[href="${url}"]`),
    });
  const pullLabel = "!16 Show active work and assigned tickets";
  const pullWork = workFor(change.url);
  const waitingWork = workFor(waiting.url);
  const pull = pullWork.getByRole("link", { name: pullLabel, exact: true });
  const sourceTicket = pullWork.getByRole("link", { name: `#42 ${active.title}` });
  const waitingLabel = `#43 ${waiting.title}`;
  const waitingTicket = waitingWork
    .getByRole("link", { name: waitingLabel, exact: true })
    .or(
      waitingWork.getByRole("link", { name: `${waiting.repository}${waitingLabel}`, exact: true }),
    );
  const capacity = waitingWork.getByText("Waiting for capacity", { exact: true });
  const waitingLog = waitingWork.getByRole("link", { name: "Execution log 180 min" });
  await expect(pull).toBeVisible();
  await expect(sourceTicket).toBeVisible();
  await expect(waitingTicket).toBeVisible();
  await expect(waitingTicket).toHaveAttribute("href", waiting.url);
  await expect(capacity).toBeVisible();
  await expect(pullWork.getByRole("img", { name: "Running now" })).toHaveCount(1);
  await expect(waitingWork.getByRole("img", { name: "Running now" })).toHaveCount(0);
  await expect(running.getByRole("link", { name: `#42 ${active.title}` })).toHaveCount(1);
  await expect(assigned.getByRole("link", { name: /#42 |#43 |!16 / })).toHaveCount(0);
  const step = running.getByRole("link", { name: /repository\/pr_inspect 12 min/ });
  await expect(step).toBeVisible();
  await expect(table).not.toContainText("Synthetic diff output");
  await expect(alex.getByRole("meter")).toHaveCount(1);
  await expect(alex.getByRole("meter", { name: "1w Fable 92%" })).toBeVisible();
  const resets = alex.getByText("4 usage limit resets", { exact: true });
  await expect(resets).toBeVisible();
  await expect(mira).not.toContainText("usage limit reset");
  await expect(sam).not.toContainText("usage limit reset");
  await expect(mira.getByRole("meter", { name: "1w 73%" })).toBeVisible();
  const limit = mira.getByRole("status").getByText(/^Rate limited .+/);
  await expect(limit).toHaveClass(/\bmantine-Badge-label\b/);
  await expect(sam.getByRole("meter")).toHaveCount(0);
  await expect(mira.getByRole("cell").first()).toContainText("Idle · Last patrol");
  await expect(mira.getByRole("cell").nth(1)).toContainText("Interactive via #42");
  await expect(table.getByRole("rowheader")).toHaveCount(3);
  const more = assigned.getByRole("link", { name: "2 more tickets" });
  await expect(more).toBeVisible();
  await expect(assigned).not.toContainText("Verify the rollback plan");

  const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (directory) mkdirSync(directory, { recursive: true });
  const capture = async (name: string, width: number, scheme: string, suffix = "") => {
    if (!directory) return;
    await page.screenshot({
      path: join(directory, `${name}-${width}-${scheme}${suffix}.png`),
      animations: "disabled",
      caret: "hide",
      style:
        '[aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
      mask: [
        page.locator(
          '.secret, .mantine-PasswordInput-input, [aria-label*="the machine the GuildBotics server runs on"]',
        ),
        page.getByLabel("Private key (PEM)", { exact: true }),
      ],
    });
  };
  const modelLine = alex.getByText(model, { exact: false });
  await expect(modelLine).toBeVisible();
  const identity = alex.getByRole("button", { name: "Alex Rivera" });
  const details = page.locator(`[id="${await identity.getAttribute("aria-controls")}"]`);
  const expectLabelFits = async (label: Locator) => {
    const { textWidth, labelWidth } = await label.evaluate((node) => {
      const range = document.createRange();
      range.selectNodeContents(node);
      return {
        textWidth: range.getBoundingClientRect().width,
        labelWidth: node.getBoundingClientRect().width,
      };
    });
    expect(textWidth).toBeLessThanOrEqual(labelWidth);
  };
  let reserved = 0;
  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 900 });
    const bounds = await table
      .locator(".list-row")
      .evaluateAll((rows) => rows.map((row) => row.getBoundingClientRect().height));
    expect(bounds).toHaveLength(3);
    // Closed rows share one height at every width, which holds two works, each
    // with its control on its progress line.
    reserved ||= bounds[1];
    expect(bounds[1]).toBe(reserved);
    expect(bounds[2]).toBe(reserved);
    // Every control keeps a gap from what lies above it.
    const controls = await table.locator(".member-status-control").evaluateAll((controls) =>
      controls.map((control) => {
        const progress = control.parentElement!;
        const top = control.getBoundingClientRect().top;
        const above = [...progress.parentElement!.children, ...progress.children]
          .filter((element) => element !== progress && element !== control)
          .map((element) => element.getBoundingClientRect().bottom)
          .filter((bottom) => bottom <= top + 0.5);
        return {
          gap: above.length > 0 ? top - Math.max(...above) : null,
          wrapped: top > progress.getBoundingClientRect().top,
        };
      }),
    );
    expect(controls).toHaveLength(2);
    for (const { gap, wrapped } of controls) {
      expect(gap).toBeGreaterThanOrEqual(6);
      expect(wrapped).toBe(false);
    }
    // A work's progress line keeps a gap from the line above it, and the running
    // column keeps the group gap from the next column.
    const progressGap = await pullWork.evaluate((lines) => {
      const progress = lines.querySelector(".member-status-progress")!;
      const above = progress.previousElementSibling!;
      return progress.getBoundingClientRect().top - above.getBoundingClientRect().bottom;
    });
    expect(progressGap).toBeGreaterThanOrEqual(6);
    const [runningBox, assignedBox] = [await running.boundingBox(), await assigned.boundingBox()];
    expect(assignedBox!.x - (runningBox!.x + runningBox!.width)).toBeCloseTo(16, 0);
    await expect(pull).toBeInViewport({ ratio: 1 });
    await expect(sourceTicket).toBeInViewport({ ratio: 1 });
    await expect(waitingTicket).toBeInViewport({ ratio: 1 });
    await expect(capacity).toBeInViewport({ ratio: 1 });
    await expectLabelFits(capacity);
    await expectLabelFits(limit);
    expect(
      await waitingLog.getByText("180 min", { exact: true }).evaluate((elapsed) => {
        const row = elapsed.closest(".member-status-lines")!.getBoundingClientRect();
        const text = elapsed.getBoundingClientRect();
        return text.right <= row.right && text.bottom <= row.bottom;
      }),
    ).toBe(true);
    expect(await resets.evaluate((line) => line.scrollWidth <= line.clientWidth)).toBe(true);
    expect(await modelLine.evaluate((line) => line.scrollWidth > line.clientWidth)).toBe(true);
    await expectLabelFits(alex.getByText("1w Fable", { exact: true }));
    const badge = mira.getByText("Interactive via #42");
    await expect(badge).toHaveCSS("font-size", "12px");
    await expectLabelFits(badge);
    // The badge never squeezes the ticket beside it below its reference.
    const interactiveTicket = mira.getByRole("cell").nth(1).getByRole("link");
    expect(
      await interactiveTicket.evaluate((link) => {
        const range = document.createRange();
        range.setStart(link.firstChild!, 0);
        range.setEnd(link.firstChild!, "#44 Review".length);
        return range.getBoundingClientRect().width <= link.getBoundingClientRect().width;
      }),
    ).toBe(true);
    expect(await table.evaluate((list) => list.scrollWidth)).toBe(
      await table.evaluate((list) => list.clientWidth),
    );
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      await test.step(`Member status ${width}px ${colorScheme}`, async () => {
        await expectLayout(page.locator(".workspace"));
        await expectDisclosure(identity, details, false);
        await capture("member-status", width, colorScheme);
        if (directory && width === 1024) {
          const session = await page.context().newCDPSession(page);
          try {
            for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
              await session.send("Emulation.setEmulatedVisionDeficiency", { type });
              await capture("member-status", width, colorScheme, `-${type}`);
            }
          } finally {
            await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
            await session.detach();
          }
        }
        await capacity.click();
        await expect(details.getByRole("heading", { name: "Usage limit resets" })).toBeVisible();
        await expectDisclosure(identity, details, true);
        await expectLayout(page.locator(".workspace"));
        await expect(page.locator("html")).toHaveAttribute(
          "data-mantine-color-scheme",
          colorScheme,
        );
        expect(await table.evaluate((list) => list.scrollWidth)).toBe(
          await table.evaluate((list) => list.clientWidth),
        );
        await capture("member-status-details", width, colorScheme);
        await identity.press("Enter");
      });
    }
  }

  await identity.press("Enter");
  await expect(identity).toHaveAttribute("aria-expanded", "true");
  await expect(details.getByText(model, { exact: false })).toBeVisible();
  await expect(details.getByRole("meter")).toHaveCount(4);
  expect(await table.evaluate((list) => list.scrollWidth)).toBe(
    await table.evaluate((list) => list.clientWidth),
  );
  await expect(details.getByRole("listitem")).toHaveText([
    /^Expires .+ · Plan reset$/,
    /^Expires .+ · Additional reset for the workspace subscription$/,
    "No expiration · Codex usage limit reset",
  ]);
  // The details start on the edge of the row's avatar and meters, not on the open/close mark's.
  const left = (box: { x: number } | null) => box?.x;
  expect(left(await details.getByRole("cell").first().boundingBox())).toBe(
    left(await alex.locator(".member-status-readings").boundingBox()),
  );
  await expect(details.getByText("1 more", { exact: true })).toBeVisible();
  await identity.press("Enter");
  // The details start right under the row's content: the open row gives up its
  // reserved height, so only the row's own bottom padding (8px) lies between them.
  // Mira's content is shorter than the reserved height, so the reserve would show.
  const miraIdentity = mira.getByRole("button", { name: "Mira Chen" });
  const miraDetails = page.locator(`[id="${await miraIdentity.getAttribute("aria-controls")}"]`);
  const control = sam.locator(".member-status-control").first();
  const pauseLeft = left(await control.boundingBox());
  await expectStableExpansion(miraIdentity, alex.getByRole("cell").or(mira.getByRole("cell")));
  await miraIdentity.press("Enter");
  expect(left(await control.boundingBox())).toBe(pauseLeft);
  const contentBottom = await mira
    .getByRole("cell")
    .or(mira.getByRole("rowheader"))
    .evaluateAll((cells) => Math.max(...cells.map((cell) => cell.getBoundingClientRect().bottom)));
  await expect(miraDetails).not.toContainText("runner-studio");
  await expect(miraDetails).not.toContainText("claude.ai");
  await expect(miraDetails.getByText(/Office · As of/)).toBeVisible();
  await expect(miraDetails.getByText(/Studio · Checking usage…/)).toBeVisible();
  await expect(mira.getByText(/Studio · Checking usage…/)).toBeVisible();
  const panelTop = (await miraDetails.locator(".member-status-panel").boundingBox())!.y;
  expect(panelTop - contentBottom).toBeGreaterThanOrEqual(0);
  expect(panelTop - contentBottom).toBeLessThanOrEqual(8);
  // The open row and its details share one background that differs from the card's,
  // and the row's meter track stays visible on it, in both themes.
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
    if (directory) {
      for (const width of [1440, 1024]) {
        await page.setViewportSize({ width, height: 900 });
        await capture("claude-usage", width, colorScheme);
      }
    }
    const colors = await mira.evaluate((row) => {
      const background = (element: Element | null) =>
        element ? getComputedStyle(element).backgroundColor : "";
      return {
        row: background(row),
        details: background(row.nextElementSibling),
        card: background(row.closest(".mantine-Card-root")),
        track: background(row.querySelector('[role="meter"]')),
      };
    });
    expect(colors.details).toBe(colors.row);
    expect(colors.row).not.toBe(colors.card);
    expect(colors.track).not.toBe(colors.row);
  }
  await page.emulateMedia({ colorScheme: null });
  await miraIdentity.press("Enter");
  await step.click();
  await expect(page).toHaveURL(/\/diagnostics\?tab=executions&trace_id=active-run$/);
  await page.getByRole("button", { name: /Command output.*Synthetic diff output/ }).press("Enter");
  await expect(page.locator(".exec-record-message")).toContainText("End of synthetic diff");

  await page.goBack();
  await more.tap();
  await expect(page).toHaveURL(/\/task-flow\?assignee=local-agent&lane=in_progress$/);
  await expect(page.getByRole("main")).toContainText("Verify the rollback plan");
  await expect(page.getByRole("main")).not.toContainText("Review the deployment procedure");

  if (directory) {
    await page.goto("/workspaces/acme/pulls");
    await expect(
      page.getByRole("row", { name: /!16 Show active work and assigned tickets/ }),
    ).toBeVisible();
    for (const width of [1440, 1024]) {
      await page.setViewportSize({ width, height: 900 });
      for (const colorScheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme });
        await expect(page.locator("html")).toHaveAttribute(
          "data-mantine-color-scheme",
          colorScheme,
        );
        await capture("pull-requests", width, colorScheme);
      }
    }
  }
});

test("keeps warning feedback, page recovery, and entry guidance readable", async ({
  page,
  browser,
  baseURL,
}) => {
  const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (directory) mkdirSync(directory, { recursive: true });
  const capture = async (target: typeof page, name: string) => {
    for (const width of [1440, 1024]) {
      await target.setViewportSize({ width, height: 900 });
      for (const colorScheme of ["light", "dark"] as const) {
        await target.emulateMedia({ colorScheme, reducedMotion: "reduce" });
        expect(await target.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
        if (!directory) continue;
        const screenshot = (suffix = "") =>
          target.screenshot({
            path: join(directory, `${name}-${width}-${colorScheme}${suffix}.png`),
            animations: "disabled",
            caret: "hide",
            mask: [
              target.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
              target.getByLabel(/Private key|秘密鍵/),
              target.getByRole("textbox", { name: "Workspace", exact: true }),
              target.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
            ],
          });
        await screenshot();
        if (name === "shell-warnings-not-found" && width === 1024) {
          const session = await target.context().newCDPSession(target);
          try {
            for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
              await session.send("Emulation.setEmulatedVisionDeficiency", { type });
              await screenshot(`-${type}`);
            }
          } finally {
            await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
            await session.detach();
          }
        }
      }
    }
  };

  // Synthetic band states keep this journey independent of providers and Hub updates.
  await page.route("**/-/guildbotics/api/health", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), machine_name: "Example device" },
    });
  });
  let showWarnings = true;
  await page.route("**/api/config/status", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: {
        ...(await response.json()),
        workspace_problem: showWarnings ? "Fixture registry failure" : "",
      },
    });
  });
  await page.route("**/-/guildbotics/api/system-alerts", (route) =>
    route.fulfill({
      json: {
        alerts: showWarnings
          ? [
              {
                id: "warning",
                code: "command_failed",
                severity: "warning",
                dismissible: true,
                occurrence_count: 1,
                person_id: "local-agent",
                command: "demo-command",
                actions: ["diagnostics", "setup"],
              },
            ]
          : [],
      },
    }),
  );
  await page.route("**/-/guildbotics/api/verify", (route) => route.fulfill({ json: { ok: true } }));
  await page.route("**/-/guildbotics/api/diagnostics/scenario", (route) =>
    route.fulfill({ json: { ok: true } }),
  );
  await page.route("**/-/guildbotics/api/system-alerts/dismiss", (route) =>
    route.fulfill({ status: 500, json: { code: "internal_error", message: "Fixture failure" } }),
  );
  await page.route("**/api/v1/admin/diagnostics", (route) =>
    route.fulfill({
      json: showWarnings
        ? { upstream: { problems: [{ repository: "acme/demo", problem: "Fixture failure" }] } }
        : {},
    }),
  );
  await page.route("**/-/guildbotics/api/hub-status", (route) =>
    route.fulfill({
      json: showWarnings
        ? {
            current: { sha: "a123456789".repeat(4), subject: "Current release", url: null },
            target: { sha: "b123456789".repeat(4), subject: "Next release", url: null },
            operation: {
              kind: "update",
              phase: "preparing",
              since: "2026-12-03T00:00:00Z",
              waiting: { runs: 0, ci_jobs: 0 },
            },
            update: {
              kind: "manual",
              sha: "b123456789".repeat(4),
              release: "release/2",
              steps: [{ version: 2, ticket: "/workspaces/acme/repos/demo/tickets/42" }],
              confirmed: false,
            },
          }
        : { current: null, target: null, operation: null },
    }),
  );
  await page.route("**/api/v1/repos/*/tickets/42", (route) =>
    route.fulfill({ json: { title: "Prepare the Hub for the next release" } }),
  );

  await page.route("**/-/guildbotics/api/scheduler/status", async (route) => {
    const response = await route.fetch();
    const status = await response.json();
    await route.fulfill({
      response,
      json: { ...status, scheduler: { ...status.scheduler, running: true, state: "running" } },
    });
  });

  const missingPath = "/workspaces/acme/missing/" + "example".repeat(22);
  await page.goto(missingPath);
  await expect(page).toHaveTitle("Page not found");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
  await expect(page.getByText(missingPath, { exact: true })).toBeVisible();
  await expect(
    page.getByRole("link", { name: "#42 Prepare the Hub for the next release" }),
  ).toBeVisible();
  await expect(page.locator(".sha").filter({ hasText: "a123456789" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Automation" }).getByRole("status")).toHaveText(
    "Running",
  );
  const band = page.getByRole("alert", { name: "demo-command failed for Local Agent." });
  await expect(band).toBeVisible();
  await band.getByRole("button", { name: "Run diagnostics" }).click();
  await expect(band.getByRole("status")).toHaveText("Diagnostics completed successfully.");
  const close = band.getByRole("button", { name: "Close" });
  // An icon-only action: no border, a background on hover.
  await expect(close).toHaveCSS("border-top-style", "none");
  await close.click();
  await expect(band.getByText("Could not dismiss this warning. Try again.")).toBeVisible();
  await capture(page, "shell-warnings-not-found");

  await page.getByRole("link", { name: "Home" }).click();
  await expect(page).toHaveURL(/\/workspaces\/acme\/task-flow$/);

  showWarnings = false;
  await page.goto("/workspaces/acme/setup?section=project");
  const settingsNav = page.getByRole("navigation", { name: "Settings sections" });
  const selectedSection = settingsNav.getByRole("link", { name: "Workspace", exact: true });
  await expect(page.getByRole("navigation", { name: "Main" })).toHaveCount(0);
  await expect(selectedSection).toHaveAttribute("aria-current", "page");
  await expect(selectedSection).toHaveCSS("font-weight", "400");
  await expect(selectedSection).toHaveCSS("font-size", "16px");
  if (directory) await capture(page, "shell-settings");

  const entry = await browser.newPage({ baseURL });
  try {
    await entry.route("**/-/guildbotics/api/session", (route) =>
      route.fulfill({ status: 500, json: { code: "internal_error", message: "Fixture failure" } }),
    );
    await entry.goto("/enter#fixture");
    await expect(entry).toHaveTitle("Sign in to GuildBotics");
    await expect(entry.getByRole("alert")).toContainText("Could not sign in to GuildBotics.");
    await capture(entry, "shell-entry");
  } finally {
    await entry.close();
  }
});

for (const language of ["ja", "en"]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`workspace actions stay visible in ${language} and ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await page.route("**/api/v1/admin/language", (r) => r.fulfill({ json: { language } }));
      let count = 3;
      await page.route("**/api/v1/workspaces*", (r) =>
        r.fulfill({
          json: {
            items: Array.from({ length: count }, (_, i) => ({
              name:
                i === 0
                  ? "acme"
                  : i === 1
                    ? "workspace-742d123456789123456789123456789"
                    : "sandbox-" + i,
              lanes: [],
            })),
          },
        }),
      );
      for (const width of [1024, 1440]) {
        count = width === 1024 ? 3 : 40;
        await page.setViewportSize({ width, height: 720 });
        await page.goto("/workspaces/acme/task-flow");
        await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
        for (const compact of [false, true]) {
          const trigger = compact
            ? page.getByRole("button", { name: /^(Workspace|ワークスペース): acme/ })
            : page.locator("#workspace-switch");
          await trigger.click();
          const role = compact ? "menuitem" : "option";
          const create = page.getByRole(role, { name: /新規作成|New workspace/ });
          const manage = page.getByRole(role, { name: /ワークスペースの管理|Manage workspaces/ });
          const names = page.locator(".workspace-options").first();
          await expect(names.getByRole(role)).toHaveCount(count);
          for (const action of [create, manage]) await expect(action).toBeInViewport({ ratio: 1 });
          const top = (await manage.boundingBox())!.y;
          await names.evaluate((el) => {
            el.scrollTop = el.scrollHeight;
          });
          if (count > 3) expect(await names.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
          for (const action of [create, manage]) await expect(action).toBeInViewport({ ratio: 1 });
          expect((await manage.boundingBox())!.y).toBeCloseTo(top, 0);
          if (compact) await manage.click();
          else {
            await page.keyboard.press("ArrowUp");
            await page.keyboard.press("Enter");
          }
          await expect(page.getByRole("dialog").getByRole("listitem")).toHaveCount(count);
          await page.keyboard.press("Escape");
          await expect(page.getByRole("dialog")).toHaveCount(0);
          await trigger.click();
          await create.click();
          await expect(page.getByRole("dialog").getByRole("textbox").first()).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(page.getByRole("dialog")).toHaveCount(0);
          await page.locator(".sidebar-toggle").click();
        }
      }
    });
  }
}
