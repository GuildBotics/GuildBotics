import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, type Page } from "@playwright/test";
import { test } from "./stack-context";

const repository = "acme/demo";
const repoPage = "/workspaces/acme/repos/demo";
const flowPage = "/workspaces/acme/task-flow";
const at = "2026-11-06T09:00:00Z";
const workspace = { name: "acme", lanes: ["new", "ready", "in_progress", "done"] };
const pageOf = (items: unknown[]) => ({ items, next_cursor: null });

async function fixture(page: Page, withFilters = false) {
  const origin = new URL(page.url()).origin;
  const ticket = {
    url: origin + repoPage + "/tickets/1",
    repository,
    key: "1",
    title: "検索結果の件数と絞り込みをリストの上に表示する",
    body: "結果を絞り込んだときも、一致した項目の件数を確認できるようにします。",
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
  const ready = [
    { ...ticket, pull_requests: [pull] },
    {
      ...ticket,
      key: "2",
      rank: "0|b",
      url: origin + repoPage + "/tickets/2",
      title: "該当する項目がないときに案内を表示する",
      blocked_by: [ticket],
      pull_requests: [],
    },
    {
      ...ticket,
      key: "3",
      rank: "0|c",
      url: origin + repoPage + "/tickets/3",
      title: "キーボードで検索条件を消せるようにする",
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
  const repo = { path: repository, labels: ["UI"], upstream: null, default_branch: "main" };
  const reads = new Map<string, unknown>([
    ["/session", { me: { name: "demo-owner", kind: "owner" }, csrf: "fixture-only" }],
    ["/workspaces", pageOf([workspace])],
    ["/workspaces/acme", workspace],
    ["/repos", pageOf([repo])],
    [
      "/members",
      pageOf([
        { name: "demo-agent", display_name: "Demo Agent", kind: "agent" },
        { name: "sample-agent", display_name: "サンプルエージェント", kind: "agent" },
      ]),
    ],
    ["/admin/diagnostics", {}],
    [`/repos/${repository}`, repo],
    [`/repos/${repository}/tickets/1`, ticket],
    [`/repos/${repository}/tickets/1/comments`, pageOf([])],
    [`/repos/${repository}/tickets/1/pulls`, pageOf([pull])],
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
      { checks: [], required_names: [], checks_expected: false },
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
      await route.fulfill({ json: pageOf(cards) });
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

async function screenshot(page: Page, name: string, width: number) {
  const dir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (!dir) return;
  mkdirSync(dir, { recursive: true });
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
    await page.screenshot({
      path: join(dir, `${name}-${width}-${colorScheme}.png`),
      animations: "disabled",
      style:
        '[aria-label="警告"], [aria-label="システム健全性アラート"], [aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
      mask: [page.locator(".secret, .mantine-PasswordInput-input")],
    });
  }
  await page.emulateMedia({ colorScheme: "light" });
}

for (const width of [1440, 1024]) {
  test(`identifies selected assignees and filters by ticket mode at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page, true);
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

    await page.getByRole("heading", { name: /検索結果の件数と絞り込み/ }).click();
    await expect(page.getByRole("textbox", { name: "タイトル" })).toBeVisible();
    const save = page.getByRole("button", { name: "保存", exact: true });
    await expect(save).toBeInViewport();
    await fitsViewport();
    await screenshot(page, "ticket-title-edit", width);
    await page.getByRole("button", { name: "キャンセル", exact: true }).click();
    await page.locator(".page-crumb").getByRole("link", { name: "タスクフロー" }).click();

    await expect(page).toHaveURL(flowPage);
    const card = page.getByRole("article", { name: /^acme\/demo#1 / });
    const lane = card.getByRole("button", { name: /^acme\/demo#1 のレーン/ });
    const graph = page.locator(".relations-board");
    await expect(graph.getByRole("search")).toBeVisible();
    const pull = card.getByRole("link", { name: "!3 オープン" });
    const pullLabel = pull.locator(".mantine-Badge-label");
    await expect(pull).toBeVisible();
    await expect(pull.locator(".mantine-Badge-root")).toHaveAttribute("style", /--color-bg-hover/);
    const stateIcon = pull.locator(".pull-state-icon");
    await expect(stateIcon).toHaveAttribute("data-branvil-state", "open");
    await expect(stateIcon).toHaveCSS("mask-image", /pull-open/);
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
