import { ESLint } from "eslint";
import { describe, expect, it } from "vitest";

// Lint with the real configuration, so the test covers both which files the
// ui layer rule applies to and how it resolves each import.
const eslint = new ESLint({ cwd: import.meta.dirname });

async function layerErrors(filePath: string, code: string): Promise<number> {
  const [result] = await eslint.lintText(code, { filePath });
  return result.messages.filter((m) => m.ruleId === "ui-layer/lower-layers-only").length;
}

describe("ui layer imports", () => {
  it.each([
    ["src/ui/Probe.tsx", 'import { AlertBand } from "./AlertBand";'],
    ["src/ui/Probe.tsx", 'import { request } from "../api/client";'],
    ["src/ui/Probe.tsx", 'import { TestMantineProvider } from "../test/TestMantineProvider";'],
    ["src/ui/Probe.tsx", 'import { Text } from "@mantine/core";'],
    ["src/ui/Probe.tsx", 'export const load = () => import("./diagram");'],
    ["src/ui/dialogs/Probe.tsx", 'import { AlertBand } from "../AlertBand";'],
    ["src/ui/dialogs/Probe.tsx", 'import { request } from "../../api/client";'],
    ["src/ui/Probe.tsx", 'import { request } from "/src/api/client";'],
  ])("lets %s use %s", async (filePath, code) => {
    expect(await layerErrors(filePath, code)).toBe(0);
  });

  it.each([
    ["src/ui/Probe.tsx", 'import { href } from "../repository/router/routes";'],
    ["src/ui/Probe.tsx", 'import { href } from "./../repository/router/routes";'],
    ["src/ui/Probe.tsx", 'import { href } from "../api/../repository/router/routes";'],
    ["src/ui/Probe.tsx", 'import { useT } from "../i18n";'],
    ["src/ui/Probe.tsx", 'import { HubStatusBand } from "../HubStatus";'],
    ["src/ui/Probe.tsx", 'import { href } from "/src/repository/router/routes";'],
    ["src/ui/Probe.tsx", 'export { href } from "../repository/router/routes";'],
    ["src/ui/Probe.tsx", 'export * from "../repository/router/routes";'],
    ["src/ui/Probe.tsx", 'export const load = () => import("../repository/router/routes");'],
    ["src/ui/Probe.tsx", "export const load = () => import(`../repository/router/routes`);"],
    ["src/ui/Probe.tsx", 'export type R = import("../repository/router/routes").Route;'],
    [
      "src/ui/Probe.test.tsx",
      'vi.mock("../repository/router/routes", async (o) => o<typeof import("../repository/router/routes")>());',
    ],
    ["src/ui/dialogs/Probe.tsx", 'import { href } from "../../repository/router/routes";'],
    ["src/ui/Probe.test.tsx", 'import { href } from "../repository/router/routes";'],
  ])("rejects %s using %s", async (filePath, code) => {
    expect(await layerErrors(filePath, code)).toBe(1);
  });

  it("leaves screens free to import one another", async () => {
    expect(
      await layerErrors(
        "src/setup/Probe.tsx",
        'import { href } from "../repository/router/routes";',
      ),
    ).toBe(0);
  });
});

const colorRule = "color-tokens/use-semantic-color";

describe("semantic color tokens", () => {
  it.each([
    ["src/probe.css", ".example { color: #123; }"],
    ["src/probe.css", ".example { box-shadow: 0 1px 2px rgb(1 2 3 / 60%); }"],
    ["src/probe.css", ".example { background: linear-gradient(rebeccapurple, transparent); }"],
    ["src/probe.css", ".example { color: var(--color-text, hsl(210 100% 30%)); }"],
    ["src/probe.css", ".example { color: var(--mantine-color-dark-6); }"],
    ["src/probe.css", ".example { color: var(--literal-slate-200); }"],
    ["src/probe.css", ".example { outline: 2px solid var(--mantine-primary-color-filled); }"],
    ["src/probe.css", ".example { color: var(--mantine-primary-color-9); }"],
    ["src/probe.css", ".example { @container (min-width: 30rem) { .child { color: red; } } }"],
    ["src/styles.css", ":root { color: red; }"],
    ["src/styles.css", ".example { --color-local: #abc; }"],
    ["src/probe.css", ":root { --color-local: #abc; }"],
    ["src/probe.ts", 'export const style = { border: "1px solid #11223344" };'],
    ["src/probe.ts", 'export const style = { boxShadow: "0 1px azure" };'],
    ["src/probe.ts", 'export const style = { backgroundColor: "oklch(0.5 0.1 180)" };'],
    ["src/probe.ts", 'export const style = { color: "var(--mantine-color-blue-7)" };'],
    ["src/probe.ts", 'export const style = { color: "var(--literal-teal-700)" };'],
    [
      "src/probe.tsx",
      'export const probe = (active: boolean) => <span color={active ? "red.6" : "warning"} />;',
    ],
    ["src/probe.tsx", 'export const node = <span style={{ color: "cornflowerblue" }} />;'],
    ["src/probe.tsx", 'export const node = <span color="#123" />;'],
    ["src/probe.tsx", 'const accent = "gray.6"; export const node = <span color={accent} />;'],
    ["src/probe.tsx", 'export const node = <span color="var(--literal-teal-700)" />;'],
    ["src/probe.tsx", 'export const node = <span fill="var(--mantine-color-gray-1)" />;'],
    [
      "src/probe.tsx",
      'export const node = <span color="var(--mantine-primary-color-light-hover)" />;',
    ],
    ["src/probe.ts", 'export const palette = { chipColor: "var(--mantine-primary-color-6)" };'],
    [
      "src/probe.ts",
      'export function cliToolStatusColor(tone: string) { return tone === "neutral" ? "gray" : tone; }',
    ],
    ["src/probe.ts", 'export const iconColor = (ok: boolean) => ok ? "green.6" : "danger";'],
    ["src/probe.ts", 'export const markColors = { done: "green", failed: "danger" } as const;'],
    [
      "src/probe.tsx",
      'const partColors = { title: "gray", border: "neutral" }; export const probe = <span color={partColors.title} />;',
    ],
    [
      "src/probe.ts",
      'export const markColors = { foreground: { done: "green", failed: "danger" } };',
    ],
    [
      "src/probe.ts",
      'export function statusColor(key: "ok" | "fail") { return { ok: "gray", fail: "danger" }[key]; }',
    ],
    [
      "src/probe.tsx",
      'export const probe = (status: "ok" | "fail") => <span color={{ ok: "success", fail: "red" }[status]} />;',
    ],
    ["src/ui/theme.ts", 'export const vars = { "--mantine-color-gray-0": "#fff" };'],
  ])("rejects %s using %s", async (filePath, code) => {
    const [result] = await eslint.lintText(code, { filePath });
    expect(result.messages.map(({ ruleId }) => ruleId)).toEqual([colorRule]);
  });

  it.each([
    [
      "src/probe.css",
      "#abc { background: color-mix(in srgb, var(--color-brand), transparent); color: inherit; }",
    ],
    ["src/probe.css", ".item { fill: currentColor; stroke: none; background-image: url(#abc); }"],
    ["src/styles.css", ":root { --literal-gray: #aaa; --color-muted: var(--literal-gray); }"],
    [
      "src/styles.css",
      ':root[data-mantine-color-scheme="dark"] { --shadow-premium: 0 1px rgb(0 0 0 / 20%); }',
    ],
    [
      "src/ui/theme.ts",
      'export const vars = { "--mantine-color-gray-0": "var(--color-bg-panel)" };',
    ],
    [
      "src/probe.tsx",
      'export const node = <span color="warning" style={{ border: "1px solid var(--color-border)", backgroundColor: "transparent" }} />;',
    ],
    [
      "src/ui/theme.ts",
      'export const vars = { "--mantine-primary-color-filled": "var(--color-primary-fill)" };',
    ],
    [
      "src/probe.ts",
      'export const markColors = { gray: "neutral", done: "var(--color-success)" }; export const labels = { done: "green" };',
    ],
    [
      "src/probe.ts",
      'export function statusColor(ok: boolean) { const label = "green"; if (ok && label) return "success"; return "danger"; } export function statusLabel() { return "red"; }',
    ],
    [
      "src/probe.ts",
      'export const markColors = { done: { label: "Green", title: "green", color: "success" } };',
    ],
    [
      "src/probe.tsx",
      'export const probe = <span color={{ green: "success", red: "danger" }["red"]} />;',
    ],
    ["src/probe.tsx", 'export const node = <span title="#123" id="red">rainbow</span>;'],
    ["src/probe.ts", 'export const style = { color: `var(--color-${"danger"}-text)` };'],
  ])("allows %s using %s", async (filePath, code) => {
    const [result] = await eslint.lintText(code, { filePath });
    expect(result.messages).toEqual([]);
  });
});

describe("shared desktop layout", () => {
  it.each([
    [
      "tsx",
      'import { Accordion as A } from "@mantine/core"; <A.Control chevron={<Icon />} />',
      "shared-disclosure",
    ],
    [
      "tsx",
      'import { Accordion } from "@mantine/core"; <Accordion disableChevronRotation />',
      "shared-disclosure",
    ],
    ["css", ".project-settings-header { position: sticky; top: 0; }", "shared-settings-heading"],
    ["tsx", "<details />", "shared-disclosure"],
    ["tsx", "<summary />", "shared-disclosure"],
    ["tsx", '<Box component="details" />', "shared-disclosure"],
    ["tsx", '<Text component={"summary"} />', "shared-disclosure"],
    ["tsx", "<Accordion />", "shared-disclosure"],
    ["ts", "open ? ChevronDown : ChevronRight", "shared-disclosure"],
    ["tsx", "open ? <ChevronRight /> : <ChevronDown />", "shared-disclosure"],
    [
      "tsx",
      'import {ChevronDown as D, ChevronRight as R} from "lucide-react"; open ? D : R',
      "shared-disclosure",
    ],
    ["tsx", "<button>▶</button>", "shared-disclosure"],
    ["tsx", 'const mark = "▼"', "shared-disclosure"],
    ["tsx", "<Select rightSection={<ChevronDown />} />", null],
    ["tsx", "next ? <ChevronRight /> : <ChevronLeft />", null],
    ["tsx", "<Disclosure heading={title} />", null],
    ["tsx", "<Menu chevron={<Icon />} />", null],
    [
      "css",
      ".intelligence-settings-heading { position: sticky; top: 0; }",
      "shared-settings-heading",
    ],
    [
      "css",
      ".setting-editor-header, .intelligence-settings-heading { position: sticky; top: calc(-1 * var(--workspace-top-padding)); }",
      null,
    ],
    ["css", ".list-header { position: sticky; }", null],
  ])("checks %s: %s", async (ext, code, rule) => {
    const [result] = await eslint.lintText(code, { filePath: `src/Example.${ext}` });
    expect(result.fatalErrorCount).toBe(0);
    expect(result.messages.filter((m) => m.ruleId?.startsWith("layout/"))).toEqual(
      rule
        ? [
            expect.objectContaining({
              ruleId: `layout/${rule}`,
              severity: 2,
              line: 1,
              column: expect.any(Number),
            }),
          ]
        : [],
    );
  });
});
