import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { homedir } from "node:os";
import { expect } from "@playwright/test";
import { test } from "./stack-context";

// Opt-in review evidence, using the same real, isolated backend as the journeys.
const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
for (const width of [1440, 1024]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`capture the desktop at ${width}px (${scheme})`, async ({ page }) => {
      test.skip(!phase, "Set GUILDBOTICS_SCREENSHOT_PHASE to capture review evidence");
      const directory = resolve(
        process.env.GUILDBOTICS_SCREENSHOT_DIR ??
          resolve(homedir(), "Documents/GuildBotics/screenshots/desktop"),
        phase!,
      );
      mkdirSync(directory, { recursive: true });
      await page.route("**/-/guildbotics/api/health", async (route) => {
        const response = await route.fetch();
        await route.fulfill({
          response,
          json: { ...(await response.json()), machine_name: "Example workstation" },
        });
      });
      await page.route("**/api/v1/admin/webhook", (route) =>
        route.fulfill({ json: { set: true, host: "hooks.example.test", problem: null } }),
      );
      const routes = {
        service: "/service",
        commands: "/commands",
        diagnostics: "/diagnostics?tab=memory",
        members: "/setup?section=members&person_id=local-agent",
        "member-patrol": "/setup?section=members&person_id=local-agent&tab=patrol",
        intelligence: "/setup?section=intelligence",
        device: "/setup?section=device",
        environment: "/setup?section=environment",
        repositories: "/workspaces/acme/settings/repositories",
        notifications: "/workspaces/acme/settings/repositories/notifications",
      };
      await page.setViewportSize({ width, height: 1000 });
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      for (const [screen, route] of Object.entries(routes)) {
        await page.goto(route);
        const main = page.locator("main");
        await expect(main).toBeVisible();
        await page.waitForLoadState("networkidle");
        if (screen === "commands") {
          await expect(page.locator(".cm-content")).toBeVisible();
          await expect(page.getByText("Cannot run this command", { exact: true })).toBeVisible();
        }
        if (screen === "repositories") {
          await page.getByRole("button", { name: "Edit", exact: true }).first().click();
        }
        if (screen === "notifications") {
          await expect(main.getByRole("heading", { name: "Notifications" })).toBeVisible();
          await expect(main.getByRole("button", { name: "Remove", exact: true })).toBeVisible();
        }
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
        const capture = (name: string) =>
          page.screenshot({
            path: `${directory}/${name}-${width}-${scheme}.png`,
            fullPage: true,
            animations: "disabled",
            caret: "hide",
            style:
              '.shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
            mask: [
              page.locator(".secret, .mantine-PasswordInput-input"),
              page.getByRole("textbox", { name: "Workspace", exact: true }),
              page.getByLabel("Private key (PEM)", { exact: true }),
              page.getByText(/(?:\/tmp\/|\/home\/|\/Volumes\/|\/root\/)/),
              page.getByRole("textbox").filter({ visible: true }).and(page.locator('[value^="/"]')),
            ],
          });
        await capture(screen);
        if (phase === "after" && width === 1024 && screen === "notifications") {
          const session = await page.context().newCDPSession(page);
          for (const type of ["protanopia", "deuteranopia", "achromatopsia"] as const) {
            await session.send("Emulation.setEmulatedVisionDeficiency", { type });
            await capture(type);
          }
          await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
          await session.detach();
        }
      }
    });
  }
}
