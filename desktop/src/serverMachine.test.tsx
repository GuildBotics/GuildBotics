import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { fakeApi, json } from "./test/http";
import i18n from "./i18n";
import "./i18n";
import { ServerMachineBadge } from "./serverMachine";
import { TestMantineProvider } from "./test/TestMantineProvider";

const t = i18n.getFixedT("en");

function renderBadge() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <TestMantineProvider>
      <QueryClientProvider client={client}>
        <ServerMachineBadge />
      </QueryClientProvider>
    </TestMantineProvider>,
  );
}

describe("ServerMachineBadge", () => {
  it("names the machine the server runs on, which 'this machine' means", async () => {
    fakeApi({ "GET /-/guildbotics/api/health": json(200, { machine_name: "studio" }) });
    renderBadge();

    const badge = await screen.findByLabelText(
      t("app.serverMachine.tooltip", { machine: "studio" }),
    );
    expect(badge).toHaveTextContent("studio");
  });

  it("shows nothing while the name is unknown", () => {
    fakeApi({ "GET /-/guildbotics/api/health": () => new Promise(() => undefined) });
    const { container } = renderBadge();

    expect(container.querySelector(".mantine-Badge-root")).toBeNull();
  });
});
