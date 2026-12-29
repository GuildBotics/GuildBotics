import { expectEditorAligned } from "./setting-editor";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { expect } from "@playwright/test";

import { readStackContext, test } from "./stack-context";

// Journey ②: add a team member through the UI against the REAL backend.
//
// This stack ("members") is seeded exactly like the configured stack — one
// active member, `Local Agent (local-agent)` — but kept isolated so mutating the
// member list never perturbs the service / commands journeys. The test opens the
// Members section of the configured Settings screen, adds a SECOND active member
// through the real `POST /config/members` wire, then asserts BOTH members render
// in the reloaded list and that the backend persisted the new member on disk.

test("adds a second member through the UI and persists it to the backend", async ({ page }) => {
  const ctx = readStackContext("members");
  expect(ctx.seeded).toBe(true);

  let releaseSave = () => {};
  const saveMayContinue = new Promise<void>((resolve) => {
    releaseSave = resolve;
  });
  await page.route("**/config/members", async (route) => {
    if (route.request().method() === "POST") {
      await saveMayContinue;
    }
    await route.continue();
  });

  // The Members section of the configured Settings screen (deep link, mirroring
  // SetupPage.test.tsx `?section=members`).
  await page.goto("/setup?section=members");
  await expect(page.getByRole("heading", { name: "Members", level: 2 })).toBeVisible();

  // The seeded member is already listed. Scope rows to the list: both the
  // default-executor select and the add-form preview repeat member labels.
  const memberList = page.getByRole("list", { name: "Members", exact: true });
  const memberRow = (label: string) => memberList.getByRole("listitem").filter({ hasText: label });

  await expect(memberRow("Local Agent")).toBeVisible({ timeout: 30_000 });

  await page.getByRole("button", { name: "Add new member" }).click();
  const dialog = page.getByRole("dialog", { name: "Add member" });
  await expect(dialog.getByLabel("Member ID")).toBeInViewport();
  const checkAlignment = async () => {
    const bounds = (await dialog.boundingBox())!;
    const title = (await dialog.getByRole("heading").boundingBox())!;
    const field = (await dialog.getByLabel("Member ID").boundingBox())!;
    const add = (await dialog.getByRole("button", { name: "Add member" }).boundingBox())!;
    expect(title.x).toBeCloseTo(bounds.x + 40, 0);
    expect(field.x).toBeCloseTo(title.x, 0);
    expect(field.x + field.width).toBeCloseTo(bounds.x + bounds.width - 40, 0);
    expect(add.x + add.width).toBeCloseTo(field.x + field.width, 0);
    const footer = dialog.locator(".member-add-footer");
    for (const colorScheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      const background = await dialog.evaluate((node) => getComputedStyle(node).backgroundColor);
      await expect(footer).toHaveCSS("border-top-width", "1px");
      await expect(footer).not.toHaveCSS("border-top-color", background);
      await expect(footer).not.toHaveCSS("border-top-color", "rgba(0, 0, 0, 0)");
    }
  };
  await checkAlignment();
  const lastField = dialog.getByLabel("Speaking style");
  await lastField.scrollIntoViewIfNeeded();
  await expect(lastField).toBeInViewport({ ratio: 1 });
  await expect(dialog.getByRole("button", { name: "Close" })).toBeInViewport();
  for (const name of ["Cancel", "Add member"]) {
    await expect(dialog.getByRole("button", { name })).toBeInViewport();
  }
  await page.getByLabel("Member ID").fill("local-agent-2");
  await page.getByLabel("Display name").fill("Second Agent");
  await page.mouse.click(5, 5);
  await expect(dialog.getByLabel("Display name")).toHaveValue("Second Agent");
  await dialog.getByText("Professional", { exact: true }).click();
  const style = await lastField.inputValue();

  // Adding a member is one real `POST /config/members`, and the backend writes
  // the member's files before it answers. Wait for the wire to answer and
  // the form to close before reading the list and the disk.
  const saveStarted = page.waitForRequest(
    (request) =>
      new URL(request.url()).pathname === "/-/guildbotics/api/config/members" &&
      request.method() === "POST",
  );
  const saved = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/-/guildbotics/api/config/members" &&
      response.request().method() === "POST",
  );
  await page.getByRole("button", { name: "Add member" }).click();
  await saveStarted;
  await expect(memberRow("Second Agent")).toHaveCount(0);
  releaseSave();
  expect((await saved).status()).toBe(200);
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add new member" })).toBeVisible();

  // The reloaded list (driven by the real /team response) now shows BOTH members.
  await expect(memberRow("Second Agent")).toBeVisible({ timeout: 30_000 });
  await expect(memberRow("Local Agent")).toBeVisible();

  // The REAL backend wrote the new member's identity under the temp home, and
  // the workspace's file of it under the temp workspace.
  const identityFile = join(
    ctx.homeDir,
    ".guildbotics",
    "identity",
    ".guildbotics",
    "config",
    "team",
    "members",
    "local-agent-2",
    "identity.yml",
  );
  expect(readFileSync(identityFile, "utf-8")).toContain("Second Agent");
  expect(existsSync(join(ctx.configDir, "team", "members", "local-agent-2", "member.yml"))).toBe(
    true,
  );

  await page.setViewportSize({ width: 1024, height: 768 });
  const first = memberRow("Local Agent");
  const second = memberRow("Second Agent");
  const columns = (row: typeof first) =>
    row
      .locator(".setting-row")
      .evaluate((element) =>
        Array.from(element.children, (cell) => cell.getBoundingClientRect().left),
      );
  expect(await columns(first)).toEqual(await columns(second));
  const defaultExecutor = await page
    .getByRole("combobox", { name: "Default executor" })
    .boundingBox();
  const firstRow = await first.boundingBox();
  expect(defaultExecutor!.y).toBeLessThan(firstRow!.y);

  const edit = first.getByRole("button", { name: "Edit Local Agent", exact: true });
  await first.locator(".setting-row").click({ position: { x: 2, y: 10 } });
  await expect(edit).toHaveAttribute("aria-expanded", "true");
  await expect(first.getByRole("tab", { name: "Basic" })).toBeVisible();
  await expect(second.getByRole("tab", { name: "Basic" })).toHaveCount(0);
  await expect(first.getByLabel("Display name")).toHaveValue("Local Agent");

  await expectEditorAligned(
    first.locator(".member-editor"),
    first.locator(".member-setting-row .person-avatar"),
  );

  await first.getByLabel("Speaking style").scrollIntoViewIfNeeded();
  await expect(first.getByRole("button", { name: "Save changes", exact: true })).toBeInViewport();
  expect(await page.evaluate(() => document.querySelector("main")!.scrollWidth)).toBe(
    await page.locator("main").evaluate((element) => element.clientWidth),
  );

  const name = first.getByLabel("Display name");
  await name.fill("Edited Agent");
  const switchRow = second.locator(".setting-row");
  await switchRow.click({ position: { x: 2, y: 10 } });
  const discard = page.getByRole("dialog", { name: "Discard changes" });
  await discard.getByRole("button", { name: "Cancel" }).click();
  await expect(name).toHaveValue("Edited Agent");
  await switchRow.click({ position: { x: 2, y: 10 } });
  await discard.getByRole("button", { name: "Discard changes" }).click();
  const remove = "Remove from this workspace";
  await second.getByRole("button", { name: remove }).click();
  await page.getByRole("dialog").getByRole("button", { name: remove }).click();
  const outside = page.getByRole("list", { name: "Members outside this workspace" });
  const removed = outside.getByRole("listitem").filter({ hasText: "Second Agent" });
  await removed.getByRole("button", { name: "Add to this workspace" }).click();
  await page.mouse.click(5, 5);
  await expect(dialog.getByLabel("Member ID")).toHaveValue("local-agent-2");
  await expect(dialog.getByLabel("Member ID")).toBeDisabled();
  await checkAlignment();
  await expect(dialog.getByLabel("Speaking style")).toHaveValue(style);
  await dialog.getByRole("button", { name: "Add member" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(second).toHaveCount(1);
  await expect(removed).toHaveCount(0);
});

test("aligns the account editor with the avatar outside the team", async ({ page }) => {
  await page.goto("/setup?section=members");
  const accounts = page.getByRole("list", { name: "Members outside this workspace" });
  const row = accounts.getByRole("listitem").first();
  await row.getByRole("button", { name: /^Edit / }).click();
  await expectEditorAligned(
    row.locator(".account-setting-row + .mantine-Card-root"),
    row.locator(".account-setting-row .person-avatar"),
  );
});

test("shows a saved custom cron again and keeps it when another field is saved", async ({
  page,
}) => {
  const cron = "2,17,32,47 15-19 * * *";
  const row = page
    .getByRole("list", { name: "Members", exact: true })
    .getByRole("listitem")
    .filter({ hasText: "Local Agent" });
  const openPatrol = () => page.goto("/setup?section=members&person_id=local-agent&tab=patrol");
  const save = async () => {
    const saved = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === "/-/guildbotics/api/config/members/local-agent" &&
        response.request().method() === "PUT",
    );
    await row.getByRole("button", { name: "Save changes", exact: true }).click();
    const response = await saved;
    expect(response.status()).toBe(200);
    const body = response.request().postDataJSON() as {
      task_schedules: { schedules: string[] }[];
    };
    expect(body.task_schedules.map(({ schedules }) => schedules)).toEqual([[cron]]);
  };
  const expectCustomCron = async () => {
    await expect(row.getByRole("radio", { name: "Custom cron" })).toBeChecked();
    await expect(row.getByLabel("Detailed schedule")).toHaveValue(cron);
  };

  await openPatrol();
  await row.getByRole("button", { name: "Add schedule" }).click();
  await row.getByText("Custom cron", { exact: true }).click();
  await row.getByLabel("Detailed schedule").fill(cron);
  await save();

  await openPatrol();
  await expectCustomCron();
  await row.getByRole("tab", { name: "Basic" }).click();
  await row.getByLabel("Speaking style").fill("Friendly");
  await save();

  await openPatrol();
  await expectCustomCron();
});
