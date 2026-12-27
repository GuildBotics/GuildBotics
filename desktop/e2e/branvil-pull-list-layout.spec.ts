// Browser layout regression coverage against the Desktop Branvil stack.
import { resolve } from "node:path";
import { expect, type Page } from "@playwright/test";
import { captureRepositoryScreen } from "./repository-screenshot";
import { test } from "./stack-context";

const AUTHOR = "build-bot-with-a-name-that-needs-to-be-truncated";
const AT = "2026-10-23T12:00:00Z";
const SHA = "a".repeat(40);
const STATES = [
  { checks: [{ name: "test", status: "completed", conclusion: "success" }], checks_expected: true },
  { checks: [{ name: "test", status: "completed", conclusion: "failure" }], checks_expected: true },
  { checks: [{ name: "test", status: "in_progress", conclusion: null }], checks_expected: true },
  { checks: [], checks_expected: true },
  { checks: [], checks_expected: false },
];
const TITLES = [
  "Make check failures easier to diagnose across repositories by grouping jobs by stage and preserving retry history",
  "Update the build matrix",
  "Check repository settings",
  "Clarify review requests",
  "Clean up the fixture",
  "Simplify the review rules",
  "Try a different release checklist",
];
const COUNTS = [0, 1, 4, 12, 4];
// Rows whose requirements are unmet name every one of them, which must not widen the status column.
// Together they name every blocker, including names longer than the list's width.
const BLOCKERS = [
  ["draft", "conflict", "head_checks", "approvals"],
  ["head_checks"],
  [
    "held",
    "base_checks_failed",
    "publish_requirements",
    "host_failed",
    "already_in_base",
    "checking",
  ],
  ["head_checks", "approvals", "unanswered"],
];
const landing = (number: number, codes: string[] = []) => ({
  repo: "repo_fixture",
  number,
  head_sha: SHA,
  base_sha: SHA,
  conflicts: [],
  required_jobs: [],
  told: [],
  notified_at: null,
  error: null,
  next: codes.length ? "conditions" : "auto_merge",
  host_url: null,
  next_detail: null,
  blockers: codes.map((code) => ({
    code,
    message: code,
    jobs: code === "head_checks" ? ["test"] : [],
    files: [],
    ...(code === "approvals" ? { count: 0, required: 1 } : {}),
  })),
  // Branvil reports every always-checked condition that is not a blocker as met.
  met: ["draft", "conflict", "head_checks", "approvals", "unanswered"]
    .filter((code) => !codes.includes(code))
    .map((code) => ({
      code,
      message: code,
      jobs: [],
      files: [],
      ...(code === "approvals" ? { count: 1, required: 1 } : {}),
    })),
});
const pulls = TITLES.map((title, i) => ({
  number: 100000 + i, label: `!${100000 + i}`, repository: "acme/demo",
  url: `http://localhost/workspaces/acme/repos/demo/pulls/${100000 + i}`,
  title,
  body: "",
  author: AUTHOR,
  state: i < STATES.length ? "open" : "closed",
  merged: i === STATES.length,
  draft: i === 0,
  head: `feature/${i}`,
  head_sha: SHA,
  base: "main",
  base_sha: SHA,
  unanswered: [],
  reviewers: [],
  review_states: Array.from({ length: COUNTS[i] }, (_, n) => ({
    member: `review-bot-${n}`,
    requested: n % 4 === 3,
    verdict: ["approve", "request_changes", "comment", null][n % 4],
    outdated: i === 4 && n < 3,
  })),
  approvals: 0,
  tickets: [],
  labels: [],
  changed_files: 0,
  diff_error: i === 0 ? "no_merge_base" : undefined,
  created_at: AT,
  updated_at: AT,
  revision: 1,
  upstream: null,
  landing: i < STATES.length ? landing(100000 + i, BLOCKERS[i]) : null,
  merge_order: [i],
}));
const repo = { path: "acme/demo", default_branch: "main", required_checks: [], protected_branches: [], required_approvals: 0, autoland: "off", upstream: null };
const pageOf = (items: unknown[]) => ({ items, next_cursor: null });

const ticket = {
  repository: "acme/demo", key: "1", title: "検索結果の件数を表示する", state: "open", lane: "new",
  parent: null, children: [], blocked_by: [], blocks: [],
};

async function fixture(page: Page) {
  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = decodeURIComponent(url.pathname);
    let body: unknown;
    if (path.endsWith("/session")) body = { me: { name: "owner", kind: "owner" }, csrf: "fixture-only" };
    else if (path.endsWith("/workspaces")) body = pageOf([{ name: "acme", lanes: [] }]);
    else if (path.endsWith("/members")) body = pageOf([
      { name: AUTHOR, display_name: "Example Author", kind: "agent" },
      { name: "review-bot-0", display_name: "Example Reviewer", kind: "agent" },
    ]);
    else if (path.endsWith("/diagnostics")) body = {};
    else if (path.endsWith("/repos")) body = pageOf([repo, { ...repo, path: "acme/web" }]);
    else if (path.endsWith("/repos/acme/demo")) body = repo;
    else if (path.endsWith("/owner-pulls"))
      body = { items: [{ repository: "acme/demo", count: 1 }, { repository: "acme/web", count: 2 }] };
    else if (path.endsWith("/board/cards")) body = pageOf([ticket]);
    else if (path.endsWith("/pulls")) {
      const state = url.searchParams.get("state");
      body = pageOf(state === "all" ? pulls : pulls.filter((pull) => pull.state === state));
    } else if (path.endsWith("/activity")) body = { comments: [], reviews: [], threads: [] };
    else if (/\/pulls\/\d+\/(threads|commits|files)$/.test(path)) body = pageOf([]);
    else if (/\/pulls\/\d+$/.test(path))
      body = pulls[Number(path.split("/").at(-1)) - 100000];
    else if (path.endsWith("/checks")) {
      const number = Number(path.match(/\/pulls\/(\d+)\//)?.[1]);
      body = { head_sha: SHA, base_sha: SHA, behind_by: 0, base_checks: 0, ...STATES[number - 100000] };
    } else if (path.endsWith("/events")) {
      await route.fulfill({ status: 200, contentType: "text/event-stream", body: ": fixture\n\n" });
      return;
    } else {
      await route.fulfill({ status: 404, json: { error: { code: "not_found", message: "No fixture branch" } } });
      return;
    }
    await route.fulfill({ json: body });
  });
}

for (const locale of ["en-US", "ja-JP"]) {
  test.describe(locale, () => {
    const japanese = locale === "ja-JP";
    test.use({ locale, hasTouch: true, colorScheme: japanese ? "light" : "dark" });
    const headers = japanese
      ? ["PR", "タイトル", "状態", "CI", "作成者", "レビュアー", "更新"]
      : ["PR", "Title", "State", "CI", "Author", "Reviewers", "Updated"];
    // Each unmet condition by name; approvals are named with their count.
    const details = japanese
      ? ["ドラフト", "衝突", "必須チェック", "承認：0 / 1"]
      : ["Draft", "Conflicts", "Required checks", "Approvals: 0 / 1"];
    for (const width of [800, 1024, 1440, 1600]) {
      test(`keeps PR rows aligned and opens full details at ${width}px`, async ({ page }, info) => {
        await page.setViewportSize({ width, height: 1000 });
        await fixture(page);
        await page.goto("/workspaces/acme/pulls");
        // The shell's health alerts can contain the browser-test host's name.
        await page.addStyleTag({
          content:
            '[aria-label="System health alerts"], [aria-label="システム健全性アラート"] { display: none !important; }',
        });
        const table = page.getByRole("table");
        await expect(table.getByRole("row")).toHaveCount(STATES.length + 1);
        const stateLabel = headers[2];
        await page.getByRole("combobox", { name: stateLabel, exact: true }).click();
        await page
          .getByRole("option", { name: `${stateLabel}: ${japanese ? "すべて" : "Any"}`, exact: true })
          .click();
        await expect(table.getByRole("row")).toHaveCount(pulls.length + 1);
        await expect(table.getByRole("columnheader")).toHaveText(headers);
        await expect(table.locator('[role="cell"]:nth-child(4) .mantine-Badge-root')).toHaveCount(
          5,
        );
        const rows = table.locator("a[role=row]");
        await expect(rows.nth(4).getByRole("cell").nth(2)).toHaveText(
          japanese ? "mainへマージ中" : "Merging into main",
        );
        await expect(rows.nth(5).getByRole("cell").nth(2)).toHaveText(
          japanese ? "マージ済み" : "Merged",
        );
        await expect(rows.nth(6).getByRole("cell").nth(2)).toHaveText(
          japanese ? "クローズ" : "Closed",
        );
        if (japanese && (width === 1440 || width === 1024)) {
          for (const scheme of ["light", "dark"] as const) {
            await page.emulateMedia({ colorScheme: scheme });
            await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
            await page.screenshot({
              path: process.env.GUILDBOTICS_SCREENSHOT_DIR
                ? resolve(process.env.GUILDBOTICS_SCREENSHOT_DIR, `pull-list-${width}-${scheme}.png`)
                : info.outputPath(`pull-list-${scheme}.png`),
              fullPage: true,
              mask: [page.locator(".secret, .mantine-PasswordInput-input")],
            });
          }
        }
        if (width === 1440) {
          const authorName = `Example Author (${AUTHOR})`;
          const author = rows.first().getByRole("img", { name: authorName });
          await page.mouse.move(0, 0);
          await rows.first().focus();
          await page.keyboard.press("Tab");
          await expect(author).toBeFocused();
          // A description shows on hover; the pointer stays the row link's, not a help mark.
          await expect(author).toHaveCSS("cursor", "pointer");
          await expect(page.getByRole("tooltip", { name: authorName, exact: true }).first()).toBeVisible();
          await page.keyboard.press("Tab");
          const reviewer = rows.nth(1).getByRole("img", {name: /^Example Reviewer \(review-bot-0\)/});
          await reviewer.tap();
          await expect(page.getByRole("tooltip", { name: /^Example Reviewer/ }).first()).toBeVisible();
          await expect(page).toHaveURL(/\/workspaces\/acme\/repos\/demo$/);
          await page.keyboard.press("Tab");
        }
        const current = rows.nth(2);
        const previous = rows.nth(4);
        for (const verdict of ["approve", "request_changes", "comment"]) {
          const stale = previous.locator(`.review-mark.${verdict}`);
          await expect(stale).toHaveCSS("border-style", "dashed");
          const colors = await stale.evaluate((mark) => {
            const style = getComputedStyle(mark);
            return { ink: style.color, base: style.backgroundColor };
          });
          await expect(stale).toHaveCSS("border-color", colors.ink);
          if (verdict !== "comment") {
            const mark = current.locator(`.review-mark.${verdict}`);
            await expect(mark).toHaveCSS("background-color", colors.ink);
            await expect(mark).toHaveCSS("color", colors.base);
          }
        }
        const issues = await table.evaluate((element) => {
          const issues: string[] = [];
          const header = [...element.querySelectorAll('[role="columnheader"]')].map(
            (cell) => cell.getBoundingClientRect().x,
          );
          const rows = [...element.querySelectorAll("a[role=row]")];
          const height = rows[0].getBoundingClientRect().height;
          const midpoint = (box: DOMRect) => (box.top + box.bottom) / 2;
          for (const row of rows) {
            if (Math.abs(row.getBoundingClientRect().height - height) > 0.5)
              issues.push("unequal row height");
            const cells = [...row.querySelectorAll<HTMLElement>(':scope > [role="cell"]')];
            if (cells.length !== header.length) issues.push("row and header column counts differ");
            const [, title, state, ci, authorCell, reviewerCell, updated] = cells;
            cells.forEach((cell, i) => {
              if (Math.abs(cell.getBoundingClientRect().x - header[i]) > 1) issues.push(`column ${i} is misaligned`);
            });
            const summary = state.querySelector<HTMLElement>(".unmet-requirements");
            const badge = state.querySelector<HTMLElement>(".mantine-Badge-root")!;
            const badgeBox = badge.getBoundingClientRect();
            const statusCenter = summary
              ? (badgeBox.top + summary.getBoundingClientRect().bottom) / 2
              : midpoint(badgeBox);
            if (Math.abs(statusCenter - midpoint(title.getBoundingClientRect())) > 1)
              issues.push("status content is not vertically centered");
            if (summary) {
              const style = getComputedStyle(summary);
              if (style.whiteSpace !== "nowrap" || style.textOverflow !== "ellipsis")
                issues.push("requirements can wrap");
              if (style.fontSize !== getComputedStyle(badge).fontSize)
                issues.push("requirements do not match the status badge font size");
              if (style.color !== getComputedStyle(updated).color)
                issues.push("requirements do not use the list's dimmed text color");
              if (summary.getBoundingClientRect().bottom > row.getBoundingClientRect().bottom)
                issues.push("requirements overflow their row");
              if (
                summary.getBoundingClientRect().right >
                state.getBoundingClientRect().right + 1
              )
                issues.push("requirements overflow their column");
            }
            for (const cell of [state, ci]) {
              for (const label of cell.querySelectorAll<HTMLElement>(".mantine-Badge-label")) {
                if (label.scrollWidth > label.clientWidth + 1) issues.push(`clipped badge: ${label.textContent}`);
              }
            }
            const reviewer = reviewerCell.getBoundingClientRect();
            for (const part of reviewerCell.querySelectorAll(".review-mark-anchor, .review-mark")) {
              const box = part.getBoundingClientRect();
              if (box.left < reviewer.left - 1 || box.right > reviewer.right + 1 || box.top < reviewer.top - 1 || box.bottom > reviewer.bottom + 1) issues.push("clipped reviewer");
            }
            const author = authorCell.getBoundingClientRect();
            for (const part of authorCell.children) {
              if (part.getBoundingClientRect().right > author.right + 1) issues.push("overflowing author");
            }
          }
          if (document.documentElement.scrollWidth > innerWidth + 1) issues.push("page overflows horizontally");
          if (innerWidth >= 1600 && element.scrollWidth > element.clientWidth + 1) issues.push("list scrolls horizontally");
          return issues;
        });
        expect(issues).toEqual([]);
        await expect(table.locator(".unmet-requirements")).toHaveCount(BLOCKERS.length);
        for (const [i, count] of COUNTS.entries()) {
          await expect(rows.nth(i).locator(".review-mark-anchor")).toHaveCount(
            count > 4 ? 3 : count,
          );
        }
        await expect(rows.nth(3).getByRole("cell").nth(5)).toContainText("+9");
        const longTitle = rows.first().getByRole("cell").nth(1);
        const longSummary = rows.nth(2).locator(".unmet-requirements");
        for (const text of [longTitle, longSummary]) {
          expect(
            await text.evaluate((element) => {
              const style = getComputedStyle(element);
              return (
                element.scrollWidth > element.clientWidth &&
                style.whiteSpace === "nowrap" &&
                style.textOverflow === "ellipsis"
              );
            }),
          ).toBe(true);
        }
        const shortSummary = rows.nth(1).locator(".unmet-requirements");
        expect(
          await shortSummary.evaluate((element) => element.scrollWidth <= element.clientWidth),
        ).toBe(true);
        if (japanese) {
          const threeConditions = rows.nth(3).locator(".unmet-requirements");
          await expect(threeConditions).toHaveText("必須チェック、承認、返答待ち");
          expect(
            await threeConditions.evaluate((element) => element.scrollWidth <= element.clientWidth),
          ).toBe(true);
        }
        // The narrow layout keeps the last column reachable within the list.
        if (width <= 1024) {
          const canReachLastColumn = await table.evaluate((element) => {
            if (element.scrollWidth <= element.clientWidth) return innerWidth !== 800;
            element.scrollLeft = element.scrollWidth;
            const reachedEnd = element.scrollWidth - element.clientWidth - element.scrollLeft < 1;
            element.scrollLeft = 0;
            return reachedEnd;
          });
          expect(canReachLastColumn).toBe(true);
        }

        await page.screenshot({
          path: info.outputPath("pull-list.png"),
          fullPage: true,
          mask: [page.locator(".secret, .mantine-PasswordInput-input")],
        });

        if (width === 1440 || width === 1024) {
          const row = rows.first();
          if (width === 1440) {
            await row.focus();
            await row.press("Enter");
          } else {
            await row.tap();
          }
          await expect(
            page.getByRole("heading", { name: `!100000 ${pulls[0].title}` }),
          ).toBeVisible();
          const journey = page.getByRole("region", {
            name: japanese ? "mainに入るまで" : "On the way into main",
          });
          for (const detail of details) {
            await expect(journey.getByText(detail, { exact: true })).toBeVisible();
          }
        }
      });
    }
  });
}

test.describe("entries that need a look", () => {
  test.use({ locale: "ja-JP" });
  for (const width of [1440, 1024]) {
    test(`lines the dots up in the menu and keeps them on the rail at ${width}px`, async ({ page }) => {
      await page.setViewportSize({ width, height: 1000 });
      // The rail is measured once it has its width, not while it narrows.
      await page.emulateMedia({ reducedMotion: "reduce" });
      await fixture(page);
      await page.goto("/workspaces/acme/pulls");
      const nav = page.getByRole("navigation", { name: "メイン" });
      const entries = [
        nav.getByRole("link", { name: /^リポジトリ ?対応待ちのプルリクエスト 3 件$/ }),
        nav.getByRole("link", { name: /^チケット管理 ?未確認 1 件$/ }),
      ];
      const dots = entries.map((entry) => entry.getByRole("img"));
      const boxes = () => Promise.all(dots.map(async (dot) => (await dot.boundingBox())!));
      for (const dot of dots) await expect(dot).toHaveCSS("animation-name", "none");
      // The dot leaves the hover to the entry, whose tooltip is the only one.
      await dots[0].hover({ force: true });
      await expect(page.getByRole("tooltip")).toHaveText("対応待ちのプルリクエスト 3 件");
      await expect(dots[0]).toHaveCSS("pointer-events", "none");
      await page.mouse.move(900, 900);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
      const [repositories, tickets] = await boxes();
      expect(repositories.x).toBe(tickets.x);
      await captureRepositoryScreen(page, "attention-menu", width);

      const filter = page.getByRole("combobox", { name: "リポジトリ" });
      await expect(filter).toHaveAccessibleDescription("ほかのリポジトリに対応待ちのプルリクエスト 2 件");
      // What is under the pointer on the corner dot carries the reason too.
      const corner = page.locator(".mantine-Indicator-indicator");
      await corner.hover();
      expect(await corner.evaluate((dot) => dot.closest("[title]")?.getAttribute("title"))).toBe(
        "ほかのリポジトリに対応待ちのプルリクエスト 2 件",
      );
      await filter.click();
      await expect(page.getByRole("option", { name: /acme\/web/ }).getByRole("img")).toBeVisible();
      await captureRepositoryScreen(page, "attention-filter", width);
      await page.keyboard.press("Escape");

      await page.getByRole("button", { name: "メニューを折りたたむ" }).click();
      for (const [i, box] of (await boxes()).entries()) {
        const icon = (await entries[i].locator("svg").boundingBox())!;
        // On the icon's top right corner, inside the rail.
        expect(box.x + box.width / 2).toBeGreaterThan(icon.x + icon.width / 2);
        expect(box.y + box.height / 2).toBeLessThan(icon.y + icon.height / 2);
        expect(box.x + box.width).toBeLessThanOrEqual(64);
      }
      await captureRepositoryScreen(page, "attention-rail", width);
    });
  }
});
