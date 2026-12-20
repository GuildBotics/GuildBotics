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
          { ...latest, percent: 54 + i * 2 - offset, peak: (54 + i * 2 - offset) * 2 ** 20 },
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
    await page.context().route("**/ci-spaces", (route) => route.fulfill({ json: rows }));
    await page.goto("/workspaces/acme/repos/demo");
    await captureRepositoryScreen(page, "pulls", width);
    const tabs = page.getByRole("navigation", { name: "リポジトリ" });
    const ci = tabs.getByRole("link", { name: /CI 状況/ });
    const opened = page.context().waitForEvent("page");
    await ci.click({ modifiers: ["ControlOrMeta"] });
    const other = await opened;
    await expect(other).toHaveURL("/workspaces/acme/repos/demo/ci");
    await expect(other.getByRole("table", { name: "CI 作業領域" })).toBeVisible();
    await other.close();
    await ci.click();
    const table = page.getByRole("table", { name: "CI 作業領域" });
    await expect(table.getByRole("row")).toHaveCount(4);
    expect(await table.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    await captureRepositoryScreen(page, "ci", width);
    await expect(table.getByRole("link", { name: /92 MiB/ })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_build",
    );
  });
}
