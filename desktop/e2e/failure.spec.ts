import { expect } from "@playwright/test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { ownerApi, readStackContext, test, type StackContext } from "./stack-context";

// Journey ⑥: critical failure — the server goes away under a loaded screen,
// then comes back.
//
// The "down" stack's spec takes the REAL backend down and brings it back up
// through a control server (see start-stack.mjs `GUILDBOTICS_E2E_CONTROL_PORT`).
// Each control answer comes only once the backend is gone, or answers again, so
// neither the screen noticing the loss nor the reconnection can race the backend. The
// session survives the restart: the server keeps it beside the owner token,
// which still authenticates.

async function control(ctx: StackContext, action: "stop-backend" | "start-backend") {
  const response = await fetch(`http://${ctx.host}:${ctx.controlPort}/control/${action}`, {
    method: "POST",
  });
  expect(response.ok).toBe(true);
}

test("warns on a lost event stream and refreshes the screen after the server restarts", async ({
  page,
}) => {
  test.setTimeout(150_000);

  const ctx = readStackContext("down");
  await expect(page.getByRole("heading", { name: "First setup" })).toBeVisible();

  await control(ctx, "stop-backend");
  const streamWarning = page.getByText(/The connection to the server is lost/);
  await expect(streamWarning).toBeVisible();
  // The shared Hub status poll can detect the loss before the stream warning.
  const unreachable = page.getByRole("dialog", { name: "Cannot reach GuildBotics" });
  await expect(unreachable).toBeVisible({ timeout: 45_000 });
  // What was on the screen stays under the notice.
  await expect(page.getByRole("navigation", { name: "Main", exact: true })).toBeAttached();

  // The service must also remain recoverable when selection encounters a
  // corrupt device registry; this exercises real startup and its HTTP contract.
  const machineState = join(ctx.homeDir, ".guildbotics", "data");
  mkdirSync(machineState, { recursive: true });
  const registry = join(machineState, "workspaces.json");
  writeFileSync(registry, "{");
  const stream = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/api/v1/events" && response.ok(),
  );
  await control(ctx, "start-backend");

  await stream;
  await expect(streamWarning).toBeHidden();
  await expect(unreachable).toHaveCount(0, { timeout: 60_000 });
  await expect(page.getByRole("navigation", { name: "Main", exact: true })).toBeVisible();
  const registryWarning = page
    .getByRole("alert")
    .filter({ hasText: "Could not read the workspace registry." });
  await expect(registryWarning).toBeVisible();
  await expect(page.getByRole("link", { name: "Settings" })).toBeVisible();

  const preparing = await ownerApi(ctx, "/hub-status", {
    method: "POST",
    body: JSON.stringify({ phase: "preparing", commit: "a".repeat(40), subject: "E2E update" }),
  });
  expect(preparing.ok).toBe(true);
  await expect(page.getByText(/Preparing an automatic/)).toBeVisible({ timeout: 10_000 });

  writeFileSync(registry, "[]\n");
  const sharedGrant = join(
    ctx.workspaceDir,
    ".guildbotics",
    "config",
    "intelligences",
    "cli_agent_filesystem_grants.yml",
  );
  const localGrant = join(
    ctx.workspaceDir,
    ".guildbotics",
    "local",
    "cli_agent_filesystem_grants.yml",
  );
  mkdirSync(join(ctx.workspaceDir, ".guildbotics", "config", "intelligences"), { recursive: true });
  mkdirSync(join(ctx.workspaceDir, ".guildbotics", "local"), { recursive: true });
  writeFileSync(sharedGrant, "documents: [");
  writeFileSync(localGrant, "paths: [");
  const selected = await ownerApi(ctx, "/workspace", {
    method: "POST",
    body: JSON.stringify({ workspace_dir: ctx.workspaceDir }),
  });
  expect(selected.ok).toBe(true);
  expect((await selected.json()).workspace_problem).toBe("");
  const broken = await ownerApi(ctx, "/intelligences/agent-environment");
  expect((await broken.json()).access.problem).not.toBe("");
  writeFileSync(sharedGrant, "{}\n");
  writeFileSync(localGrant, "{}\n");
  const repaired = await ownerApi(ctx, "/intelligences/agent-environment");
  expect((await repaired.json()).access.problem).toBe("");
  const recovered = await ownerApi(ctx, "/config/status");
  expect(recovered.ok).toBe(true);
  expect((await recovered.json()).input_store_problem).toBe("");
  await expect(registryWarning).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("navigation", { name: "Main", exact: true })).toBeVisible();
  // The shell appears before the browser has read the recovered device configuration.
  await expect(page.getByRole("textbox", { name: "Workspace", exact: true })).toHaveValue(/\S/);
  await expect(registryWarning).toHaveCount(0);
});
