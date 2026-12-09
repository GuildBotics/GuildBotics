import { expect, type Page } from "@playwright/test";
import { join } from "node:path";

export async function captureRepositoryScreen(page: Page, screen: string, width: number) {
  const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (!directory) return;
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
    await page.screenshot({
      path: join(directory, `${screen}-${width}-${scheme}.png`),
      animations: "disabled",
      caret: "hide",
      fullPage: true,
      style:
        '.shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label="警告"], [aria-label="システム健全性アラート"], [aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
      mask: [
        page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
        page.getByLabel(/秘密鍵|Private key/),
        page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
      ],
    });
  }
  await page.emulateMedia({ colorScheme: "light" });
}
