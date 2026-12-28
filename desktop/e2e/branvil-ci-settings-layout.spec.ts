import { expectEditorAligned } from "./setting-editor";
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
  if (!destination && kind !== "machine-status") return;
  if (destination) mkdirSync(destination, { recursive: true });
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
      if (kind === "machine-status") {
        const meters = page.locator(".machine-status-meter");
        expect(
          await meters.evaluateAll((nodes) => nodes.every((n) => n.scrollWidth <= n.clientWidth)),
        ).toBe(true);
      }
      if (!destination) continue;
      await page.screenshot({
        path: resolve(destination, `${kind}-${width}-${scheme}.png`),
        fullPage: true,
        animations: "disabled",
        maskColor: "#666",
        mask: [
          page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
          page.getByLabel(/Private key/),
          page
            .getByText(/\/(?:tmp|var|home|Users|Volumes|private|root)\//)
            .filter({ visible: true }),
        ],
        style:
          ".shell { height: auto; overflow: visible; } .workspace { overflow: visible; } [aria-label='System health alerts'] { display: none; }" +
          (kind === "machine-status" ? "" : "[aria-label='Warnings'] {display:none;}"),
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
  const table = page.getByRole("table", { name: "Machines" });
  await expect(
    table
      .getByRole("row")
      .filter({ has: page.getByText("Hub", { exact: true }) })
      .getByText("The runner has not connected yet"),
  ).toBeVisible();
  const bench = table.getByRole("row").filter({ hasText: "Bench" });
  await expect(bench.getByRole("switch", { name: "CI on Bench" })).toBeVisible();
  await expect(bench.getByRole("switch", { name: "Member runs on Bench" })).toBeVisible();
  await bench.getByRole("link", { name: "Bench settings" }).click();
  await expect(page).toHaveURL(
    /\/settings\/repositories\/machines\?machine=machine-status-runner$/,
  );
  await expect(page.getByRole("region", { name: "Bench settings" })).toBeVisible();
});

test("saves one machine's settings together, under its row", async ({ page }) => {
  await page.goto("/settings/repositories/machines");
  await addRunner(page, "studio-settings-runner", "Studio");
  await page.reload();
  const editor = page.getByRole("region", { name: "Studio settings" });
  const studio = page.getByRole("button", {
    name: "Edit Studio",
    exact: true,
  });
  await expect(editor).toHaveCount(0);
  await studio.click();
  await expect(studio).toHaveAttribute("aria-expanded", "true");
  const row = page.getByRole("listitem").filter({ has: studio });
  await expectEditorAligned(
    row.getByRole("region", { name: "Studio settings" }),
    row.locator(".machine-setting-name"),
  );
  await expect(editor.getByRole("textbox", { name: "Display name" })).toHaveValue("Studio");

  await addRunner(page, "workshop-settings-runner", "Workshop");
  await page.reload();
  await page.getByRole("button", { name: "Edit Workshop", exact: true }).click();
  await expect(editor).toHaveCount(0);
  await studio.click();
  await expect(editor).toBeVisible();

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
  await page.getByRole("button", { name: "Edit Studio CI", exact: true }).click();
  const saved = page.getByRole("region", { name: "Studio CI settings" });
  await expect(saved.getByRole("textbox", { name: "Parallel runs" })).toHaveValue("2");
  await expect(saved.getByRole("textbox", { name: "CPUs per run" })).toHaveValue("5");
  await expect(saved.getByRole("textbox", { name: "Display name" })).toHaveValue("Studio CI");
  await expect(saved.getByRole("switch", { name: "CI", exact: true })).toBeChecked({
    checked: !wasEnabled,
  });
  await expect(saved.getByRole("textbox", { name: "CPUs per job", exact: true })).toHaveValue("3");
});

async function machineFixtures(page: Page, statusBase?: string) {
  await page.route("**/-/guildbotics/api/health", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), machine_name: "Test Hub" },
    });
  });
  const online = {
    connection: "online",
    ci_state: "enabled",
    member_runs_enabled: true,
    member_run_preparation: { state: "ready" },
    executor: "microsandbox",
    executor_state: "ready",
    architecture: "arm64",
    last_seen_at: "2026-11-26T12:00:00Z",
    version: "example-build",
    version_matches: true,
    machine: { logical_cpus: 16, total_memory_mib: 32768, available_memory_mib: 24576 },
  };
  const disk = (total: number, free: number) => ({
    ...online.machine,
    disk: {
      total: total * 2 ** 30,
      available: free * 2 ** 30,
      used: (total - free) * 2 ** 30,
      measured_at: online.last_seen_at,
    },
  });
  const runners = [
    {
      name: "hub-runner",
      ...online,
      machine: disk(256, 88),
      resource_wait: {
        attempt_id: "att_waiting",
        repo: "acme/demo",
        job: "rust-test",
        cpu_shortfall: 2,
        memory_shortfall_mib: 2048,
      },
    },
    {
      name: "studio-runner",
      ...online,
      machine: disk(2048, 150),
      running: ["build", "test", "lint"].map((job) => ({
        job,
        id: job,
        sha: "123456789",
        repo: "acme/demo",
      })),
      member_run_preparation: { state: "preparing" },
    },
    {
      name: "workshop-runner",
      ...online,
      machine: disk(512, 52),
      disk_paused: true,
      ci_state: "draining",
      version_matches: false,
    },
    {
      name: "offline-runner",
      ...online,
      machine: disk(512, 112),
      connection: "offline",
      member_runs_enabled: false,
    },
    { name: "old-runner", connection: "never_seen" },
  ];
  const names: Record<string, string> = {
    "offline-runner": "Offline runner with a long display name for build and verification jobs",
    "old-runner": "Old build machine",
  };
  const baseName = statusBase ?? "studio-runner";
  if (statusBase) {
    await addRunner(page, baseName, "");
    await page.route("**/api/v1/members*", (route) =>
      route.fulfill({
        json: {
          items: runners.map(({ name }) => ({
            name,
            kind: "runner",
            display_name: names[name] ?? "",
          })),
          next_cursor: null,
        },
      }),
    );
    await page.route("**/api/v1/admin/diagnostics", (route) =>
      route.fulfill({ json: { runner: { state: "ready", runners } } }),
    );
  } else
    for (const { name } of runners) {
      if (name !== "hub-runner") await addRunner(page, name, names[name] ?? "");
    }
  await page.route("**/api/v1/admin/ci", async (route) => {
    const response = await route.fetch();
    const settings = await response.json();
    const base = settings.runner.runners.find(
      (runner: { name: string }) => runner.name === baseName,
    );
    await route.fulfill({
      response,
      json: {
        ...settings,
        executor: { ...settings.executor, msb: null, problem: "msb exited with status 1" },
        runner: {
          ...settings.runner,
          state: "ready",
          runners: runners.map((runner) => ({
            ...base,
            ...runner,
            limits: runner.name === "studio-runner" ? { ...base.limits, max_jobs: 4 } : base.limits,
          })),
        },
      },
    });
  });
  const seen = "2026-11-26T12:00:00Z";
  const machine = (id: string, name: string, roles: string[], more: object = {}) => ({
    id,
    name,
    roles,
    last_seen: seen,
    ...more,
  });
  const view = {
    schedule: { Minutes: 60, Daily: "21:00" },
    host: "studio",
    port: "7878",
    fingerprint: "SHA256:example",
    hub: { name: "Test Hub", runner: "hub-runner" },
    pending: [] as object[],
    machines: [] as object[],
  };
  const few = {
    ...view,
    pending: [{ code: "ABCD-EFGH", name: "Laptop", roles: ["member"] }],
    machines: [
      machine("m1", "Studio", ["member", "runner"], { runner: "studio-runner" }),
      machine("m2", "Workshop", ["runner", "backup"], {
        runner: "workshop-runner",
        backup_state: {
          Since: "2026-11-25T12:00:00Z",
          Light: "2026-11-27T11:00:00Z",
          Full: "2026-11-26T21:00:00Z",
          Reason: "write",
          Failed: "2026-11-27T12:00:00Z",
          Destination: { Path: "/archive", Light: 24, Full: 7 },
        },
      }),
      machine("m3", "Attic", ["runner"], { runner: "offline-runner" }),
      machine("m4", "Restored", ["member", "runner"], { paused_at: seen }),
      machine("m5", "Notebook", ["owner"]),
    ],
  };
  let machines: typeof view = few;
  await page.route("**/-/guildbotics/api/machines", (route) => route.fulfill({ json: machines }));
  const source = { cpu_fallback: false, memory_fallback: true };
  await page.route("**/runners/*/capacity", (route) =>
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
  return {
    view,
    few,
    machine,
    setMachines: (value: typeof view) => {
      machines = value;
    },
  };
}

test("shows disk pressure alongside running work on narrow and wide machines pages", async ({
  page,
}) => {
  await machineFixtures(page, "disk-status-base");
  await page.goto("/workspaces/acme/machines");
  await expect(page.getByRole("link", { name: /rust-test$/ })).toBeVisible();
  await expect(page.getByText("Low disk space, new runs paused")).toHaveCount(1);
  await expect(page.getByText("Caution", { exact: true })).toBeVisible();
  await capture(page, "machine-status");
  await page
    .getByRole("region", { name: "Warnings" })
    .getByRole("link", { name: "Workshop" })
    .click();
  await expect(page.locator("#runner-workshop-runner[data-target]")).toBeInViewport();
});

test("captures the machine settings and the screens its parts moved to", async ({ page }) => {
  const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
  test.skip(!process.env.GUILDBOTICS_SCREENSHOT_DIR || !phase, "Comparison capture only");

  await page.route("**/-/guildbotics/api/hub-status", (route) =>
    route.fulfill({
      json: {
        current: { tag: "preview/example", sha: "a".repeat(40), subject: "Example", url: null },
        preferences: { channel: "stable", paused: true, until: "" },
        check: {
          state: "available",
          tag: "stable/example",
          sha: "b".repeat(40),
          checked: "2026-01-01T00:00:00Z",
        },
        clients: [
          { system: "windows", state: "ready" },
          { system: "linux", state: "building" },
          { system: "macos", state: "failed", reason: "ld: missing header" },
        ],
      },
    }),
  );
  const { view, few, machine, setMachines } = await machineFixtures(page);
  await page.goto("/settings/repositories/machines");
  const list = page.getByRole("list", { name: "Machines" });
  await expect(list.getByRole("listitem")).toHaveCount(7);
  await page.getByRole("button", { name: "Add machine" }).click();
  await capture(page, "machines-list");
  await page.getByRole("button", { name: "Add machine" }).click();

  const open = (name: string) =>
    page.getByRole("button", { name: `Edit ${name}`, exact: true }).click();
  await open("Workshop");
  await expect(page.getByText(/Write failed/)).toBeVisible();
  await capture(page, "machines-backup");
  await open("Restored");
  await expect(page.getByRole("button", { name: "Resume" })).toBeVisible();
  await capture(page, "machines-paused");
  await open("Test Hub");
  await expect(page.getByText("Hub version (example-build)")).toBeVisible();
  await expect(page.getByText("Use recommended 3")).toBeVisible();
  await expect(page.getByText(/CPU limit .*estimated 14, limit 12/)).toBeVisible();
  await capture(page, "machines-hub");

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

  setMachines({
    ...view,
    machines: Array.from({ length: 20 }, (_, index) =>
      machine(`n${index}`, `Machine ${index + 1}`, index % 2 ? ["owner"] : ["member"]),
    ),
  });
  await page.goto("/settings/repositories/machines");
  await expect(list.getByRole("listitem")).toHaveCount(25);
  await capture(page, "machines-many");
  setMachines(few);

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
  await expect(page.getByText("The Hub cannot use msb.")).toBeVisible();
  await expect(page.getByRole("rowheader", { name: "Base image" })).toBeVisible();
  await capture(page, `environment-${phase}`);

  await page.goto("/workspaces/acme/setup?section=project");
  await expect(page.getByText("Advanced settings", { exact: true })).toBeVisible();
  await capture(page, "workspace");

  await page.goto("/workspaces/acme/repos/demo/settings");
  await expect(page.getByRole("tab", { name: "CI", exact: true, selected: true })).toBeVisible();
  await capture(page, "repositories-reference");
});

test.describe("Japanese machine status", () => {
  test.use({ locale: "ja-JP" });

  test("keeps headers on one line and shows both environment sizes in full", async ({ page }) => {
    await machineFixtures(page, "size-status-base");
    await page.goto("/workspaces/acme/machines");
    const hub = page.getByRole("row").filter({ hasText: "Test Hub" });
    await expect(hub.getByText(/^1 作業あたり .*CPU .*GiB$/)).toHaveCount(1);
    const sizes = hub.getByText(/^1 (環境|作業)あたり .*CPU .*GiB$/);
    await expect(sizes).toHaveCount(2);
    const list = page.locator(".machine-status-list");
    for (const width of [1024, 1440]) {
      await page.setViewportSize({ width, height: 1000 });
      expect(await list.evaluate((node) => node.scrollWidth - node.clientWidth)).toBe(0);
      const heights = await list
        .locator(".machine-status-row")
        .evaluateAll((rows) => rows.map((row) => row.offsetHeight));
      expect(new Set(heights).size).toBe(1);
      for (const name of ["CI 実行環境", "エージェント実行環境"]) {
        const header = page.getByRole("columnheader", { name });
        expect(
          await header.evaluate(
            (node) =>
              node.scrollWidth <= node.clientWidth &&
              node.scrollHeight <= Math.ceil(parseFloat(getComputedStyle(node).lineHeight)),
          ),
        ).toBe(true);
      }
      expect(
        await sizes.evaluateAll((nodes) =>
          nodes.every(
            (node) =>
              node.scrollWidth <= node.clientWidth && node.scrollHeight <= node.clientHeight,
          ),
        ),
      ).toBe(true);
    }
  });
});
