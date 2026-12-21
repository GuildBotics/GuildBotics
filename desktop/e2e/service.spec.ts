import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { expect, type Locator, type Page, type Route } from "@playwright/test";

import { readStackContext, test } from "./stack-context";

// Journey ③: Service Runtime against the REAL backend.
//
// The "configured" harness (`e2e/start-stack.mjs` with GUILDBOTICS_E2E_SEED=1)
// pre-seeds the temp workspace with a project + one active member, embedded
// Branvil for tickets/code and local chat, so the app boots already-configured.
//
// This journey starts only the event-trigger source (chat handling), observes
// the UI reach a running state driven by the REAL backend status/websocket
// events, then stops and observes stopped. It proves that the three source
// toggles, saved on the backend, select the runtime units it starts.

const RUN_BUTTON = "Run";
const STOP_BUTTON = "Stop";

function panel(page: Page, title: string): Locator {
  return page.getByRole("region", { name: title, exact: true });
}

// Mantine renders the switch as a visually-hidden <input> with a visible track
// rendered from the input's <label>, so the input itself is not click-actionable
// in a real browser. Clicking the visible track toggles it the way a user would.
// The choice is saved on the backend and outlives the test, so the switch is
// set to what the test needs rather than flipped.
async function setTarget(panelLocator: Locator, included: boolean): Promise<void> {
  const target = panelLocator.getByRole("switch", { name: "Include in service run" });
  // The switches show the saved settings once they have loaded.
  await expect(panelLocator.page().getByRole("textbox", { name: /interval/i })).not.toHaveValue("");
  if ((await target.isChecked()) !== included) {
    await expect(target).toBeEnabled();
    await panelLocator.locator(".mantine-Switch-track").click();
  }
  await expect(target).toBeChecked({ checked: included });
}

async function ensureStopped(page: Page): Promise<void> {
  const stop = page.getByRole("button", { name: STOP_BUTTON });
  if (await stop.isVisible().catch(() => false)) {
    await stop.click();
    await expect(page.getByRole("button", { name: RUN_BUTTON })).toBeVisible({ timeout: 30_000 });
  }
}

test.beforeEach(async ({ page }) => {
  // Each test starts from a stopped runtime, regardless of order. The service
  // screen only renders the Stop button while running, so this no-ops when the
  // runtime is already stopped.
  await page.goto("/service");
  await expect(page.getByRole("heading", { name: "Automation", exact: true })).toBeVisible();
  await ensureStopped(page);
});

test("seeded workspace boots configured and lands on the service screen", () => {
  const ctx = readStackContext("configured");
  expect(ctx.seeded).toBe(true);
  expect(ctx.memberId).toBe("local-agent");
});

test("keeps warning bands at their content height on a long page and preserves the fill page", async ({
  page,
}) => {
  // Supply exceptional notices without stopping or corrupting the real stack.
  // The service page and its content still come from the seeded backend.
  const workspaceProblem = "Raw workspace registry error";
  const inputProblem = "Raw upload directory error";
  await page.route("**/api/config/status", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: {
        ...(await response.json()),
        workspace_problem: workspaceProblem,
        input_store_problem: inputProblem,
      },
    });
  });
  await page.route("**/api/hub-status", (route) =>
    route.fulfill({
      json: {
        current: null,
        target: null,
        operation: {
          kind: "update",
          phase: "draining",
          since: "2026-11-17T00:00:00Z",
          waiting: { runs: 3, ci_jobs: 2 },
        },
      },
    }),
  );
  // Keep host health alerts from changing the available height mid-measurement.
  await page.route("**/api/system-alerts", (route) => route.fulfill({ json: { alerts: [] } }));
  await page.setViewportSize({ width: 1000, height: 650 });
  await page.reload();
  const workspace = page.locator(".workspace");
  const bands = workspace.locator(":scope > .mantine-Alert-root");
  await expect(bands).toHaveCount(3);
  await expect(
    bands.getByText("Could not read the workspace registry.", { exact: true }),
  ).toBeVisible();
  await expect(bands.getByText("Command uploads are unavailable.", { exact: true })).toBeVisible();
  await expect(workspace).not.toContainText(workspaceProblem);
  await expect(workspace).not.toContainText(inputProblem);
  await expect(bands.getByText("The Hub is updating automatically.")).toBeVisible();
  expect(await workspace.evaluate((el) => el.scrollHeight > el.clientHeight)).toBe(true);
  for (const band of await bands.all()) {
    await expect
      .poll(() => band.evaluate((el) => el.scrollHeight - el.clientHeight))
      .toBeLessThanOrEqual(1);
  }

  await page.setViewportSize({ width: 1000, height: 1100 });
  await page.goto("/commands");
  const fill = workspace.locator(":scope > .workspace-fill");
  await expect(fill).toBeVisible();
  await expect(page.locator(".cm-content")).toBeVisible();
  await expect(bands).toHaveCount(3);
  // With notices above it, the editor must take exactly the remaining space.
  const remainingSpace = () =>
    fill.evaluate((el) => {
      const parent = el.parentElement!;
      const style = getComputedStyle(parent);
      return (
        parent.getBoundingClientRect().bottom -
        Number.parseFloat(style.paddingBottom) -
        el.getBoundingClientRect().bottom
      );
    });
  await expect.poll(remainingSpace).toBeCloseTo(0, 0);
  const tall = await fill.evaluate((el) => el.getBoundingClientRect().height);
  await page.setViewportSize({ width: 1000, height: 1050 });
  await expect.poll(remainingSpace).toBeCloseTo(0, 0);
  await expect
    .poll(() => fill.evaluate((el) => el.getBoundingClientRect().height))
    .toBeCloseTo(tall - 50, 0);
});

test("keeps paired service cards and their settings actions aligned", async ({ page }) => {
  const patrol = panel(page, "Patrol commands");
  const scheduled = panel(page, "Scheduled commands");
  const events = panel(page, "Event triggers");
  const workers = panel(page, "Member workers");
  const editSettings = "Edit member settings";
  const bottom = (locator: Locator) => locator.evaluate((el) => el.getBoundingClientRect().bottom);

  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 1000 });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      for (const [left, right] of [
        [patrol, scheduled],
        [events, workers],
      ] as const) {
        const leftBox = (await left.boundingBox())!;
        const rightBox = (await right.boundingBox())!;
        expect(leftBox.x + leftBox.width).toBeLessThan(rightBox.x);
        expect(leftBox.y).toBeCloseTo(rightBox.y);
        expect(leftBox.height).toBeCloseTo(rightBox.height);
      }
      expect(await bottom(patrol.getByRole("link", { name: editSettings }))).toBeCloseTo(
        await bottom(scheduled.getByRole("link", { name: editSettings })),
      );
      expect(
        await page.locator(".workspace").evaluate((el) => el.scrollWidth - el.clientWidth),
      ).toBeLessThanOrEqual(1);
    }
  }
});

test("starts the events target, reaches running via real events, then stops", async ({ page }) => {
  await page.goto("/service");
  await expect(page.getByRole("heading", { name: "Automation", exact: true })).toBeVisible();

  const patrolPanel = panel(page, "Patrol commands");
  const eventsPanel = panel(page, "Event triggers");
  const scheduledPanel = panel(page, "Scheduled commands");

  // Leave the event triggers alone in the run: the last source left on cannot
  // be switched off, so it is switched on first.
  await setTarget(eventsPanel, true);
  await setTarget(patrolPanel, false);
  await setTarget(scheduledPanel, false);

  const start = page.getByRole("button", { name: RUN_BUTTON });
  await expect(start).toBeEnabled();
  const starting = page.waitForResponse(
    (r) => r.url().endsWith("/scheduler/start") && r.request().method() === "POST",
  );
  await start.click();
  const response = await starting;
  expect(response.status(), await response.text()).toBe(200);

  // The REAL backend reports the events unit running; the UI swaps Start for Stop
  // and the events card shows current activity alongside the saved setting.
  const stop = page.getByRole("button", { name: STOP_BUTTON });
  await expect(stop).toBeVisible({ timeout: 30_000 });
  await expect(eventsPanel.getByText("Running", { exact: true })).toBeVisible({
    timeout: 30_000,
  });
  // The disabled patrol target never reaches a running state.
  const reset = eventsPanel.getByRole("button", { name: "Discard unprocessed messages" });
  await expect(reset).toBeDisabled();
  await expect(eventsPanel.getByText("Available only while the service is stopped.")).toBeVisible();
  await expect(patrolPanel.getByText("Running", { exact: true })).toHaveCount(0);

  const workerPanel = panel(page, "Member workers");
  await expect(
    workerPanel.getByRole("textbox", { name: "In-progress ticket limit per member" }),
  ).toHaveValue("2");
  await expect(workerPanel.getByText("Local Agent", { exact: true })).toHaveCount(0);
  await expect(workerPanel.getByText("0 / 2 in progress", { exact: true })).toHaveCount(0);
  await expect(workerPanel.getByText("Starts allowed", { exact: true })).toHaveCount(0);

  const serviceUrl = page.url();
  await page.getByRole("link", { name: "Members" }).click();
  const memberStatusUrl = page.url();
  const member = page.getByRole("row").filter({
    has: page.getByRole("rowheader", { name: "Local Agent" }),
  });
  await expect(member.getByText("0 / 2 in progress", { exact: true })).toBeVisible();
  await expect(member.getByText("Starts allowed", { exact: true })).toBeVisible();

  const screenshotDir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (screenshotDir) {
    await captureScreens(page, screenshotDir, serviceUrl, memberStatusUrl);
  }
  await page.goto(serviceUrl);
  await expect(stop).toBeVisible();

  // Stop and observe the runtime return to a stopped state driven by the backend.
  await stop.click();
  await expect(start).toBeVisible({ timeout: 30_000 });
  await expect(eventsPanel.getByText("Running", { exact: true })).toHaveCount(0);
  await expect(reset).toBeEnabled();
});

async function captureScreens(
  page: Page,
  directory: string,
  serviceUrl: string,
  membersUrl: string,
) {
  mkdirSync(directory, { recursive: true });
  const tool = "demo-tool";
  const reading = (route: Route) =>
    route.fulfill({
      json: {
        agent: tool,
        usage: {
          agent: tool,
          checked_at: "2026-11-01T13:00:00Z",
          limit_reached: false,
          windows: [
            {
              window: "primary",
              label: "",
              window_minutes: 300,
              used_percent: 42,
              resets_at: "2026-11-01T17:00:00Z",
            },
            {
              window: "weekly",
              label: "",
              window_minutes: 10080,
              used_percent: 85,
              resets_at: "2026-11-02T08:00:00Z",
            },
          ],
        },
        check: { status: "failed", checked_at: "2026-11-01T14:00:00Z", trace_id: "fixture" },
        refreshing: false,
      },
    });
  const config = (route: Route) =>
    route.fulfill({
      json: {
        cli_agent_mapping: { default: `cli_agents/${tool}/default.yml` },
      },
    });
  const environment = (route: Route) =>
    route.fulfill({
      json: { tools: [{ name: tool, label: "Demo CLI", usage_supported: true }] },
    });
  const meterRoutes = [
    [`**/intelligences/cli-agents/${tool}/usage`, reading],
    ["**/config/intelligences?person_id=local-agent", config],
    ["**/intelligences/agent-environment", environment],
  ] as const;
  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 1440 });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      for (const [screen, route, heading] of [
        ["service", serviceUrl, "Automation"],
        ["members", membersUrl, "Members"],
        ["settings-reference", "/setup?section=members&tab=patrol", "Members"],
        ["pulls-reference", "/workspaces/acme/pulls", "Repositories"],
      ]) {
        if (screen === "members") {
          for (const [url, response] of meterRoutes) await page.route(url, response);
        }
        await page.goto(route);
        await expect(
          page.getByRole("heading", { name: heading, exact: true, level: 2 }),
        ).toBeVisible();
        if (screen === "service") {
          await expect(
            panel(page, "Member workers").getByRole("textbox", {
              name: "In-progress ticket limit per member",
            }),
          ).toHaveValue("2");
        }
        if (screen === "members") {
          const count = page.getByText("0 / 2 in progress", { exact: true });
          const startStatus = page.getByText("Starts allowed", { exact: true });
          for (const text of [count, startStatus]) {
            await expect(text).toBeVisible();
            expect(
              await text.evaluate((el) => el.scrollWidth - el.clientWidth),
            ).toBeLessThanOrEqual(1);
          }
          await expect(page.getByRole("meter")).toHaveCount(1);
          await expect(page.getByRole("meter", { name: /85%/ })).toBeVisible();
          // The row itself does nothing when pressed, so it keeps its background on hover.
          const memberRow = page.locator(".member-status-row").first();
          await memberRow.hover();
          await expect(memberRow).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
        }
        await expect
          .poll(() => page.locator(".workspace").evaluate((el) => el.scrollWidth - el.clientWidth))
          .toBeLessThanOrEqual(1);
        await page.screenshot({
          path: resolve(directory, `${screen}-${width}-${colorScheme}.png`),
          fullPage: true,
          animations: "disabled",
          caret: "hide",
          style:
            '[aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
          mask: [
            page.locator(
              '.secret, .mantine-PasswordInput-input, [aria-label*="the machine the GuildBotics server runs on"]',
            ),
            page.getByRole("textbox", { name: "Workspace", exact: true }),
            page.getByLabel("Private key (PEM)", { exact: true }),
            page.getByText(/Enter a path on .*the machine the GuildBotics server runs on/),
          ],
        });
        if (screen === "members") {
          for (const [url, response] of meterRoutes) await page.unroute(url, response);
        }
      }
    }
  }
}

for (const language of ["ja", "en"]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`workspace settings with a long location in ${language} and ${scheme}`, async ({
      page,
    }) => {
      const dir = process.env.GUILDBOTICS_SCREENSHOT_DIR;
      test.skip(!dir, "Set the screenshot output directory");
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await page.route("**/api/v1/admin/language", (route) =>
        route.fulfill({ json: { language } }),
      );
      await page.route("**/-/guildbotics/api/workspace/storage", (route) =>
        route.fulfill({
          status: 409,
          json: {
            code: "unsafe_host_path",
            message:
              language === "ja" ? "移動先は既に使用中です。" : "The destination is already in use.",
          },
        }),
      );
      await page.goto("/setup?section=project");
      const advanced = page.getByText(language === "ja" ? "詳細設定" : "Advanced settings", {
        exact: true,
      });
      await advanced.click();
      await page
        .getByRole("button", { name: language === "ja" ? "変更" : "Change", exact: true })
        .click();
      const target = page.getByLabel(language === "ja" ? "データの移動先" : "Data destination");
      await target.fill("/example/" + "long-folder-".repeat(20));
      const change = language === "ja" ? "移動" : "Move";
      for (const width of [1024, 1440]) {
        await page.setViewportSize({ width, height: 1000 });
        await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
        const capture = async (state: string) => {
          expect(
            await page.locator(".workspace").evaluate((el) => el.scrollWidth <= el.clientWidth),
          ).toBe(true);
          await page.screenshot({
            path: resolve(dir!, `${language}-${scheme}-${width}-${state}.png`),
            animations: "disabled",
            mask: [page.locator(".secret,.mantine-PasswordInput-input")],
          });
        };
        await capture("settings");
        await page.getByRole("button", { name: change, exact: true }).click();
        const dialog = page.getByRole("dialog");
        await dialog.getByRole("button", { name: change, exact: true }).click();
        await expect(dialog.getByRole("alert")).toBeVisible();
        expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
        await capture("error");
        await page.keyboard.press("Escape");
        await expect(dialog).toHaveCount(0);
      }
    });
  }
}
