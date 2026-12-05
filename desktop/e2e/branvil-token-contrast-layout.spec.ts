// Use the built app so these checks cover both Mantine's variables and the compiled CSS.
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
  "--mantine-color-body",
];
const tones = ["success", "warning", "danger", "info"];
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
  ...tones.flatMap((tone) =>
    against(`--color-${tone}-text`, [...textSurfaces, `--color-${tone}-bg`], 4.5),
  ),
  ...against(
    "--mantine-color-white",
    ["--mantine-color-teal-filled", "--mantine-color-teal-filled-hover"],
    4.5,
  ),
  ...against(
    "--color-primary-button-text",
    ["--color-primary-button-bg", "--color-primary-button-hover"],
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
      "--mantine-color-default-hover",
    ],
    3,
  ),
  ...against("--color-brand", [...surfaces, "--color-brand-bg-subtle"], 3),
  ...against("--color-danger", [...surfaces, "--color-danger-bg"], 3),
  ...against(
    "--color-success",
    ["--color-bg-sidebar", "--color-brand-bg-subtle", "--color-success-bg"],
    3,
  ),
  ...against(
    "--color-warning",
    ["--color-bg-sidebar", "--color-brand-bg-subtle", "--color-warning-bg"],
    3,
  ),
  ...against("--color-meter-track", surfaces, 3),
  ...["--color-meter-fill", "--color-meter-warning", "--color-meter-danger"].flatMap((fill) =>
    against(fill, ["--color-meter-track"], 3),
  ),
  ...against("--color-series-text", series, 4.5),
  ...series.flatMap((fill) => against(fill, surfaces, 3)),
];

for (const scheme of ["light", "dark"] as const) {
  test(`text and controls meet contrast requirements in ${scheme}`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto("/service");
    await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", scheme);
    const inputBackground = scheme === "dark" ? "--mantine-color-dark-6" : "--mantine-color-white";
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
        ...against("--color-control-border", [inputBackground], 3),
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

test("only animates the stopping indicator when motion is allowed", async ({ page }) => {
  await page.goto("/service");
  await page.evaluate(() => {
    for (const state of ["running", "stopping"]) {
      const indicator = document.body.appendChild(document.createElement("span"));
      indicator.className = `nav-status-indicator ${state}`;
    }
  });
  const animation = (state: string) =>
    page
      .locator(`body > .nav-status-indicator.${state}`)
      .evaluate((indicator) => getComputedStyle(indicator, "::before").animationName);
  await page.emulateMedia({ reducedMotion: "no-preference" });
  expect(await animation("running")).toBe("none");
  expect(await animation("stopping")).toBe("nav-status-pulse");
  await page.emulateMedia({ reducedMotion: "reduce" });
  expect(await animation("running")).toBe("none");
  expect(await animation("stopping")).toBe("none");
});
