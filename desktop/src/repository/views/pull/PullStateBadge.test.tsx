import { TestMantineProvider } from "../../../test/TestMantineProvider";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { theme } from "../../../ui/theme";
import { StateBadge } from "../../components/common";
import { PullStateBadge } from "./PullStateBadge";

describe("PullStateBadge", () => {
  it("uses the same neutral tone and distinct shapes for open, merged, and closed PRs", () => {
    const { container } = render(
      <TestMantineProvider theme={theme}>
        <StateBadge>Default</StateBadge>
        <PullStateBadge state="open" />
        <PullStateBadge state="merged" />
        <PullStateBadge state="closed" />
      </TestMantineProvider>,
    );

    const neutral = screen.getByText("Default").closest(".mantine-Badge-root");
    const icons = [...container.querySelectorAll(".pull-state-icon")];
    expect(icons.map((icon) => icon.getAttribute("data-branvil-state"))).toEqual([
      "open",
      "merged",
      "closed",
    ]);
    for (const icon of icons) {
      expect(icon).toHaveAttribute("aria-hidden", "true");
      expect(icon.closest(".mantine-Badge-root")?.getAttribute("style")).toBe(
        neutral?.getAttribute("style"),
      );
    }
  });
});
