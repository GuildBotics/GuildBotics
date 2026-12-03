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

async function fixture(page: Page) {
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
  let cards = ready;
  const repo = { path: repository, labels: ["UI"], upstream: null, default_branch: "main" };
  const reads = new Map<string, unknown>([
    ["/session", { me: { name: "demo-owner", kind: "owner" }, csrf: "fixture-only" }],
    ["/workspaces", pageOf([workspace])],
    ["/workspaces/acme", workspace],
    ["/repos", pageOf([repo])],
    ["/members", pageOf([{ name: "demo-agent", display_name: "Demo Agent", kind: "agent" }])],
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
        landing: { next: "conditions", blockers: [] },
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

for (const width of [1440, 1024]) {
  test(`keeps ticket and task-flow controls close to their results at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    await fixture(page);
    const fitsViewport = async () =>
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    const screenshot = async (name: string) => {
      const dir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
      if (!dir) return;
      mkdirSync(dir, { recursive: true });
      await page.screenshot({
        path: join(dir, `${name}-${width}.png`),
        animations: "disabled",
        style:
          '[aria-label="警告"], [aria-label="システム健全性アラート"], [aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
        mask: [page.locator(".secret, .mantine-PasswordInput-input")],
      });
    };

    await page.goto(repoPage + "/tickets/1");
    await expect(page.getByText("コメントはまだありません。")).toBeVisible();
    const close = page.getByRole("button", { name: "クローズ", exact: true });
    await expect(page.getByRole("button", { name: "削除", exact: true })).toBeVisible();
    await close.click();
    await expect(close.locator("../../..").getByRole("alert")).toContainText(
      "完了としてクローズできません",
    );
    await fitsViewport();
    await screenshot("ticket-detail");

    await page.getByRole("heading", { name: /検索結果の件数と絞り込み/ }).click();
    await expect(page.getByRole("textbox", { name: "タイトル" })).toBeVisible();
    const save = page.getByRole("button", { name: "保存", exact: true });
    await expect(save).toBeInViewport();
    await fitsViewport();
    await screenshot("ticket-title-edit");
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
    await expect(pull.locator(".mantine-Badge-root")).toHaveAttribute("style", /success/);
    await expect(pullLabel).toHaveCSS("text-decoration-line", "none");
    await pull.hover();
    await expect(pullLabel).toHaveCSS("text-decoration-line", "underline");
    await lane.click();
    await page.getByRole("menuitem", { name: "作業中" }).click();
    const cardUndo = card.locator("..").getByRole("button", { name: "元に戻す" });
    await expect(cardUndo).toBeInViewport();
    await screenshot("flow-card-move");
    await cardUndo.click();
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
    await page.keyboard.press("Space");
    await expect(panel.getByRole("button", { name: "元に戻す" })).toBeInViewport();
    await fitsViewport();
    await screenshot("flow-pickup-order");

    const waiting = rows.filter({ hasText: "acme/demo#2" });
    await waiting.press("Enter");
    await expect(panel.locator(".pickup-detail")).toContainText("acme/demo#1 が閉じるまで");
    await page.emulateMedia({ colorScheme: "dark" });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", "dark");
    await expect(panel.getByRole("button", { name: "元に戻す" })).toBeInViewport();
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
