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
    const daily = (offset: number) =>
      Object.fromEntries(
        Array.from({ length: 20 }, (_, i) => [
          `2026-12-${String(i + 1).padStart(2, "0")}`,
          {
            ...latest,
            id: `att_${i + 1}`,
            percent: 54 + i * 2 - offset,
            peak: (54 + i * 2 - offset) * 2 ** 20,
          },
        ]),
      );
    const rows = ["/tmp", "/work", "RAM"].map((area, i) => ({
      area,
      job: "build",
      latest: { ...latest, peak: (92 - 6 * i) * 2 ** 20, percent: 92 - 6 * i },
      state: ["warning", "caution", "normal"][i],
      alert: i === 0 ? latest : null,
      daily: daily(6 * i),
    }));
    await page.route("**/acme%2Fdemo/ci-spaces", (route) => route.fulfill({ json: rows }));
    await page.goto("/workspaces/acme/repos/demo");
    const tabs = page.getByRole("navigation", { name: "リポジトリ" });
    const ci = tabs.getByRole("link", { name: /CI 状況/ });
    await expect(page.getByText("acme/demo の CI 作業領域に警告が 1 件あります")).toBeVisible();
    await expect(ci).toContainText("注意 1・警告 1");
    await captureRepositoryScreen(page, "pulls", width);
    await ci.click();
    const table = page.getByRole("table", { name: "CI 作業領域" });
    await expect(table.getByRole("row")).toHaveCount(4);
    expect(await table.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    await page.reload();
    await expect(table.getByRole("row")).toHaveCount(4);
    await captureRepositoryScreen(page, "ci", width);
    await expect(table.getByRole("link", { name: /92 MiB/ })).toHaveAttribute(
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
    const days = table.getByRole("row").last().getByRole("cell").last();
    const first = days.getByTitle("2026-12-01");
    await first.scrollIntoViewIfNeeded();
    const scroll = () => days.evaluate((el) => el.scrollTop);
    const top = await scroll();
    const listTop = await workspace.evaluate((el) => el.scrollTop);
    expect(listTop).toBeGreaterThan(0);
    expect(top).toBeGreaterThan(0);
    const dialog = page.getByRole("dialog");
    for (const day of [1, 2]) {
      const link = days.getByTitle(`2026-12-0${day}`);
      if (day === 1) await link.click();
      else await link.press("Enter");
      await expect(dialog.getByText(`att_${day}`, { exact: true })).toBeVisible();
      await expect(page).toHaveURL(url);
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      await expect(page).toHaveURL(url);
      await expect(ci).toHaveAttribute("aria-current", "page");
      expect(await scroll()).toBe(top);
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
