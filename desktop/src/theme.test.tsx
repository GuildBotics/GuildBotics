import { ActionIcon, Alert, Avatar, Badge, Button, CloseButton, Group, rem } from "@mantine/core";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";

import { TestMantineProvider } from "./test/TestMantineProvider";
import { theme } from "./ui/theme";

function renderThemed(ui: ReactNode) {
  return render(<TestMantineProvider theme={theme}>{ui}</TestMantineProvider>);
}

function rootStyle(text: string, selector: string) {
  const root = screen.getByText(text).closest<HTMLElement>(selector);
  if (!root) {
    throw new Error(`no ${selector} around ${text}`);
  }
  return root.style;
}

function badgeColors(style: CSSStyleDeclaration) {
  return ["--badge-bg", "--badge-color", "--badge-bd"].map((name) => style.getPropertyValue(name));
}

const TONES = ["success", "warning", "danger", "info"];

describe("app theme", () => {
  it("uses the same xxs spacing token for gaps, padding, and margins", () => {
    renderThemed(
      <Group gap="xxs" p="xxs" mb="xxs">
        Component spacing
      </Group>,
    );

    const { style } = screen.getByText("Component spacing");
    const spacing = "var(--mantine-spacing-xxs)";
    expect(style.padding).toBe(spacing);
    expect(style.marginBottom).toBe(spacing);
    expect(style.getPropertyValue("--group-gap")).toBe(spacing);
    const cssValue = getComputedStyle(document.documentElement).getPropertyValue(
      "--mantine-spacing-xxs",
    );
    expect(cssValue.replace(/\s/g, "")).toBe(rem(6).replace(/\s/g, ""));
  });

  it.each([
    ["neutral", "var(--color-bg-hover)", "var(--color-text-subtle)", "var(--color-border-subtle)"],
    [
      "info",
      "var(--color-bg-hover-subtle)",
      "var(--color-text-subtle)",
      "var(--color-border-subtle)",
    ],
    ...["success", "warning", "danger"].map((tone) => [
      tone,
      `var(--color-${tone}-bg)`,
      `var(--color-${tone}-text)`,
      `var(--color-${tone}-border)`,
    ]),
  ])("gives a %s badge its tokens and keeps its text as written", (color, bg, text, border) => {
    renderThemed(
      <Badge color={color} variant="light">
        codex
      </Badge>,
    );

    const style = rootStyle("codex", ".mantine-Badge-root");
    expect(style.textTransform).toBe("none");
    expect(style.getPropertyValue("--badge-radius")).toBe("6px");
    expect(badgeColors(style)).toEqual([bg, text, `1px solid ${border}`]);
  });

  it("gives brand and neutral avatars their respective surface and text tokens", () => {
    renderThemed(
      <>
        <Avatar color="brand">AG</Avatar>
        <Avatar color="neutral">HM</Avatar>
      </>,
    );

    const agent = rootStyle("AG", ".mantine-Avatar-root");
    expect(agent.getPropertyValue("--avatar-bg")).toBe("var(--color-brand-bg-subtle)");
    expect(agent.getPropertyValue("--avatar-color")).toBe("var(--color-brand)");
    const human = rootStyle("HM", ".mantine-Avatar-root");
    expect(human.getPropertyValue("--avatar-bg")).toBe("var(--color-bg-muted)");
    expect(human.getPropertyValue("--avatar-color")).toBe("var(--color-text-subtle)");
  });

  it("gives an outline badge its tokens whatever its colour", () => {
    renderThemed(
      <Badge color="danger" variant="outline">
        memory
      </Badge>,
    );

    expect(badgeColors(rootStyle("memory", ".mantine-Badge-root"))).toEqual([
      "transparent",
      "var(--color-text-muted)",
      "1px solid var(--color-border)",
    ]);
  });

  it("outlines text actions lightly, keeps icon-only actions borderless, and fills the primary action", () => {
    renderThemed(
      <>
        <Button color="danger">Delete</Button>
        <ActionIcon color="danger" aria-label="Remove">
          <span />
        </ActionIcon>
        <Button>Close</Button>
        <ActionIcon aria-label="More">
          <span />
        </ActionIcon>
        <CloseButton aria-label="Dismiss" />
        <Button variant="filled">Save</Button>
      </>,
    );

    const remove = rootStyle("Delete", ".mantine-Button-root");
    expect(remove.getPropertyValue("--button-color")).toBe("var(--color-danger-text)");
    expect(remove.getPropertyValue("--button-bd")).toBe("1px solid var(--color-danger-text)");
    expect(remove.getPropertyValue("--button-hover")).toBe("var(--color-danger-bg)");

    const close = rootStyle("Close", ".mantine-Button-root");
    expect(close.getPropertyValue("--button-bd")).toBe(
      "1px solid var(--color-control-border-subtle)",
    );

    // An icon-only action has no border; its hover background shows it can be pressed.
    for (const [name, color, hover] of [
      ["Remove", "var(--color-danger-text)", "var(--color-danger-bg)"],
      ["More", "var(--color-text-subtle)", "var(--color-bg-hover)"],
    ]) {
      const style = screen.getByRole("button", { name }).style;
      expect(style.getPropertyValue("--ai-bg")).toBe("transparent");
      expect(style.getPropertyValue("--ai-bd")).toBe("1px solid transparent");
      expect(style.getPropertyValue("--ai-color")).toBe(color);
      expect(style.getPropertyValue("--ai-hover")).toBe(hover);
    }
    expect(screen.getByRole("button", { name: "Dismiss" }).style.borderStyle).toBe("");

    // The primary action keeps white text on its fill.
    const save = rootStyle("Save", ".mantine-Button-root");
    expect(save.getPropertyValue("--button-bg")).toBe("var(--color-primary-fill)");
    expect(save.getPropertyValue("--button-color")).toBe("var(--color-on-primary)");
  });

  it.each(TONES)("draws a %s alert, its left line, and its icon in its tone", (tone) => {
    renderThemed(
      <Alert color={tone} title="Environment" icon={<span>!</span>}>
        Not ready
      </Alert>,
    );

    const style = rootStyle("Not ready", ".mantine-Alert-root");
    expect(style.getPropertyValue("--alert-bg")).toBe(`var(--color-${tone}-bg)`);
    expect(style.getPropertyValue("--alert-bd")).toBe(`1px solid var(--color-${tone}-border)`);
    expect(style.getPropertyValue("--alert-color")).toBe(`var(--color-${tone}-text)`);
    expect(style.borderLeftWidth).toBe("4px");
    expect(style.borderLeftColor).toBe(`var(--color-${tone})`);
    expect(rootStyle("Not ready", ".mantine-Alert-message").color).toBe(
      `var(--color-${tone}-text)`,
    );
    expect(rootStyle("!", ".mantine-Alert-icon").color).toBe(`var(--color-${tone})`);
  });

  it("draws other alerts on the panel colours with a neutral line and icon", () => {
    renderThemed(
      <Alert color="neutral" title="Live" icon={<span>?</span>}>
        Watching
      </Alert>,
    );

    const style = rootStyle("Watching", ".mantine-Alert-root");
    expect(style.getPropertyValue("--alert-bg")).toBe("var(--color-bg-panel-subtle)");
    expect(style.getPropertyValue("--alert-bd")).toBe("1px solid var(--color-border-subtle)");
    expect(style.getPropertyValue("--alert-color")).toBe("var(--color-text-main)");
    expect(style.borderLeftColor).toBe("var(--color-border)");
    expect(rootStyle("Watching", ".mantine-Alert-message").color).toBe("var(--color-text-subtle)");
    expect(rootStyle("?", ".mantine-Alert-icon").color).toBe("");
  });

  it("gives every alert the panel's radius, padding, and shadow", () => {
    renderThemed(<Alert color="danger">Failed</Alert>);

    const style = rootStyle("Failed", ".mantine-Alert-root");
    expect(style.getPropertyValue("--alert-radius")).toBe("10px");
    expect(style.padding).toBe("12px 16px");
    expect(style.boxShadow).toBe("var(--shadow-premium)");
  });
});
