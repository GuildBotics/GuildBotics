import { expect } from "@playwright/test";
import { expectDisclosure } from "./layout";
import { captureRepositoryScreen } from "./repository-screenshot";
import { test } from "./stack-context";

const repo = "acme/demo";
const authoredAt = "2026-11-26T03:00:00Z";
const author = "Synthetic Author";
const commits = [
  { sha: "1".repeat(40), title: "次の配布に検索機能を加える", mark: "waiting" },
  { sha: "d".repeat(40), title: "リリース設定と配布用の変更をまとめる", mark: "verified" },
  { sha: "c".repeat(40), title: "データ形式の更新を反映する", mark: "verified" },
  { sha: "b".repeat(40), title: "確認結果の再試行を記録する", mark: "failed" },
  {
    sha: "e".repeat(40),
    title: "まとめて確認されるコミットの説明と、長い件名も省略して表示する",
    mark: null,
    covered_by: { sha: "b".repeat(40), mark: "failed" },
  },
  { sha: "9".repeat(40), title: "実行中の確認の表示を見直す", mark: "verifying" },
  {
    sha: "8".repeat(40),
    title: "検索結果を更新する",
    mark: null,
    covered_by: { sha: "9".repeat(40), mark: "verifying" },
  },
  { sha: "a".repeat(40), title: "確認結果の表示を改善する", mark: "verified" },
].map((commit) => ({ ...commit, author, authored_at: authoredAt }));
const [queued, latest, separate, failed, covered, running, included] = commits;
const oldCommit = commits.pop()!;
const releases = {
  tag_prefix: "release/",
  schedule: ["12:00"],
  time_zone: "Asia/Tokyo",
  next_at: "2026-11-27T03:00:00Z",
  problem: null,
  next_name: "release/2026-11-27-1",
  points: [
    {
      sha: latest.sha,
      notes: [{ job: "data", attempt_id: "att_2", message: "Update the database" }],
    },
    {
      sha: separate.sha,
      notes: [{ job: "schema", attempt_id: "att_1", message: "Update the data format" }],
    },
  ],
  reserved: [
    { sha: latest.sha, mark: "verified" },
    { sha: failed.sha, mark: "failed" },
    { sha: included.sha, mark: "verifying", target_sha: running.sha, include_later: true },
  ],
  releases: [
    { ...oldCommit, has_other_commits: true, name: "release/2026-11-25-1" },
    { ...oldCommit, name: "release/2026-11-24-1" },
  ],
};

test.use({ locale: "ja-JP", hasTouch: true, colorScheme: "light" });

for (const width of [1440, 1024]) {
  test(`keeps release list columns aligned at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1240 });
    let candidatesData = commits;
    let problem: string | null = null;
    let preview = false;
    let historyData = releases.releases;
    await page.route("**/api/v1/**", async (route) => {
      const path = decodeURIComponent(new URL(route.request().url()).pathname);
      if (path.endsWith(`/repos/${repo}/releases`)) {
        if (route.request().method() === "POST" && route.request().postDataJSON().promote) {
          return route.fulfill({
            json: {
              promotion: {
                name: "stable/2026-11-26-1",
                previous: "stable/2026-11-24-1",
                changes: [latest.title, separate.title],
                manual: [],
              },
            },
          });
        }
        return route.fulfill({
          json: {
            ...releases,
            reserved: candidatesData === commits ? releases.reserved : [],
            points: candidatesData === commits ? releases.points : [],
            problem,
            publish_previews: preview,
            tag_prefix: preview ? "preview/" : releases.tag_prefix,
            releases: historyData,
          },
        });
      }
      if (path.endsWith(`/repos/${repo}/verification/commits`)) {
        if (new URL(route.request().url()).searchParams.get("range") === oldCommit.sha) {
          return route.fulfill({
            json: {
              items: [
                { ...covered, sha: "f".repeat(40), title: "公開に必要な情報を追加する" },
                { ...covered, authored_at: "2026-01-02T01:00:00Z" },
              ],
              next_cursor: null,
            },
          });
        }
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
      if (path.endsWith(`/repos/${repo}/pulls`)) {
        return route.fulfill({
          json: {
            next_cursor: null,
            items: [
              {
                url: "/workspaces/acme/repos/demo/pulls/16",
                repository: repo,
                number: 16,
                label: "!16",
                title: "リリース一覧の列と操作を見直す",
                state: "open",
                base: "main",
                head_sha: oldCommit.sha,
                author: "local-agent",
                updated_at: authoredAt,
                merge_order: [0, 0, 0],
                unanswered: [],
                reviewers: [],
                review_states: [],
              },
            ],
          },
        });
      }
      if (path.endsWith(`/repos/${repo}/pulls/16/checks`)) {
        return route.fulfill({ json: { head_sha: oldCommit.sha, checks: [] } });
      }
      return route.fallback();
    });
    await page.goto("/workspaces/acme/repos/demo/releases");
    const candidates = page.getByRole("table", { name: "未リリースのコミット" });
    await expect(candidates.getByRole("row")).toHaveCount(commits.length + 1);
    const history = page.getByRole("table", { name: "これまでのリリース" });
    await expect(history.getByRole("row")).toHaveCount(3);
    const waiting = candidates.getByRole("row").filter({ hasText: queued.title });
    await expect(
      waiting.getByRole("button", { name: "リリースを予約" }),
    ).toHaveAccessibleDescription(/予約後にマージ/);
    const batch = candidates.getByRole("row").filter({ hasText: included.title });
    await expect(batch.getByText("99999999 で確認中")).toBeVisible();
    await expect(batch.getByRole("button", { name: "予約を取り消す" })).toBeVisible();
    await captureRepositoryScreen(page, "releases", width);
    await expect(page.getByRole("heading", { name: "リリース方法" })).toBeVisible();
    const gaps = await page
      .getByRole("heading", { name: /^(リリース方法|未リリースのコミット|これまでのリリース)$/ })
      .evaluateAll((headings) =>
        headings.map((heading) => {
          const content = heading.closest(".mantine-Stack-root")!.children[1];
          return content.getBoundingClientRect().top - heading.getBoundingClientRect().bottom;
        }),
      );
    expect(gaps).toEqual([12, 12, 12]);
    await expect(page.getByText(/次の自動のリリース/)).toBeVisible();
    await expect(candidates.getByRole("columnheader")).toHaveCount(6);
    await expect(history.getByRole("columnheader")).toHaveCount(6);
    await expect(history.getByRole("button", { name: "タグ" })).toHaveCount(0);
    expect(await history.evaluate((list) => list.scrollWidth)).toBe(
      await history.evaluate((list) => list.clientWidth),
    );
    const inherited = candidates.getByRole("row").filter({ hasText: covered.title });
    const commitLink = inherited.getByRole("link", { name: new RegExp(covered.sha.slice(0, 8)) });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      await expect(commitLink).toHaveCSS("text-decoration-line", "underline");
    }
    await page.emulateMedia({ colorScheme: "light" });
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
      expect(
        size.rows.every((row) => row.every((left, i) => Math.abs(left - size.header[i]) <= 1)),
      ).toBeTruthy();
      expect(new Set(size.heights).size).toBe(1);
      expect(size.clippedBadges).toEqual([]);
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    if (width === 1024) {
      expect(
        await candidates.evaluate((element) => {
          element.scrollLeft = element.scrollWidth;
          const reachedEnd =
            element.scrollLeft > 0 &&
            element.scrollWidth - element.clientWidth - element.scrollLeft < 1;
          element.scrollLeft = 0;
          return reachedEnd;
        }),
      ).toBe(true);
    }
    await page.emulateMedia({ colorScheme: "dark" });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", "dark");
    const point = candidates
      .getByRole("row")
      .filter({ hasText: separate.title })
      .getByRole("button", { name: "単独リリースの理由" });
    await point.tap();
    await expect(page.getByText(/Update the data format/)).toBeVisible();
    await expect(page.getByRole("link", { name: "schema" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_1",
    );
    await page.keyboard.press("Escape");

    const cell = candidates.getByRole("cell", { name: queued.title, exact: true });
    const bounds = (await cell.boundingBox())!;
    await page.touchscreen.tap(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
    await expect(page).toHaveURL(new RegExp(`/commits/${queued.sha}$`));

    await page.goto(`/workspaces/${repo.replace("/", "/repos/")}/commits/${covered.sha}`);
    const checks = page.getByRole("region", { name: "チェック" });
    const source = checks.getByRole("link", { name: "bbbbbbbb", exact: true });
    await expect(source).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${failed.sha}`,
    );
    await expect(checks.getByText("bbbbbbbb 以降のリリースに含まれます")).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    await captureRepositoryScreen(page, "commit-checks", width);
    await source.tap();
    await expect(page).toHaveURL(new RegExp(`/commits/${failed.sha}$`));

    problem = "Invalid schedule";
    candidatesData = [];
    historyData = [];
    await page.goto("/workspaces/acme/repos/demo/releases");
    await expect(candidates.locator(".empty-row")).toBeVisible();
    await expect(history.locator(".empty-row")).toBeVisible();
    await captureRepositoryScreen(page, "empty", width);
    await expect(page.getByText(/リリースのルールを読めない/)).toBeVisible();
    problem = null;
    candidatesData = Array.from({ length: 30 }, (_, index) => ({
      ...covered,
      sha: (index + 1).toString(16).padStart(40, "0"),
    }));
    historyData = candidatesData.map((commit, index) => ({
      ...commit,
      name: `release/2026-11-25-${index + 1}`,
    }));
    await page.reload();
    await expect(history.locator(".list-row")).toHaveCount(10);
    await page.locator("#release-history").getByRole("button", { name: "続きを読む" }).click();
    await expect(history.locator(".list-row")).toHaveCount(30);
    await captureRepositoryScreen(page, "many", width);
    expect(await history.evaluate((list) => list.scrollWidth - list.clientWidth)).toBe(0);
    await expect(candidates.getByText("bbbbbbbb で失敗")).toHaveCount(30);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);

    preview = true;
    candidatesData = commits;
    historyData = releases.releases.map((row, index) => ({
      ...row,
      name: `preview/2026-11-25-${index + 1}`,
      promotable: index === 1,
      running: index === 1,
      publication: index
        ? { status: "published", stage: "publish", url: "https://github.com/example/demo/releases" }
        : { status: "stopped", stage: "assets", reason: "conflict" },
    }));
    await page.reload();
    await expect(history.getByRole("columnheader", { name: "GitHub" })).toBeVisible();
    for (const scheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: scheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
      for (const table of [candidates, history]) {
        const cells = await table.evaluate((list) => {
          const header = list.querySelector(".list-header")!;
          const last = header.lastElementChild!;
          return {
            sameBackground:
              getComputedStyle(list.querySelector(".list-row > :last-child")!).backgroundColor ===
              getComputedStyle(list.closest("section")!).backgroundColor,
            clearBorder:
              last.getBoundingClientRect().bottom <= header.getBoundingClientRect().bottom - 2,
          };
        });
        expect.soft(cells).toEqual({ sameBackground: true, clearBorder: true });
      }
    }
    for (const name of ["リリースする", "正式版にする", "再試行"]) {
      const button = page.getByRole("button", { name, exact: true }).last();
      await expect(button).toBeEnabled();
      expect(
        await button.evaluate((element) => {
          const table = element.closest('[role="table"]')!;
          const box = element.getBoundingClientRect();
          const bounds = table.getBoundingClientRect();
          return (
            table.scrollLeft === 0 &&
            box.left >= bounds.left &&
            box.right <= bounds.right &&
            box.right <= window.innerWidth
          );
        }),
      ).toBe(true);
      await button.click({ trial: true });
    }
    const published = history.getByRole("link", { name: "公開済み" });
    await published.click({ trial: true });
    await expect(history.locator(".release-sha")).toHaveText(
      historyData.map((row) => row.sha.slice(0, 10)),
    );
    expect(
      await history
        .locator(".release-sha")
        .evaluateAll((cells) => cells.every((cell) => cell.scrollWidth <= cell.clientWidth)),
    ).toBe(true);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    const toggle = history.getByRole("button", { name: /含まれるほかのコミット/ });
    const panel = history.locator(".release-others");
    await expectDisclosure(toggle, panel, false);
    await toggle.click();
    await expectDisclosure(toggle, panel, true);
    await expect(history.getByText("公開に必要な情報を追加する")).toBeVisible();
    await captureRepositoryScreen(page, "preview", width);
    const rows = panel.locator(".release-other");
    await expect(rows).toHaveCount(2);
    const [first, second] = await rows.evaluateAll((elements) =>
      elements.map((row) => Array.from(row.children, (cell) => cell.getBoundingClientRect().left)),
    );
    expect(second).toEqual(first);
    await toggle.click();

    await history.getByRole("button", { name: "正式版にする" }).click();
    const publish = page.getByRole("button", { name: "正式版として公開する" });
    await expect(publish).toBeEnabled();
    await publish.click({ trial: true });
    await expect(page.getByRole("dialog").locator("ol")).toHaveCSS("list-style-position", "inside");
    await captureRepositoryScreen(page, "promotion", width);
    await page.keyboard.press("Escape");

    if (process.env.GUILDBOTICS_SCREENSHOT_DIR) {
      await page.goto("/workspaces/acme/repos/demo");
      const pulls = page.getByRole("table", { name: "プルリクエスト" });
      await expect(pulls.getByRole("row", { name: /!16/ })).toBeVisible();
      await captureRepositoryScreen(page, "pulls", width);
    }
  });
}
