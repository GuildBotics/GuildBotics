import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, type Page } from "@playwright/test";
import { captureRepositoryScreen } from "./repository-screenshot";
import { test } from "./stack-context";

const repository = "acme/demo";
const repoPage = "/workspaces/acme/repos/demo";
const flowPage = "/workspaces/acme/task-flow";
const at = "2026-11-06T09:00:00Z";
const workspace = { name: "acme", lanes: ["new", "ready", "in_progress", "done"] };
const pageOf = (items: unknown[]) => ({ items, next_cursor: null });

async function fixture(
  page: Page,
  { withFilters = false, dense = false, withContext = false, withLinks = false, fresh = 0, delayed = false } = {},
) {
  const origin = new URL(page.url()).origin;
  const ticket = {
    url: origin + repoPage + "/tickets/1",
    repository,
    key: "1",
    title: "検索結果の件数と絞り込みをリストの上に表示する",
    body: withLinks
      ? "結果を絞り込んだときの表示を、[画面の仕様](https://example.com/spec)にまとめました。"
      : "結果を絞り込んだときも、一致した項目の件数を確認できるようにします。",
    state: "open",
    state_reason: null,
    author: "demo-owner",
    repair: false,
    lane: "ready",
    rank: "0|a",
    labels: ["UI"],
    assignee: { name: "demo-agent", assigned_at: at },
    interactive: false,
    interactive_ancestor: null,
    upstream_issue: null,
    parent: null,
    children: [],
    blocked_by: [],
    blocks: [],
    comments: [],
    created_at: at,
    updated_at: at,
    closed_at: null,
    revision: 1,
  };
  const pull = {
    url: origin + repoPage + "/pulls/3",
    label: "!3",
    title: "検索結果の件数を表示する",
    state: "open",
    merged: false,
    closes: true,
  };
  const title = "検索条件を変えても、キーボードで結果を確認しながら操作を続けられるようにする";
  const linkedPulls = dense
    ? [
        { ...pull, title },
        ...Array.from({ length: 12 }, (_, i) => ({
          ...pull,
          url: origin + repoPage + `/pulls/${i + 4}`,
          label: `!${i + 4}`,
          title: title.repeat(i + 1),
          state: i < 4 ? "open" : "closed",
          merged: i >= 4 && i < 8,
          closes: i % 2 === 0,
        })),
      ]
    : [pull];
  const labels = dense
    ? [
        "不具合",
        "検索",
        "アクセシビリティ",
        ...Array.from({ length: 10 }, (_, i) => `ラベル ${i + 1}`),
        "UI",
      ]
    : ticket.labels;
  const relations = dense
    ? Array.from({ length: 3 }, (_, index) => ({
        ...ticket,
        key: String(index + 4),
        url: origin + repoPage + `/tickets/${index + 4}`,
        title: title.repeat(index),
        state: index === 1 ? "closed" : "open",
      }))
    : [];
  if (dense) relations[0].title = "検索欄を作る";
  const closed = {
    ...ticket,
    key: "4",
    url: origin + repoPage + "/tickets/4",
    title: "検索できる項目を整理する",
    state: "closed",
    lane: "done",
    blocks: [ticket],
    pull_requests: [],
  };
  const second = {
    ...ticket,
    key: "2",
    rank: "0|b",
    url: origin + repoPage + "/tickets/2",
    title: "該当する項目がないときに案内を表示する",
    labels: [],
    assignee: dense ? null : ticket.assignee,
    blocked_by: withContext ? [] : [ticket],
    blocks: withContext ? [ticket] : [],
    pull_requests: dense ? linkedPulls.slice(-1) : [],
  };
  const ready = [
    {
      ...ticket,
      labels,
      blocked_by: withContext ? [closed, second] : [],
      pull_requests: linkedPulls,
    },
    second,
    {
      ...ticket,
      key: "3",
      rank: "0|c",
      url: origin + repoPage + "/tickets/3",
      title: dense ? ticket.title : "キーボードで検索条件を消せるようにする",
      labels: [],
      pull_requests: [],
    },
  ];
  let cards = withFilters
    ? [
        ...ready.slice(0, 2),
        {
          ...ready[2],
          assignee: { name: "sample-agent", assigned_at: at },
          interactive: true,
        },
      ]
    : ready;
  if (delayed) second.blocked_by = [ready[2]];
  for (let i = 0; i < fresh; i++) {
    cards.push({
      ...ready[2],
      key: String(i + 6),
      url: origin + repoPage + "/tickets/" + (i + 6),
      lane: "new",
      title: i ? title.repeat(3) : "検索結果を保存する",
      labels: i % 3 === 1 ? ["UI", "不具合", "検索", "アクセシビリティ", "後回し"] : ["UI"],
      comment_summary: i % 3 === 1 ? { count: 12, last_at: at } : null,
    });
  }
  const repo = { path: repository, labels: ["UI"], upstream: null, default_branch: "main" };
  const reads = new Map<string, unknown>([
    ["/session", { me: { name: "demo-owner", kind: "owner" }, csrf: "fixture-only" }],
    ["/workspaces", pageOf([workspace])],
    ["/workspaces/acme", workspace],
    [
      "/repos",
      pageOf(
        dense
          ? [
              { ...repo, labels },
              { ...repo, path: "acme/web" },
            ]
          : [repo],
      ),
    ],
    [
      "/members",
      pageOf([
        { name: "demo-agent", display_name: "Demo Agent", kind: "agent" },
        { name: "sample-agent", display_name: "サンプルエージェント", kind: "agent" },
      ]),
    ],
    ["/admin/diagnostics", {}],
    [`/repos/${repository}`, { ...repo, labels }],
    [
      `/repos/${repository}/tickets/1`,
      { ...ticket, children: relations, labels, blocked_by: withLinks ? [second] : [] },
    ],
    [
      `/repos/${repository}/tickets/1/comments`,
      pageOf(
        withLinks
          ? [
              {
                id: "cmt_example",
                author: "demo-agent",
                body: `更新した[確認結果](https://example.com/results)です。関連するチケットは <a href="${repoPage}/tickets/2" data-branvil-kind="ticket" data-branvil-state="open">#2</a> と <a href="${repoPage}/tickets/4" data-branvil-kind="ticket" data-branvil-state="closed">#4</a> です。`,
                created_at: at,
                reactions: [],
              },
            ]
          : [],
      ),
    ],
    [`/repos/${repository}/tickets/1/pulls`, pageOf(linkedPulls)],
    [
      `/repos/${repository}/pulls/3`,
      {
        ...pull,
        number: 3,
        repository,
        body: "",
        author: "demo-agent",
        head: "search-count",
        head_sha: "a".repeat(40),
        base: "main",
        base_sha: "b".repeat(40),
        draft: false,
        created_at: at,
        updated_at: at,
        review_states: [],
        tickets: [],
        unanswered: [],
        changed_files: 1,
        revision: 1,
        landing: { next: "conditions", blockers: [], met: [] },
      },
    ],
    [
      `/repos/${repository}/pulls/3/checks`,
      {
        checks: dense ? [] : [{ name: "test", status: "completed", conclusion: "failure" }],
        required_names: [],
        checks_expected: !dense,
      },
    ],
  ]);
  await page.route("**/api/v1/**", async (route) => {
    const path = decodeURIComponent(new URL(route.request().url()).pathname).replace(
      /^\/api\/v1/,
      "",
    );
    if (path === "/events") {
      await route.fulfill({ contentType: "text/event-stream", body: ": fixture\n\n" });
    } else if (path.endsWith("/board/cards")) {
      const showClosed =
        withContext && new URL(route.request().url()).searchParams.get("state") === "all";
      await route.fulfill({ json: pageOf(showClosed ? [...cards, closed] : cards) });
    } else if (path.endsWith("/board/seen")) {
      const { tickets } = route.request().postDataJSON() as { tickets: string[] };
      cards = cards.map((card) =>
        tickets.includes(`${card.repository}#${card.key}`) ? { ...card, seen: true } : card,
      );
      await route.fulfill({ status: 204 });
    } else if (path.endsWith("/tickets/6/board")) {
      await route.fulfill({
        status: 409,
        json: { error: { code: "conflict", message: "チケットが更新されました。" } },
      });
    } else if (path.endsWith("/tickets/1/board")) {
      const { lane } = route.request().postDataJSON();
      const moved = { ...ready[0], lane };
      cards = lane === "ready" ? ready : [moved, ...ready.slice(1)];
      await route.fulfill({ json: moved });
    } else if (path.endsWith("/tickets/3/board")) {
      cards = [cards[2], ...cards.slice(0, 2)];
      await route.fulfill({ json: cards[0] });
    } else if (path.endsWith("/tickets/1") && route.request().method() === "PATCH") {
      await route.fulfill({
        status: 409,
        json: { error: { code: "children_open", message: "Children are still open." } },
      });
    } else if (/\/pulls\/[89]\/checks$/.test(path)) {
      await route.fulfill({ json: { checks: [], post_merge_checks: { status: "failing" } } });
    } else if (path.endsWith("/checks") && !reads.has(path)) {
      await route.fulfill({ json: { checks: [], checks_expected: false } });
    } else if (reads.has(path)) {
      await route.fulfill({ json: reads.get(path) });
    } else {
      await route.fulfill({
        status: 404,
        json: { error: { code: "not_found", message: "No fixture" } },
      });
    }
  });
}

test.use({ locale: "ja-JP", colorScheme: "light" });

async function screenshot(page: Page, name: string, width: number, ready?: () => Promise<void>) {
  const dir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (!dir) return;
  mkdirSync(dir, { recursive: true });
  const style = await page.addStyleTag({
    content:
      '[aria-label="警告"], [aria-label="システム健全性アラート"], [aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
  });
  try {
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      await ready?.();
      await page.screenshot({
        path: join(dir, `${name}-${width}-${colorScheme}.png`),
        animations: "disabled",
        mask: [page.locator(".secret, .mantine-PasswordInput-input")],
      });
    }
  } finally {
    await style.evaluate((element) => element.remove());
    await page.emulateMedia({ colorScheme: "light" });
  }
}

async function visionScreenshots(page: Page, name: string, width: number) {
  if (width !== 1024 || !process.env.GUILDBOTICS_SCREENSHOT_DIR) return;
  const cdp = await page.context().newCDPSession(page);
  for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
    await cdp.send("Emulation.setEmulatedVisionDeficiency", { type });
    await screenshot(page, `${name}-${type}`, width);
  }
  await cdp.detach();
}

test("moves a panel row to the top of Ready in empty space above a dependency-shifted card", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1100 });
  await fixture(page, { fresh: 1, delayed: true });
  await page.goto(flowPage);
  await page.getByRole("button", { name: "新規 1" }).click();
  const row = page.getByRole("listitem").filter({ hasText: "検索結果を保存する" });
  const column = page
    .locator(".rel-column")
    .filter({ has: page.getByRole("article", { name: /^acme\/demo#2 / }) });
  await expect.poll(() => column.evaluate((el) =>
    el.firstElementChild!.getBoundingClientRect().top - el.getBoundingClientRect().top,
  )).toBeGreaterThan(80);
  const placed = page.waitForRequest((req) => req.url().endsWith("/tickets/6/board"));
  // The column accepts pointer events only once the drag has started.
  const box = (await column.boundingBox())!;
  await row.hover();
  await page.mouse.down();
  await page.mouse.move(box.x + 40, box.y + 20, { steps: 12 });
  await page.mouse.up();
  expect((await placed).postDataJSON()).toEqual({ lane: "ready" });
});

for (const width of [1440, 1024]) {
  test(`distinguishes text links from ticket references at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { withLinks: true });
    await page.goto(repoPage + "/tickets/1");

    const bodyLink = page.getByRole("link", { name: "画面の仕様" });
    const comment = page.locator("#cmt_example");
    const commentLink = comment.getByRole("link", { name: "確認結果" });
    const timestamp = comment.locator('a[href$="#cmt_example"]');
    const openReference = comment.getByRole("link", { name: /^#2,/ });
    const closedReference = comment.getByRole("link", { name: /^#4,/ });
    const relation = page.getByRole("link", { name: /#2 該当する項目がないとき/ });
    const row = page.getByRole("link", { name: /!3 検索結果の件数を表示する/ });
    await expect(row).toBeVisible();
    await expect(closedReference).toBeVisible();

    const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
    if (phase) await captureRepositoryScreen(page, `ticket-links-${phase}`, width);

    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      await page.mouse.move(0, 0);
      await expect(commentLink).toHaveCSS("text-decoration-line", "underline");
      await expect(bodyLink).toHaveCSS("text-decoration-line", "underline");
      await expect(timestamp).toHaveCSS("text-decoration-line", "underline");
      await expect(relation).toHaveCSS("text-decoration-line", "underline");
      await expect(row).toHaveCSS("text-decoration-line", "none");
      const rowBackground = await row.evaluate((link) => getComputedStyle(link).backgroundColor);
      await row.hover();
      await expect(row).toHaveCSS("text-decoration-line", "none");
      await expect(row).not.toHaveCSS("background-color", rowBackground);

      const icons = [];
      for (const reference of [openReference, closedReference]) {
        const icon = await reference.evaluate(
          (link) => getComputedStyle(link, "::before").maskImage,
        );
        expect(icon).not.toBe("none");
        icons.push(icon);
        await expect(reference).toHaveCSS("text-decoration-line", "none");
        await reference.hover();
        await expect(reference).toHaveCSS("text-decoration-line", "underline");
      }
      expect(new Set(icons).size).toBe(2);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    }
  });

  test(`distinguishes task-flow context at ${width}px`, async ({ page }) => {
    const before = process.env.GUILDBOTICS_SCREENSHOT_PHASE === "before";
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { withContext: true });
    await page.goto(flowPage);
    const card = (key: number) =>
      page.getByRole("article", { name: new RegExp(`^acme/demo#${key} `) });
    const selection = (key: number) =>
      page.locator(".rel-card[aria-current=true]").filter({ has: card(key) });
    const closed = card(4);
    await card(1).click({ position: { x: 6, y: 30 } });
    await expect(closed.getByText("クローズ", { exact: true })).toBeVisible();
    await expect(selection(1)).toBeVisible();
    await page.mouse.move(0, 0);
    await screenshot(page, "flow-selected", width);

    if (!before) {
      await expect(card(1)).toHaveCSS("opacity", "1");
      await expect(card(2)).toHaveCSS("opacity", "1");
      await expect(closed).toHaveCSS("opacity", "0.7");
    }
    await closed.click({ position: { x: 6, y: 30 } });
    await expect(selection(4)).toBeVisible();
    if (!before) {
      await expect(closed).toHaveCSS("opacity", "0.7");
      await expect(selection(4)).toHaveCSS("opacity", "1");
      await expect(selection(4)).not.toHaveCSS("box-shadow", "none");
    }
    await page.mouse.move(0, 0);
    await screenshot(page, "flow-selected-closed", width);

    await page.keyboard.press("Escape");
    const filter = page.getByRole("textbox", { name: "テキスト" });
    await filter.fill("検索結果の件数");
    await expect(card(2)).toBeVisible();
    await expect(closed).toHaveCount(0);
    await expect(card(3)).toHaveCount(0);
    await screenshot(page, "flow-context", width);
    if (before) return;

    await expect(card(1)).toHaveCSS("opacity", "1");
    await card(1).click({ position: { x: 6, y: 30 } });
    await expect(closed).toBeVisible();
    for (const context of [card(2), closed]) {
      await expect(context).toHaveCSS("opacity", "0.7");
      await expect(context).toHaveCSS("outline-style", "none");
      await expect(context.getByText("絞り込み対象外", { exact: true })).toBeVisible();
    }
    await expect(
      page.locator(".rel-lines g[data-from='acme/demo#4'][data-to='acme/demo#1']"),
    ).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    await visionScreenshots(page, "flow-context", width);

    await page.keyboard.press("Escape");
    await expect(closed).toHaveCount(0);
    await filter.fill("一致しない検索");
    await expect(page.getByRole("article")).toHaveCount(0);
    await filter.clear();
    await page.getByRole("checkbox", { name: "クローズしたチケットも表示" }).check();
    await expect(closed).toHaveCSS("opacity", "0.7");
    await expect(closed.getByText("絞り込み対象外")).toHaveCount(0);
  });

  test(`keeps the new tickets list beside the figure at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { withFilters: true, fresh: 30 });
    await page.goto(flowPage + "?assignee=demo-agent&assignee=sample-agent");
    await page.getByRole("button", { name: "新規 30" }).click();
    const panel = page.getByRole("complementary", { name: /新規チケット/ });
    const rows = panel.getByRole("listitem");
    await expect(rows).toHaveCount(30);
    await screenshot(page, "many", width);
    // A row with comments is as high as one without, and shows all of their count and date.
    const heights = await rows.evaluateAll((all) => all.map((row) => row.clientHeight));
    expect(new Set(heights.slice(1)).size).toBe(1);
    const comments = rows.nth(1).getByText("コメント 12 件 · 最終 2026/11/06");
    await expect(comments).toBeVisible();
    expect(
      await comments.evaluate((el) => {
        const row = el.closest("li")!;
        return el.scrollWidth <= el.clientWidth && row.scrollHeight <= row.clientHeight;
      }),
    ).toBe(true);
    await rows.last().scrollIntoViewIfNeeded();
    const add = panel.getByRole("button", { name: "チケットを追加" });
    await expect(add).toBeInViewport();
    expect(await add.evaluate((button) => button.scrollHeight <= button.clientHeight)).toBe(true);
    await expect(page.getByRole("article").first()).toBeInViewport();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    const card = page.getByRole("article").first();
    const placed = page.waitForRequest((req) => req.url().endsWith("/tickets/6/board"));
    await rows.first().dragTo(card, { targetPosition: { x: 20, y: 5 } });
    expect((await placed).postDataJSON()).toEqual({ lane: "ready", before: "acme/demo#1" });
    await expect(panel.getByRole("alert")).toBeVisible();
    await screenshot(page, "failure", width);
  });

  test(`captures the card filter menu and new-ticket form at ${width}px`, async ({ page }) => {
    test.skip(!process.env.GUILDBOTICS_SCREENSHOT_DIR, "Set the screenshot output directory");
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { withFilters: true });
    await page.goto(flowPage + "?assignee=demo-agent&assignee=sample-agent");
    const toolbar = page.getByRole("search");
    await toolbar.getByRole("combobox", { name: "進め方" }).click();
    await expect(page.getByRole("option", { name: "対話のみ", exact: true })).toBeVisible();
    await screenshot(page, "flow-menu", width);
    await page.keyboard.press("Escape");

    await page.getByRole("button", { name: "新規 0" }).click();
    await screenshot(page, "empty", width);
    await page.getByRole("button", { name: "チケットを追加", exact: true }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await dialog.getByText("UI", { exact: true }).click();
    await screenshot(page, "flow-new-ticket", width);
  });

  test(`captures a new ticket in the panel at ${width}px`, async ({ page }) => {
    test.skip(!process.env.GUILDBOTICS_SCREENSHOT_DIR, "Set the screenshot output directory");
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { withFilters: true, fresh: 1 });
    await page.goto(flowPage + "?assignee=demo-agent&assignee=sample-agent");
    const button = page.getByRole("button", { name: "新規 1" });
    await expect(button).toHaveAccessibleDescription("未確認 1 件");
    await screenshot(page, "button", width);
    await visionScreenshots(page, "button", width);
    await button.click();
    await expect(page.getByRole("img", { name: "未確認" })).toBeVisible();
    await screenshot(page, "after", width);
    await visionScreenshots(page, "unseen", width);
  });

  test(`identifies selected assignees and filters by ticket mode at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { withFilters: true });
    await page.goto(flowPage + "?assignee=demo-agent&assignee=sample-agent");
    const toolbar = page.getByRole("search");
    const ordinary = page.getByRole("article", { name: /^acme\/demo#1 / });
    const interactive = page.getByRole("article", { name: /^acme\/demo#3 / });
    await expect(ordinary).toBeVisible();
    await expect(interactive).toBeVisible();
    await screenshot(page, "flow-filters", width);

    const demo = toolbar.getByRole("img", { name: "Demo Agent (demo-agent)" });
    const sample = toolbar.getByRole("img", { name: "サンプルエージェント (sample-agent)" });
    await expect(demo).toBeVisible();
    await expect(sample).toBeVisible();
    await demo.focus();
    await expect(page.getByRole("tooltip")).toHaveText("Demo Agent (demo-agent)");
    await demo.press("Escape");
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);

    const mode = toolbar.getByRole("combobox", { name: "進め方" });
    for (const [option, visible, hidden] of [
      ["対話以外", ordinary, interactive],
      ["対話のみ", interactive, ordinary],
    ] as const) {
      await mode.click();
      await page.getByRole("option", { name: option, exact: true }).click();
      await expect(visible).toBeVisible();
      await expect(hidden).toHaveCount(0);
    }
    await mode.click();
    await page.getByRole("option", { name: "進め方: すべて" }).click();
    await expect(ordinary).toBeVisible();
    await expect(interactive).toBeVisible();

    await toolbar
      .getByRole("button", { name: "サンプルエージェントを絞り込みから外す" })
      .press("Enter");
    await expect(sample).toHaveCount(0);
    await expect(interactive).toHaveCount(0);
    await expect(ordinary).toBeVisible();

    await toolbar.getByRole("combobox", { name: "担当者" }).fill("サンプル");
    await page.getByRole("option", { name: "サンプルエージェント" }).click();
    await expect(sample).toBeVisible();
    await expect(interactive).toBeVisible();
  });

  test(`bounds ticket relations, pull requests and card labels at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, { dense: true });
    const capturingBefore = process.env.GUILDBOTICS_SCREENSHOT_PHASE === "before";
    await page.goto(repoPage + "/tickets/1");
    const pulls = page.getByRole("region", { name: "プルリクエスト" });
    const relations = page.getByRole("group", { name: "子チケット", exact: true });
    await expect(pulls.getByRole("link")).toHaveCount(13);
    await expect(relations.getByRole("link")).toHaveCount(3);
    await screenshot(page, "ticket-dense", width);
    if (process.env.GUILDBOTICS_SCREENSHOT_DIR) {
      await page
        .getByRole("heading", { name: "関係", exact: true })
        .evaluate((el) => el.scrollIntoView({ block: "start" }));
      await screenshot(page, "ticket-links", width);
    }
    if (!capturingBefore) {
      const repo = page.locator(".page-meta").getByRole("combobox", { name: "リポジトリ" });
      await expect(repo).toHaveValue("acme/demo");
      await expect(
        page.getByText("acme/demo", { exact: true }).filter({ visible: true }),
      ).toHaveCount(0);
      for (const group of [pulls, relations]) {
        const dimensions = await group.getByRole("link").evaluateAll((links) =>
          links.map((link) => ({
            height: link.getBoundingClientRect().height,
            spills:
              link.getBoundingClientRect().right >
              link.parentElement!.getBoundingClientRect().right,
          })),
        );
        const name = group === pulls ? "pull requests" : "child tickets";
        expect(dimensions, name).toEqual(
          dimensions.map(() => ({ height: dimensions[0].height, spills: false })),
        );
        const title =
          group === pulls
            ? pulls.getByRole("link").last().locator(".mantine-Text-root").first()
            : relations.getByRole("link").last();
        await expect(title).toHaveCSS("text-overflow", "ellipsis");
        expect(await title.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
      }
      const hiddenStates = await pulls
        .locator(".mantine-Badge-root")
        .evaluateAll(
          (badges) =>
            badges.filter(
              (badge) =>
                badge.getBoundingClientRect().right >
                badge.closest("a")!.getBoundingClientRect().right,
            ).length,
        );
      expect(hiddenStates).toBe(0);
      await expect(pulls.getByRole("img", { name: /マージでこのチケット/ })).toHaveCount(7);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    }
    await page.goto(flowPage);
    const dense = page.getByRole("article", { name: /^acme\/demo#1 / });
    const empty = page.getByRole("article", { name: /^acme\/demo#3 / });
    await expect(dense).toBeVisible();
    await expect(empty).toBeVisible();
    const filterByUi = async () => {
      await page.getByRole("combobox", { name: "ラベル", exact: true }).click();
      await page.getByRole("option", { name: "UI", exact: true }).click();
    };
    if (capturingBefore) {
      await screenshot(page, "flow-dense", width);
      await filterByUi();
      await screenshot(page, "flow-filtered-labels", width);
      return;
    }

    const summary = dense.getByRole("group", { name: "プルリクエスト" });
    await expect(summary.getByRole("link")).toHaveCount(1);
    const problem = summary.getByRole("link", { name: /!8 マージ済み.*マージ後の確認/ });
    await expect(problem).toHaveAttribute("href", repoPage + "/pulls/8#post-merge-checks");
    const problemLabel = problem.locator(".mantine-Badge-label");
    await expect(problemLabel).toHaveCSS("text-decoration-line", "none");
    await problem.hover();
    await expect(problemLabel).toHaveCSS("text-decoration-line", "underline");
    await problem.blur();
    await page.mouse.move(0, 0);
    await screenshot(page, "flow-dense", width);
    const labels = dense.getByRole("group", { name: "ラベル", exact: true });
    await expect(dense.getByRole("link", { name: "demo#1" })).toBeVisible();
    await expect(labels.getByText("不具合", { exact: true })).toBeVisible();
    await expect(labels.getByText("検索", { exact: true })).toBeVisible();
    await expect(labels.getByText("UI", { exact: true })).toBeHidden();
    const more = labels.getByRole("button", { name: "ほか 12 件のラベル" });
    await more.press("Enter");
    const rest = page.getByRole("dialog", { name: "ほか 12 件のラベル" });
    await expect(rest.getByText("アクセシビリティ", { exact: true })).toBeVisible();
    await expect(rest.getByText("UI", { exact: true })).toBeVisible();
    await expect(rest.getByText("不具合", { exact: true })).toHaveCount(0);
    await screenshot(page, "flow-label-list", width);
    await page.keyboard.press("Escape");
    await expect(rest).toHaveCount(0);
    await expect(more).toBeFocused();
    await expect(empty.getByRole("group", { name: "プルリクエスト" })).toHaveCount(0);
    expect((await dense.boundingBox())!.height).toBeGreaterThan(
      (await empty.boundingBox())!.height,
    );

    const withoutLabels = page.getByRole("article", { name: /^acme\/demo#2 / });
    const single = withoutLabels.getByRole("link", { name: "!15 クローズ" });
    for (const [card, pull] of [
      [dense, problem],
      [withoutLabels, single],
    ]) {
      const assignee = card.getByRole("button", { name: /担当/ });
      await expect(pull).toBeVisible();
      const [cardBox, pullBox, assigneeBox] = await Promise.all([
        card.boundingBox(),
        pull.boundingBox(),
        assignee.boundingBox(),
      ]);
      expect(
        Math.abs(pullBox!.y + pullBox!.height / 2 - assigneeBox!.y - assigneeBox!.height / 2),
      ).toBeLessThan(1);
      expect(pullBox!.x + pullBox!.width).toBeLessThan(assigneeBox!.x);
      expect(cardBox!.y + cardBox!.height - assigneeBox!.y - assigneeBox!.height).toBeLessThan(16);
    }

    const trigger = summary.getByRole("button", { name: "全13件" });
    await expect(trigger).toHaveText("+12");
    const [linkBox, triggerBox] = await Promise.all([problem.boundingBox(), trigger.boundingBox()]);
    expect(Math.abs(triggerBox!.x - linkBox!.x - linkBox!.width)).toBeLessThan(1);
    const height = (await dense.boundingBox())!.height;
    await page.emulateMedia({ reducedMotion: "reduce" });
    await trigger.press("Enter");
    const list = page.getByRole("dialog", { name: "全13件" });
    await expect(list.getByRole("link")).toHaveCount(13);
    const first = list.getByRole("link", { name: "!3 オープン", exact: true });
    const warning = list.getByRole("link", { name: /!8 マージ済み.*マージ後の確認/ });
    await expect(first).toBeVisible();
    const expectAligned = async () => {
      await expect(async () => {
        const [reference, anchor, item, longItem, popup] = await Promise.all([
          problem.boundingBox(),
          summary.boundingBox(),
          first.boundingBox(),
          warning.boundingBox(),
          list.boundingBox(),
        ]);
        expect(Math.abs(reference!.x - popup!.x)).toBeLessThan(2);
        expect(item!.x - popup!.x).toBeGreaterThanOrEqual(6);
        expect(popup!.x + popup!.width - longItem!.x - longItem!.width).toBeGreaterThanOrEqual(6);
        expect(
          Math.min(
            Math.abs(popup!.y - anchor!.y - anchor!.height),
            Math.abs(anchor!.y - popup!.y - popup!.height),
          ),
        ).toBeLessThan(2);
      }).toPass({ timeout: 5000 });
    };
    await expectAligned();
    await expect(summary).toHaveCSS("border-bottom-left-radius", "0px");
    await expect(list).toHaveCSS("border-top-left-radius", "0px");
    const bottomRadius = await list.evaluate(
      (element) => getComputedStyle(element).borderBottomLeftRadius,
    );
    await expect(summary).toHaveCSS("border-top-left-radius", bottomRadius);
    await expect(problem).toHaveCSS("border-top-left-radius", bottomRadius);
    await expect(warning).toHaveAttribute("href", repoPage + "/pulls/8#post-merge-checks");
    expect((await dense.boundingBox())?.height).toBe(height);
    await expect(page).toHaveURL(flowPage);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    await screenshot(page, "flow-pull-list", width, expectAligned);
    await expectAligned();
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);
    await expect(trigger).toBeFocused();

    const anchor = (await summary.boundingBox())!;
    await page.setViewportSize({ width, height: Math.ceil(anchor.y + anchor.height + 96) });
    await trigger.press("Enter");
    await expect(list).toBeVisible();
    await expectAligned();
    await expect(summary).toHaveCSS("border-top-left-radius", "0px");
    await expect(list).toHaveCSS("border-bottom-left-radius", "0px");
    const topRadius = await list.evaluate(
      (element) => getComputedStyle(element).borderTopLeftRadius,
    );
    await expect(summary).toHaveCSS("border-bottom-left-radius", topRadius);
    await expect(problem).toHaveCSS("border-bottom-left-radius", topRadius);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);
    await page.setViewportSize({ width, height: 1100 });
    await filterByUi();
    await expect(labels.getByText("UI", { exact: true })).toBeVisible();
    expect((await labels.getByText("UI", { exact: true }).boundingBox())!.x).toBeLessThan(
      (await labels.getByText("不具合", { exact: true }).boundingBox())!.x,
    );
    await expect(withoutLabels.getByText("UI", { exact: true })).toHaveCount(0);
    await screenshot(page, "flow-filtered-labels", width);
    if (width === 1024 && process.env.GUILDBOTICS_SCREENSHOT_PHASE === "after") {
      const cdp = await page.context().newCDPSession(page);
      for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
        await cdp.send("Emulation.setEmulatedVisionDeficiency", { type });
        await screenshot(page, `flow-${type}`, width);
      }
      await cdp.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
      await cdp.detach();
    }
  });

  test(`keeps ticket and task-flow controls close to their results at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page);
    const fitsViewport = async () =>
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);

    await page.goto(repoPage + "/tickets/1");
    await expect(page.getByText("コメントはまだありません。")).toBeVisible();
    const close = page.getByRole("button", { name: "クローズ", exact: true });
    await expect(page.getByRole("button", { name: "削除", exact: true })).toBeVisible();
    await close.click();
    await expect(close.locator("../../..").getByRole("alert")).toContainText(
      "完了としてクローズできません",
    );
    await fitsViewport();
    await screenshot(page, "ticket-detail", width);
    if (process.env.GUILDBOTICS_SCREENSHOT_PHASE === "before") return;

    await page.getByRole("heading", { name: /検索結果の件数と絞り込み/ }).click();
    await expect(page.getByRole("textbox", { name: "タイトル" })).toBeVisible();
    const save = page.getByRole("button", { name: "保存", exact: true });
    await expect(save).toBeInViewport();
    await fitsViewport();
    await screenshot(page, "ticket-title-edit", width);
    await page.getByRole("button", { name: "キャンセル", exact: true }).click();
    await page.locator(".page-crumb").getByRole("link", { name: "チケット管理" }).click();

    await expect(page).toHaveURL(flowPage);
    const card = page.getByRole("article", { name: /^acme\/demo#1 / });
    const lane = card.getByRole("button", { name: /^acme\/demo#1 の進行状況/ });
    const graph = page.locator(".relations-board");
    await expect(graph.getByRole("search")).toBeVisible();
    const pull = card.getByRole("link", { name: /^!3 オープン/ });
    const pullLabel = pull.locator(".mantine-Badge-label");
    await expect(pull).toBeVisible();
    await expect(pullLabel).toHaveCSS("text-decoration-line", "none");
    await pull.hover();
    await expect(pullLabel).toHaveCSS("text-decoration-line", "underline");
    await lane.click();
    await page.getByRole("menuitem", { name: "作業中" }).click();
    // A move that is made shows in the figure alone: no notice by the card.
    await expect(lane).toHaveText("作業中");
    await expect(lane).toBeEnabled();
    await expect(page.locator(".rel-feedback")).toHaveCount(0);
    await screenshot(page, "flow-card-move", width);
    await lane.click();
    await page.getByRole("menuitem", { name: "着手可" }).click();
    await expect(lane).toHaveText("着手可");

    await card.getByRole("button", { name: /着手の順を開く/ }).click();
    const panel = page.getByRole("complementary", { name: "着手の順" });
    const rows = panel.locator(".pickup-row");
    await expect(rows).toHaveCount(3);
    const columns = await rows.evaluateAll((elements) =>
      elements.map((row) => ({
        x: row.querySelector(".pickup-ticket")!.getBoundingClientRect().x,
        height: row.getBoundingClientRect().height,
      })),
    );
    expect(
      columns.every((column) => column.x === columns[0].x && column.height === columns[0].height),
    ).toBe(true);
    await rows.filter({ hasText: "acme/demo#3" }).focus();
    await page.keyboard.press("Space");
    await page.keyboard.press("ArrowUp");
    await page.keyboard.press("ArrowUp");
    const written = page.waitForResponse((response) => response.url().endsWith("/tickets/3/board"));
    await page.keyboard.press("Space");
    await written;
    // A reorder that is made shows in the rows alone: once settled, the panel says nothing of it.
    await expect(rows.first()).toContainText("acme/demo#3");
    await expect(rows.first()).toHaveAttribute("draggable", "true");
    await expect(panel.getByRole("status")).toHaveCount(0);
    await expect(panel.getByRole("alert")).toHaveCount(0);
    await fitsViewport();
    await screenshot(page, "flow-pickup-order", width);

    const waiting = rows.filter({ hasText: "acme/demo#2" });
    await waiting.press("Enter");
    await expect(panel.locator(".pickup-detail")).toContainText("acme/demo#1 が閉じるまで");
    await page.emulateMedia({ colorScheme: "dark" });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", "dark");
    await fitsViewport();

    await page.goto(flowPage);
    // The link participates in sequential focus and opens the PR with Enter.
    await pull.focus();
    await page.keyboard.press("Shift+Tab");
    await expect(pull).not.toBeFocused();
    await page.keyboard.press("Tab");
    await expect(pull).toBeFocused();
    await expect(pull).toHaveCSS("outline-style", "solid");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(repoPage + "/pulls/3");
    await expect(page.getByRole("heading", { name: "!3 検索結果の件数を表示する" })).toBeVisible();
  });
}

for (const [locale, filters] of [
  ["en-US", [
    ["Progress", ["New", "Ready", "In progress", "Done", "Progress: Any"]],
    ["Mode", ["Interactive only", "Non-interactive only", "Mode: Any"]],
  ]],
  ["ja-JP", [
    ["進行状況", ["新規", "着手可", "作業中", "完了", "進行状況: すべて"]],
    ["進め方", ["対話のみ", "対話以外", "進め方: すべて"]],
  ]],
] as const) {
  test.describe(locale, () => {
    test.use({ locale });
    for (const dense of [false, true]) {
      const count = dense ? 2 : 1;
      test(`shows full filter values (repositories: ${count})`, async ({ page }) => {
        await fixture(page, { withFilters: true, dense });
        await page.goto(flowPage + "?assignee=demo-agent&assignee=sample-agent");
        const toolbar = page.getByRole("search");
        const fields = toolbar.locator("input[readonly]");
        await expect(fields).toHaveCount(dense ? 4 : 3);
        for (const width of [1440, 1024]) {
          await page.setViewportSize({ width, height: 1100 });
          for (const [name, options] of filters) {
            const select = toolbar.getByRole("combobox", { name, exact: true });
            for (const option of options) {
              await select.click();
              await page.getByRole("option", { name: option, exact: true }).click();
              await expect(select).toHaveValue(option);
              const clipped = await fields.evaluateAll((inputs) =>
                inputs
                  .filter((e) => e.scrollWidth > e.clientWidth)
                  .map((e) => (e as HTMLInputElement).value),
              );
              expect.soft(clipped, `${width}px: ${option}`).toEqual([]);
            }
          }
          await screenshot(page, `filters-${locale}-${count}`, width);
        }
      });
    }
  });
}
