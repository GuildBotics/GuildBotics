import { existsSync, mkdirSync, readFileSync, unlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { expect, type Page } from "@playwright/test";

import { ownerApi, readStackContext, test } from "./stack-context";

// Journey ④: Command editor against the REAL backend.
//
// The "configured" harness pre-seeds a temp workspace (project + one active
// member). This journey opens the command editor, creates a new Markdown
// command, edits and saves its source through the REAL `/commands/files`
// endpoints, asserts the edited source reached disk, and finally deletes the
// command so the file leaves the workspace again.
//
// Every command runs in the isolated agent environment, which this stack's
// device cannot hold (see start-stack.mjs): the command's requirements, read
// from the REAL backend, refuse the run before it starts, and say why.

// Every line starts at column 0 on purpose: the editor keeps the previous
// line's indentation when Enter is typed, so an indented block (such as a
// nested `inputs:` mapping) would push the closing `---` and the body out of
// column 0 and leave the frontmatter unterminated. The `message` input keeps
// its default `optional` policy, which the run does not need to fill in.
const SOURCE = ["---", "name: E2E note", "brain: none", "---", "E2E marker body"].join("\n");

test("creates, edits and saves a shared command, and says why it cannot run here", async ({
  page,
}) => {
  const ctx = readStackContext("configured");

  await page.clock.install();
  const stream = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/api/v1/events" && response.ok(),
  );
  await page.goto("/workspaces/acme/commands");
  await stream;
  await expect(page.getByRole("heading", { name: "Commands" })).toBeVisible();

  // The assistant is a drawer, as on the diagnostics screen: the editor owns
  // the full width until it is asked for, and closing it hands the width back.
  await expect(page.getByRole("region", { name: "AI assistant" })).toBeHidden();
  await page.getByRole("button", { name: "Ask AI" }).click();
  await expect(page.getByRole("region", { name: "AI assistant" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("region", { name: "AI assistant" })).toBeHidden();

  // Create a new Markdown command through the dialog.
  await page.getByRole("button", { name: "New command" }).click();
  await expect(page.getByRole("textbox", { name: "What should this command do?" })).toBeVisible();
  await page.getByText("Create myself", { exact: true }).click();
  await page.getByRole("textbox", { name: "Command name" }).fill("e2e-note");
  await page.getByRole("button", { name: "Create" }).click();

  // The editor loads the new file (its path row shows the shared location).
  await expect(page.getByText(/commands\/e2e-note\.md$/)).toBeVisible({ timeout: 30_000 });

  // Replace the source with a deterministic brain:none command.
  const editor = page.locator(".cm-content");
  await editor.click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type(SOURCE);

  await expect(page.getByText("Unsaved changes")).toBeVisible();
  await page.getByRole("link", { name: "Logs", exact: true }).click();
  const guard = page.getByRole("dialog", { name: "Unsaved changes" });
  await guard.getByRole("button", { name: "Cancel" }).click();
  await expect(guard).toBeHidden();
  await expect(editor).toContainText("E2E marker body");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();

  // Browser-preview mode cannot expose native dropped paths, but it exercises
  // the other half of the attachment contract: a pasted clipboard image is
  // persisted by the REAL Local API in GuildBotics' own storage (under the
  // stack's own HOME), which no microVM writes, and its path, as the
  // environment spells it, enters the message.
  const message = page.getByRole("textbox", { name: "Input text" });
  await message.evaluate((element) => {
    const clipboard = new DataTransfer();
    clipboard.items.add(new File(["e2e-image"], "clipboard.png", { type: "image/png" }));
    element.dispatchEvent(
      new ClipboardEvent("paste", {
        bubbles: true,
        cancelable: true,
        clipboardData: clipboard,
      }),
    );
  });
  await expect(message).toHaveValue(
    /[/\\]\.guildbotics[/\\]data[/\\]command_inputs[/\\][a-f0-9]{32}[/\\]clipboard\.png$/,
  );
  const pastedImage = await message.inputValue();
  const storedPath = pastedImage.match(/[/\\]([a-f0-9]{32})[/\\](clipboard\.png)$/);
  expect(storedPath).not.toBeNull();
  const [, uploadId, name] = storedPath as RegExpMatchArray;
  const storedImage = join(ctx.homeDir, ".guildbotics", "data", "command_inputs", uploadId, name);
  expect(readFileSync(storedImage, "utf-8")).toBe("e2e-image");

  // The run is refused on this device, in the words the environment's
  // status gives.
  await expect(page.getByText(/^Isolated environment: .+/)).toBeVisible({ timeout: 30_000 });
  await expect(page.getByRole("button", { name: "Save and run" })).toBeDisabled();

  // The edited source actually reached disk, byte for byte: an editor that
  // reformats what was typed (auto-indent, bracket closing) would break the
  // frontmatter and must fail here with a readable diff.
  const commandFile = join(ctx.configDir, "commands", "e2e-note.md");
  expect(readFileSync(commandFile, "utf-8")).toBe(SOURCE);

  // A command requested from outside this page reaches the real runtime and
  // records the failure. The signed-in tab re-reads its list on the stream.
  await expect(page.getByText("No command result yet.")).toBeVisible();
  const requested = await ownerApi(ctx, "/commands/run", {
    method: "POST",
    headers: { "X-GuildBotics-Workspace": "acme" },
    body: JSON.stringify({ command: "e2e-note" }),
  });
  expect(requested.status).toBe(400);
  const selectedTrace = (await requested.json()).context.trace_id;
  expect(selectedTrace).toBeTruthy();
  await expect(
    page.locator(".command-run-meta").getByText("Failed", { exact: true }),
  ).toBeVisible();

  // A newer run for a different command cannot replace this result.
  writeFileSync(join(ctx.configDir, "commands", "e2e-note-other.md"), SOURCE);
  const other = await ownerApi(ctx, "/commands/run", {
    method: "POST",
    headers: { "X-GuildBotics-Workspace": "acme" },
    body: JSON.stringify({ command: "e2e-note-other" }),
  });
  expect(other.status).toBe(400);
  const otherTrace = (await other.json()).context.trace_id;
  expect(otherTrace).toBeTruthy();
  expect(otherTrace).not.toBe(selectedTrace);
  // Let the debounced editor selection persist even on a fast backend.
  await page.clock.fastForward(1_000);
  await page.reload();
  await expect(
    page.locator(".command-run-meta").getByText("Failed", { exact: true }),
  ).toBeVisible();
  await expect(page.locator(".command-run-meta")).toContainText("Local Agent");
  await page.getByRole("tab", { name: "Output" }).click();
  const raw = page.getByText("Developer details", { exact: true }).locator("..");
  await expect(raw.locator("pre")).toBeHidden();
  await raw.locator("summary").click();
  await expect(raw.locator("pre")).toContainText(selectedTrace);
  unlinkSync(join(ctx.configDir, "commands", "e2e-note-other.md"));

  // Deleting through the confirm dialog removes the real file from the
  // workspace, not just the entry in the list.
  await page.getByRole("button", { name: "Delete" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Delete" }).click();
  await expect(page.getByRole("dialog")).toBeHidden({ timeout: 30_000 });
  await expect.poll(() => existsSync(commandFile), { timeout: 30_000 }).toBe(false);
});

const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
const screenshotDir = process.env.GUILDBOTICS_SCREENSHOT_DIR;

async function prepareReviewPage(page: Page, width: number, scheme: "light" | "dark") {
  await page.setViewportSize({ width, height: 1000 });
  await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
  await page.route("**/-/guildbotics/api/health", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), machine_name: "Example device" },
    });
  });
}

for (const width of [1440, 1024]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`capture command editor at ${width}px in ${scheme}`, async ({ page }) => {
      test.skip(!phase || !screenshotDir, "Set the screenshot phase and output directory");
      const dir = join(screenshotDir!, phase!);
      mkdirSync(dir, { recursive: true });
      const openScreen = async (path: string) => {
        await page.goto(`/workspaces/acme/${path}`);
        await page.addStyleTag({
          content:
            '[aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
        });
      };
      const capture = (screen: string) =>
        page.screenshot({
          path: join(dir, `${screen}-${width}-${scheme}.png`),
          animations: "disabled",
          caret: "hide",
          maskColor: "#808080",
          mask: [
            page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
            page.getByLabel(/Private key|秘密鍵/),
            page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
            page.getByText(/GuildBotics server is running on/i),
          ],
        });

      await prepareReviewPage(page, width, scheme);
      const ctx = readStackContext("configured");
      const command = "review-example";
      mkdirSync(join(ctx.configDir, "commands"), { recursive: true });
      writeFileSync(join(ctx.configDir, "commands", `${command}.md`), SOURCE);
      await page.route("**/execution-status?*", async (route) => {
        const response = await route.fetch();
        const status = await response.json();
        const requirements = status.requirements.map(
          (requirement: { kind: string; message: string }) =>
            requirement.kind === "environment"
              ? { ...requirement, message: "The isolated environment is not ready on this device." }
              : requirement,
        );
        await route.fulfill({ response, json: { ...status, requirements } });
      });
      await openScreen(`commands?command=${command}`);
      await expect(page.locator(".cm-content")).toContainText("E2E marker body");
      const blocked = page.getByText(/^Isolated environment: .+/);
      await expect(blocked).toBeVisible();
      if (phase === "after") {
        const run = page.getByRole("button", { name: "Save and run" });
        await expect(run).toBeInViewport();
        await expect(page.getByRole("textbox", { name: "Input text" })).toBeInViewport();
        await expect(blocked).toBeInViewport();
        const session = await page.context().newCDPSession(page);
        for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
          await session.send("Emulation.setEmulatedVisionDeficiency", { type });
          await expect(blocked).toBeVisible();
        }
        await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
        await session.detach();
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
      await capture("commands");

      await page.route("**/commands/author", async (route) => {
        const request = route.request().postDataJSON();
        await route.fulfill({
          json: {
            trace_id: "example-trace",
            action: "propose_changes",
            message: "The revised command prints a clearer message.",
            changes: [
              {
                operation: "update",
                command,
                format: "markdown",
                relative_path: `${command}.md`,
                content: SOURCE.replace("E2E marker body", "Write a brief status update."),
                file_id: request.file_id,
                expected_revision: request.revision,
              },
            ],
          },
        });
      });
      await page.getByRole("button", { name: "Ask AI" }).click();
      await page
        .getByRole("textbox", { name: "Message to AI assistant" })
        .fill("Make the output clearer");
      await page.getByRole("button", { name: "Send" }).click();
      const proposal = page.getByRole("region", { name: "Proposed command changes" });
      await expect(proposal.getByRole("button", { name: "Apply changes" })).toBeVisible();
      if (phase === "after") {
        await expect(
          page.getByRole("dialog").getByRole("region", {
            name: "Proposed command changes",
          }),
        ).toBeVisible();
      }
      await capture("proposal");
      if (phase === "after") {
        await proposal.getByRole("button", { name: "Discard" }).click();
        await expect(proposal).toBeHidden();
        await expect(page.locator(".cm-content")).toContainText("E2E marker body");
      }

      await openScreen("diagnostics?tab=executions");
      await expect(page.getByRole("heading", { name: "Logs", exact: true })).toBeVisible();
      await page.waitForLoadState("networkidle");
      await capture("diagnostics");

      if (phase !== "after" || width !== 1024 || scheme !== "light") return;

      await page.route("**/commands/files", (route) => route.fulfill({ json: { files: [] } }));
      await openScreen("commands");
      await expect(page.getByText("No commands yet")).toBeVisible();
      await expect(page.getByRole("button", { name: "New command" })).toHaveCount(1);
      await capture("empty");
      await page.unroute("**/commands/files");

      const longCommand = "review-example-with-a-long-name-for-a-detailed-workspace-report";
      for (let index = 1; index <= 12; index++) {
        writeFileSync(join(ctx.configDir, "commands", `review-${index}.md`), SOURCE);
      }
      writeFileSync(
        join(ctx.configDir, "commands", `${longCommand}.md`),
        SOURCE.replace(
          "E2E note",
          "Weekly summary with the full workspace build and verification history",
        ),
      );
      await openScreen(`commands?command=${longCommand}`);
      const selection = page.getByRole("combobox", { name: "Command to edit" });
      await expect(selection).toHaveValue(new RegExp(longCommand));
      await selection.fill("");
      await expect(page.getByRole("option").nth(13)).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
      await capture("many-commands");
      await page.keyboard.press("Escape");

      await page.route(/\/commands\/files\/[^/]+$/, (route) => {
        if (route.request().method() !== "PUT") return route.continue();
        return route.fulfill({
          status: 409,
          json: {
            code: "command_file_changed",
            message: "The file was changed by another editor.",
          },
        });
      });
      const editor = page.locator(".cm-content");
      await editor.press("End");
      await page.keyboard.type(" edited");
      const run = page.getByRole("button", { name: "Save and run" });
      await run.click();
      await expect(page.getByText("File changed elsewhere")).toHaveCount(1);
      await expect(page.getByText("File changed elsewhere")).toBeInViewport();
      await capture("save-conflict");
    });
  }
}
