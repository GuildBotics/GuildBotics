import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { expect, type Page } from "@playwright/test";
import { test } from "./stack-context";

async function addRunner(page: Page, name: string, displayName: string) {
  const { csrf } = await (await page.request.get("/api/v1/session")).json();
  const response = await page.request.post("/api/v1/members", {
    headers: { "X-GuildBotics-CSRF": csrf },
    data: { name, display_name: displayName, kind: "runner" },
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
        path: resolve(destination, `${kind}-${width}-${scheme}.png`),
        fullPage: true,
        animations: "disabled",
        mask: [page.locator(".secret, .mantine-PasswordInput-input")],
        style:
          ".shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label='System health alerts'] { display: none; }",
      });
    }
  }
}

test("saves runner settings together and opens the repository CI editor from Network", async ({
  page,
}) => {
  await page.goto("/settings/repositories/ci");
  await addRunner(page, "studio-runner", "Studio");
  await page.reload();
  const editor = page.getByRole("region", { name: "Studio (studio-runner) settings" });
  const studio = page.getByRole("radio", { name: "Studio (studio-runner)", exact: true });
  await studio.check();
  await expect(editor.getByRole("textbox", { name: "Display name" })).toHaveValue("Studio");
  if (process.env.GUILDBOTICS_SCREENSHOT_DIR) {
    const ciUrl = "**/api/v1/admin/ci";
    await page.route(ciUrl, async (route) => {
      const response = await route.fetch();
      const settings = await response.json();
      await route.fulfill({
        response,
        json: {
          ...settings,
          runner: {
            ...settings.runner,
            state: "ready",
            detail: "",
            runners: settings.runner.runners.map((runner: { name: string }) =>
              runner.name === "studio-runner"
                ? {
                    ...runner,
                    connection: "online",
                    executor: "microsandbox",
                    executor_state: "ready",
                    last_seen_at: "2026-11-26T12:00:00Z",
                    version: "example-build",
                    version_matches: true,
                  }
                : runner,
            ),
          },
        },
      });
    });
    await page.reload();
    await studio.check();
    await expect(editor.getByText("Hub version (example-build)")).toBeVisible();
    await capture(page, "after");
    await page.unroute(ciUrl);
  }

  await addRunner(page, "workshop-runner", "Workshop");
  await page.reload();
  await page.getByRole("radio", { name: "Workshop (workshop-runner)", exact: true }).check();
  await expect(editor).toHaveCount(0);
  await studio.check();
  await expect(editor).toBeVisible();

  await page.getByRole("button", { name: "Add runner" }).click();
  const steps = page.getByRole("dialog", { name: "Add runner" }).getByRole("listitem");
  await expect(steps).toHaveText([
    /ssh <SSH destination>.*host key/,
    /scripts\/hub-forward\.sh install/,
    /guildbotics runner join/,
    /Approve the runner.*token/,
  ]);
  await page.keyboard.press("Escape");

  const save = editor.getByRole("button", { name: "Save", exact: true });
  await expect(page.getByRole("button", { name: "Save", exact: true })).toHaveCount(1);
  await editor.getByRole("textbox", { name: "Display name" }).fill("Studio CI");
  const ci = editor.getByRole("switch", { name: "CI", exact: true });
  const wasEnabled = await ci.isChecked();
  await ci.click();
  await editor.getByRole("textbox", { name: "CPUs", exact: true }).fill("3");
  await expect(save).toBeInViewport();

  await save.click();
  await expect(page.getByText("Saved.", { exact: true })).toBeVisible();
  await page.reload();
  await page.getByRole("radio", { name: "Studio CI (studio-runner)", exact: true }).check();
  const saved = page.getByRole("region", { name: "Studio CI (studio-runner) settings" });
  await expect(saved.getByRole("textbox", { name: "Display name" })).toHaveValue("Studio CI");
  await expect(saved.getByRole("switch", { name: "CI", exact: true })).toBeChecked({
    checked: !wasEnabled,
  });
  await expect(saved.getByRole("textbox", { name: "CPUs", exact: true })).toHaveValue("3");

  await page.getByRole("link", { name: "CI settings for acme/demo" }).click();
  await expect(page.getByRole("tab", { name: "CI", exact: true, selected: true })).toBeVisible();
  await capture(page, "reference");
});
