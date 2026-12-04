// Browser coverage of the detail layout with synthetic repository data.
import { expect, type Page } from "@playwright/test";
import { resolve } from "node:path";
import { test } from "./stack-context";

const repoPath = "acme/demo";
const pagePath = "/workspaces/acme/repos/demo";
const at = "2026-10-23T12:00:00Z";
const head = "a".repeat(40);
const base = "b".repeat(40);
const repo = {
  path: repoPath,
  default_branch: "main",
  labels: [],
  auto_land: false,
};
const upstream = {
  provider: "github",
  host: "GitHub",
  repository: "example-project/search-demo",
  url: "https://github.com/example-project/search-demo",
  reader: { member: "dev", chosen: false },
  following: { tip: base, checked_at: null, followed_at: null, error: null, stopped: null },
};
const publishedUrl = upstream.url + "/pull/42";
const ticket = {
  key: "12",
  repository: repoPath,
  title: "検索結果の件数を表示する",
  body: "検索フォームの近くに件数を表示し、絞り込み後に更新する。",
  state: "open",
  author: "dev",
  assignee: null,
  lane: "in_progress",
  labels: [],
  interactive: false,
  parent: null,
  children: [],
  blocks: [],
  blocked_by: [],
  created_at: at,
  updated_at: at,
  revision: 1,
};
const title = "検索結果の件数を表示する";
const pageOf = (items: unknown[]) => ({ items, next_cursor: null });

async function fixture(page: Page, origin: string, published = false) {
  const repository = { ...repo, upstream: published ? upstream : null };
  const linked = { ...ticket, url: origin + pagePath + "/tickets/12" };
  const pull = {
    url: origin + pagePath + "/pulls/3",
    number: 3,
    label: "!3",
    repository: repoPath,
    title,
    body: "検索結果を更新すると、フォームの下に一致した項目の件数を表示します。",
    public_text: published
      ? { title: "検索結果の件数表示", body: "絞り込みのたびに件数を更新します。" }
      : null,
    state: "open",
    merged: false,
    draft: !published,
    head: "search-count",
    head_sha: head,
    base: "main",
    base_sha: base,
    author: "dev",
    created_at: at,
    updated_at: at,
    changed_files: 2,
    review_states: [],
    tickets: [{ url: linked.url, closes: true }],
    unanswered: [],
    upstream: published
      ? {
          provider: upstream.provider,
          host: upstream.host,
          repository: upstream.repository,
          url: publishedUrl,
          number: 42,
          account: "dev",
          state: "open",
          pushed: head,
          published_at: at,
          error: null,
          stopped: null,
          auto: false,
        }
      : null,
    revision: 1,
    landing: published
      ? { next: "host_checks", host_url: publishedUrl, blockers: [] }
      : {
          next: "conditions",
          blockers: [
            { code: "draft", jobs: [] },
            { code: "approvals", jobs: [], count: 0, required: 1 },
            { code: "head_checks", jobs: ["browser-tests"] },
          ],
        },
  };
  const endpoints = new Map<string, unknown>([
    ["/session", { me: { name: "owner", kind: "owner" }, csrf: "fixture-local" }],
    ["/workspaces", pageOf([{ name: "acme", lanes: [] }])],
    ["/members", pageOf([])],
    ["/admin/diagnostics", {}],
    ["/repos", pageOf([repository])],
    [`/repos/${repoPath}`, repository],
    [`/repos/${repoPath}/tickets/12`, linked],
    [`/repos/${repoPath}/tickets/12/comments`, pageOf([])],
    [`/repos/${repoPath}/tickets/12/pulls`, pageOf([{ ...pull, closes: true }])],
    [`/repos/${repoPath}/pulls/3`, pull],
    [`/repos/${repoPath}/pulls/3/activity`, { comments: [], reviews: [] }],
    ...["threads", "commits"].map((part): [string, unknown] => [
      `/repos/${repoPath}/pulls/3/${part}`,
      pageOf([]),
    ]),
    [
      `/repos/${repoPath}/pulls/3/files`,
      pageOf([
        { path: "src/Search.tsx", additions: 8, deletions: 1 },
        { path: "src/Search.test.tsx", additions: 12, deletions: 0 },
      ]),
    ],
    [
      `/repos/${repoPath}/pulls/3/checks`,
      {
        head_sha: head,
        base_sha: base,
        behind_by: 0,
        checks_expected: true,
        required_names: ["browser-tests"],
        checks: [
          {
            name: "browser-tests",
            status: "completed",
            conclusion: published ? "success" : "failure",
            attempt_id: "attempt_fixture",
            attempt: 1,
            runner: "linux",
            started_at: at,
            finished_at: "2026-10-23T12:00:22Z",
          },
          {
            name: "format-with-a-name-that-exceeds-the-width-of-the-column-at-a-narrow-viewport",
            status: "completed",
            conclusion: "success",
          },
          {
            name: "package",
            status: "completed",
            conclusion: "skipped",
            path_skip: { reason: "post_merge", paths: [], bases: [] },
          },
        ],
      },
    ],
  ]);
  await page.route("**/api/v1/**", async (route) => {
    const path = decodeURIComponent(new URL(route.request().url()).pathname).slice(
      "/api/v1".length,
    );
    if (path === "/events") {
      await route.fulfill({ contentType: "text/event-stream", body: ": fixture\n\n" });
    } else if (path === `/repos/${repoPath}/pulls/3` && route.request().method() === "PATCH") {
      const patch = route.request().postDataJSON();
      expect(patch).toEqual({
        revision: 1,
        public_text: {
          title: "検索結果の件数を更新する",
          body: "絞り込み後の件数をフォームの下に表示します。",
        },
      });
      const updated = { ...pull, public_text: patch.public_text, revision: 2 };
      endpoints.set(path, updated);
      await route.fulfill({ json: updated });
    } else if (endpoints.has(path)) {
      await route.fulfill({ json: endpoints.get(path) });
    } else {
      await route.fulfill({
        status: 404,
        json: { error: { code: "not_found", message: "Fixture" } },
      });
    }
  });
}

const aligned = (rows: HTMLElement[]) => {
  const cells = rows.map((row) => row.children[2].getBoundingClientRect().left);
  const heights = rows.map((row) => row.getBoundingClientRect().height);
  return (
    cells.every((left) => Math.abs(left - cells[0]) < 1) && heights.every((h) => h === heights[0])
  );
};

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(colorScheme, () => {
    test.use({ locale: "ja-JP", colorScheme });
    for (const width of [1024, 1440]) {
      test(`keeps PR detail controls and checks aligned at ${width}px`, async ({
        page,
        baseURL,
      }, info) => {
        await page.setViewportSize({ width, height: 1320 });
        await fixture(page, baseURL!);
        await page.goto(pagePath + "/pulls/3");
        const heading = page.getByRole("heading", { name: `!3 ${title}` });
        await expect(heading).toBeVisible();
        const journey = page.getByRole("region", { name: "mainに入るまで" });
        await expect(journey).toBeInViewport({ ratio: 1 });
        const actions = page.getByRole("region", { name: "PRの操作" });
        await expect(actions.getByRole("button", { name: "クローズ" })).toBeInViewport();
        const checks = page.getByRole("region", { name: "チェック", exact: true });
        const rows = checks.getByRole("button");
        await expect(rows).toHaveCount(3);
        expect(await rows.evaluateAll(aligned)).toBe(true);
        const link = page.getByRole("link", { name: `#12 ${ticket.title}` });
        await expect(link).toBeVisible();
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );

        const capture = async (screen: "pull" | "ticket" | "published") => {
          const file = `detail-${screen}-${width}.png`;
          await page.screenshot({
            path: process.env.GUILDBOTICS_SCREENSHOT_DIR
              ? resolve(process.env.GUILDBOTICS_SCREENSHOT_DIR, file)
              : info.outputPath(file),
            fullPage: true,
            animations: "disabled",
            caret: "hide",
            style: '[aria-label="システム健全性アラート"] { display: none !important; }',
            mask: [page.locator(".secret, .mantine-PasswordInput-input")],
          });
        };
        if (colorScheme === "light") await capture("pull");

        await expect(journey.getByRole("button", { name: "レビュー可能にする" })).toBeVisible();
        const reviewLink = journey.getByRole("link", { name: "レビューを書く" });
        await reviewLink.focus();
        await reviewLink.press("Enter");
        await expect(page.getByRole("button", { name: "承認", exact: true })).toBeInViewport();
        await heading.click();
        await expect(page.getByRole("textbox", { name: "タイトル" })).toBeInViewport();
        await expect(page.getByRole("button", { name: "保存", exact: true })).toBeInViewport();
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );
        await page.getByRole("button", { name: "キャンセル", exact: true }).click();

        await link.click();
        await expect(page.getByRole("heading", { name: `#12 ${ticket.title}` })).toBeVisible();
        if (colorScheme === "light") await capture("ticket");

        await page.unroute("**/api/v1/**");
        await fixture(page, baseURL!, true);
        await page.goto(pagePath + "/pulls/3");
        const publishedLink = page.locator(".page-meta").getByRole("link", {
          name: `${upstream.host} ${upstream.repository}#42`,
        });
        await expect(publishedLink).toBeInViewport();
        await expect(publishedLink).toHaveAttribute("href", publishedUrl);
        const reviewer = page.getByRole("button", { name: /^レビュアー:/ });
        const draft = actions.getByRole("button", { name: "ドラフトに戻す" });
        await expect(draft).toBeInViewport();
        const reviewerBox = (await reviewer.boundingBox())!;
        const draftBox = (await draft.boundingBox())!;
        expect(draftBox.x).toBeGreaterThanOrEqual(reviewerBox.x + reviewerBox.width);
        expect(draftBox.y).toBe(reviewerBox.y);
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );
        if (colorScheme === "light") await capture("published");
        const card = page.getByRole("region", { name: "GitHub に出す" });
        await expect(card.getByText("絞り込みのたびに件数を更新します。")).toBeVisible();
        await card.getByRole("button", { name: "公開用の文面を編集" }).click();
        const publicTitle = card.getByRole("textbox", { name: "公開用のタイトル" });
        const publicBody = card.getByRole("textbox", { name: "公開用の本文" });
        await expect(publicTitle).toHaveValue("検索結果の件数表示");
        await publicTitle.fill("検索結果の件数を更新する");
        await publicBody.fill("絞り込み後の件数をフォームの下に表示します。");
        await card.getByRole("button", { name: "保存" }).click();
        await expect(card.getByText("絞り込み後の件数をフォームの下に表示します。")).toBeVisible();
        await expect(
          page.getByText("検索結果を更新すると、フォームの下に一致した項目の件数を表示します。"),
        ).toBeVisible();
      });
    }
  });
}
