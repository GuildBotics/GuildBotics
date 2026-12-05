import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { MemberSelector } from "./MemberSelector";
import { TestMantineProvider } from "./test/TestMantineProvider";
import { theme } from "./ui/theme";

describe("MemberSelector", () => {
  it("selects a member when no member is currently resolved", async () => {
    const onChange = vi.fn();
    const user = userEvent.setup();
    render(
      <TestMantineProvider>
        <MemberSelector
          ariaLabel="Choose member"
          member={null}
          members={[{ person_id: "aiko", name: "Aiko" }]}
          onChange={onChange}
        />
      </TestMantineProvider>,
    );

    await user.click(screen.getByRole("button", { name: "Choose member" }));
    await user.click(await screen.findByRole("menuitem", { name: "Aiko" }));

    expect(onChange).toHaveBeenCalledWith("aiko");
  });

  it("shows its avatar without a border, like an icon-only action", () => {
    render(
      <TestMantineProvider theme={theme}>
        <MemberSelector
          ariaLabel="Choose member"
          member={null}
          members={[{ person_id: "aiko", name: "Aiko" }]}
          onChange={vi.fn()}
        />
      </TestMantineProvider>,
    );

    const style = screen.getByRole("button", { name: "Choose member" }).style;
    expect(style.getPropertyValue("--button-bd")).toBe("1px solid transparent");
    expect(style.getPropertyValue("--button-hover")).toBe("var(--color-bg-hover)");
  });

  it("is disabled only when there are no selectable members", () => {
    render(
      <TestMantineProvider>
        <MemberSelector ariaLabel="Choose member" member={null} members={[]} onChange={vi.fn()} />
      </TestMantineProvider>,
    );

    expect(screen.getByRole("button", { name: "Choose member" })).toBeDisabled();
  });
});
