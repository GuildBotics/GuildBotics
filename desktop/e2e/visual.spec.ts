import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { homedir } from "node:os";
import { expect, type Page } from "@playwright/test";
import { test } from "./stack-context";
import { makeTraceRecord } from "../src/test/factories";

// Opt-in review evidence, using the same real, isolated backend as the journeys.
const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
const selectedScreens = process.env.GUILDBOTICS_SCREENSHOT_SCREENS?.split(",");
const setupSections = ["project", "intelligence", "environment", "members", "verification"];
const screens = {
  service: "/service",
  members: "/members",
  pulls: "/workspaces/acme/pulls",
  "members-empty": "/members?capture=empty",
  "members-one": "/members?capture=one",
  "members-error": "/members?capture=error",
  commands: "/commands",
  diagnostics: "/diagnostics?tab=executions",
  memory: "/diagnostics?tab=memory",
  "member-editor": "/setup?section=members&person_id=local-agent",
  "member-patrol": "/setup?section=members&person_id=local-agent&tab=patrol",
  "member-review": "/setup?section=members&person_id=local-agent&tab=review",
  setup: "/setup",
  "settings-machines": "/settings/repositories/machines",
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
      await page.route("**/-/guildbotics/api/team", async (route) => {
        const response = await route.fetch();
        const team = await response.json();
        const url = new URL(page.url());
        if (url.pathname.endsWith("/members") && !url.searchParams.has("capture")) {
          const local = team.members.find(
            (m: { person_id: string }) => m.person_id === "local-agent",
          );
          team.members.push(
            ...["Rui", "Mika", "Sana"].map((name) => ({
              ...local,
              name,
              person_id: name.toLowerCase(),
            })),
          );
        }
        if (url.searchParams.get("section") !== "members") {
          await route.fulfill({ response, json: team });
          return;
        }
        if (new URL(page.url()).searchParams.get("capture") === "empty") {
          await route.fulfill({ response, json: { ...team, default_person_id: "", members: [] } });
          return;
        }
        const local = team.members[0];
        await route.fulfill({
          response,
          json: {
            ...team,
            default_person_id: "local-agent",
            members: [
              local,
              { ...local, person_id: "mika", name: "Mika", is_active: false },
              {
                ...local,
                person_id: "nia",
                name: "Nia Example",
                person_type: "human",
                is_active: false,
              },
              { ...local, person_id: "rui", name: "Rui Example", is_active: true },
              {
                ...local,
                person_id: "sana",
                name: "Sana Example with a Long Display Name",
                is_active: true,
              },
            ],
          },
        });
      });
      await page.route("**/-/guildbotics/api/intelligences/agent-environment", async (route) => {
        const response = await route.fetch();
        const environment = await response.json();
        if (new URL(page.url()).searchParams.get("section") === "members") {
          environment.members = [
            {
              person_id: "local-agent",
              slots: [
                {
                  slot: "default",
                  problems: [{ reason: "The configured directory is unavailable." }],
                },
              ],
            },
          ];
        }
        await route.fulfill({ response, json: environment });
      });
      await page.route(/\/api\/v1\/members(?:\?|$)/, async (route) => {
        const response = await route.fetch();
        const body = await response.json();
        if (new URL(page.url()).searchParams.get("section") === "members" && body.items) {
          const local = {
            name: "local-agent",
            display_name: "Local Agent",
            kind: "agent",
            reviewers: [],
            accounts: [
              {
                provider: "github",
                login: "example-agent",
                kind: "token",
                set_at: "2026-11-26T12:00:00Z",
              },
            ],
          };
          body.items = [
            ...body.items.filter((member: { name: string }) => member.name !== local.name),
            local,
          ];
        }
        await route.fulfill({ response, json: body });
      });
      await page.route(/\/api\/v1\/members\/local-agent\/tokens(?:\?|$)/, (route) =>
        route.fulfill({
          json: {
            items: [
              {
                id: "sample-token",
                label: "Integration",
                created_at: "2026-11-26T12:00:00Z",
                last_used_at: null,
              },
            ],
            next_cursor: null,
          },
        }),
      );
      await page.route("**/-/guildbotics/api/config/members/local-agent", async (route) => {
        if (route.request().method() === "PUT") {
          await route.fulfill({
            status: 400,
            json: { code: "invalid_member", message: "Check the member settings.", context: {} },
          });
          return;
        }
        const response = await route.fetch();
        const member = await response.json();
        await route.fulfill({
          response,
          json: {
            ...member,
            character: {
              archetype: "Planner",
              traits: ["Organized"],
              interests: ["Project planning"],
              conversation_preferences: {
                join_when: ["When a plan needs review"],
                avoid_when: ["When the team has already decided"],
                contribution_style: ["Clarify next actions"],
              },
            },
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
      await page.route("**/service/member-ticket-load", (route) =>
        route.fulfill({
          json: Object.fromEntries(
            ["local-agent", "rui", "mika", "sana"].map((id, i) => [
              id,
              { count: i === 1 ? 1 : 0, limit: 3, deferred: false },
            ]),
          ),
        }),
      );
      await page.route("**/board/cards?*", (route) =>
        route.fulfill({
          json: {
            items: new URL(page.url()).searchParams.has("capture")
              ? []
              : [
                  {
                    key: "42",
                    title: "Check the release plan",
                    url: "/workspaces/acme/repos/demo/tickets/42",
                    repository: "acme/demo",
                    lane: "in_progress",
                    state: "open",
                    assignee: { name: "rui" },
                    pull_requests: [],
                    labels: [],
                    children: [],
                    blocked_by: [],
                    blocks: [],
                  },
                ],
            next_cursor: null,
          },
        }),
      );
      await page.route("**/-/guildbotics/api/members/status", async (route) => {
        const fixture = new URL(page.url()).searchParams.get("capture");
        if (fixture === "empty") {
          await route.fulfill({ json: { active_works: [], member_routines: [], rate_limits: {} } });
          return;
        }
        if (fixture === "error") {
          await route.fulfill({
            status: 503,
            json: {
              code: "execution_deferred",
              message: "Member status is temporarily unavailable.",
            },
          });
          return;
        }
        const active = (id: string, command: string, minutes: number) => ({
          id,
          command,
          stoppable: true,
          person_id: "local-agent",
          source: "routine",
          started_at: new Date(Date.now() - minutes * 60_000).toISOString(),
        });
        await route.fulfill({
          json: {
            active_works: [
              active("sample-run", "Implement retention policy", 4),
              ...(fixture === "one"
                ? []
                : [
                    {
                      ...active("sample-review", "Review the proposed status display", 2),
                      waiting_for_capacity: true,
                    },
                    active("sample-stopping", "Check the release notes", 3),
                    active("sample-feedback", "Respond to feedback about concurrent runs", 1),
                  ]),
            ],
            paused_works:
              fixture === "one"
                ? []
                : [
                    { ...active("sample-stopping", "Check the release notes", 3), paused: true },
                    { ...active("sample-paused", "Update the test plan", 5), paused: true },
                  ],
            thread_waits: fixture
              ? []
              : [
                  {
                    person_id: "rui",
                    channel: "general",
                    thread: "T12",
                    owner: "Local Agent",
                    paused: false,
                  },
                  {
                    person_id: "mika",
                    channel: "design",
                    thread: "T34",
                    owner: "Local Agent",
                    paused: true,
                  },
                ],
            member_routines: [{ person_id: "sana", last_routine_at: new Date().toISOString() }],
            rate_limits: {},
          },
        });
      });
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
        if (selectedScreens && !selectedScreens.includes(screen)) continue;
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
        if (screen === "members-error") {
          await expect(main.getByRole("table").getByRole("alert")).toBeVisible();
        }
        if (phase === "after" && screen === "members") {
          const currentWork = main.getByRole("table", { name: "Members" });
          await expect(currentWork.getByText("Stopping", { exact: true })).toBeInViewport();
          await expect(currentWork.getByText("Waiting for capacity")).toBeInViewport({ ratio: 1 });
          for (const name of [
            "Respond to feedback about concurrent runs",
            "Implement retention policy",
          ]) {
            await expect(currentWork.getByRole("link", { name })).toBeInViewport({ ratio: 1 });
          }
          const session = await page.context().newCDPSession(page);
          for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
            await session.send("Emulation.setEmulatedVisionDeficiency", { type });
            await expect(currentWork.getByText("Waiting for capacity")).toBeInViewport({
              ratio: 1,
            });
          }
          await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
          await session.detach();
          for (const action of ["finish", "resume"]) {
            const badge = currentWork.getByText(`Waiting for Local Agent to ${action}`);
            await badge.scrollIntoViewIfNeeded();
            await expect(badge).toBeInViewport({ ratio: 1 });
            expect(
              await badge.evaluate((el) => {
                const rect = el.getBoundingClientRect();
                return (
                  rect.top >= 0 &&
                  rect.bottom <= window.innerHeight &&
                  el.scrollWidth <= el.clientWidth &&
                  el.scrollHeight <= el.clientHeight
                );
              }),
            ).toBe(true);
          }
        }
        if (screen.startsWith("member-")) {
          await expect(main.getByRole("tab", { name: "Basic" })).toBeVisible();
        }
        if (screen === "commands") {
          await expect(page.locator(".cm-content")).toBeVisible();
          await expect(page.getByText("Cannot run this command", { exact: true })).toBeVisible();
        }
        if (screen === "settings-repositories") {
          await main.getByRole("button", { name: "Edit acme/demo", exact: true }).click();
        }
        if (screen === "settings-notifications") {
          await expect(
            main.getByRole("heading", { name: "Notifications", level: 3 }),
          ).toBeVisible();
          await expect(main.getByRole("button", { name: "Remove", exact: true })).toBeVisible();
        }
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
        const capture = (name: string) =>
          page.screenshot({
            path: `${directory}/${name}-${width}-${scheme}.png`,
            fullPage: name !== "member-discard",
            animations: "disabled",
            caret: "hide",
            style:
              '.shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
            maskColor: "#6e7681",
            mask: [
              page.getByRole("textbox", { name: "Workspace", exact: true }),
              page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
              page.getByLabel(/Private key|秘密鍵/),
              page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
            ],
          });
        if (phase === "after" && screen === "settings-members") {
          await main.locator(".member-setting-row").first().hover();
        }
        await capture(screen);
        if (phase === "after" && screen === "settings-members") {
          const row = main.locator(".member-setting-row").first();
          await row.click();
          await main.getByLabel("Display name", { exact: true }).fill("Updated Agent");
          await row.click();
          await expect(page.getByRole("dialog", { name: "Discard changes" })).toBeVisible();
          await capture("member-discard");
          await page.goto(`${route}&capture=empty`);
          await page.waitForLoadState("networkidle");
          await expect(main.getByText("No members in this workspace.")).toBeVisible();
          await capture("settings-members-empty");
        }
        if (phase === "after" && screen === "member-editor") {
          await main.getByRole("button", { name: "Save changes", exact: true }).click();
          await expect(main.getByText("Failed to update member")).toBeVisible();
          await expect(main.getByText("Check the member settings.")).toBeVisible();
          await capture("member-save-failure");
        }
        if (
          phase === "after" &&
          width === 1024 &&
          (screen === "settings-notifications" || screen === "member-editor")
        ) {
          const session = await page.context().newCDPSession(page);
          for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
            await session.send("Emulation.setEmulatedVisionDeficiency", { type });
            await capture(screen === "member-editor" ? `member-${type}` : type);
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
      test.skip(
        Boolean(selectedScreens),
        "Capture the selected screens in the desktop presentation suite",
      );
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
            '.shell { height: auto; overflow: visible; } .workspace { overflow: visible; } .intelligence-settings-heading, .member-editor .setting-editor-header { position: static; } [aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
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
      await page
        .locator("main")
        .getByRole("button", { name: "Edit acme/demo", exact: true })
        .click();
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
      await page.route("**/-/guildbotics/api/device/workspaces/details", (route) =>
        route.fulfill({
          json: {
            "/examples/workspace": { name: "acme", available: true, protected: "active" },
            "/examples/design": { name: "design", available: true, protected: "" },
          },
        }),
      );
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
            page.locator(".machine-setting-name, .machine-setting-list .setting-editor-header"),
            page.locator(".secret, .mantine-PasswordInput-input"),
            page.getByLabel(/Private key|秘密鍵/),
            page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
          ],
        });
      };
      await page.goto("/settings/repositories");
      await page.getByRole("button", { name: "Edit acme/demo", exact: true }).click();
      await capture("reference");

      await page.goto("/setup?section=project");
      await expect(page.getByLabel("Project description")).toBeVisible();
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

      await page.goto("/settings/repositories/machines");
      const manage = async () => {
        await page
          .locator(".machine-setting-row")
          .filter({ hasText: "Hub" })
          .first()
          .getByRole("button")
          .click();
        await page.getByText("Advanced settings", { exact: true }).click();
      };
      await manage();
      await expect(page.getByText(locations[1]!, { exact: true })).toBeVisible();
      if (phase === "after" && width === 1024) {
        for (const state of ["empty", "many", "failed"] as const) {
          registry = state;
          await page.reload();
          await manage();
          const label =
            state === "empty"
              ? "No data locations are registered."
              : state === "many"
                ? locations[1]!
                : "The registry could not be read.";
          await expect(page.getByRole("region", { name: "Managed data locations" })).toContainText(
            label,
          );
          if (state === "many") {
            const registry = page.getByRole("list", { name: "Managed data locations" });
            const row = registry.getByRole("listitem").last();
            const action = row.getByRole("button", { name: /^Remove registration for / });
            const listBounds = (await registry.boundingBox())!;
            const actionBounds = (await action.boundingBox())!;
            expect(actionBounds.x + actionBounds.width).toBeLessThanOrEqual(
              listBounds.x + listBounds.width,
            );
          }
          await capture(`workspace-${state}`);
        }
      }
    });
  }
}
