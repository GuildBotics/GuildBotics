import { captureRepositoryScreen } from "./repository-screenshot";
import { mkdtempSync, readFileSync, realpathSync } from "node:fs";
import { join } from "node:path";

import { expect } from "@playwright/test";

import { ownerApi, readStackContext, test } from "./stack-context";

// Follow First setup starting at the browser entry from `guildbotics open`. The fixture starts the real Go backend with
// an empty workspace and uses test credentials without contacting providers.

for (const width of [1440, 1024]) {
  test(`captures the first setup warnings at ${width}px`, async ({ page }) => {
    test.skip(!process.env.GUILDBOTICS_SCREENSHOT_DIR, "Set the screenshot output directory");
    await page.setViewportSize({ width, height: 1050 });
    await page.route("**/-/guildbotics/api/health", async (route) => {
      const response = await route.fetch();
      await route.fulfill({
        response,
        json: { ...(await response.json()), machine_name: "Example device" },
      });
    });
    await page.goto("/");
    await expect(page.locator(".nav-item .mantine-ThemeIcon-root").first()).toBeVisible();
    await captureRepositoryScreen(page, "setup-warnings", width);
  });
}

test("follows the first setup, saves the workspace, and opens Service", async ({ page }) => {
  const ctx = readStackContext("setup");
  const projectFile = join(ctx.workspaceDir, ".guildbotics", "config", "team", "project.yml");
  const readProject = () => JSON.parse(readFileSync(projectFile, "utf-8"));
  const closeTerms = async (name: string) => {
    const terms = page.getByRole("dialog", { name, exact: true });
    await terms.getByRole("button", { name: "Close", exact: true }).click();
    await expect(terms).toHaveCount(0);
  };

  await page.goto("/");
  await expect(page.getByRole("heading", { name: "First setup" })).toBeVisible();

  await test.step("1. Confirm the workspace and describe the project", async () => {
    await expect(
      page.getByRole("link", { name: "Workspace", exact: true, current: "page" }),
    ).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Workspace", exact: true })).toHaveCount(0);
    const description = page.getByLabel("Project description");
    await description.fill("E2E automation workspace");
    const next = page.getByRole("button", { name: "Next", exact: true });
    if (process.env.GUILDBOTICS_SCREENSHOT_PHASE !== "before") {
      await expect(next).toBeEnabled();
      expect((await next.boundingBox())!.y).toBeGreaterThan((await description.boundingBox())!.y);
    }
  });

  await test.step("2. Configure the LLM and AI CLI tool", async () => {
    await page.getByRole("link", { name: "LLM / AI CLI tools", exact: true }).click();
    await page.getByRole("button", { name: "Codex", exact: true }).click();
    await page.getByRole("button", { name: "Configure OpenAI API key" }).click();
    await page.getByLabel("OpenAI API key", { exact: true }).fill("sk-e2e-test-key");
  });

  await test.step("3. Leave chat unused", async () => {
    await page.getByRole("link", { name: "Integrations", exact: true }).click();
    const chat = page.getByRole("combobox", { name: "Chat", exact: true });
    await expect(chat).toHaveValue("Not used");
    await chat.click();
    await expect(page.getByRole("option")).toHaveText(["Not used", "Slack"]);
    await chat.press("Escape");
  });

  await test.step("4. Add an active member", async () => {
    await page.getByRole("link", { name: "Members", exact: true }).click();
    await page.getByRole("button", { name: "Add new member" }).click();
    await page.getByLabel("Member ID").fill("local-agent");
    await page.getByLabel("Display name").fill("Local Agent");
    await expect(page.getByLabel("Speaking style")).not.toHaveValue("");
    await page.getByRole("button", { name: "Add member" }).click();
    const members = page.getByRole("list", { name: "Members", exact: true });
    await expect(members.getByText("Local Agent", { exact: true })).toBeVisible();
  });

  await test.step("5. Create the initial settings and open Service", async () => {
    await page.getByRole("button", { name: "Create initial settings" }).click();
    await closeTerms("OpenAI API terms");
    const created = page.getByRole("alert").filter({ hasText: "Initial settings created" });
    await expect(created).toBeVisible();
    // It stays until closed, over the top right corner of a dialog.
    await created.getByRole("button").click();
    await expect(created).toHaveCount(0);
    await expect(
      page.getByRole("navigation", { name: "Settings sections" }).locator('[aria-current="page"]'),
    ).toBeVisible();
    await page.getByRole("link", { name: "Back", exact: true }).click();
    await expect(page).toHaveURL(/\/service$/);
    await expect(page.getByRole("heading", { name: "Automation", exact: true })).toBeVisible();
    expect(readProject()).toMatchObject({
      language: "en",
      description: "E2E automation workspace",
    });
    expect(readProject().services).toEqual({
      code_hosting_service: { name: "branvil" },
      ticket_service: { name: "branvil" },
    });
    const settings = await ownerApi(ctx, "/config/project");
    expect(settings.ok).toBe(true);
    expect(await settings.json()).toMatchObject({ llm_api_type: "openai", cli_agent: "codex" });
  });

  await test.step("Enable Slack after initial setup", async () => {
    await page.getByRole("link", { name: "Settings", exact: true }).click();
    await page.getByRole("link", { name: "Integrations", exact: true }).click();
    await page.getByRole("combobox", { name: "Chat", exact: true }).click();
    await page.getByRole("option", { name: "Slack", exact: true }).click();
    await closeTerms("Slack terms");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect
      .poll(() => readProject().services)
      .toEqual({
        chat_service: { name: "slack" },
        code_hosting_service: { name: "branvil" },
        ticket_service: { name: "branvil" },
      });
  });

  const memberFile = join(ctx.configDir, "team", "members", "local-agent", "member.yml");
  await page.getByRole("link", { name: "Members", exact: true }).click();
  const editMember = page
    .getByRole("list", { name: "Members", exact: true })
    .getByRole("button", { name: "Edit Local Agent", exact: true });
  const slackTab = page.getByRole("tab", { name: "Slack", exact: true });
  await editMember.click();
  await page.getByRole("tab", { name: "Basic", exact: true }).click();
  await expect(page.getByRole("textbox", { name: "Display name", exact: true })).toHaveValue(
    "Local Agent",
  );
  await slackTab.click();
  await page.getByLabel("Slack Bot token", { exact: true }).fill("xoxb-e2e-test");
  await page.getByLabel("Slack App token", { exact: true }).fill("xapp-e2e-test");
  await page.getByRole("textbox", { name: "Channel", exact: true }).fill("C0123456789");
  await page.getByRole("button", { name: "Add channel", exact: true }).click();
  await page.getByRole("textbox", { name: "Channel", exact: true }).first().fill("random");
  await page.getByRole("button", { name: "Add channel", exact: true }).click();
  if (process.env.GUILDBOTICS_SCREENSHOT_DIR) {
    await page.route("**/-/guildbotics/api/health", async (route) => {
      const response = await route.fetch();
      await route.fulfill({
        response,
        json: { ...(await response.json()), machine_name: "Example device" },
      });
    });
    await page.route("**/-/guildbotics/api/config/providers/slack/verify-tokens", (route) =>
      route.fulfill({
        json: {
          bot_ok: true,
          bot_display_name: "example-bot",
          bot_user_id: "U0123456789",
          workspace: "Example workspace",
          bot_source: "input",
          scopes_ok: true,
          app_token_ok: false,
          app_token_source: "input",
          app_token_error: "invalid_auth",
          channels: [],
        },
      }),
    );
    await page.getByRole("button", { name: "Verify app", exact: true }).click();
    await expect(page.getByText(/rejected by Slack/)).toBeVisible();
    for (const width of [1440, 1024]) {
      await page.setViewportSize({ width, height: 1050 });
      await page.mouse.move(0, 0);
      await page.locator(".workspace").evaluate((el) => el.scrollTo(0, 0));
      await captureRepositoryScreen(page, "setup-slack", width);
    }
  }
  const saveMember = async () => {
    const saved = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === "/-/guildbotics/api/config/members/local-agent" &&
        response.request().method() === "PUT",
    );
    await page.getByRole("button", { name: "Save changes", exact: true }).click();
    expect((await saved).status()).toBe(200);
  };
  await saveMember();
  const member = JSON.parse(readFileSync(memberFile, "utf-8"));
  expect(member.message_channels.map((channel: { chat: object }) => channel.chat)).toEqual([
    { enabled: true, participation: "strict", channel_id: "C0123456789" },
    { enabled: true, participation: "strict", channel_name: "random" },
  ]);
  await page.reload();
  await editMember.click();
  await slackTab.click();
  await expect(page.locator('input[value="C0123456789"]')).toBeVisible();
  await expect(page.locator('input[value="random"]')).toBeVisible();

  // Effort overlay: the settings UI builds typed controls from the descriptor
  // the backend serves for the provider. jsdom can only prove the editor state
  // changed; that a number survives client -> FastAPI -> YAML as a number needs
  // this real stack. Branch coverage stays in the unit / component tests.
  await page.getByRole("link", { name: "LLM / AI CLI tools", exact: true }).click();
  await page.getByRole("button", { name: "Advanced settings", exact: true }).click();

  // Only the top cards change the default provider. Check the dropdown in
  // an added slot, which can use a different provider from the default.
  await expect(page.getByRole("combobox", { name: "LLM provider", exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: "Add LLM slot", exact: true }).click();
  const provider = page.getByRole("combobox", { name: "LLM provider", exact: true });
  const slot = page.locator(".mantine-Card-root").filter({ has: provider }).last();
  await provider.click();
  const providerOption = page.getByRole("option", { name: "Google Gemini", exact: true });
  // The page is still settling while the provider and CLI-tool cards land, and
  // Mantine hides an open dropdown for good the moment floating-ui calls the
  // trigger clipped -- nothing brings it back, so the control keeps saying
  // `aria-expanded="true"` over a list that is not rendered (#427). A dropdown
  // that claims to be open has to still be showing its list after the page
  // moves under it, which is a real-browser measurement jsdom cannot make.
  await page.mouse.wheel(0, 400);
  await page.mouse.wheel(0, -400);
  // floating-ui remeasures on the frames after the scroll, so give the latch
  // its chance to happen before asserting that it did not.
  await page.waitForTimeout(200);
  await expect(providerOption).toBeVisible();
  await providerOption.click();
  await closeTerms("Gemini API terms");
  await slot.getByRole("button", { name: "Customize" }).click();
  await slot.getByLabel("high thinking_budget").fill("4096");
  await slot.getByLabel("low thinking_budget").fill("0");

  // Saving is deliberate: one button writes the basic settings and the advanced
  // editor, and the advanced half is composed against what the basic half just
  // wrote. Nothing reaches disk until it is pressed.
  await page.getByRole("button", { name: "Save", exact: true }).click();

  // Poll until the backend has written the file. The read tolerates a
  // not-yet-written file so the poll can keep waiting.
  const modelFile = join(
    ctx.workspaceDir,
    ".guildbotics",
    "config",
    "intelligences",
    "models",
    "gemini",
    "new_llm_slot.yml",
  );
  const readModelFile = () => {
    try {
      return readFileSync(modelFile, "utf-8");
    } catch {
      return "";
    }
  };
  await expect.poll(readModelFile, { timeout: 15_000 }).toMatch(/"?thinking_budget"?:\s*4096/);
  const modelYaml = readModelFile();
  expect(modelYaml).toMatch(/"?thinking_budget"?:\s*0/);
  // An integer must not arrive quoted; a provider would reject that.
  expect(modelYaml).not.toContain("'4096'");
  if (process.env.GUILDBOTICS_SCREENSHOT_PHASE !== "before") {
    await test.step("Inspect registrations while viewing another workspace", async () => {
      const original = realpathSync.native(ctx.workspaceDir);
      const alternate = realpathSync.native(mkdtempSync(join(ctx.workspaceDir, "alternate-")));
      await page.getByRole("link", { name: "Workspace", exact: true }).click();
      await expect(page).toHaveURL(/\/workspaces\/[^/]+\/setup/);

      const created = await ownerApi(ctx, "/config/init", {
        method: "POST",
        body: JSON.stringify({
          config_dir: join(alternate, ".guildbotics", "config"),
          language: "en",
          description: "Alternate test workspace",
          llm_api_type: "openai",
          cli_agent: "codex",
        }),
      });
      expect(created.ok).toBe(true);
      const alternateName = alternate.split(/[\\/]/).at(-1)!;
      await page.goto(`/workspaces/${encodeURIComponent(alternateName)}/setup?section=project`);
      await expect(page.getByLabel("Project description")).toHaveValue("Alternate test workspace");
      await page.getByRole("link", { name: "Machines", exact: true }).click();
      await page
        .locator(".machine-setting-row")
        .filter({ hasText: "Hub" })
        .first()
        .getByRole("button")
        .click();
      await page.getByText("Advanced settings", { exact: true }).click();
      const list = page.getByRole("list", { name: "Managed data locations" });
      const alternateRow = list.getByRole("listitem").filter({ hasText: alternate });
      await expect(
        list.getByRole("button", { exact: true, name: `Remove registration for ${original}` }),
      ).toBeDisabled();
      const remove = alternateRow.getByRole("button", {
        name: `Remove registration for ${alternate}`,
      });
      await remove.click();
      await page.getByRole("button", { name: "Confirm removal" }).click();
      await expect(alternateRow).toHaveCount(0);
    });
  }
});

test("one entry opens both screens and the machine settings API", async ({ page, context }) => {
  await expect.poll(async () => (await page.request.get("/api/v1/session")).status()).toBe(200);
  const gb = await (await page.request.get("/-/guildbotics/api/session")).json();
  const bv = await (await page.request.get("/api/v1/session")).json();
  expect(bv.me.kind).toBe("owner");
  expect(bv.csrf).toBe(gb.csrf);
  const write = (csrf: string) =>
    page.request.post("/api/v1/workspaces", {
      headers: { "x-guildbotics-csrf": csrf },
      data: { name: "shared-session" },
    });
  expect((await write("wrong")).status()).toBe(403);
  expect((await write(bv.csrf)).status()).toBe(201);
  const link = await (
    await page.request.post("/-/guildbotics/api/session/links", {
      headers: { "x-guildbotics-csrf": bv.csrf },
      data: { next: "/" },
    })
  ).json();
  expect(new URL(link.url).pathname).toBe("/enter");
  await context.clearCookies();
  await page.goto(link.url);
  await expect(page).toHaveURL(/\/(?:members|setup)$/);
  await page.goto("/workspaces/shared-session/task-flow");
  await expect(
    page.getByRole("heading", { name: /^(Ticket management|チケット管理)$/ }),
  ).toBeVisible();
  expect((await page.request.get("/-/guildbotics/api/machines")).status()).toBe(200);
  await page.goto("/");
  expect((await page.request.get("/-/guildbotics/api/session")).status()).toBe(200);
  expect(
    (await page.request.post("/api/v1/session", { data: { code: "old-code" } })).status(),
  ).toBe(405);
});

test("creates a named workspace, moves its data and deletes only the registration and name", async ({
  page,
}) => {
  const ctx = readStackContext("setup");
  const name = "storage-example";
  await page.locator("#workspace-switch").click();
  await page.getByRole("option", { name: "+ New workspace…" }).click();
  const create = page.getByRole("dialog");
  await create.getByRole("textbox", { name: "Name" }).fill(name);
  await create.getByRole("button", { name: "Create", exact: true }).click();
  await expect(page).toHaveURL(/\/workspaces\/storage-example\/task-flow/);
  const settings = "/workspaces/" + name + "/setup?section=project";
  await page.goto(settings);
  await page.getByText("Advanced settings", { exact: true }).click();
  const source = await page
    .getByText("Data location on the Hub")
    .locator("..")
    .locator("p")
    .last()
    .innerText();
  const init = await ownerApi(ctx, "/config/init", {
    method: "POST",
    headers: { "X-GuildBotics-Workspace": name },
    body: JSON.stringify({
      config_dir: join(source, ".guildbotics", "config"),
      language: "en",
      description: "Example for relocation",
    }),
  });
  expect(init.ok).toBe(true);
  await page.reload();
  await expect(page.getByLabel("Project description")).toHaveValue("Example for relocation");
  await page.getByText("Advanced settings", { exact: true }).click();
  const destination = join(realpathSync.native(ctx.homeDir), "storage-example");
  await page.getByRole("button", { name: "Change", exact: true }).click();
  await page.getByLabel("Data destination").fill(destination);
  const change = page.getByRole("button", { name: "Move", exact: true });
  await change.click();
  const moving = page.waitForResponse((response) => response.url().endsWith("/workspace/storage"));
  await page.getByRole("dialog").getByRole("button", { name: "Move" }).click();
  expect((await moving).status()).toBe(200);
  await expect(page.getByText(destination, { exact: true })).toBeAttached();
  await expect(page.getByLabel("Project description")).toHaveValue("Example for relocation");
  await page.locator("#workspace-switch").click();
  await page.getByRole("option", { name: "Manage workspaces" }).click();
  page.once("dialog", async (dialog) => {
    expect(dialog.message()).toContain(destination);
    await dialog.accept();
  });
  await page.getByRole("button", { name: "Actions for " + name }).click();
  await page.getByRole("menuitem", { name: "Delete " + name }).click();
  await expect(page).not.toHaveURL(/storage-example/);
  expect(
    readFileSync(join(destination, ".guildbotics", "config", "team", "project.yml"), "utf8"),
  ).toContain("Example for relocation");
});

// The stack has a selected folder. Start without it, then use the real creation and setup APIs.
for (const width of process.env.GUILDBOTICS_SCREENSHOT_DIR ? [1440, 1024] : [1024]) {
  test(`creates the first workspace and continues setup at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    const name = "example-" + width;
    await page.route("**/-/guildbotics/api/config/status", (route) =>
      route.request().headers()["x-guildbotics-workspace"]
        ? route.continue()
        : route.fulfill({
            json: { workspace: null, project_file_exists: false, branvil_available: true },
          }),
    );
    // Keep the other journeys' workspaces out of the list even when creation refreshes it.
    await page.route(/\/api\/v1\/workspaces(\?.*)?$/, async (route) => {
      const response = await route.fetch();
      const list = await response.json();
      list.items = list.items.filter((item: { name: string }) => item.name === name);
      await route.fulfill({ response, json: list });
    });
    await page.route("**/-/guildbotics/api/health", (route) =>
      route.fulfill({ json: { machine_name: "Example device" } }),
    );
    await page.goto("/setup");
    await expect(page.getByRole("heading", { name: "First setup" })).toBeVisible();
    await captureRepositoryScreen(page, "setup-empty", width);
    if (process.env.GUILDBOTICS_SCREENSHOT_PHASE === "before") return;
    await page.getByRole("button", { name: "New workspace" }).click();
    const dialog = page.getByRole("dialog", { name: "New workspace" });
    await dialog.getByRole("textbox", { name: "Name" }).fill("example-workspace-".repeat(5));
    await dialog.getByRole("button", { name: "Create", exact: true }).click();
    await expect(dialog.getByRole("alert")).toBeVisible();
    await captureRepositoryScreen(page, "setup-error", width);
    await dialog.getByRole("textbox", { name: "Name" }).fill(name);
    await dialog.getByRole("button", { name: "Create", exact: true }).click();
    await expect(page).toHaveURL("/workspaces/" + name + "/setup");
    await page.getByLabel("Project description").fill("Example");
    await expect(page.getByRole("button", { name: "Next", exact: true })).toBeEnabled();
    await page.getByText("Advanced settings", { exact: true }).click();
    await captureRepositoryScreen(page, "setup-model", width);
  });
}
