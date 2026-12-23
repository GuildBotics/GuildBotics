import { expect } from "@playwright/test";
import { captureRepositoryScreen } from "./repository-screenshot";
import { test } from "./stack-context";

test.use({ locale: "ja-JP", colorScheme: "light" });
for (const width of [1440, 1024]) {
  test(`CI usage remains readable at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    const latest = {
      id: "att_build",
      runner: "linux",
      at: "2026-12-20T01:00:00Z",
      peak: 92 * 2 ** 20,
      limit: 100 * 2 ** 20,
      percent: 92,
      level: "warning",
    };
    const series = Array.from({ length: 30 }, (_, i) => i + 50);
    const rows = [
      {
        job: "build",
        since: "2026-12-01",
        areas: [
          { area: "/work", latest, alert: latest, state: "warning" },
          { area: "RAM", latest, state: "caution" },
        ],
        runs: 30,
        failed: 2,
        median: 63,
        startup: 0,
        timeout: 0,
        longest: { id: "att_1", value: 79 },
        memory: { id: "att_2", value: 79, peak: 79, limit: 100 },
        space: { id: "att_build", value: 92 },
        times: series,
        failure_rates: series.map((i) => (i > 77 ? 100 : 0)),
        previous_rate: 0,
        recent_rate: 100,
        memories: series,
        spaces: series,
        recent: [{ id: "att_3", at: latest.at, kind: "failure" }],
      },
    ];
    await page.route("**/acme%2Fdemo/ci-spaces", (route) => route.fulfill({ json: rows }));
    await page.goto("/workspaces/acme/repos/demo");
    const tabs = page.getByRole("navigation", { name: "リポジトリ" });
    const ci = tabs.getByRole("link", { name: /CI 状況/ });
    await expect(page.getByText("acme/demo で作業領域が警告のジョブが 1 件あります")).toBeVisible();
    await expect(ci).toContainText("警告 1");
    await captureRepositoryScreen(page, "pulls", width);
    await ci.click();
    const table = page.getByRole("table", { name: "CI 作業領域" });
    await expect(table.getByRole("row")).toHaveCount(2);
    expect(await table.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    await page.reload();
    await expect(table.getByRole("row")).toHaveCount(2);
    await table.getByText("build", { exact: true }).click();
    await expect(table.getByRole("button", { name: "build" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    await expect(table.getByText("日別の推移")).toBeVisible();
    await expect(page.getByText("acme/demo で作業領域が警告のジョブが 1 件あります")).toHaveCount(
      0,
    );
    await captureRepositoryScreen(page, "ci", width);
    await expect(table.getByRole("link", { name: /92 MiB/ }).first()).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_build",
    );

    const sha = "a".repeat(40);
    const context = page.context();
    await context.route("**/acme%2Fdemo/jobs/**", (route) => {
      const [id, part] = new URL(route.request().url()).pathname.split("/jobs/")[1]!.split("/");
      const job = {
        id,
        job: "build",
        sha,
        attempt: Number(id!.split("_")[1]),
        status: "completed",
        conclusion: "success",
        artifact_names: [],
      };
      return route.fulfill({
        json:
          part === "log"
            ? { log: id, log_bytes: id.length, truncated: false }
            : part === "attempts"
              ? [job]
              : job,
      });
    });
    await context.route(`**/acme%2Fdemo/commits/${sha}`, (route) =>
      route.fulfill({
        json: { sha, message: "Build demo", author: "Demo", authored_at: latest.at, parents: [] },
      }),
    );
    await context.route(`**/acme%2Fdemo/commits/${sha}/checks`, (route) =>
      route.fulfill({ json: { sha, checks: [], checks_expected: false } }),
    );
    const url = page.url();
    await page.setViewportSize({ width, height: 480 });
    const workspace = page.locator(".workspace");
    const peak = (id: number) => table.locator('a[href$="/att_' + id + '"]');
    const first = peak(1);
    await first.evaluate((el) => el.scrollIntoView({ block: "center" }));
    const listTop = await workspace.evaluate((el) => el.scrollTop);
    expect(listTop).toBeGreaterThan(0);
    const dialog = page.getByRole("dialog");
    for (const day of [1, 2]) {
      const link = peak(day);
      if (day === 1) await link.click();
      else await link.press("Enter");
      await expect(dialog.getByText(`att_${day}`, { exact: true })).toBeVisible();
      await expect(page).toHaveURL(url);
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      await expect(page).toHaveURL(url);
      await expect(ci).toHaveAttribute("aria-current", "page");

      expect(await workspace.evaluate((el) => el.scrollTop)).toBe(listTop);
    }
    const opened = context.waitForEvent("page");
    await first.click({ modifiers: ["ControlOrMeta"] });
    const other = await opened;
    await other.setViewportSize({ width, height: 900 });
    await expect(other).toHaveURL("/workspaces/acme/repos/demo/jobs/att_1");
    await expect(other.getByText("Build demo", { exact: true })).toBeVisible();
    await expect(other.getByRole("dialog").getByText("att_1", { exact: true })).toBeVisible();
    await captureRepositoryScreen(other, "commit-job", width);
    await other.keyboard.press("Escape");
    await expect(other).toHaveURL(`/workspaces/acme/repos/demo/commits/${sha}`);
    await other.close();
    if (process.env.GUILDBOTICS_SCREENSHOT_DIR) {
      await page.setViewportSize({ width, height: 900 });
      await first.click();
      await expect(dialog.getByText("att_1", { exact: true })).toBeVisible();
      await captureRepositoryScreen(page, "ci-job", width);
    }
    await expect(page).toHaveURL(url);
  });
}
