import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { expect, type Page } from "@playwright/test";
import { test } from "./stack-context";

const archivedRepo = "acme/old";

async function addRepository(page: Page, path: string) {
  const { csrf } = await (await page.request.get("/api/v1/session")).json();
  const response = await page.request.post("/api/v1/repos", {
    headers: { "X-GuildBotics-CSRF": csrf },
    data: { path },
  });
  expect(response.ok()).toBe(true);
}

async function capture(page: Page, kind: string) {
  const destination = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (!destination) return;
  mkdirSync(destination, { recursive: true });
  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 1000 });
    for (const scheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await page.screenshot({
        path: resolve(destination, `repository-${kind}-${width}-${scheme}.png`),
        fullPage: true,
        animations: "disabled",
        mask: [page.locator(".secret, .mantine-PasswordInput-input")],
        style:
          ".shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label='システム健全性アラート'] { display: none; }",
      });
    }
  }
}

test.use({ locale: "ja-JP", colorScheme: "light" });

test("archives a repository from its settings and unarchives it from the list", async ({
  page,
}) => {
  await addRepository(page, archivedRepo);
  await page.goto("/workspaces/acme/settings/repositories");
  const list = page.getByRole("list", { name: "リポジトリ" });
  const row = list.getByRole("listitem").filter({ hasText: archivedRepo });
  await row.getByRole("button", { name: "編集" }).click();
  const archive = row.getByRole("button", { name: "アーカイブ", exact: true });
  await expect(archive).toBeVisible();
  await capture(page, "active");

  await archive.click();
  const dialog = page.getByRole("dialog", { name: "アーカイブ" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("button", { name: "キャンセル" })).toBeFocused();
  await capture(page, "confirm");
  await dialog.getByRole("button", { name: "キャンセル" }).click();
  await expect(archive).toBeVisible();
  await archive.click();
  await dialog.getByRole("button", { name: "アーカイブ", exact: true }).click();
  await expect(row.getByText("アーカイブ済み", { exact: true })).toBeVisible();
  const unarchive = row.getByRole("button", { name: "アーカイブを解除" });
  await expect(unarchive).toBeVisible();
  await expect(
    list.getByRole("listitem").filter({ hasText: "acme/demo" }).getByText("アーカイブ済み"),
  ).toHaveCount(0);
  await capture(page, "archived");

  await page.reload();
  await row.getByRole("button", { name: "編集" }).click();
  await unarchive.click();
  await expect(row.getByText("アーカイブ済み", { exact: true })).toHaveCount(0);
  await expect(archive).toBeVisible();
});
