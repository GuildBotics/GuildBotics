import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { homedir } from "node:os";
import { expect, type Page } from "@playwright/test";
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
          for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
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
          for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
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

async function openIntelligenceForCapture(page: Page, path: string) {
  await page.goto(path);
  const inherit = page.getByRole("switch", { name: "Use team defaults" });
  if (path.includes("section=members")) {
    await expect(inherit).toBeVisible();
    if (await inherit.isChecked()) await inherit.click();
  }
  const advanced = page.getByRole("button", { name: "Advanced settings", exact: true });
  if ((await advanced.getAttribute("aria-expanded")) !== "true") await advanced.click();
  await expect(page.getByRole("heading", { name: "LLM & Models", exact: true })).toBeVisible();
  const customize = page.getByRole("button", { name: "Customize", exact: true }).first();
  if (await customize.isVisible()) await customize.click();
  const previousCliSlot = page.getByRole("button", { name: /^default ➔/ }).first();
  if (await previousCliSlot.isVisible()) await previousCliSlot.click();
}

for (const width of [1440, 1024]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`capture AI settings and the repository reference at ${width}px in ${scheme}`, async ({
      page,
    }) => {
      const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
      test.skip(!phase || !directory, "Set the screenshot phase and output directory");
      await page.setViewportSize({ width, height: 1050 });
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await page.route("**/-/guildbotics/api/health", async (route) => {
        const response = await route.fetch();
        await route.fulfill({
          response,
          json: { ...(await response.json()), machine_name: "Example device" },
        });
      });
      const capture = async (name: string) => {
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
        if (phase === "after") {
          expect(
            await page
              .locator(".workspace")
              .evaluate((workspace) => workspace.scrollWidth <= workspace.clientWidth),
          ).toBe(true);
        }
        await page.mouse.move(0, 0);
        await page.locator(".workspace").evaluate((workspace) => workspace.scrollTo(0, 0));
        await page.screenshot({
          path: resolve(directory!, phase!, `ai-settings-${name}-${width}-${scheme}.png`),
          fullPage: true,
          animations: "disabled",
          caret: "hide",
          style:
            '.shell { height: auto; overflow: visible; } .workspace { overflow: visible; } .intelligence-settings-heading, .form-footer[data-sticky] { position: static; } [aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
          mask: [
            page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
            page.getByLabel(/Private key|秘密鍵/),
            page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
            page.getByText(/GuildBotics server is running on/i),
          ],
        });
      };
      await openIntelligenceForCapture(page, "/setup?section=intelligence&advanced=intelligence");
      await capture("team");
      const memberSettings = "/setup?section=members&person_id=local-agent&tab=intelligence";
      await openIntelligenceForCapture(page, memberSettings);
      await capture("member");
      if (phase === "after" && width === 1024) {
        const model = "example-model-" + "long-identifier-".repeat(6);
        await page.route("**/intelligences/cli-agents/last-turns", (route) =>
          route.fulfill({
            json: [
              {
                person_id: "local-agent",
                agent: "codex",
                model,
                model_specified: true,
                effort: "high",
                timestamp: "2026-11-26T12:00:00Z",
              },
            ],
          }),
        );
        await openIntelligenceForCapture(page, memberSettings);
        await expect(page.getByText(model, { exact: false })).toBeVisible();
        const links = page.locator(".option-card-with-link > a");
        const rows = await links.evaluateAll((items) => {
          const linksByRow = new Map<number, number[]>();
          for (const link of items) {
            const row = link.parentElement!.getBoundingClientRect().top;
            const bottom = link.getBoundingClientRect().bottom;
            linksByRow.set(row, [...(linksByRow.get(row) ?? []), bottom]);
          }
          return [...linksByRow.values()];
        });
        expect(rows.some((links) => links.length > 1)).toBe(true);
        for (const bottoms of rows) expect(new Set(bottoms).size).toBe(1);
        await page.getByRole("button", { name: "Add CLI slot" }).click();
        await page.getByRole("button", { name: "Add CLI slot" }).click();
        await capture("member-long");
      }
      await page.goto("/settings/repositories");
      await page.locator("main").getByRole("button", { name: "Edit", exact: true }).first().click();
      await capture("repository");
    });
  }
}

for (const width of [1440, 1024]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`capture the settings sections and their repository reference at ${width}px in ${scheme}`, async ({
      page,
    }) => {
      const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
      test.skip(!phase || !directory, "Set the screenshot phase and output directory");
      const output = resolve(directory!, phase!);
      mkdirSync(output, { recursive: true });
      await page.setViewportSize({ width, height: 1000 });
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await page.route("**/-/guildbotics/api/health", async (route) => {
        const response = await route.fetch();
        await route.fulfill({
          response,
          json: { ...(await response.json()), machine_name: "Example device" },
        });
      });
      let registry: "normal" | "empty" | "many" | "failed" = "normal";
      const locations = ["/examples/workspace", "/examples/design"];
      await page.route("**/-/guildbotics/api/device/workspaces", (route) =>
        registry === "failed"
          ? route.fulfill({
              status: 503,
              json: { code: "unavailable", message: "The registry could not be read." },
            })
          : route.fulfill({
              json:
                registry === "empty"
                  ? []
                  : registry === "many"
                    ? [
                        ...locations,
                        ...Array.from(
                          { length: 12 },
                          (_, index) => `/examples/${index}/${"long-workspace-name-".repeat(12)}`,
                        ),
                      ]
                    : locations,
            }),
      );
      await page.route("**/-/guildbotics/api/config/status", async (route) => {
        const response = await route.fetch();
        await route.fulfill({
          response,
          json: { ...(await response.json()), workspace: locations[0] },
        });
      });
      await page.route("**/-/guildbotics/api/diagnostics/scenario", (route) =>
        route.fulfill({
          json: {
            ok: false,
            checks: [
              {
                code: "config_load",
                status: "ok",
                message: "Configuration loaded",
                section: "config",
                target: "",
                person_id: "",
                context: {},
              },
              {
                code: "llm_api_key",
                status: "error",
                message: "OPENAI_API_KEY is not configured",
                section: "llm",
                target: "OPENAI_API_KEY",
                person_id: "",
                context: {},
              },
            ],
          },
        }),
      );
      await page.route("**/-/guildbotics/api/config/project", async (route) => {
        if (route.request().method() === "GET") await route.continue();
        else
          await route.fulfill({
            status: 503,
            json: { code: "unavailable", message: "The project could not be saved." },
          });
      });
      await page.route("**/-/guildbotics/api/config/providers/branvil/git_config", (route) =>
        registry === "failed"
          ? route.fulfill({
              status: 503,
              json: {
                code: "unavailable",
                message: "Git authentication settings could not be loaded.",
              },
            })
          : route.fulfill({
              json: {
                git_config:
                  '[credential "http://hub.example.test"]\n  helper = "!guildbotics git-credential"',
              },
            }),
      );

      const capture = async (name: string) => {
        await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
        if (phase === "after") {
          expect(
            await page.locator(".workspace").evaluate((el) => el.scrollWidth <= el.clientWidth),
          ).toBe(true);
        }
        await page.mouse.move(0, 0);
        await page.locator(".workspace").evaluate((el) => el.scrollTo(0, 0));
        await page.screenshot({
          path: resolve(output, `small-settings-${name}-${width}-${scheme}.png`),
          fullPage: true,
          animations: "disabled",
          caret: "hide",
          style:
            '.shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
          mask: [
            page.locator(".secret, .mantine-PasswordInput-input"),
            page.getByLabel(/Private key|秘密鍵/),
            page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
          ],
        });
      };
      await page.goto("/settings/repositories");
      await page.getByRole("button", { name: "Edit", exact: true }).first().click();
      await capture("reference");

      await page.goto("/setup?section=project");
      await expect(page.getByRole("textbox", { name: "Workspace", exact: true })).toHaveValue(
        locations[0]!,
      );
      await page.getByRole("button", { name: "Save", exact: true }).click();
      await expect(page.getByRole("alert").filter({ hasText: "Save failed" })).toBeVisible();
      await capture("workspace");

      await page.goto("/setup?section=integrations");
      await expect(page.getByRole("combobox", { name: "Chat", exact: true })).toBeVisible();
      await capture("integrations");

      await page.goto("/setup?section=verification");
      await page.getByRole("button", { name: "Validate settings" }).click();
      await expect(page.getByText("LLM API key is missing", { exact: true })).toBeVisible();
      await capture("verification");
      if (phase === "after" && width === 1024) {
        const session = await page.context().newCDPSession(page);
        for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
          await session.send("Emulation.setEmulatedVisionDeficiency", { type });
          await capture(`verification-${type}`);
        }
        await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
        await session.detach();
      }

      await page.goto("/setup?section=device");
      await expect(page.getByText(locations[1]!, { exact: true })).toBeVisible();
      await expect(page.getByRole("button", { name: "Copy", exact: true })).toBeVisible();
      if (phase === "after") {
        const path = page.getByText(locations[0]!, { exact: true });
        expect(await path.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
      }
      await capture("device");
      if (phase === "after" && width === 1024) {
        for (const state of ["empty", "many", "failed"] as const) {
          registry = state;
          await page.reload();
          const label =
            state === "empty"
              ? "No workspaces are registered on this device."
              : state === "many"
                ? locations[1]!
                : "The registry could not be read.";
          await expect(page.getByText(label, { exact: true })).toBeVisible();
          if (state === "many") {
            const registry = page.getByRole("list", { name: "Registered workspaces" });
            const row = registry.getByRole("listitem").last();
            const action = row.getByRole("button", { name: /^Remove registration for / });
            const listBounds = (await registry.boundingBox())!;
            const actionBounds = (await action.boundingBox())!;
            expect(actionBounds.x + actionBounds.width).toBeLessThanOrEqual(
              listBounds.x + listBounds.width,
            );
          }
          await capture(`device-${state}`);
        }
      }
    });
  }
}
