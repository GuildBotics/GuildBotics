import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { homedir } from "node:os";
import { expect } from "@playwright/test";
import { test } from "./stack-context";
import { makeTraceRecord } from "../src/test/factories";

// Opt-in review evidence, using the same real, isolated backend as the journeys.
const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
const setupSections = [
  "project",
  "intelligence",
  "environment",
  "members",
  "verification",
  "device",
];
const screens = {
  service: "/service",
  members: "/members",
  commands: "/commands",
  diagnostics: "/diagnostics?tab=executions",
  memory: "/diagnostics?tab=memory",
  "member-editor": "/setup?section=members&person_id=local-agent",
  "member-patrol": "/setup?section=members&person_id=local-agent&tab=patrol",
  setup: "/setup",
  "settings-ci": "/settings/repositories/ci",
  "settings-repositories": "/settings/repositories",
  "settings-notifications": "/settings/repositories/notifications",
  ...Object.fromEntries(
    setupSections.map((section) => [`settings-${section}`, `/setup?section=${section}`]),
  ),
};

for (const width of [1440, 1024]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`capture the desktop presentation for review at ${width}px in ${scheme}`, async ({
      page,
    }) => {
      test.skip(!phase, "Set GUILDBOTICS_SCREENSHOT_PHASE to capture review evidence");
      const directory = resolve(
        process.env.GUILDBOTICS_SCREENSHOT_DIR ??
          resolve(homedir(), "Documents/GuildBotics/screenshots/desktop"),
        phase!,
      );
      mkdirSync(directory, { recursive: true });
      await page.setViewportSize({ width, height: 1000 });
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      // Keep names of machines from the host out of the captures.
      await page.route("**/-/guildbotics/api/health", async (route) => {
        const response = await route.fetch();
        await route.fulfill({
          response,
          json: { ...(await response.json()), machine_name: "Example device" },
        });
      });
      await page.route("**/api/v1/admin/webhook", (route) =>
        route.fulfill({ json: { set: true, host: "hooks.example.test", problem: null } }),
      );
      await page.route("**/-/guildbotics/api/scheduler/status", async (route) => {
        const response = await route.fetch();
        const status = await response.json();
        await route.fulfill({
          response,
          json: {
            ...status,
            scheduler: {
              ...status.scheduler,
              running: true,
              state: "running",
              scheduled_source_enabled: true,
            },
            events: { ...status.events, running: true, state: "stopping" },
          },
        });
      });
      const run = {
        trace_id: "sample-run",
        source: "manual",
        person_id: "local-agent",
        command: "example",
        workflow: "",
        title: "Example command",
        started_at: "2026-11-26T12:00:00Z",
        updated_at: "2026-11-26T12:00:05Z",
        status: "running",
        event_count: 0,
        log_count: 0,
        error_count: 0,
        span_count: 0,
        attributes: {},
      };
      await page.route(/\/api\/diagnostics\/traces(?:\?|$)/, (route) =>
        route.fulfill({ json: { traces: [run] } }),
      );
      await page.route("**/api/diagnostics/traces/sample-run", (route) =>
        route.fulfill({ json: { summary: run, records: [], transcript_available: true } }),
      );
      await page.route(/\/api\/diagnostics\/global\?/, (route) =>
        route.fulfill({
          json: {
            summary: null,
            records: ["scheduler", "event_listener"].map((type) =>
              makeTraceRecord({
                type,
                trace_id: null,
                source: "system",
                presentation: {
                  label_key: `diagnostics.executions.eventTypes.${type}`,
                  label_fallback: type,
                  message_key: "",
                  message: "The service has started.",
                  message_params: {},
                  tone: "success",
                  effort: "",
                },
              }),
            ),
          },
        }),
      );
      for (const [screen, route] of Object.entries(screens)) {
        await page.goto(route);
        const main = page.locator("main");
        await expect(main).toBeVisible();
        await page.waitForLoadState("networkidle");
        if (phase === "after" && screen === "service") {
          const running = page.locator("main .activity-dot:not([data-transition])").first();
          const stopping = page.locator("main .activity-dot[data-transition]").first();
          await expect(running).toHaveCSS("animation-name", "none");
          await expect(stopping).toHaveCSS("animation-name", "none");
          await expect(stopping.locator("..")).toHaveText("Stopping");
          await page.emulateMedia({ reducedMotion: "no-preference" });
          await expect(running).toHaveCSS("animation-name", "none");
          await expect(stopping).toHaveCSS("animation-name", "activity-pulse");
          await page.emulateMedia({ reducedMotion: "reduce" });
          const session = await page.context().newCDPSession(page);
          for (const type of ["protanopia", "deuteranopia", "achromatopsia"] as const) {
            await session.send("Emulation.setEmulatedVisionDeficiency", { type });
            await expect(stopping.locator("..")).toBeVisible();
            await expect(running).toBeVisible();
          }
          await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
          await session.detach();
        }
        if (screen === "commands") {
          await expect(page.locator(".cm-content")).toBeVisible();
          await expect(page.getByText("Cannot run this command", { exact: true })).toBeVisible();
        }
        if (screen === "settings-repositories") {
          await main.getByRole("button", { name: "Edit", exact: true }).first().click();
        }
        if (screen === "settings-notifications") {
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
              page.getByRole("textbox", { name: "Workspace", exact: true }),
              page.locator(
                ".secret, .mantine-PasswordInput-input, input[value^='/'], .mantine-InputWrapper-description",
              ),
              page.getByLabel(/Private key|秘密鍵/),
              page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
            ],
          });
        await capture(screen);
        if (phase === "after" && width === 1024 && screen === "settings-notifications") {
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
