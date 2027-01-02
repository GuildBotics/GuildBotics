import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { readStackContext, test } from "./stack-context";
import { expect, type Page } from "@playwright/test";

async function closeJevTerms(page: Page) {
  const terms = page.getByRole("dialog", { name: "Jev terms", exact: true });
  await terms.getByRole("button", { name: "Close", exact: true }).click();
  await expect(terms).toHaveCount(0);
}

// Credentials use the isolated stack's fake keychain. Assignment persistence
// and the section save go through the real API. No model call is needed.
test("uses the common brain assignment for chat judgment and restores it after reload", async ({
  page,
}) => {
  // A nonempty existing mapping does not inherit newly added template features.
  const ctx = readStackContext("configured");
  writeFileSync(
    join(ctx.configDir, "intelligences", "brain_mapping.yml"),
    "default:\n  kind: model\n  model: default\n",
  );
  await page.goto("/setup?section=intelligence&advanced=intelligence");
  const card = page.locator("#decision-settings");
  await expect(card.getByText("Chat judgment engine", { exact: true })).toBeVisible();
  await expect(card.getByRole("combobox")).toHaveCount(2);
  await expect(card.getByRole("combobox").nth(0)).toHaveValue("");
  for (const title of ["LLM & Models", "AI CLI Tools"]) {
    expect(
      await page
        .getByText(title, { exact: true })
        .last()
        .evaluate(
          (node) =>
            !!(
              node.compareDocumentPosition(document.getElementById("decision-settings")!) &
              Node.DOCUMENT_POSITION_FOLLOWING
            ),
        ),
    ).toBe(true);
  }
  await expect(page.getByText("Environment declaration", { exact: true })).toHaveCount(0);
  await expect(card.getByLabel("Jev API key", { exact: true })).toHaveCount(0);
  const row = card;
  await row.getByRole("combobox").nth(0).click();
  await page.getByRole("option", { name: "Jev", exact: true }).click();
  await closeJevTerms(page);
  await expect(card.getByRole("combobox")).toHaveCount(1);
  await expect(
    card.getByText("Uses jev-latest (latest official release).", { exact: true }),
  ).toBeVisible();
  await card.getByLabel("Jev API key", { exact: true }).fill("synthetic-e2e-jev-key");
  await expect(card.getByRole("button", { name: /Save Jev|Check saved/ })).toHaveCount(0);
  const inputWidth = await card
    .getByLabel("Jev API key", { exact: true })
    .evaluate((el) => el.getBoundingClientRect().width);
  const cardWidth = await card.evaluate((el) => el.getBoundingClientRect().width);
  expect(inputWidth).toBeGreaterThan(cardWidth * 0.8);
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();
  await page.reload();
  await expect(row.getByRole("combobox").nth(0)).toHaveValue("Jev");
  await expect(card.getByRole("combobox")).toHaveCount(1);
  await expect(card.getByLabel("Jev API key", { exact: true })).toHaveValue("");
  await expect(card.getByLabel("Jev API key", { exact: true })).toHaveAttribute(
    "placeholder",
    "••••••••••••",
  );
  // A save with a blank field must retain the stored credential.
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved", { exact: true })).toBeVisible();
  await page.reload();
  await expect(card.getByLabel("Jev API key", { exact: true })).toHaveAttribute(
    "placeholder",
    "••••••••••••",
  );
});

for (const width of [1440, 1024]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`captures judgment notices at ${width}px in ${scheme}`, async ({ page }) => {
      const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
      const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
      test.skip(!phase || !directory, "Set the screenshot phase and output directory");
      const dest = join(directory!, phase!);
      mkdirSync(dest, { recursive: true });
      const ctx = readStackContext("configured");
      writeFileSync(
        join(ctx.configDir, "intelligences", "brain_mapping.yml"),
        "default:\n  kind: model\n  model: default\n",
      );
      await page.setViewportSize({ width, height: 1050 });
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await page.route("**/intelligences/decisions/options", (route) =>
        route.fulfill({ status: 503, json: { code: "unavailable", message: "Example" } }),
      );
      await page.goto("/setup?section=intelligence&advanced=intelligence");
      const card = page.locator("#decision-settings");
      await expect(card.getByRole("alert")).toBeVisible();
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
      await card.scrollIntoViewIfNeeded();
      const capture = (name: string) =>
        page.screenshot({
          path: join(dest, `judgment-${name}-${width}-${scheme}.png`),
          animations: "disabled",
          caret: "hide",
          style:
            '[aria-label="System health alerts"], [aria-label="Warnings"] { display: none !important; }',
          mask: [
            page.locator(".secret, .mantine-PasswordInput-input, input[value^='/']"),
            page.getByLabel(/Private key|秘密鍵/),
            page.getByText(/\/(?:tmp|home|Users|Volumes|private|root)\//),
            page.getByText(/GuildBotics server is running on/i),
          ],
        });
      await capture("warning");
      await card.getByRole("combobox").first().click();
      await page.getByRole("option", { name: "Jev", exact: true }).click();
      await closeJevTerms(page);
      await expect(card.getByRole("alert")).toBeVisible();
      await expect(card.getByLabel("Jev API key", { exact: true })).toBeVisible();
      await capture("failure");
      if (phase === "after" && width === 1024) {
        const session = await page.context().newCDPSession(page);
        for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
          await session.send("Emulation.setEmulatedVisionDeficiency", { type });
          await capture(`failure-${type}`);
        }
        await session.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
        await session.detach();
      }
    });
  }
}
