import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { fakeApi, json } from "../test/http";
import i18n from "../i18n";
import { RegisteredWorkspaces } from "./RegisteredWorkspaces";
import { renderWithProviders } from "../test/render";

const t = i18n.getFixedT("en");

const workspaceRoute = "/-/guildbotics/api/device/workspaces";

function renderSettings(
  workspaces: string[] = [],
  active: string | null = null,
  remove: () => ReturnType<typeof json> | Promise<ReturnType<typeof json>> = () => json(200, []),
) {
  const api = fakeApi({
    [`GET ${workspaceRoute}`]: json(200, workspaces),
    [`DELETE ${workspaceRoute}`]: remove,
    "GET /-/guildbotics/api/config/status": json(200, { workspace: active }),
  });
  renderWithProviders(<RegisteredWorkspaces disabled={false} />);
  return api;
}

describe("registered workspaces", () => {
  it("keeps the confirmation open during removal and shows a later failure", async () => {
    let respond!: (result: ReturnType<typeof json>) => void;
    const response = new Promise<ReturnType<typeof json>>((resolve) => {
      respond = resolve;
    });
    const user = userEvent.setup();
    renderSettings(["/work/one"], null, () => response);
    await user.click(
      await screen.findByRole("button", {
        name: t("setup.registeredWorkspaces.removePath", { path: "/work/one" }),
      }),
    );
    await user.click(
      screen.getByRole("button", { name: t("setup.registeredWorkspaces.confirmLabel") }),
    );
    await user.keyboard("{Escape}");
    await user.click(document.body);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("setup.registeredWorkspaces.cancel") }),
    ).toBeDisabled();
    respond(json(500, { code: "registry_error", message: "Removal failed" }));
    const error = await screen.findByText("Removal failed");
    expect(error.closest('[role="dialog"]')).not.toBeNull();
    expect(
      screen.getByRole("button", { name: t("setup.registeredWorkspaces.cancel") }),
    ).toBeEnabled();
  });
  it("allows cancellation and displays mutation failures inside the confirmation", async () => {
    const user = userEvent.setup();
    const api = renderSettings(["/work/one"], null, () =>
      json(500, { code: "registry_error", message: "Registry is locked" }),
    );
    const open = await screen.findByRole("button", {
      name: t("setup.registeredWorkspaces.removePath", { path: "/work/one" }),
    });
    await user.click(open);
    await user.click(screen.getByRole("button", { name: t("setup.registeredWorkspaces.cancel") }));
    expect(api.calls("DELETE", workspaceRoute)).toHaveLength(0);
    await user.click(open);
    await user.click(
      screen.getByRole("button", { name: t("setup.registeredWorkspaces.confirmLabel") }),
    );
    const error = await screen.findByText("Registry is locked");
    expect(error.closest('[role="dialog"]')).not.toBeNull();
    await user.click(screen.getByRole("button", { name: t("setup.registeredWorkspaces.cancel") }));
    await user.click(open);
    expect(screen.queryByText("Registry is locked")).not.toBeInTheDocument();
  });
  it("marks the selected workspace and disables its removal", async () => {
    const api = renderSettings(["/work/one"], "/work/one");
    expect(await screen.findByText(t("setup.registeredWorkspaces.active"))).toBeInTheDocument();
    expect(
      screen.getByRole("button", {
        name: t("setup.registeredWorkspaces.removePath", { path: "/work/one" }),
      }),
    ).toBeDisabled();
    expect(api.calls("DELETE", workspaceRoute)).toHaveLength(0);
  });
  it("lists every location and removes only the requested registration", async () => {
    const user = userEvent.setup();
    let workspaces = ["/work/one", "/work/two"];
    const api = fakeApi({
      [`GET ${workspaceRoute}/details`]: json(200, {
        "/work/one": { name: "", available: false },
        "/work/two": { name: "Beta", available: true },
      }),
      [`GET ${workspaceRoute}`]: () => json(200, workspaces),
      [`DELETE ${workspaceRoute}`]: ({ body }) => {
        const { workspace_dir } = body as { workspace_dir: string };
        workspaces = workspaces.filter((path) => path !== workspace_dir);
        return json(200, workspaces);
      },
    });
    renderWithProviders(<RegisteredWorkspaces disabled={false} />);
    expect(await screen.findByText(/Not linked.*Inaccessible/)).toBeVisible();
    await user.click(
      await screen.findByRole("button", {
        name: t("setup.registeredWorkspaces.removePath", { path: "/work/one" }),
      }),
    );
    expect(api.calls("DELETE", workspaceRoute)).toHaveLength(0);
    await user.click(
      screen.getByRole("button", { name: t("setup.registeredWorkspaces.confirmLabel") }),
    );
    expect(api.calls("DELETE", workspaceRoute).map(({ body }) => body)).toEqual([
      { workspace_dir: "/work/one" },
    ]);
    await waitFor(() => expect(screen.queryByText("/work/one")).not.toBeInTheDocument());
    expect(screen.getByText("/work/two")).toBeInTheDocument();
  });
});

it("retries a failed list", async () => {
  const api = fakeApi({
    [`GET ${workspaceRoute}`]: [
      json(500, { code: "registry_error", message: "The registry did not respond." }),
      json(200, ["/work/one"]),
    ],
    "GET /-/guildbotics/api/config/status": json(200, { workspace: null }),
  });
  renderWithProviders(<RegisteredWorkspaces disabled={false} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("The registry did not respond.");
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByText("/work/one")).toBeInTheDocument();
  expect(api.calls("GET", workspaceRoute)).toHaveLength(2);
});
