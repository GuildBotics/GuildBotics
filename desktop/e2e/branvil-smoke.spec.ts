// Real-wire journeys against the disposable service owned by start-stack.mjs.

import { readFile } from "node:fs/promises";
import { expect, request, test, type Page } from "@playwright/test";
import { enter, entryEnv } from "./branvil-enter";

const env = {
  workspace: "acme",
};

test.describe.configure({ mode: "serial" });

// Script errors and CSP violations fail every test (a 404 of an optional endpoint does not).
const problems = new WeakMap<Page, string[]>();
test.beforeEach(({ page }) => {
  const list: string[] = [];
  problems.set(page, list);
  page.on("pageerror", (e) => list.push(`pageerror: ${e.message}`));
  page.on("console", (m) => {
    if (m.type() === "error" && /Content Security Policy|Refused to/i.test(m.text()))
      list.push(m.text());
  });
});
test.afterEach(({ page }) => {
  expect(problems.get(page) ?? []).toEqual([]);
});

async function openTaskFlow(page: Page) {
  await enter(page, `/workspaces/${env.workspace}/task-flow`);
  await expect(
    page.getByRole("heading", { name: /^(Ticket management|チケット管理)$/ }),
  ).toBeVisible();
}

test("enters through the host session and keeps it across reloads", async ({ page, context }) => {
  await enter(page, "/workspaces");
  await page.reload();
  await expect(page.getByRole("link", { name: /^(Settings|設定)$/ })).toBeVisible();
  // No secret is kept in web storage.
  const stored = await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }));
  expect(stored).not.toMatch(/bvt_/);
  // Without the session cookie every page shows how to get one; an unknown code is refused.
  await context.clearCookies();
  await page.goto("/settings/repositories");
  await expect(page.getByText("guildbotics open", { exact: true })).toBeVisible();
  await expect(page.getByText("sh scripts/hub-forward.sh join --hub <Hub>", { exact: true })).toBeVisible();
  await expect(page.getByRole("textbox")).toHaveCount(0);
  await page.goto("/enter#reused-or-made-up");
  await expect(
    page.getByText(/already been used or has expired|使用済みか、期限が切れています/),
  ).toBeVisible();
});

async function addTicket(page: Page) {
  const toggle = page.getByRole("button", { name: /^(New|新規) \d+$/ });
  await expect(toggle).toBeEnabled();
  if ((await toggle.getAttribute("aria-expanded")) === "false") await toggle.click();
  await page.getByRole("complementary", { name: /New tickets|新規チケット/ })
    .getByRole("button", { name: /^(Add ticket|チケットを追加)$/ }).click();
}

test("downloads a ticket attachment with its original name and bytes", async ({ page }) => {
  await openTaskFlow(page);
  await addTicket(page);
  const dialog = page.getByRole("dialog");
  const names = ["確認 1.png", "__init__%202026.csv", "[a](b).txt"];
  const buffer = Buffer.from("<html><body>not an image</body></html>");
  await dialog.getByRole("textbox", { name: /^(Title|タイトル)$/ }).fill("Download attachment");
  const choosing = page.waitForEvent("filechooser");
  await dialog.getByRole("button", { name: /^(Attach files|ファイルを添付)$/ }).click();
  await (await choosing).setFiles(names.map((name) => ({ name, mimeType: "image/png", buffer })));
  await expect(dialog.getByRole("textbox", { name: /^(Description|本文)$/ })).toHaveValue(/^\[確認 1\.png\]\(\/api\//);
  const created = page.waitForResponse((res) =>
    res.request().method() === "POST" && res.url().endsWith("/tickets"),
  );
  await dialog.getByRole("button", { name: /^(Create ticket|チケットを作成)$/ }).click();
  const ticket = await (await created).json();
  await page.goto(new URL(ticket.url).pathname);
  for (const name of names) {
    const downloading = page.waitForEvent("download");
    await page.getByRole("link", { name, exact: true }).click();
    const download = await downloading;
    expect(download.suggestedFilename()).toBe(name);
    expect(await readFile(await download.path())).toEqual(buffer);
  }
});

test("creates a ticket, moves it from the new tickets panel, and persists the move across reloads", async ({
  page,
}) => {
  await openTaskFlow(page);
  const title = `E2E ticket ${Date.now()}`;
  await addTicket(page);
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("combobox", { name: /^(Progress|進行状況)$/ }).click();
  const newOption = page.getByRole("option", { name: /^(New|新規)$/ });
  await expect(newOption).toBeVisible();
  await expect(page.getByRole("option", { name: /^(Done|完了)$/ })).toHaveCount(0);
  await newOption.click();
  await dialog.getByRole("textbox", { name: /^(Title|タイトル)$/ }).fill(title);
  const seen = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/api/v1/workspaces/acme/board/seen",
  );
  await dialog.getByRole("button", { name: /^(Create ticket|チケットを作成)$/ }).click();
  const card = page.getByRole("article", { name: new RegExp(title) });
  const row = page.getByRole("listitem").filter({ hasText: title });
  await expect(row).toBeInViewport({ ratio: 0.9 });
  await expect(card).toHaveCount(0);
  // Displayed in the panel, it is seen on every screen.
  expect((await seen).ok()).toBe(true);
  await expect(page.getByRole("button", { name: /^(New|新規) \d+$/ })).toHaveAccessibleDescription("");

  // One representative write journey; drag and assignment branches live in component tests.
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      /^\/api\/v1\/repos\/[^/]+\/tickets\/[^/]+\/board$/.test(new URL(response.url()).pathname),
  );
  await row.getByRole("button", { name: /Move to top of Ready|着手可の最初へ/ }).click();
  expect((await saved).ok()).toBe(true);
  const ready = card.getByRole("button", { name: /^(Progress of .*: Ready |.* の進行状況: 着手可 )/ });
  await expect(ready).toBeVisible();

  await page.reload();
  await expect(ready).toBeVisible();
});

test("persists a card dropped in the space between two Ready cards", async ({ page }) => {
  // Keep the drag source and the gap in view together.
  await page.setViewportSize({ width: 1440, height: 1200 });
  await openTaskFlow(page);
  for (const title of ["Gap third", "Gap second", "Gap first"]) {
    await addTicket(page);
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: /^(Progress|進行状況)$/ }).click();
    await page.getByRole("option", { name: /^(Ready|着手可)$/ }).click();
    await dialog.getByRole("textbox", { name: /^(Title|タイトル)$/ }).fill(title);
    await dialog.getByRole("button", { name: /^(Create ticket|チケットを作成)$/ }).click();
    await expect(page.getByRole("article", { name: new RegExp(title) })).toBeVisible();
  }
  const cards = page.getByRole("article", { name: /Gap / });
  await expect(cards).toHaveText([/Gap first/, /Gap second/, /Gap third/]);
  // Hover can scroll the figure, so measure the gap afterwards.
  await cards.nth(2).hover({ position: { x: 40, y: 8 } });
  const first = (await cards.nth(0).boundingBox())!;
  const second = (await cards.nth(1).boundingBox())!;
  const x = first.x + 40;
  const y = (first.y + first.height + second.y) / 2;
  await page.mouse.down();
  await page.mouse.move(x, y, { steps: 12 });
  await page.mouse.move(x + 1, y);
  await page.mouse.up();
  const order = [/Gap first/, /Gap third/, /Gap second/];
  await expect(cards).toHaveText(order);
  await page.reload();
  await expect(cards).toHaveText(order);
});

test("shows a change made elsewhere without a reload (event stream)", async ({ page }) => {
  // The change must come after the page's event stream is open (the GUI shows no indicator for it).
  const streamOpen = page.waitForResponse(
    (r) => new URL(r.url()).pathname === "/api/v1/events" && r.ok(),
  );
  await openTaskFlow(page);
  await streamOpen;
  const empty = page.getByText(/^(No tickets to show\.|表示するチケットはありません。)$/);
  await expect(page.getByRole("article").first().or(empty)).toBeVisible();
  // Another HTTP client uses the shared host session to create a ticket in the
  // workspace's first repository.
  const api = await request.newContext({
    baseURL: entryEnv.base,
    storageState: await page.context().storageState(),
  });
  const { csrf } = await (await api.get("/api/v1/session")).json();
  const repos = (await (await api.get("/api/v1/repos")).json()) as { items: { path: string }[] };
  const repo = repos.items.find((r) => r.path.startsWith(`${env.workspace}/`))?.path as string;
  const title = `Made elsewhere ${Date.now()}`;
  const created = await api.post(`/api/v1/repos/${encodeURIComponent(repo)}/tickets`, {
    headers: { "X-GuildBotics-CSRF": csrf },
    data: { title, body: "", labels: [], lane: "ready" },
  });
  expect(created.status()).toBe(201);
  await expect(page.getByRole("article", { name: new RegExp(title) })).toBeVisible();
  const ticket = (await created.json()) as { url: string; key: string };
  const posted = await api.post(`/api/v1/repos/${encodeURIComponent(repo)}/tickets/${ticket.key}/comments`, {
    headers: { "X-GuildBotics-CSRF": csrf },
    data: { body: "Opened through a comment link" },
  });
  expect(posted.status()).toBe(201);
  const comment = (await posted.json()) as { url: string; id: string };
  expect(new URL(ticket.url).pathname).toBe(`/workspaces/acme/repos/demo/tickets/${ticket.key}`);
  const tab = await page.context().newPage();
  await tab.goto(comment.url);
  const target = tab.locator(`[id="${comment.id}"]`);
  await expect(target).toHaveAttribute("data-target", "true");
  await tab.reload();
  await expect(target).toHaveAttribute("data-target", "true");
  await tab.close();
  await api.dispose();
});

test("defines labels with the ticket and keeps both selections after reload", async ({ page }) => {
  await openTaskFlow(page);
  await addTicket(page);
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox", { name: /^(Title|タイトル)$/ }).fill("検索結果を整理");
  const add = page.getByRole("button", { name: /New label|新規ラベル/ });
  const input = page.getByRole("textbox", { name: /Label name|ラベル名/ });
  await add.click();
  await expect(input).toBeFocused();
  await input.press("Escape");
  await expect(input).toBeHidden();
  await add.click();
  await input.fill("UI");
  await input.press("Enter");
  const first = page.getByRole("checkbox", { name: "UI", exact: true });
  await expect(first).toBeChecked();
  const saved = page.waitForResponse(
    (r) => r.request().method() === "POST" && r.url().endsWith("/tickets"),
  );
  await dialog.getByRole("button", { name: /^(Create ticket|チケットを作成)$/ }).click();
  const ticket = (await (await saved).json()) as { url: string };
  await page.goto(new URL(ticket.url).pathname);
  await expect(first).toBeChecked();
  await add.click();
  await input.fill("検索");
  await input.press("Enter");
  const second = page.getByRole("checkbox", { name: "検索", exact: true });
  await expect(second).toBeChecked();
  await page.reload();
  await expect(first).toBeChecked();
  await expect(second).toBeChecked();
});

test("adds a blocker by title and keeps it after reload", async ({ page }) => {
  await openTaskFlow(page);
  const api = page.request;
  const { csrf } = await (await api.get("/api/v1/session")).json();
  const create = async (title: string) => {
    const response = await api.post("/api/v1/repos/acme%2Fdemo/tickets", {
      headers: { "X-GuildBotics-CSRF": csrf },
      data: { title, body: "", labels: [], lane: "ready" },
    });
    expect(response.status()).toBe(201);
    return response.json();
  };
  for (let i = 1; i <= 6; i++) await create(`検索欄の候補 ${i}`);
  const blocker = await create("検索欄を作る（入力中の条件を保持して、候補が多数ある場合もすべての結果を順に確認できるようにする）");
  const ticket = await create("候補を表示する");
  const group = page.getByRole("group", { name: /^(Blocked by|依存先)$/ });
  const input = group.getByRole("combobox");
  const option = page.getByRole("option", { name: /検索欄を作る/ });
  const link = group.getByRole("link", { name: /検索欄を作る/ });
  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 900 });
    for (const drawer of [true, false]) {
      if (drawer) {
        await page.goto(`/workspaces/${env.workspace}/task-flow`);
        await page.getByRole("link", { name: ticket.title }).click();
      } else {
        await page.goto(new URL(ticket.url).pathname);
      }
      await group.getByRole("button", { name: /Add to Blocked by|依存先を追加/ }).click();
      await input.fill("検索欄");
      const list = page.getByRole("listbox");
      await expect(list).toBeInViewport({ ratio: 1 });
      await expect.poll(async () => (await list.boundingBox())?.width).toBeGreaterThan(440);
      await option.hover();
      await expect(page.getByRole("tooltip", { name: blocker.title })).toContainText(blocker.title);
      await option.click();
      await expect(link).toContainText(blocker.title);
      await expect.poll(() => link.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    }
  }
  await expect(link).toHaveAttribute("href", new URL(blocker.url).pathname);
  await group.getByRole("button", { name: /^(Add|追加)$/ }).click();
  await expect(input).toBeHidden();
  await page.reload();
  await expect(link).toBeVisible();
  await link.focus();
  await expect(page.getByRole("tooltip", { name: blocker.title })).toContainText(blocker.title);
});

test("marks an interactive blocker until it is started from its card", async ({ page }) => {
  const stream = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/v1/events" && r.ok());
  await openTaskFlow(page);
  await stream;
  const api = page.request;
  const { csrf } = await (await api.get("/api/v1/session")).json();
  const headers = { "X-GuildBotics-CSRF": csrf };
  const tickets = "/api/v1/repos/acme%2Fdemo/tickets";
  const created: string[] = [];
  const create = async (data: object) => {
    const response = await api.post(tickets, { headers, data });
    expect(response.status()).toBe(201);
    const ticket = await response.json();
    created.push(ticket.key);
    return ticket;
  };
  try {
    const work = await create({ title: "Publish results", lane: "in_progress" });
    const check = await create({ title: "Check on device", lane: "ready", interactive: true });
    const card = page.getByRole("article", { name: /Check on device/ });
    await expect(card).toBeVisible();
    const linked = await api.patch(`${tickets}/${work.key}`, {
      headers, data: { add_blocked_by: [check.url] },
    });
    expect(linked.status()).toBe(200);

    const badge = card.getByText(/^(Awaiting start|開始待ち)$/);
    const entry = page.getByRole("link", { name: /^(Ticket management|チケット管理)/ });
    const mode = page.getByRole("combobox", { name: /^(Mode|進め方)$/ });
    const count = /1 awaiting start|開始待ち 1 件/;
    await expect(badge).toBeVisible();
    await expect(entry).toHaveAccessibleName(count);
    await expect(mode).toHaveAccessibleDescription(count);
    await card.getByRole("button", { name: /Progress of|の進行状況/ }).click();
    await page.getByRole("menuitem", { name: /^(In progress|作業中)$/ }).click();
    await expect(card.getByRole("button", { name: /In progress|作業中/ })).toBeVisible();
    await expect(badge).toBeHidden();
    await expect(entry).not.toHaveAccessibleName(count);
    await expect(mode).toHaveAccessibleDescription("");
  } finally {
    // The service journey counts in-progress tickets in this same workspace.
    for (const key of created) {
      const closed = await api.patch(`${tickets}/${key}`, { headers, data: { state: "closed" } });
      expect.soft(closed.status()).toBe(200);
    }
  }
});
