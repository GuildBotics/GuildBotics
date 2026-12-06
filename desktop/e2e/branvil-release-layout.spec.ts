import { expect } from "@playwright/test";
import { join } from "node:path";
import { test } from "./stack-context";

const repo = "acme/demo";
const authoredAt = "2026-11-26T03:00:00Z";
const author = "Synthetic Author";
const commits = [
  { sha: "d".repeat(40), title: "リリース設定と配布用の変更をまとめる", mark: "verified" },
  { sha: "c".repeat(40), title: "データ形式の更新を反映する", mark: "verified" },
  { sha: "b".repeat(40), title: "確認結果の再試行を記録する", mark: "failed" },
  {
    sha: "e".repeat(40),
    title: "まとめて確認されるコミットの説明と、長い件名も省略して表示する",
    mark: null,
    covered_by: { sha: "b".repeat(40), mark: "failed" },
  },
  { sha: "a".repeat(40), title: "確認結果の表示を改善する", mark: "verified" },
].map((commit) => ({ ...commit, author, authored_at: authoredAt }));
const covered = commits[3];
const oldCommit = commits[4];
const releases = {
  tag_prefix: "release/",
  schedule: ["12:00"],
  time_zone: "Asia/Tokyo",
  next_at: "2026-11-27T03:00:00Z",
  problem: null,
  next_name: "release/2026-11-27-1",
  points: [
    {
      sha: commits[1].sha,
      notes: [{ job: "schema", attempt_id: "att_1", message: "Update the data format" }],
    },
  ],
  releases: [
    { ...oldCommit, name: "release/2026-11-25-1" },
    { ...oldCommit, name: "release/2026-11-24-1" },
  ],
};

test.use({ locale: "ja-JP", hasTouch: true, colorScheme: "light" });

for (const width of [1440, 1024]) {
  test(`keeps release list columns aligned at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1240 });
    let candidatesData = commits;
    await page.route("**/api/v1/**", async (route) => {
      const path = decodeURIComponent(new URL(route.request().url()).pathname);
      if (path.endsWith(`/repos/${repo}/releases`)) return route.fulfill({ json: releases });
      if (path.endsWith(`/repos/${repo}/verification/commits`)) {
        return route.fulfill({
          json: {
            items: candidatesData,
            next_cursor: candidatesData === commits ? "fixture-next" : null,
          },
        });
      }
      if (path.endsWith(`/repos/${repo}/commits/${covered.sha}/checks`)) {
        return route.fulfill({
          json: {
            sha: covered.sha,
            checks: [],
            checks_expected: true,
            run_registered: false,
            verification: covered,
          },
        });
      }
      if (path.endsWith(`/repos/${repo}/commits/${covered.sha}`)) {
        return route.fulfill({ json: { ...covered, message: covered.title, parents: [] } });
      }
      return route.fallback();
    });
    await page.goto("/workspaces/acme/repos/demo/releases");
    const candidates = page.getByRole("table", { name: "確認済みのコミット" });
    await expect(candidates.getByRole("row")).toHaveCount(commits.length + 1);
    const history = page.getByRole("table", { name: "これまでのリリース" });
    await expect(history.getByRole("row")).toHaveCount(3);
    const screenshotDir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
    const screenshotOptions = {
      fullPage: true,
      animations: "disabled" as const,
      style:
        '[aria-label="警告"], [aria-label="システム健全性アラート"] { display: none !important; }',
      mask: [page.locator(".secret, .mantine-PasswordInput-input")],
    };
    if (screenshotDir) {
      for (const scheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme: scheme });
        await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
        await page.screenshot({
          path: join(screenshotDir, `releases-${width}-${scheme}.png`),
          ...screenshotOptions,
        });
      }
      await page.emulateMedia({ colorScheme: "light" });
    }
    const inherited = candidates.getByRole("row").filter({ hasText: covered.title });
    const timing = inherited.getByText("bbbbbbbb 以降のリリースに含まれます");
    await expect(inherited.getByText("bbbbbbbb で失敗")).toBeVisible();
    expect(
      await timing.evaluate((element) => ({
        truncated: element.scrollWidth > element.clientWidth,
        overflow: getComputedStyle(element).textOverflow,
      })),
    ).toEqual({ truncated: true, overflow: "ellipsis" });

    const sizes = await page.locator(".release-list").evaluateAll((lists) => {
      return lists.map((list) => {
        const leftOf = (cells: HTMLCollection) =>
          Array.from(cells, (cell) => cell.getBoundingClientRect().left);
        const [header, ...rows] = Array.from(list.children);
        return {
          header: leftOf(header.children),
          rows: rows.map((row) => leftOf(row.children)),
          heights: rows.map((row) => row.getBoundingClientRect().height),
          clippedBadges: Array.from(list.querySelectorAll(".mantine-Badge-label"))
            .filter((label) => label.scrollWidth > label.clientWidth + 1)
            .map((label) => [label.textContent, label.clientWidth, label.scrollWidth]),
        };
      });
    });
    for (const size of sizes) {
      expect(size.header).toEqual(sizes[0].header);
      expect(
        size.rows.every((row) => row.every((left, i) => Math.abs(left - size.header[i]) <= 1)),
      ).toBeTruthy();
      expect(new Set(size.heights).size).toBe(1);
      expect(size.clippedBadges).toEqual([]);
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    if (width === 1024) {
      for (const list of [candidates, history]) {
        expect(
          await list.evaluate((element) => {
            element.scrollLeft = element.scrollWidth;
            const reachedEnd =
              element.scrollLeft > 0 &&
              element.scrollWidth - element.clientWidth - element.scrollLeft < 1;
            element.scrollLeft = 0;
            return reachedEnd;
          }),
        ).toBe(true);
      }
    }
    await page.emulateMedia({ colorScheme: "dark" });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", "dark");
    const point = candidates.getByRole("button", { name: "単独リリースの理由" });
    await point.tap();
    await expect(page.getByText(/Update the data format/)).toBeVisible();
    await expect(page.getByRole("link", { name: "schema" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_1",
    );
    await page.keyboard.press("Escape");

    const cell = candidates.getByRole("cell", { name: commits[0].title, exact: true });
    const bounds = (await cell.boundingBox())!;
    await page.touchscreen.tap(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
    await expect(page).toHaveURL(new RegExp(`/commits/${commits[0].sha}$`));

    await page.goto(`/workspaces/${repo.replace("/", "/repos/")}/commits/${covered.sha}`);
    const checks = page.getByRole("region", { name: "チェック" });
    const source = checks.getByRole("link", { name: "bbbbbbbb", exact: true });
    await expect(source).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${commits[2].sha}`,
    );
    await expect(checks.getByText("bbbbbbbb 以降のリリースに含まれます")).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    if (screenshotDir) {
      for (const scheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme: scheme });
        await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
        await page.screenshot({
          path: join(screenshotDir, `commit-checks-${width}-${scheme}.png`),
          ...screenshotOptions,
        });
      }
    }
    await source.tap();
    await expect(page).toHaveURL(new RegExp(`/commits/${commits[2].sha}$`));

    candidatesData = [];
    await page.goto("/workspaces/acme/repos/demo/releases");
    await expect(candidates.locator(".empty-row")).toBeVisible();
    candidatesData = Array.from({ length: 30 }, (_, index) => ({
      ...covered,
      sha: (index + 1).toString(16).padStart(40, "0"),
    }));
    await page.reload();
    await expect(candidates.getByText("bbbbbbbb で失敗")).toHaveCount(30);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
  });
}
