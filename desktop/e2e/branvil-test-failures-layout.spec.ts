import { expect } from "@playwright/test";
import { captureRepositoryScreen } from "./repository-screenshot";
import { test } from "./stack-context";

const repoPath = "/workspaces/acme/repos/demo";
const failurePath = `${repoPath}/test-failures`;
const name = "releases::preserve_existing_tags";
const attempts = [
  "desktop-quality",
  "desktop-quality-with-a-long-job-name-to-check-that-the-attempt-column-truncates",
  "desktop-quality-retry",
].map((job, index) => ({
  attempt_id: `att_${index + 1}`,
  job,
  runner: index === 1 ? "linux-aarch64-with-a-long-runner-name-for-the-release-branch" : "linux",
  sha: String(index + 1).repeat(40),
  finished_at: `2026-11-2${7 - index}T03:00:00Z`,
  url: `${repoPath}/jobs/att_${index + 1}`,
}));

test.use({ locale: "ja-JP", colorScheme: "light" });

for (const width of [1440, 1024]) {
  test(`keeps the test failure rows aligned and actionable at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1240 });
    await page.route("**/api/v1/repos/*/test-failures?*", (route) => {
      const name = new URL(route.request().url()).searchParams.get("name");
      if (name === "unavailable") return route.fulfill({ status: 403, json: {} });
      return route.fulfill({ json: name === "no_results" ? [] : attempts });
    });
    await page.goto(`${failurePath}?name=${name}`);
    const list = page.getByRole("table", { name });
    await expect(list.getByRole("row")).toHaveCount(attempts.length + 1);
    await captureRepositoryScreen(page, "test-failures", width);

    const layout = await list.evaluate((table) => {
      const cellOffsets = (row: Element) =>
        Array.from(row.children, (cell) => cell.getBoundingClientRect().left);
      const [header, ...rows] = Array.from(table.children);
      return {
        header: cellOffsets(header),
        rows: rows.map(cellOffsets),
        heights: rows.map((row) => row.getBoundingClientRect().height),
        overflow: table.scrollWidth - table.clientWidth,
      };
    });
    expect(layout.rows).toEqual(attempts.map(() => layout.header));
    expect(new Set(layout.heights).size).toBe(1);
    expect(layout.overflow).toBe(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);

    const row = list.getByRole("row").filter({ hasText: attempts[1].job });
    const runner = (await row.getByText(attempts[1].runner).boundingBox())!;
    await page.mouse.click(runner.x + runner.width / 2, runner.y + runner.height / 2);
    await expect(page).toHaveURL(new RegExp(`${attempts[1].url}$`));

    await page.goto(`${failurePath}?name=no_results`);
    await expect(
      page.getByRole("table", { name: "no_results" }).locator(".empty-row"),
    ).toBeVisible();
    await page.goto(`${failurePath}?name=unavailable`);
    await expect(
      page.locator("main").getByRole("alert").filter({ hasText: "権限がありません。" }),
    ).toBeVisible();
    await expect(page.getByRole("table", { name: "unavailable" })).toHaveCount(0);
  });
}
