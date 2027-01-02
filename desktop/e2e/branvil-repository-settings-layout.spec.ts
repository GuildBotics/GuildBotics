import { expectEditorAligned } from "./setting-editor";
import { expect, type Page } from "@playwright/test";
import { captureRepositoryScreen } from "./repository-screenshot";
import { test } from "./stack-context";

const settings = "/workspaces/acme/settings/repositories";

async function capture(page: Page, name: string) {
  const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
  const workspace = page.locator(".workspace");
  for (const width of [1440, 1024]) {
    await page.setViewportSize({ width, height: 1000 });
    if (phase === "after") {
      await expect.poll(() => workspace.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
    }
    await workspace.evaluate((node) => node.scrollTo(0, 0));
    const screenshotStyle = await page.addStyleTag({
      content: `
        .shell { height: auto; min-height: 100vh; overflow: visible; }
        .workspace { overflow: visible; }
        [aria-label="Warnings"], [aria-label="System health alerts"] { display: none; }
      `,
    });
    await captureRepositoryScreen(page, `${name}-${phase}`, width);
    await screenshotStyle.evaluate((node) => node.remove());
  }
}

const phase = process.env.GUILDBOTICS_SCREENSHOT_PHASE;
const captureEnabled = Boolean(phase && process.env.GUILDBOTICS_SCREENSHOT_DIR);

async function useSyntheticMachineName(page: Page) {
  await page.route("**/-/guildbotics/api/health", async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      response,
      json: { ...(await response.json()), machine_name: "Test Hub" },
    });
  });
}

test("captures the empty repository list and creation form", async ({ page }) => {
  test.skip(!captureEnabled, "Comparison capture only");
  await useSyntheticMachineName(page);
  const longWorkspace = "creative-studio-for-research-and-tooling";
  await page.route("**/api/v1/workspaces?**", async (route) => {
    const response = await route.fetch();
    const workspaces = await response.json();
    await route.fulfill({
      response,
      json: { ...workspaces, items: [...workspaces.items, { name: longWorkspace, lanes: [] }] },
    });
  });
  await page.goto(`/workspaces/${longWorkspace}/settings/repositories`);
  await expect(page.getByText("No repositories yet.")).toBeVisible();
  await page.getByRole("button", { name: "Create repository" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await capture(page, "repository-empty-and-create");
});

test("captures the repository editor and upstream failure", async ({ page }) => {
  test.skip(!captureEnabled, "Comparison capture only");
  await useSyntheticMachineName(page);

  await page.route("**/api/v1/repos?**", async (route) => {
    const response = await route.fetch();
    const repos = await response.json();
    const [demo] = repos.items;
    await route.fulfill({
      response,
      json: {
        ...repos,
        items: [
          {
            ...demo,
            upstream: {
              provider: "github",
              host: "GitHub",
              repository: "example/demo",
              url: "https://github.com/example/demo",
              reader: { member: "reader", chosen: true },
              following: { tip: null, checked_at: "2026-12-02T12:00:00Z", error: "Unavailable" },
            },
          },
          ...["integration-tests", "preview", "release-automation"].map((name) => ({
            ...demo,
            ci_network: true,
            archived: name === "preview",
            path: `acme/${name}`,
          })),
        ],
      },
    });
  });
  await page.route("**/api/v1/members?**", async (route) => {
    const response = await route.fetch();
    const members = await response.json();
    await route.fulfill({
      response,
      json: {
        ...members,
        items: [
          ...members.items,
          {
            name: "reader",
            display_name: "Morgan Chen",
            kind: "agent",
            accounts: [{ provider: "github", login: "reader" }],
          },
        ],
      },
    });
  });
  await page.goto(settings);
  await expect(page.getByText("acme/preview", { exact: true })).toBeVisible();
  await capture(page, "repository-list");
  await page
    .getByRole("listitem")
    .filter({ hasText: "acme/demo" })
    .getByRole("button", { name: "Edit acme/demo", exact: true })
    .click();
  await capture(page, "repository-basics");
  await page.getByRole("tab", { name: "CI", exact: true }).click();
  await capture(page, "repository-ci");
  await page.getByRole("switch", { name: /^Publish releases to GitHub/ }).click();
  await capture(page, "repository-preview");
  await page.getByRole("switch", { name: /^Publish releases to GitHub/ }).click();
  await page.getByRole("switch", { name: /^Land automatically/ }).click();
  await page.getByRole("tab", { name: "Upstream" }).click();
  await expect(
    page.getByTitle("Morgan Chen", { exact: true }).filter({ visible: true }),
  ).toBeVisible();
  await capture(page, "repository-upstream");
});

test("captures notification settings and the settings layout model", async ({ page }) => {
  test.skip(!captureEnabled, "Comparison capture only");
  await useSyntheticMachineName(page);

  await page.route("**/api/v1/admin/webhook", (route) =>
    route.fulfill({ json: { set: true, host: "hooks.example.test", problem: "Synthetic error" } }),
  );
  await page.goto("/workspaces/acme/setup?section=integrations");
  await expect(page.getByText("Set (hooks.example.test)")).toBeVisible();
  await capture(page, "integrations");

  await page.goto("/workspaces/acme/setup?section=environment");
  await expect(page.getByRole("rowheader", { name: "Base image" })).toBeVisible();
  await capture(page, "repository-settings-model");
});

test("saves repository settings from different tabs and keeps Save in view", async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 650 });
  await page.goto(settings);
  const repo = page.getByRole("listitem").filter({ hasText: "acme/demo" });
  await repo.getByRole("button", { name: "Edit acme/demo", exact: true }).click();
  const editor = repo.getByRole("region", { name: "acme/demo" });
  const save = editor.getByRole("button", { name: "Save", exact: true });
  await expect(save).toBeDisabled();
  await expectEditorAligned(editor, repo.locator(".setting-row-summary"));
  await editor.getByRole("tab", { name: "CI", exact: true }).click();
  const approvals = editor.getByRole("textbox", { name: "Required approvals" });
  await approvals.fill("2");
  await editor.getByRole("textbox", { name: /Automatic re-review limit/ }).scrollIntoViewIfNeeded();
  await expect(save).toBeInViewport();
  await editor.getByRole("tab", { name: "Labels", exact: true }).click();
  const labels = editor.getByRole("combobox", { name: "Ticket labels" });
  await labels.fill("layout");
  await labels.press("Enter");
  await expect(editor.getByRole("tab", { name: /CI.*Unsaved/ })).toBeVisible();
  await expect(editor.getByRole("tab", { name: /Labels.*Unsaved/ })).toBeVisible();
  await save.click();
  await expect(editor.getByText("Saved.", { exact: true })).toBeVisible();
  await page.reload();
  await repo.getByRole("button", { name: "Edit acme/demo", exact: true }).click();
  await editor.getByRole("tab", { name: "CI", exact: true }).click();
  await expect(approvals).toHaveValue("2");
  await editor.getByRole("tab", { name: "Labels", exact: true }).click();
  await expect(editor.getByText("layout", { exact: true })).toBeVisible();
});

test("uses the saved repository schedule on the releases page", async ({ page }) => {
  const releases = "/workspaces/acme/repos/demo/releases";
  await page.goto(releases);
  await expect(page.getByRole("heading", { name: "Release method" })).toBeVisible();
  await expect(page.getByText(/Manual releases only/)).toBeVisible();
  if (captureEnabled) await capture(page, "method");
  await page.getByRole("link", { name: "Change release method" }).click();
  await page.getByRole("switch", { name: "Automatic releases" }).click();
  const times = page.getByLabel("Release times");
  await expect(times).not.toHaveAttribute("aria-invalid", "true");
  await expect(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
  if (captureEnabled) await capture(page, "empty");
  await times.fill("09:00,");
  await expect(times).toHaveAttribute("aria-invalid", "true");
  await expect(page.getByText(/Use 09:00 or/)).toBeVisible();
  await times.fill("09:00, *:30");
  await page.getByLabel("Release time zone").fill("Asia/Tokyo");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved.", { exact: true })).toBeVisible();
  await page.goto(releases);
  await expect(
    page.getByText(/every day at 09:00, every hour at minute 30 .Asia\/Tokyo/),
  ).toBeVisible();
  await expect(page.getByRole("heading", { name: "Release method" })).toBeVisible();
  await expect(page.getByText(/Next automatic release/)).toBeVisible();

  await page.getByRole("link", { name: "Change release method" }).click();
  const automatic = page.getByRole("switch", { name: "Automatic releases" });
  await automatic.click();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved.", { exact: true })).toBeVisible();
  await automatic.click();
  await expect(times).toHaveValue("");
});
