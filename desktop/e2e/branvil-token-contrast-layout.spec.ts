// Use the built app so these checks cover both Mantine's variables and the compiled CSS.
import { readFileSync } from "node:fs";
import { expect } from "@playwright/test";
import { test } from "./stack-context";

type Pair = { foreground: string; background: string; minimum: number; overlay?: string };
function against(foreground: string, backgrounds: string[], minimum: number): Pair[] {
  return backgrounds.map((background) => ({ foreground, background, minimum }));
}

const surfaces = ["--color-bg-base", "--color-bg-panel", "--color-bg-panel-subtle"];
const textSurfaces = [
  ...surfaces,
  "--color-brand-bg-subtle",
  "--color-info-bg",
  "--color-bg-muted",
];
const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
const toneBackgrounds = new Set(
  [...css.matchAll(/--color-([\w-]+)-bg:/g)].map((match) => match[1]),
);
const tones = [...css.matchAll(/--color-([\w-]+)-text:/g)]
  .map((match) => match[1])
  .filter((tone) => toneBackgrounds.has(tone));
const series = Array.from({ length: 6 }, (_, i) => `--color-series-${i + 1}`);
const pairs = [
  ...against("--mantine-color-dimmed", textSurfaces, 4.5),
  {
    foreground: "--mantine-color-dimmed",
    background: "--color-bg-panel",
    overlay: "--color-bg-hover-subtle",
    minimum: 4.5,
  },
  ...against("--mantine-color-anchor", textSurfaces, 4.5),
  ...against("--color-text-subtle", textSurfaces, 4.5),
  ...against("--color-brand", ["--color-brand-bg-subtle"], 4.5),
  ...against("--color-brand-text", ["--color-bg-panel", "--color-brand-bg-subtle"], 4.5),
  ...against("--color-tooltip-text", ["--color-tooltip-bg"], 4.5),
  ...against(
    "--color-text-main",
    ["--color-success-bg", "--color-danger-bg", "--color-bg-muted"],
    4.5,
  ),
  ...against("--color-text-subtle", ["--color-success-bg", "--color-danger-bg"], 4.5),
  // The diff signs and stale review marks use the base tone on these surfaces.
  ...against("--color-success", ["--color-success-bg", "--color-bg-base"], 4.5),
  ...against("--color-danger", ["--color-danger-bg", "--color-bg-base"], 4.5),
  ...against("--color-text-muted", textSurfaces, 4.5),
  ...against("--color-text-main", ["--color-brand-bg-subtle"], 4.5),
  ...tones.flatMap((tone) => against(`--color-${tone}-text`, [`--color-${tone}-bg`], 4.5)),
  ...["success", "warning", "danger", "info"].flatMap((tone) =>
    against(`--color-${tone}-text`, textSurfaces, 4.5),
  ),
  ...against(
    "--mantine-color-white",
    ["--mantine-color-teal-filled", "--mantine-color-teal-filled-hover"],
    4.5,
  ),
  ...against("--color-text-muted", surfaces, 3),
  ...against("--color-danger-text", surfaces, 3),
  ...surfaces.map((background): Pair => ({
    foreground: "--color-text-main",
    background,
    overlay: "--color-bg-hover",
    minimum: 4.5,
  })),
  ...surfaces.map((background): Pair => ({
    foreground: "--color-text-muted",
    background,
    overlay: "--color-bg-hover",
    minimum: 3,
  })),
  ...against(
    "--color-control-border",
    [
      ...surfaces,
      "--color-bg-sidebar",
      "--color-brand-bg-subtle",
      "--color-info-bg",
      "--mantine-color-default",
    ],
    3,
  ),
  {
    foreground: "--color-control-border",
    background: "--mantine-color-default",
    overlay: "--mantine-color-default-hover",
    minimum: 3,
  },
  ...against("--color-brand", [...surfaces, "--color-brand-bg-subtle"], 3),
  ...against("--color-danger", ["--color-bg-panel", "--color-bg-panel-subtle"], 3),
  ...against(
    "--color-success",
    ["--color-bg-panel", "--color-bg-panel-subtle", "--color-bg-sidebar", "--color-brand-bg-subtle"],
    3,
  ),
  ...against(
    "--color-warning",
    [...surfaces, "--color-bg-sidebar", "--color-brand-bg-subtle", "--color-warning-bg"],
    3,
  ),
  // A meter's fill keeps its meaning's color; its end is read against the light track.
  ...["--color-brand", "--color-warning", "--color-danger"].flatMap((fill) =>
    against(fill, ["--color-border"], 3),
  ),
  // A kind's fill is set apart from the row by an outline of --color-text-muted (checked above).
  ...against("--color-series-text", series, 4.5),
];

for (const scheme of ["light", "dark"] as const) {
  test(`text and controls meet contrast requirements in ${scheme}`, async ({ page }) => {
    expect(tones.length).toBeGreaterThan(0);
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto("/service");
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
    const inputBackground = "--mantine-color-default";
    const ratios = await page.evaluate(
      (pairs) => {
        const probe = document.body.appendChild(document.createElement("span"));
        const canvas = document.createElement("canvas");
        canvas.width = canvas.height = 1;
        const context = canvas.getContext("2d", { willReadFrequently: true })!;
        function paint(token: string) {
          probe.style.color = `var(${token})`;
          const style = getComputedStyle(probe);
          if (!style.getPropertyValue(token)) throw new Error(`Missing color token ${token}`);
          context.fillStyle = style.color;
          context.fillRect(0, 0, 1, 1);
        }
        function luminance() {
          const [r, g, b] = [...context.getImageData(0, 0, 1, 1).data].map((value) => {
            const channel = value / 255;
            return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
          });
          return r * 0.2126 + g * 0.7152 + b * 0.0722;
        }
        const measured = pairs.map((pair) => {
          context.clearRect(0, 0, 1, 1);
          paint(pair.background);
          if (pair.overlay) paint(pair.overlay);
          const background = luminance();
          paint(pair.foreground);
          const foreground = luminance();
          return {
            ...pair,
            ratio:
              (Math.max(foreground, background) + 0.05) / (Math.min(foreground, background) + 0.05),
          };
        });
        probe.remove();
        return measured;
      },
      [
        ...pairs,
        ...against("--mantine-color-placeholder", [inputBackground], 4.5),
        ...against("--color-brand", [inputBackground], 3),
      ],
    );
    for (const { foreground, background, overlay, minimum, ratio } of ratios) {
      expect
        .soft(
          ratio,
          `${foreground} on ${background}${overlay ? ` + ${overlay}` : ""}: ${ratio.toFixed(2)}:1`,
        )
        .toBeGreaterThanOrEqual(minimum);
    }
  });
}

test("shows sidebar transitions with a label and respects reduced motion", async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 900 });
  await page.emulateMedia({ reducedMotion: "no-preference" });
  let state = "running";
  await page.route("**/-/guildbotics/api/scheduler/status", async (route) => {
    const response = await route.fetch();
    const status = await response.json();
    await route.fulfill({
      response,
      json: { ...status, scheduler: { ...status.scheduler, state, running: state !== "starting" } },
    });
  });
  const sidebar = page.getByRole("complementary");
  await page.goto("/service");
  const running = sidebar.getByRole("status", { name: "Service is running" });
  const runningDot = running.locator(".activity-dot");
  await expect(runningDot).toHaveCSS("animation-name", "none");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect(runningDot).toHaveCSS("animation-name", "none");
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await sidebar.getByRole("button", { name: "Collapse the menu" }).click();

  for (const [transition, label, name] of [
    ["starting", "Starting", "Service is starting"],
    ["stopping", "Stopping", "Service is stopping"],
  ]) {
    state = transition;
    await page.reload();
    await expect(sidebar.getByRole("button", { name: "Expand the menu" })).toBeVisible();
    const indicator = sidebar.getByRole("status", { name });
    const transitionLabel = indicator.getByText(label, { exact: true });
    await expect(transitionLabel).toBeVisible();
    const labelBox = await transitionLabel.boundingBox();
    const sidebarBox = await sidebar.boundingBox();
    expect(labelBox!.x).toBeGreaterThanOrEqual(sidebarBox!.x);
    expect(labelBox!.x + labelBox!.width).toBeLessThanOrEqual(sidebarBox!.x + sidebarBox!.width);
    const dot = indicator.locator(".activity-dot");
    await expect(dot).toHaveCSS("animation-name", "activity-pulse");
    await page.emulateMedia({ reducedMotion: "reduce" });
    await expect(dot).toHaveCSS("animation-name", "none");
    await page.emulateMedia({ reducedMotion: "no-preference" });
  }
});
