import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { TestMantineProvider } from "../../test/TestMantineProvider";
import { CommitAuthor, Person } from "../components/common";
import { createQueryClient } from "../query/hooks";
import { fakeApi, json } from "../test/fakeApi";

function renderPerson(children: ReactNode) {
  fakeApi({
    "GET /api/v1/members": json(200, {
      items: [
        {
          name: "example",
          display_name: "Example Member",
          kind: "agent",
          avatar_url: "/avatar/example",
        },
        { name: "no-name", display_name: " ", kind: "owner" },
      ],
      next_cursor: null,
    }),
  });
  return render(
    <TestMantineProvider>
      <QueryClientProvider client={createQueryClient()}>{children}</QueryClientProvider>
    </TestMantineProvider>,
  );
}

describe("Person", () => {
  it("uses the display name and avatar for a resolved Git author", async () => {
    const { container } = renderPerson(
      <CommitAuthor author="example-app[bot]" author_member="example" />,
    );
    expect(await screen.findByText("Example Member")).toBeVisible();
    expect(container.querySelector("img")).toHaveAttribute("src", "/avatar/example");
    expect(screen.queryByText("example-app[bot]")).not.toBeInTheDocument();
  });

  it("keeps the original name and initial for an unresolved author even if a member shares the name", () => {
    const { container } = renderPerson(<CommitAuthor author="example" author_member={null} />);
    expect(screen.getByText("example")).toBeVisible();
    expect(screen.getByText("E")).toBeInTheDocument();
    expect(container.querySelector("img")).toBeNull();
  });

  it("uses only the account or system name when a display name is unavailable", () => {
    renderPerson(
      <>
        <Person name="no-name" iconOnly />
        <Person name="branvil" iconOnly />
      </>,
    );
    expect(screen.getByRole("img", { name: "no-name" })).toBeVisible();
    expect(screen.getByRole("img", { name: "GuildBotics" })).toBeVisible();
  });

  it("opens the description from the keyboard and a tap without opening the row", async () => {
    const user = userEvent.setup();
    const rowClick = vi.fn();
    renderPerson(
      <a href="/pulls/1" onClick={rowClick}>
        <Person name="example" iconOnly />
      </a>,
    );
    const avatar = await screen.findByRole("img", { name: "Example Member (example)" });
    expect(screen.queryByText("Example Member")).not.toBeInTheDocument();
    await user.tab();
    await user.tab();
    expect(avatar).toHaveFocus();
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Example Member (example)");
    await user.keyboard("{Tab}");
    await user.click(avatar);
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Example Member (example)");
    expect(rowClick).not.toHaveBeenCalled();
  });
});
