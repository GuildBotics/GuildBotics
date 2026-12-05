import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { TestMantineProvider } from "../test/TestMantineProvider";
import { Header, Heading } from "./Header";
import { theme } from "./theme";

describe("desktop headings", () => {
  it("uses semantic heading levels and renders descriptions at the supplement size", () => {
    render(
      <TestMantineProvider theme={theme}>
        <Header title="Repository settings" />
        <Header order={3} title="CI" />
        <Header order={4} title="Runner" description="Settings for this runner" />
        <Header order={5} title="Limits" />
        <Heading order={5}>Concurrent jobs</Heading>
      </TestMantineProvider>,
    );

    expect(screen.getByRole("heading", { level: 2 })).toHaveTextContent("Repository settings");
    expect(screen.getByRole("heading", { level: 3 })).toHaveTextContent("CI");
    expect(screen.getByRole("heading", { level: 4 })).toHaveTextContent("Runner");
    expect(screen.getAllByRole("heading", { level: 5 })).toHaveLength(2);
    expect(screen.getByText("Settings for this runner")).toHaveAttribute("data-size", "xs");
  });
});
