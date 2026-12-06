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
