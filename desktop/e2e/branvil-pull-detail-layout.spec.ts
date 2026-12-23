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
  body: [
    "検索フォームの近くに[件数](/workspaces/acme/task-flow)を表示し、絞り込み後に更新する。",
    "",
    "```mermaid",
    "pie",
    "  accTitle: 絞り込みの種類",
    '  "名前" : 50',
    '  "担当者" : 30',
    '  "状態" : 20',
    "```",
  ].join("\n"),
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

async function fixture(
  page: Page,
  origin: string,
  state: "draft" | "preview" | "published" | "merged" | "unrelated" = "draft",
) {
  const published = state === "published";
  const merged = state === "merged";
  const unrelated = state === "unrelated";
  const reviewed = state !== "draft" && !unrelated;
  const hasUpstream = published || state === "preview";
  const repository = { ...repo, upstream: hasUpstream ? upstream : null };
  const linked = { ...ticket, url: origin + pagePath + "/tickets/12" };
  const pull = {
    url: origin + pagePath + "/pulls/3",
    number: 3,
    label: "!3",
    repository: repoPath,
    title,
    body: "検索結果を更新すると、フォームの下に一致した項目の件数を表示します。",
    public_text: hasUpstream
      ? { title: "検索結果の件数表示", body: "絞り込みのたびに件数を更新します。" }
      : null,
    state: merged ? "closed" : "open",
    merged,
    draft: !reviewed,
    head: "search-count",
    head_sha: head,
    base: "main",
    base_sha: base,
    author: "dev",
    created_at: at,
    updated_at: at,
    changed_files: unrelated ? 0 : 3,
    diff_error: unrelated ? "no_merge_base" : undefined,
    review_states: [
      {
        member: "ken",
        requested: !reviewed,
        verdict: reviewed ? "approve" : null,
        outdated: false,
      },
    ],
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
    landing: hasUpstream
      ? {
          next: published ? "owner_merge_host" : "owner_publish",
          ...(published ? { host_url: publishedUrl } : {}),
          blockers: [],
          met: [
            { code: "draft", jobs: [] },
            { code: "conflict", jobs: [] },
            { code: "head_checks", jobs: ["browser-tests"] },
            { code: "approvals", jobs: [], count: 1, required: 1 },
            { code: "unanswered", jobs: [] },
          ],
        }
      : {
          next: "conditions",
          blockers: [
            { code: "draft", jobs: [] },
            ...(unrelated ? [{ code: "conflict", jobs: [], files: [] }] : []),
            { code: "approvals", jobs: [], count: 0, required: 1 },
            { code: "head_checks", jobs: ["browser-tests"] },
          ],
          met: [
            ...(unrelated ? [] : [{ code: "conflict", jobs: [] }]),
            { code: "unanswered", jobs: [] },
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
    [
      `/repos/${repoPath}/pulls/3/publish`,
      {
        ...pull.public_text,
        body: `${pull.public_text?.body}\n\nCloses #12`,
        host: upstream.host,
        repository: upstream.repository,
        head: pull.head,
        base: pull.base,
        account: "dev",
        login: "example-dev",
      },
    ],
    [`/repos/${repoPath}/pulls/3/activity`, { comments: [], reviews: [] }],
    ...["threads", "commits"].map((part): [string, unknown] => [
      `/repos/${repoPath}/pulls/3/${part}`,
      pageOf([]),
    ]),
    [
      `/repos/${repoPath}/pulls/3/files`,
      pageOf([
        { path: "src/Search.test.tsx", status: "added", additions: 12, deletions: 0, patch: null },
        {
          path: "src/Search.tsx",
          status: "modified",
          additions: 1,
          deletions: 1,
          patch:
            "@@ -1,2 +1,2 @@\n const query = readQuery();\n-const count = items.length;\n+const count = results.length;",
          patch_complete: true,
        },
        { path: "src/OldSearch.tsx", status: "removed", additions: 0, deletions: 8, patch: null },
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
            conclusion: hasUpstream ? "success" : "failure",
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
  const cells = rows.map((row) => row.children[3].getBoundingClientRect().left);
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
        await page.setViewportSize({
          width,
          height: process.env.GUILDBOTICS_SCREENSHOT_PHASE ? 1700 : 1320,
        });
        await fixture(page, baseURL!);
        await page.goto(pagePath + "/pulls/3");
        const heading = page.getByRole("heading", { name: `!3 ${title}` });
        await expect(heading).toBeVisible();
        const journey = page.getByRole("region", { name: "mainに入るまで" });
        await expect(journey).toBeInViewport({ ratio: 1 });
        // Unmet conditions run left to right on their own row, met ones below them.
        const panel = journey.getByRole("group", { name: "条件" });
        const conditions = panel.getByRole("listitem");
        await expect(conditions).toHaveCount(5);
        const [unmetRow, metRow] = [panel.getByRole("list").nth(0), panel.getByRole("list").nth(1)];
        await expect(unmetRow.getByRole("listitem")).toHaveCount(3);
        await expect(metRow.getByRole("listitem")).toHaveCount(2);
        expect(
          await conditions.evaluateAll((items) =>
            items.every((item) => {
              const style = getComputedStyle(item);
              return style.backgroundColor === "rgba(0, 0, 0, 0)" && style.borderTopWidth === "0px";
            }),
          ),
        ).toBe(true);
        await expect
          .poll(() =>
            conditions.evaluateAll(([first, second]) => {
              const left = first.getBoundingClientRect();
              const right = second.getBoundingClientRect();
              return { sameRow: right.y === left.y, secondOnRight: right.x > left.x };
            }),
          )
          .toEqual({ sameRow: true, secondOnRight: true });
        expect((await metRow.boundingBox())!.y).toBeGreaterThan(
          (await unmetRow.boundingBox())!.y + (await unmetRow.boundingBox())!.height - 1,
        );
        // Conditions on one line share their top and bottom edges, and their actions one baseline.
        const lines = (selector: string) =>
          conditions.evaluateAll((items, selector) => {
            const rows = new Map<number, Set<number>>();
            for (const li of items) {
              const target = selector ? li.querySelector(selector) : li;
              if (!target) continue;
              const top = Math.round(li.getBoundingClientRect().top);
              const row = rows.get(top) ?? new Set();
              rows.set(top, row.add(Math.round(target.getBoundingClientRect().bottom)));
            }
            return [...rows.values()].every((bottoms) => bottoms.size === 1);
          }, selector);
        expect(await lines("")).toBe(true);
        expect(await lines(".condition-actions")).toBe(true);
        await expect(
          journey.locator('[data-stop="conditions"]').getByText("5 件中 2 件を満たしています"),
        ).toHaveCount(1);
        // The panel's caret points at the conditions stop's dot.
        expect(
          await journey.evaluate((card) => {
            const list = card.querySelector<HTMLElement>(".conditions")!;
            const caret = getComputedStyle(list, "::before");
            const caretCenter =
              list.getBoundingClientRect().left +
              list.clientLeft +
              parseFloat(caret.left) +
              parseFloat(caret.width) / 2;
            const dot = card
              .querySelector('[data-stop="conditions"] .journey-dot')!
              .getBoundingClientRect();
            return Math.abs(caretCenter - (dot.left + dot.width / 2));
          }),
        ).toBeLessThan(1.5);
        // Each condition holds its links and buttons, and a failed required check is marked failed.
        expect(
          await conditions.evaluateAll((items) =>
            items.every((li) => li.scrollWidth <= li.clientWidth),
          ),
        ).toBe(true);
        await expect(conditions.filter({ hasText: "必須チェック" })).toHaveAttribute(
          "data-state",
          "failed",
        );
        expect(
          await page
            .locator(".page-meta")
            .getByText("search-count")
            .evaluate((head) => head.parentElement!.textContent),
        ).toBe("search-count → main");
        // The pull request's own actions wait in one menu at the heading's right.
        const actions = page.getByRole("button", { name: "PRの操作" });
        await expect(actions).toBeInViewport();
        await expect(page.getByRole("button", { name: "クローズ", exact: true })).toHaveCount(0);
        const checks = page.getByRole("region", { name: "チェック", exact: true });
        const rows = checks.getByRole("button");
        await expect(rows).toHaveCount(3);
        expect(await rows.evaluateAll(aligned)).toBe(true);
        const withoutMetadata = rows.filter({ hasText: /^format-with-a-name/ });
        expect(
          await withoutMetadata.evaluate((row) => {
            const midpoint = ({ top, bottom }: DOMRect) => (top + bottom) / 2;
            const name = row.querySelector(".check-name")!.getBoundingClientRect();
            return Math.abs(midpoint(name) - midpoint(row.getBoundingClientRect()));
          }),
        ).toBeLessThan(1);
        // A row's chevron, with the row's gap and padding, fits without a horizontal scrollbar.
        expect(
          await checks.getByRole("list").evaluate((list) => list.scrollWidth <= list.clientWidth),
        ).toBe(true);
        const link = page.getByRole("link", { name: `#12 ${ticket.title}` });
        await expect(link).toBeVisible();
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );

        const capture = async (
          screen:
            | "pull"
            | "ticket"
            | "preview"
            | "published"
            | "menu"
            | "unrelated"
            | "merged"
            | "files"
            | "public-edit",
          // An open menu floats over the viewport; a full-page capture resizes it away from its button.
          fullPage = screen !== "menu",
        ) => {
          const file = `detail-${screen}-${width}-${colorScheme}.png`;
          await page.screenshot({
            path: process.env.GUILDBOTICS_SCREENSHOT_DIR
              ? resolve(process.env.GUILDBOTICS_SCREENSHOT_DIR, file)
              : info.outputPath(file),
            fullPage,
            animations: "disabled",
            caret: "hide",
            style: '[aria-label="システム健全性アラート"] { display: none !important; }',
            mask: [
              page.locator(".secret, .mantine-PasswordInput-input"),
              page.getByLabel("秘密鍵（PEM）"),
            ],
          });
        };
        if (
          colorScheme === "light" ||
          process.env.GUILDBOTICS_SCREENSHOT_DIR ||
          process.env.GUILDBOTICS_SCREENSHOT_PHASE
        )
          await capture("pull");

        await page.getByRole("button", { name: /3 ファイル/ }).click();
        const files = page.getByRole("dialog", { name: /変更ファイル/ });
        await expect(files.getByText("追加", { exact: true })).toBeVisible();
        await expect(files.getByText("削除", { exact: true })).toBeVisible();
        await files.getByText("src/Search.tsx", { exact: true }).click();
        for (const [text, tone] of [
          ["+const count = results.length;", "--color-success"],
          ["-const count = items.length;", "--color-danger"],
        ]) {
          const line = files.getByText(text, { exact: true });
          await expect(line).toBeVisible();
          const { marker, code, toneColor } = await line.evaluate((element, tone) => {
            const marker = getComputedStyle(element, "::first-letter").color;
            const code = getComputedStyle(element).color;
            const probe = element.appendChild(document.createElement("span"));
            probe.style.color = `var(${tone})`;
            const toneColor = getComputedStyle(probe).color;
            probe.remove();
            return { marker, code, toneColor };
          }, tone);
          expect(marker).toBe(toneColor);
          expect(code).not.toBe(toneColor);
        }
        if (process.env.GUILDBOTICS_SCREENSHOT_DIR) await capture("files");
        await files.getByRole("button", { name: "閉じる" }).click();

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
        const pie = page.getByRole("img", { name: "絞り込みの種類" });
        await expect(pie).toBeVisible();
        const src = await pie.getAttribute("src");
        const svg = decodeURIComponent(src!.split(",")[1]);
        expect(svg).toContain("2 · 30%");
        expect(svg).toContain("font-size: 12px");
        if (
          colorScheme === "light" ||
          process.env.GUILDBOTICS_SCREENSHOT_DIR ||
          process.env.GUILDBOTICS_SCREENSHOT_PHASE
        )
          await capture("ticket");

        await page.unroute("**/api/v1/**");
        if (process.env.GUILDBOTICS_SCREENSHOT_PHASE) {
          await fixture(page, baseURL!, "preview");
          await page.goto(pagePath + "/pulls/3");
          const card = page.getByRole("region", { name: "GitHub に出す" });
          await expect(card.getByText(/Closes #12/)).toBeVisible();
          const pencil = card.getByRole("button", { name: "公開用の文面を編集" });
          await expect(pencil).toBeVisible();
          await expect
            .poll(() =>
              pencil.evaluate((button) => {
                const card = button.closest("section")!;
                return card.getBoundingClientRect().right - button.getBoundingClientRect().right;
              }),
            )
            .toBeLessThan(45);
          expect(
            await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
          ).toBe(true);
          if (colorScheme === "light" || process.env.GUILDBOTICS_SCREENSHOT_PHASE)
            await capture("preview");
          await page.unroute("**/api/v1/**");
        }
        await fixture(page, baseURL!, "published");
        await page.goto(pagePath + "/pulls/3");
        const publishedLink = page.locator(".page-meta").getByRole("link", {
          name: `${upstream.host} ${upstream.repository}#42`,
        });
        await expect(publishedLink).toBeInViewport();
        await expect(publishedLink).toHaveAttribute("href", publishedUrl);
        // Reviewers stand with the requirements they approve, not where the author would be.
        const approvals = journey
          .getByRole("group", { name: "条件" })
          .getByRole("listitem")
          .filter({ hasText: "承認：1 / 1" });
        await expect(
          approvals.getByRole("button", { name: /^レビュアー: ken · 承認/ }),
        ).toBeInViewport();
        await expect(
          actions.locator("xpath=..").getByRole("button", { name: /^レビュアー:/ }),
        ).toHaveCount(0);
        // Merging on the host is the main button under the next step; setting back to draft is in the menu.
        const merge = journey.getByRole("link", { name: `${upstream.host}でマージする` });
        await expect(merge).toBeInViewport();
        await expect(merge).toHaveAttribute("href", publishedUrl);
        await expect(page.getByRole("button", { name: "ドラフトに戻す" })).toHaveCount(0);
        await actions.click();
        await expect(page.getByRole("menuitem", { name: "ドラフトに戻す" })).toBeVisible();
        if (process.env.GUILDBOTICS_SCREENSHOT_DIR) await capture("menu");
        // Closing with the pointer, as a person would, leaves no keyboard focus ring in the captures.
        await actions.click();
        await expect(page.getByRole("menuitem", { name: "ドラフトに戻す" })).toBeHidden();
        await expect(
          page.locator(".post > .post-head").getByText("dev", { exact: true }),
        ).toBeVisible();
        await expect(page.locator(".page-meta").getByText("dev", { exact: true })).toHaveCount(0);
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );
        if (
          colorScheme === "light" ||
          process.env.GUILDBOTICS_SCREENSHOT_DIR ||
          process.env.GUILDBOTICS_SCREENSHOT_PHASE
        )
          await capture("published");
        const card = page.getByRole("region", { name: "GitHub に出す" });
        await expect(card.getByText("絞り込みのたびに件数を更新します。")).toBeVisible();
        await card.getByRole("button", { name: "公開用の文面を編集" }).click();
        const publicTitle = card.getByRole("textbox", { name: "公開用のタイトル" });
        const publicBody = card.getByRole("textbox", { name: "公開用の本文" });
        await expect(publicTitle).toHaveValue("検索結果の件数表示");
        await publicTitle.fill("検索結果の件数を更新する");
        await publicBody.fill("絞り込み後の件数をフォームの下に表示します。");
        if (process.env.GUILDBOTICS_SCREENSHOT_PHASE) await capture("public-edit");
        await card.getByRole("button", { name: "保存" }).click();
        await expect(card.getByText("絞り込み後の件数をフォームの下に表示します。")).toBeVisible();
        await expect(
          page.getByText("検索結果を更新すると、フォームの下に一致した項目の件数を表示します。"),
        ).toBeVisible();

        await page.unroute("**/api/v1/**");
        await fixture(page, baseURL!, "merged");
        await page.goto(pagePath + "/pulls/3");
        // A merged PR keeps who approved it beside its state, and no picker.
        await expect(page.locator(".page-meta").getByText("マージ済み")).toBeInViewport();
        await expect(
          page.locator(".page-meta").getByRole("img", { name: "ken · 承認" }),
        ).toBeInViewport();
        await expect(page.getByRole("button", { name: /^レビュアー:/ })).toHaveCount(0);
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );
        if (
          colorScheme === "light" ||
          process.env.GUILDBOTICS_SCREENSHOT_DIR ||
          process.env.GUILDBOTICS_SCREENSHOT_PHASE
        )
          await capture("merged");

        await page.unroute("**/api/v1/**");
        await fixture(page, baseURL!, "unrelated");
        await page.goto(pagePath + "/pulls/3");
        await expect(page.getByText("共通の祖先がないため差分を表示できません。")).toBeVisible();
        if (process.env.GUILDBOTICS_SCREENSHOT_DIR) await capture("unrelated");
      });
    }
  });
}

test("check timing columns stay in place across status and digit changes", async ({
  page,
  baseURL,
}) => {
  await page.setViewportSize({ width: 1024, height: 900 });
  await fixture(page, baseURL!);
  await page.clock.setFixedTime(new Date(at));
  const running = (secs: number) => ({
    status: "in_progress",
    started_at: new Date(Date.parse(at) - secs * 1000).toISOString(),
    expected_secs: 120,
  });
  let check: unknown;
  await page.route("**/pulls/3/checks", (route) =>
    route.fulfill({
      json: {
        head_sha: head,
        base_sha: base,
        checks_expected: true,
        checks: [check],
      },
    }),
  );
  const row = page.locator(".check-list button").first();
  let initial: number[] | undefined;
  for (const state of [
    { status: "queued" },
    running(9),
    running(65),
    running(125),
    { ...running(3605), status: "completed", conclusion: "timed_out", finished_at: at },
  ]) {
    check = { name: "build", attempt_id: "build", attempt: 1, ...state };
    await page.goto(pagePath + "/pulls/3");
    await expect(row).toBeVisible();
    const positions = await row.evaluate((el) =>
      Array.from(el.children)
        .slice(1, 4)
        .map((cell) => cell.getBoundingClientRect().left),
    );
    initial ??= positions;
    expect(positions).toEqual(initial);
    expect(
      await row.evaluate((el) =>
        Array.from(el.children)
          .slice(1, 4)
          .every((cell) => cell.scrollWidth <= cell.clientWidth),
      ),
    ).toBe(true);
  }
});
