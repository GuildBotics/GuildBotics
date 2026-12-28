import { appendFileSync, mkdirSync, readFileSync, rmdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { expect, type Locator, type Page } from "@playwright/test";

import { readStackContext, test } from "./stack-context";

const screenshotDirectory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
const widths = [1440, 1024] as const;

async function captureDiagnostics(page: Page, screen: string) {
  if (!screenshotDirectory) return;
  mkdirSync(screenshotDirectory, { recursive: true });
  const viewport = page.viewportSize();
  for (const width of widths) {
    await page.setViewportSize({ width, height: 1000 });
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
      await page.screenshot({
        path: join(screenshotDirectory, `diagnostics-${screen}-${width}-${colorScheme}.png`),
        animations: "disabled",
        caret: "hide",
        style:
          '[aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
        mask: [
          page.locator(".secret, .mantine-PasswordInput-input"),
          page.getByLabel("Private key (PEM)", { exact: true }),
          page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
        ],
      });
    }
  }
  await page.emulateMedia({ colorScheme: "light" });
  if (viewport) await page.setViewportSize(viewport);
}

test("selects a tool by its terms and checks its login without probing missing credentials", async ({
  page,
}) => {
  const usageRequests: string[] = [];
  page.on("request", (request) => {
    if (/\/intelligences\/cli-agents\/[^/]+\/usage/.test(request.url()))
      usageRequests.push(request.url());
  });
  // The captures name no real machine.
  await page.route("**/-/guildbotics/api/health", async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...(await response.json()), machine_name: "studio" } });
  });
  await page.goto("/setup?section=environment&focus=agent-environment-tool-codex");
  const row = page.locator("#agent-environment-tool-codex");
  await expect(row).toBeVisible();
  // Nothing is chosen at first: no login is offered until its terms are read.
  await expect(row.getByText("Not selected: neither downloaded nor run.")).toBeVisible();
  await expect(row.getByRole("button", { name: "Log in", exact: true })).toHaveCount(0);
  await captureDiagnostics(page, "cli-tool-unselected");
  await row.getByRole("button", { name: "Terms and selection of Codex" }).click();
  const terms = page.getByRole("dialog", { name: "Terms and selection of Codex" });
  // What to know before choosing is told at once, and the grounds on request.
  await expect(terms.getByText("Charges", { exact: true })).toBeVisible();
  await captureDiagnostics(page, "cli-tool-guidance");
  const schedules = terms.getByRole("region", { name: "Your schedules and patrols" });
  await expect(schedules).toHaveCount(0);
  await terms.getByText("Read more", { exact: true }).click();
  await expect(schedules).toBeVisible();
  await captureDiagnostics(page, "cli-tool-details");
  await terms.getByText("Read more", { exact: true }).click();
  await terms.getByRole("checkbox", { name: "studio" }).check();
  await captureDiagnostics(page, "cli-tool-machines");
  await terms.getByRole("checkbox", { name: "Select “Login kept by the Hub”" }).check();
  await captureDiagnostics(page, "cli-tool-terms");
  await terms.getByRole("button", { name: "Save selection" }).click();
  await expect(terms).toHaveCount(0);
  await expect(row.getByText(/^Downloaded to: /)).toBeVisible();
  await expect(row.getByText(/^No credentials saved on .+$/)).toBeVisible();
  await captureDiagnostics(page, "cli-tool-selected");
  await expect(row.getByRole("button", { name: "Check again", exact: true })).toBeDisabled();
  await expect(row.getByText("Usage check succeeded", { exact: true })).toHaveCount(0);
  await expect(row.getByRole("link", { name: "Error details", exact: true })).toHaveCount(0);
  const before = usageRequests.length;
  const refreshed = page.waitForResponse(
    (response) =>
      response.url().endsWith("/intelligences/agent-environment") && response.status() === 200,
  );
  await page.getByRole("button", { name: "Refresh display", exact: true }).click();
  await refreshed;
  expect(usageRequests.length).toBe(before);
  // A saved login stays when the tool is stopped, until it is deleted by itself.
  let saved = true;
  await page.route("**/-/guildbotics/api/intelligences/agent-environment", async (route) => {
    const response = await route.fetch();
    const status = await response.json();
    const codex = status.tools.find(({ name }: { name: string }) => name === "codex");
    if (saved) Object.assign(codex, { credentials: "saved", credentials_saved: true });
    await route.fulfill({ response, json: status });
  });
  await page.route("**/intelligences/cli-agents/codex/login", async (route) => {
    const response = await route.fetch();
    saved = !response.ok();
    await route.fulfill({ response });
  });
  await page.getByRole("button", { name: "Refresh display", exact: true }).click();
  await expect(row.getByText(/^Credentials saved on .+$/)).toBeVisible();
  await captureDiagnostics(page, "cli-tool-login-saved");
  await row.getByRole("button", { name: "Delete the saved Codex login" }).click();
  const deletion = page.getByRole("dialog", { name: "Delete the saved Codex login" });
  await expect(
    deletion.getByText(/^This deletes the Codex login saved on this Hub\./),
  ).toBeVisible();
  await captureDiagnostics(page, "cli-tool-login-delete");
  await deletion.getByRole("button", { name: "Delete the saved Codex login" }).click();
  await expect(row.getByText(/^No credentials saved on .+$/)).toBeVisible();
  await expect(row.getByText(/^Downloaded to: /)).toBeVisible();
  await captureDiagnostics(page, "cli-tool-login-deleted");
  // Once chosen, the tool serves schedules and patrols without another choice.
  await page.goto("/setup?section=members&person_id=local-agent&tab=patrol");
  await expect(page.getByText("Codex is selected", { exact: true })).toBeVisible();
  await captureDiagnostics(page, "cli-tool-patrol");
});

test("shows the build started by the Hub without losing the environment", async ({ page }) => {
  // The stack has no runtime. Enable the button in the preflight only, so
  // the real build endpoint supplies the response the screen must handle.
  await page.route("**/intelligences/agent-environment", async (route) => {
    const response = await route.fetch();
    const status = await response.json();
    status.runtime.available = true;
    status.image.problem = "";
    status.snapshot.state = "missing";
    await route.fulfill({ response, json: status });
  });
  await page.goto("/setup?section=environment");
  const snapshot = page.locator("#agent-environment-snapshot");
  await snapshot.getByRole("button", { name: "Build", exact: true }).click();
  await expect(snapshot.getByText("Building", { exact: true })).toBeVisible();
});

// Journey ⑤: Diagnostics against the REAL backend.
//
// The "diagnostics" stack is seeded WITHOUT an LLM API key (offline mode), so
// the backend's missing-key short-circuit in `_check_llm` returns a fast error
// WITHOUT firing a live LLM call. This keeps `npm run e2e` fully offline and
// deterministic — no dependency on api.openai.com latency or availability —
// while still exercising the real backend-frontend wiring end-to-end. This
// journey:
//   * asserts the Settings screen's Verification section renders backend-derived
//     status badges (config Configured, embedded Branvil for tickets/code,
//     and local chat) for the seeded workspace;
//   * runs the real scenario diagnostics (`POST /diagnostics/scenario`) and
//     asserts the missing-key check renders the i18n-mapped "LLM API key is
//     missing" alert, plus a context line naming the env var (OPENAI_API_KEY);
//   * reads transcript settings/storage from the real backend and opens the
//     pinned Global/system transcript.

test("renders readiness badges and reports the missing-key LLM check from scenario diagnostics", async ({
  page,
}) => {
  const ctx = readStackContext("diagnostics");
  expect(ctx.seeded).toBe(true);
  expect(ctx.seededWithoutLlmKey).toBe(true);

  // Readiness badges and the scenario check live in the Verification section of
  // the Settings screen; the Diagnostics screen owns executions and transcripts.
  await page.goto("/setup?section=verification");
  await expect(page.getByRole("heading", { name: "Verification" }).first()).toBeVisible();

  // Readiness badges are derived from the real /config/status, /team and
  // /config/project responses for the seeded workspace: config "Configured",
  // the Hub for tickets and code, and the local chat used by the fixture.
  await expect(page.getByText("Configured", { exact: true })).toBeVisible({ timeout: 30_000 });
  const status = page.locator("dl.status-list");
  await expect(status.getByText("Hub", { exact: true })).toHaveCount(2);
  await expect(status.getByText("local", { exact: true })).toHaveCount(1);
  // Run the real read-only scenario diagnostics. With no OpenAI key configured
  // the backend short-circuits BEFORE any network call, so this resolves in
  // milliseconds rather than waiting for a live HTTPS round-trip.
  const runButton = page.getByRole("button", { name: "Validate settings" });
  await expect(runButton).toBeEnabled();
  await runButton.click();

  // The missing-key check uses the existing `llm_api_key` i18n entry shared
  // with the static verify checks: title "LLM API key is missing" + the
  // env-var detail "OPENAI_API_KEY is not configured" surfaced from the
  // backend's check message.
  await expect(page.getByText("LLM API key is missing")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(/OPENAI_API_KEY is not configured/)).toBeVisible();

  // The all-ok summary must NOT appear when a check failed.
  await expect(page.getByText("Settings validated")).toHaveCount(0);

  await page.goto("/diagnostics");
  await expect(page.getByRole("heading", { name: "Logs" })).toBeVisible();

  await page.getByRole("link", { name: "Log settings" }).click();
  await expect(page.getByText("Session transcripts", { exact: true })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Detail", exact: true })).toHaveValue(
    "Standard (recommended)",
  );
  await expect(page.getByText("rebuild threshold: 8.0 MiB", { exact: false })).toBeVisible();
  await expect(page.getByText("0 B / 8.0 MiB", { exact: true })).toBeVisible();
  await expect(page.getByRole("textbox", { name: "Retention days" })).toHaveValue("30");

  await page.getByRole("link", { name: "Back" }).click();
  await expect(page.getByText("Global / system", { exact: true }).first()).toBeVisible();
  await expect(page.getByText("Service events & unscoped logs")).toBeVisible();
});

test("sends a troubleshooting question through the real backend and reports the failure", async ({
  page,
}) => {
  // The assistant is the bundled `assistants/troubleshoot` command, whose prompt
  // is `brain: agent`, so the question reaches the real FastAPI endpoint, runs
  // through the command path, and launches the member's AI CLI tool —
  // Every turn of an AI CLI tool boots inside the isolated agent environment,
  // and the harness makes this stack a device that cannot hold that
  // environment's runtime (see `start-stack.mjs`), so the device refuses the
  // turn before any process starts. That refusal is
  // exactly the wire this journey exists to prove: client.ts ->
  // /diagnostics/troubleshoot -> AppRuntime -> error mapping -> the panel's
  // error alert. Answer quality and the branch matrix are covered by the unit /
  // component tests.
  const ctx = readStackContext("diagnostics");

  await page.goto("/diagnostics?tab=executions");
  await expect(page.getByText("Global / system", { exact: true }).first()).toBeVisible();
  const started = page.getByRole("button", { name: /System started/ });
  await expect(started).toBeVisible();
  await expect(started).not.toHaveAccessibleName(/\b[a-f0-9]{32}\b/);
  await captureDiagnostics(page, "global");
  await page.getByRole("button", { name: "Ask AI" }).click();

  const panel = page.getByRole("region", { name: "Troubleshooting AI" });
  await expect(panel).toBeVisible();
  // The executions list stays visible: the drawer overlays, it does not replace.
  await expect(page.getByText("Global / system", { exact: true }).first()).toBeVisible();

  const follow = panel.getByLabel("Follow selection");
  await expect(follow).toBeChecked();
  const scope = panel.locator(".mantine-Badge-root").first();
  await expect(scope).toBeVisible();
  const followBeforeScope = await follow.evaluate((input) =>
    Boolean(
      input.compareDocumentPosition(
        input.closest(".mantine-Group-root")!.querySelector(".mantine-Badge-root")!,
      ) & Node.DOCUMENT_POSITION_FOLLOWING,
    ),
  );
  expect(followBeforeScope).toBe(true);
  await captureDiagnostics(page, "assistant");

  const request = page.waitForResponse(
    (response) =>
      response.url().includes("/diagnostics/troubleshoot") &&
      response.request().method() === "POST",
  );
  await panel.getByLabel("Message to troubleshooting AI").fill("Why did the service fail?");
  await panel.getByRole("button", { name: "Send" }).click();

  // The wire contract this journey proves: the device's refusal comes back as
  // the typed 502 (not an unmapped 500, not a refused request),
  // and the panel shows the backend's reason for the failure, not just a
  // generic failure title. The reason differs by machine (no virtualization,
  // no runtime, no snapshot) and its wording is owned by the environment
  // status, so the assertion pins the error type and echoes the response
  // message into the panel instead of hard-coding backend prose.
  const response = await request;
  expect(response.status()).toBe(502);
  const body = await response.json();
  expect(body.code).toBe("troubleshooting_failed");
  const alert = panel.getByRole("alert", { name: "The troubleshooting AI could not answer" });
  await expect(alert.getByText(body.message)).toBeVisible();
  await captureDiagnostics(page, "assistant-failure");

  // The turn never reached a process: no AI CLI tool runs on the host, and the
  // environment gate closed before one could start inside the microVM. The
  // harness still shadows every tool on PATH as a tripwire, and its log staying
  // empty is what proves that nothing on the machine running the suite — a
  // real, possibly logged-in binary — was ever launched.
  expect(readFileSync(ctx.cliStubLog, "utf-8")).toBe("");
});

async function expectSelectionBackground(page: Page, row: Locator, selected: boolean) {
  await page.mouse.move(0, 0);
  const background = expect(row);
  if (selected) await background.not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  else await background.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
}

async function checkHistorySelection(page: Page, row: Locator, detail: Locator) {
  const select = row.getByRole("button");
  const reset = page.locator(".diagnostics-list:visible").getByRole("button").first();
  for (const position of ["center", "right", "icon", "title", "keyboard"]) {
    await expect(select).toHaveAttribute("aria-pressed", "false");
    await expect(detail).toBeHidden();
    await expectSelectionBackground(page, row, false);
    if (position === "keyboard") await select.press("Enter");
    else if (position === "title") await select.click();
    else {
      await row.scrollIntoViewIfNeeded();
      const bounds = (await row.boundingBox())!;
      const icon = (await row.locator(".person-avatar").boundingBox())!;
      const x =
        position === "icon"
          ? icon.x + icon.width / 2
          : bounds.x + (position === "right" ? bounds.width - 16 : bounds.width / 2);
      await page.mouse.click(x, icon.y + icon.height / 2);
    }
    await expect(select, position).toHaveAttribute("aria-pressed", "true");
    await expect(detail).toBeVisible();
    await expectSelectionBackground(page, row, true);
    await reset.click();
  }
}

test("keeps executions and their records readable at both widths", async ({ page }) => {
  // Earlier journeys leave system alerts whose bands push the card out of view once they load.
  await page.route("**/api/system-alerts", (route) => route.fulfill({ json: { alerts: [] } }));
  await page.setViewportSize({ width: 1280, height: 1000 });
  const ctx = readStackContext("diagnostics");
  const traceId = "e2e-runner-placement";
  const command = "e2e runner placement";
  const startedAt = new Date().toISOString();
  const runDir = join(ctx.workspaceDir, ".guildbotics", "state", "task-runs", traceId);
  const diagnosticsDir = join(ctx.workspaceDir, ".guildbotics", "local", "run");
  mkdirSync(runDir, { recursive: true });
  mkdirSync(diagnosticsDir, { recursive: true });
  writeFileSync(
    join(runDir, "result.json"),
    JSON.stringify({
      run_id: traceId,
      work_kind: "ticket",
      execution_mode: "autonomous",
      member_id: ctx.memberId,
      device_id: "e2e",
      started_at: startedAt,
      attributes: { runner: "hub-runner" },
    }),
  );
  const memorySources = [
    { type: "ticket", url: "/workspaces/acme/repos/demo/tickets/42", label: "acme/demo #42" },
    { type: "pr", url: "/workspaces/acme/repos/demo/pulls/7", label: "acme/demo !7" },
    { type: "thread", url: "https://chat.example.test/archives/C123/p123", label: "Chat thread" },
  ];
  const source = memorySources.map(({ type, url }) => ({ type, url }));
  const expectSources = async (container: Locator) => {
    for (const { url, label } of memorySources) {
      const link = container.getByRole("link", { name: label, exact: true });
      await expect(link).toBeVisible();
      await expect(link).toHaveAttribute("href", url);
    }
  };
  const longMessage =
    "Compare the recorded command output with the previous execution before retrying the operation.";
  const trace = {
    trace_id: traceId,
    source: "routine",
    person_id: ctx.memberId,
    command,
  };
  const started = {
    ...trace,
    kind: "event",
    type: "command.started",
    timestamp: startedAt,
    attributes: {
      "target.kind": "ticket",
      "target.label": "#42",
      "target.url": "https://example.test/issues/42",
    },
    payload: {},
  };
  const request = {
    ...trace,
    kind: "io",
    type: "llm.request",
    span_id: "report-step",
    call_id: "report-call",
    timestamp: new Date(Date.parse(startedAt) + 1000).toISOString(),
    message: longMessage,
    attributes: {},
    payload: { effort: { resolved: "high" } },
  };
  const memory = {
    ...trace,
    kind: "memory",
    type: "memory.record",
    message: "memory record: Deployment note",
    timestamp: new Date(Date.parse(startedAt) + 2000).toISOString(),
    attributes: { "memory.action": "record", "memory.doc_id": "test-note" },
    payload: { title: "Deployment note", source },
  };
  appendFileSync(join(diagnosticsDir, "diagnostics.jsonl"), JSON.stringify(started) + "\n");
  const sessions = join(diagnosticsDir, "sessions");
  mkdirSync(sessions, { recursive: true });
  writeFileSync(
    join(sessions, `${traceId}.jsonl`),
    [started, request, memory].map((record) => JSON.stringify(record)).join("\n") + "\n",
  );

  await page.goto("/diagnostics?tab=executions");
  const selectExecution = page.getByRole("button", { name: "Ticket #42", exact: true });
  const card = page.locator(".diagnostics-list .diagnostics-item").filter({ has: selectExecution });
  await expect(card.getByText("Hub", { exact: true })).toBeInViewport();
  await expect(card.getByRole("img", { name: "Local Agent (local-agent)" })).toBeVisible();
  const link = card.getByRole("link", { name: "#42", exact: true });
  const url = "https://example.test/issues/42";
  await page.context().route(url, (route) => route.fulfill({ body: "Ticket" }));
  const opened = page.waitForEvent("popup");
  await link.click();
  const popup = await opened;
  await expect(popup).toHaveURL(url);
  await popup.close();
  const detail = page.waitForResponse((response) =>
    response.url().endsWith(`/diagnostics/traces/${traceId}`),
  );
  await expect(selectExecution).toHaveAttribute("aria-pressed", "false");
  await checkHistorySelection(
    page,
    card,
    page.locator(".exec-summary").getByText("Hub", { exact: true }),
  );
  expect((await detail).ok()).toBe(true);
  await selectExecution.click();
  const selectedUrl = page.url();
  await page.getByRole("link", { name: "Log settings" }).click();
  await expect(page.getByRole("link", { name: "Logs", exact: true })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await expect(page.getByRole("textbox", { name: "Retention days" })).toBeVisible();
  await page.getByRole("link", { name: "Back" }).click();
  await expect(page).toHaveURL(selectedUrl);
  await expect(selectExecution).toHaveAttribute("aria-pressed", "true");
  const summary = page.locator(".exec-summary");
  await expect(summary.getByText("Hub", { exact: true })).toBeInViewport();
  await expect(summary.getByText("Local Agent", { exact: true })).toBeVisible();

  const timeline = page.locator(".exec-timeline");
  const effort = timeline.getByRole("button", { name: new RegExp(longMessage) });
  await expect(effort.getByText("High", { exact: true })).toBeVisible();
  const target = page.getByRole("link", { name: "#42", exact: true });
  await expect(target).toHaveCount(2);
  await expect(target.first()).toHaveAttribute("href", "https://example.test/issues/42");
  await target.first().click({ trial: true });
  const developer = summary.getByText("Developer details", { exact: true });
  const traceCode = summary.getByText(traceId, { exact: true });
  await expect(traceCode).toBeHidden();
  await developer.click();
  await expect(traceCode).toBeVisible();
  await developer.click();

  for (const width of widths) {
    await page.setViewportSize({ width, height: 900 });
    const listBounds = (await card.boundingBox())!;
    const detailBounds = (await summary.boundingBox())!;
    if (width === 1024) {
      expect(detailBounds.y).toBeGreaterThan(listBounds.y + listBounds.height);
    } else {
      expect(detailBounds.x).toBeGreaterThan(listBounds.x + listBounds.width);
    }
    const rows = await timeline.getByRole("button").evaluateAll((buttons) =>
      buttons.map((button) => {
        const message = button.children[3].getBoundingClientRect();
        const chevron = button.children[4].getBoundingClientRect();
        return {
          height: button.getBoundingClientRect().height,
          x: message.x,
          width: message.width,
          chevronX: chevron.x,
        };
      }),
    );
    expect(rows).toHaveLength(3);
    expect(rows).toEqual([rows[0], rows[0], rows[0]]);
    expect(rows[0].width).toBeGreaterThan(190);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
  }
  await captureDiagnostics(page, "executions");
  const scope = page.getByRole("combobox", { name: "Filter by step or call" });
  await scope.fill("Compare the recorded");
  const reportCall = page.getByRole("option", {
    name: /^Call · LLM request · Compare the recorded/,
  });
  await expect(reportCall).toBeVisible();
  await reportCall.click();
  await expect(timeline.getByRole("button")).toHaveCount(1);
  await expect(effort).toBeVisible();
  await page.getByRole("button", { name: "Clear detail filter" }).click();
  await expect(timeline.getByRole("button")).toHaveCount(3);
  await effort.press("Enter");
  await expect(page.getByRole("dialog").getByText(longMessage)).toBeVisible();

  await captureDiagnostics(page, "record");

  await page.keyboard.press("Escape");
  await timeline.getByRole("button", { name: /Deployment note/ }).click();
  await expectSources(page.getByRole("dialog"));
  await page.mouse.move(0, 0);
  await captureDiagnostics(page, "memory-record");
  await page.keyboard.press("Escape");

  const documents = join(ctx.workspaceDir, ".guildbotics", "state", "documents");
  const audits = join(documents, "memory_events");
  mkdirSync(audits, { recursive: true });
  writeFileSync(
    join(audits, "layout.jsonl"),
    Array.from({ length: 18 }, (_, index) => (index % 2 === 0 ? "record" : "touch"))
      .map((action, index) =>
        JSON.stringify({
          kind: "memory",
          type: `memory.${action}`,
          timestamp: new Date(Date.parse(startedAt) - 1000 * index).toISOString(),
          person_id: ctx.memberId,
          attributes: {
            "memory.action": action,
            "memory.doc_id": "test-note",
            "memory.scope": "team",
          },
          payload: {
            title:
              index === 0
                ? "Check the deployment report"
                : `Deployment review ${index}: compare the previous report with the verified build`,
            summary: "Compare the report with the verified build.",
            source: index === 0 ? source : [],
          },
        }),
      )
      .join("\n") + "\n",
  );
  await page.goto("/diagnostics?tab=memory");
  await expect(page.getByRole("heading", { name: "Check the deployment report" })).toBeVisible();
  const sources = page.getByRole("group", { name: "Source", exact: true });
  await expectSources(sources);
  await expect(page.getByText("Raw source", { exact: true })).toBeHidden();
  const actionStyle = (action: Locator) =>
    action.evaluate((element) => {
      const { height, top } = element.getBoundingClientRect();
      return { height, top, fontSize: getComputedStyle(element).fontSize };
    });
  for (const width of widths) {
    await page.setViewportSize({ width, height: 1000 });
    expect(await actionStyle(page.getByRole("link", { name: "Log settings" }))).toEqual(
      await actionStyle(page.getByRole("button", { name: "Ask AI", exact: true })),
    );
    await sources.getByRole("link", { name: "acme/demo #42", exact: true }).click({ trial: true });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
  }
  await page.mouse.move(0, 0);
  await captureDiagnostics(page, "memory");
  await checkHistorySelection(
    page,
    page.locator(".diagnostics-item").filter({ hasText: /Deployment review 1:/ }),
    page.getByRole("heading", { name: /Deployment review 1:/ }),
  );
  if (screenshotDirectory) {
    await page.getByRole("link", { name: "Log settings" }).click();
    await expect(page.getByRole("combobox", { name: "Detail", exact: true })).toBeVisible();
    await captureDiagnostics(page, "settings");
    const retention = page.getByRole("textbox", { name: "Retention days" });
    await retention.fill((await retention.inputValue()) === "14" ? "15" : "14");
    const save = page.getByRole("button", { name: "Save transcript settings" });
    await expect(save).toBeEnabled();
    for (const width of [1440, 1024]) {
      await page.setViewportSize({ width, height: 900 });
      for (const colorScheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
        await expect(page.locator("html")).toHaveAttribute(
          "data-mantine-color-scheme",
          colorScheme,
        );
        await expect(save).toBeInViewport();
      }
    }
  }
});

test("organizes stored notes and returns through the activity log", async ({ page }) => {
  const ctx = readStackContext("diagnostics");
  const root = join(ctx.workspaceDir, ".guildbotics", "state", "documents");
  const dir = join(root, "personal", ctx.memberId, "release");
  mkdirSync(dir, { recursive: true });
  writeFileSync(
    join(dir, "meta.yml"),
    JSON.stringify({
      title: "Deployment checklist",
      summary: "Verify the release report before publishing.",
      created_by: ctx.memberId,
      updated_by: ctx.memberId,
      created_at: "2026-11-01T09:00:00Z",
      updated_at: "2026-11-03T09:00:00Z",
      kind: "note",
      source: [{ type: "ticket", url: "/workspaces/acme/repos/demo/tickets/42" }],
    }),
  );
  writeFileSync(
    join(dir, "body.md"),
    "### Verify the build\n\nCompare the report with the previous deployment.\n\n- Review failed checks\n- Record the build number",
  );
  await page.goto("/notes");
  const button = (name: string) => page.getByRole("button", { name, exact: true });
  const title = page.getByRole("heading", { name: "Deployment checklist" });
  await expect(title).toBeVisible();
  await button("Pin").click();
  await expect(button("Unpin")).toBeVisible();
  await captureDiagnostics(page, "notes");
  await button("Share with team").click();
  await button("Cancel").click();
  await button("Share with team").click();
  await button("Share with team").click();
  await expect(
    page.locator(".diagnostics-detail").getByText("Team", { exact: true }),
  ).toBeVisible();
  await button("Archive").click();
  await button("Archive").click();
  await expect(title).toHaveCount(0);
  await button("Archived").click();
  await expect(button("Restore")).toBeVisible();
  const destination = join(root, "team", "release");
  mkdirSync(destination);
  await page.reload();
  await expect(title).toBeVisible();
  await expect(page.getByText(/Cannot restore this note/)).toBeVisible();
  await expect(button("Restore")).toHaveCount(0);
  await captureDiagnostics(page, "conflict");
  rmdirSync(destination);
  await page.reload();
  await button("Restore").click();
  await captureDiagnostics(page, "restore");
  await button("Restore").click();
  await expect(button("Unpin")).toBeVisible();
  await page.reload();
  await expect(title).toBeVisible();
  await page.getByRole("link", { name: "Activity", exact: true }).click();
  await expect(page).toHaveURL(/doc_id=release/);
  await page.getByRole("link", { name: "Open current note" }).click();
  await expect(title).toBeVisible();
  await page.goBack();
  await page.goBack();
  await expect(button("Unpin")).toBeVisible();
});

test("checks empty, populated and unreadable note lists", async ({ page }) => {
  const ctx = readStackContext("diagnostics");
  const team = join(ctx.workspaceDir, ".guildbotics", "state", "documents", "team");
  await page.goto("/notes?q=no-matching-result");
  await expect(page.getByText("No matching notes")).toBeVisible();
  await captureDiagnostics(page, "empty-notes");
  for (let i = 1; i <= 18; i++) {
    const dir = join(team, "example-" + i);
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      join(dir, "meta.yml"),
      JSON.stringify({
        title:
          "Review " + i + " – compare the release report with the latest successful deployment",
        summary: "Review each affected package and check the previous build before publishing.",
        updated_at: "2026-10-01T12:00:00Z",
        created_at: "2026-10-01T10:00:00Z",
        updated_by: ctx.memberId,
        created_by: ctx.memberId,
        pinned: i % 2 === 0,
      }),
    );
    writeFileSync(join(dir, "body.md"), "Compare the reports.");
  }
  await page.goto("/notes?q=affected");
  await expect(page.locator(".note-row")).toHaveCount(18);
  await captureDiagnostics(page, "many-notes");
  const notes = page.locator(".note-row");
  await expectSelectionBackground(page, notes.first(), true);
  await notes.nth(1).click();
  await expect(notes.nth(1)).toHaveAttribute("aria-pressed", "true");
  await expectSelectionBackground(page, notes.first(), false);
  await expectSelectionBackground(page, notes.nth(1), true);
  writeFileSync(join(team, "example-1", "meta.yml"), "[");
  await page.reload();
  await expect(page.getByText(/1 note excluded/)).toBeVisible();
  await expect(page.getByText("Invalid metadata: 1")).toBeVisible();
  await expect(page.locator(".note-row")).toHaveCount(17);
  await page.locator(".note-row").last().click();
  await expect(page.getByText("Compare the reports.")).toBeVisible();
  await captureDiagnostics(page, "error-notes");
});
