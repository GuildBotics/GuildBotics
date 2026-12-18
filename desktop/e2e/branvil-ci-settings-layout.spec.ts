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
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
      const workspace = page.locator(".workspace");
      await workspace.evaluate((node) => node.scrollTo(0, 0));
      if (process.env.GUILDBOTICS_SCREENSHOT_PHASE === "after") {
        await expect
          .poll(() => workspace.evaluate((node) => node.scrollWidth - node.clientWidth))
          .toBe(0);
      }
      await page.screenshot({
        path: resolve(destination, `${kind}-${width}-${scheme}.png`),
        fullPage: true,
        animations: "disabled",
        maskColor: "#666",
        mask: [
          page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
          page.getByLabel(/Private key/),
          page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//).filter({ visible: true }),
        ],
        style:
          ".shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label='Warnings'], [aria-label='System health alerts'] { display: none; }",
      });
    }
  }
}

test("lists the machines and runners and opens a runner's settings from its row", async ({
  page,
}) => {
  await page.goto("/workspaces/acme/machines");
  await addRunner(page, "machine-status-runner", "Bench");
  await page.reload();
  const table = page.getByRole("table", { name: "Machine status" });
  await expect(
    table
      .getByRole("row")
      .filter({ has: page.getByText("Hub", { exact: true }) })
      .getByText("The Hub's runner has not connected yet"),
  ).toBeVisible();
  const bench = table.getByRole("row").filter({ hasText: "Bench" });
  await expect(bench.getByRole("switch", { name: "CI on Bench" })).toBeVisible();
  await expect(bench.getByRole("switch", { name: "Member runs on Bench" })).toBeVisible();
  await bench.getByRole("link", { name: "Bench settings" }).click();
  await expect(page).toHaveURL(/\/settings\/repositories\/ci\?runner=machine-status-runner$/);
  await expect(
    page.getByRole("region", { name: "Bench (machine-status-runner) settings" }),
  ).toBeVisible();
});

test("saves runner settings together and opens the repository CI editor from Network", async ({
  page,
}) => {
  await page.goto("/settings/repositories/ci");
  await addRunner(page, "studio-settings-runner", "Studio");
  await page.reload();
  const editor = page.getByRole("region", { name: "Studio (studio-settings-runner) settings" });
  const studio = page.getByRole("button", {
    name: "Edit Studio (studio-settings-runner)",
    exact: true,
  });
  await expect(editor).toHaveCount(0);
  await studio.click();
  await expect(studio).toHaveAttribute("aria-expanded", "true");
  await expect(
    page
      .getByRole("listitem")
      .filter({ has: studio })
      .getByRole("region", { name: "Studio (studio-settings-runner) settings" }),
  ).toBeVisible();
  await expect(editor.getByRole("textbox", { name: "Display name" })).toHaveValue("Studio");

  await addRunner(page, "workshop-settings-runner", "Workshop");
  await page.reload();
  await page
    .getByRole("button", { name: "Edit Workshop (workshop-settings-runner)", exact: true })
    .click();
  await expect(editor).toHaveCount(0);
  await studio.click();
  await expect(editor).toBeVisible();

  await expect(page.getByRole("link", { name: "Connected machines" }).first()).toHaveAttribute(
    "href",
    /machines/,
  );

  const save = editor.getByRole("button", { name: "Save", exact: true });
  await expect(page.getByRole("button", { name: "Save", exact: true })).toHaveCount(1);
  await editor.getByRole("textbox", { name: "Display name" }).fill("Studio CI");
  const ci = editor.getByRole("switch", { name: "CI", exact: true });
  const wasEnabled = await ci.isChecked();
  await ci.click();
  await editor.getByRole("textbox", { name: "CPUs per job", exact: true }).fill("3");
  await editor.getByRole("textbox", { name: "Parallel runs" }).fill("2");
  await editor.getByRole("textbox", { name: "CPUs per run" }).fill("5");
  await expect(save).toBeInViewport();

  await save.click();
  await expect(page.getByText("Saved.", { exact: true })).toBeVisible();
  await page.reload();
  await page
    .getByRole("button", { name: "Edit Studio CI (studio-settings-runner)", exact: true })
    .click();
  const saved = page.getByRole("region", { name: "Studio CI (studio-settings-runner) settings" });
  await expect(saved.getByRole("textbox", { name: "Parallel runs" })).toHaveValue("2");
  await expect(saved.getByRole("textbox", { name: "CPUs per run" })).toHaveValue("5");
  await expect(saved.getByRole("textbox", { name: "Display name" })).toHaveValue("Studio CI");
  await expect(saved.getByRole("switch", { name: "CI", exact: true })).toBeChecked({
    checked: !wasEnabled,
  });
  await expect(saved.getByRole("textbox", { name: "CPUs per job", exact: true })).toHaveValue("3");

  await page.getByRole("link", { name: "CI settings for acme/demo" }).click();
  await expect(page.getByRole("tab", { name: "CI", exact: true, selected: true })).toBeVisible();
});

test("captures the settings comparison", async ({ page }) => {
  const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
  test.skip(!process.env.GUILDBOTICS_SCREENSHOT_DIR || !phase, "Comparison capture only");

  await page.route("**/-/guildbotics/api/health", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), machine_name: "Test Hub" },
    });
  });
  await page.goto("/settings/repositories/ci");
  const runnerName = "studio-runner";
  await addRunner(page, runnerName, "Studio");
  await addRunner(page, "workshop-runner", "Workshop");
  await addRunner(
    page,
    "offline-runner",
    "Offline runner with a long display name for build and verification jobs",
  );
  await page.route("**/api/v1/admin/ci", async (route) => {
    const response = await route.fetch();
    const settings = await response.json();
    await route.fulfill({
      response,
      json: {
        ...settings,
        executor: { ...settings.executor, problem: null },
        runner: {
          ...settings.runner,
          state: "ready",
          runners: settings.runner.runners
            .filter(({ name }: { name: string }) =>
              [runnerName, "workshop-runner", "offline-runner"].includes(name),
            )
            .map((runner: { name: string; limits: object }) =>
              runner.name === runnerName
                ? {
                    ...runner,
                    connection: "online",
                    machine: {
                      logical_cpus: 16,
                      total_memory_mib: 32768,
                      available_memory_mib: 24576,
                    },
                    limits: { ...runner.limits, max_jobs: 4 },
                    member_runs_enabled: true,
                    member_run_preparation: { state: "preparing" },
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
  const source = { cpu_fallback: false, memory_fallback: true };
  await page.route("**/runners/studio-runner/capacity", (route) =>
    route.fulfill({
      json: {
        full: { max_jobs: 4, max_member_runs: 2, cpu_limit: 16, memory_limit_mib: 29491 },
        spare: {
          max_jobs: 3,
          max_member_runs: 0,
          run_shortfalls: [{ resource: "cpu", estimate: 14, limit: 12, other_count: 4 }],
          cpu_limit: 12,
          memory_limit_mib: 22118,
        },
        ci: source,
        members: source,
        allocated_cpus: 18,
        estimated_cpus: 14,
        estimated_memory_mib: 20480,
      },
    }),
  );
  await page.reload();
  await page.getByRole("button", { name: "Edit Studio (studio-runner)", exact: true }).click();
  await expect(page.getByText("Hub version (example-build)")).toBeVisible();
  await expect(page.getByText("Use recommended 3")).toBeVisible();
  await expect(page.getByText(/CPU limit .*estimated 14, limit 12/)).toBeVisible();
  await capture(page, `ci-${phase}`);

  const parallel = page.getByRole("textbox", { name: "Parallel runs" });
  const position = () =>
    parallel.evaluate(
      (input) =>
        input.getBoundingClientRect().top - input.closest("form")!.getBoundingClientRect().top,
    );
  const before = await position();
  await parallel.clear();
  await expect(page.getByRole("button", { name: "Use recommended 3" })).toBeDisabled();
  expect(await position()).toBe(before);

  await page.route("**/-/guildbotics/api/intelligences/agent-environment", async (route) => {
    const response = await route.fetch();
    const status = await response.json();
    await route.fulfill({
      response,
      json: {
        ...status,
        runtime: { ...status.runtime, home: "/tmp/example-runtime" },
        snapshot: { ...status.snapshot, name: "example-snapshot" },
        dns: { ...status.dns, problem: "The test DNS declaration could not be read." },
      },
    });
  });
  await page.goto("/workspaces/acme/setup?section=environment");
  await expect(page.getByRole("button", { name: "Save", exact: true })).toBeVisible();
  await expect(page.getByRole("rowheader", { name: "Base image" })).toBeVisible();
  await capture(page, `environment-${phase}`);

  if (phase === "after") {
    await page.goto("/settings/repositories/machines");
    await expect(page.getByText("Registered machines")).toBeVisible();
    await page.route("**/-/guildbotics/api/machines", (route) =>
      route.fulfill({
        json: {
          schedule: { Minutes: 60, Daily: "21:00" },
          host: "studio",
          port: "7878",
          fingerprint: "SHA256:example",
          pending: [{ code: "ABCD-EFGH", name: "Laptop", roles: ["member"] }],
          machines: [
            {
              id: "test",
              name: "Workshop",
              roles: ["runner", "backup"],
              backup_state: {
                Since: "2026-11-25T12:00:00Z",
                Light: "2026-11-27T11:00:00Z",
                Full: "2026-11-26T21:00:00Z",
                Reason: "write",
                Failed: "2026-11-27T12:00:00Z",
                Destination: { Path: "/archive", Light: 24, Full: 7 },
              },
              paused_at: "2026-11-27T12:00:00Z",
              last_seen: "2026-11-26T12:00:00Z",
            },
          ],
        },
      }),
    );
    await page.reload();
    await expect(page.getByText("Workshop", { exact: true })).toBeVisible();
    await capture(page, "machines");
    await page.goto("/workspaces/acme/repos/demo/settings");
    await expect(page.getByRole("tab", { name: "CI", exact: true, selected: true })).toBeVisible();
    await capture(page, "repositories-reference");
  }
});
