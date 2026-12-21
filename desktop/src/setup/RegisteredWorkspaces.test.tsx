import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fakeApi, json } from "../test/http";
import i18n from "../i18n";
import { ManageStorage } from "./Storage";
import { RegisteredWorkspaces } from "./RegisteredWorkspaces";
import { renderWithProviders } from "../test/render";

const t = i18n.getFixedT("en");

const workspaceRoute = "/-/guildbotics/api/device/workspaces";

async function renderSettings(
  workspaces: string[] = [],
  active: string | null = null,
  remove: () => ReturnType<typeof json> | Promise<ReturnType<typeof json>> = () => json(200, []),
) {
  const api = fakeApi({
    [`GET ${workspaceRoute}`]: json(200, workspaces),
    ["GET " + workspaceRoute + "/details"]: json(
      200,
      Object.fromEntries(
        workspaces.map((path) => [
          path,
          { name: "", available: true, protected: path === active ? "active" : "" },
        ]),
      ),
    ),
    [`DELETE ${workspaceRoute}`]: remove,
  });
  renderWithProviders(<RegisteredWorkspaces disabled={false} />);
  await userEvent.setup().click(screen.getByText("Advanced settings"));
  return api;
}

describe("registered workspaces", () => {
  it("keeps the confirmation open during removal and shows a later failure", async () => {
    let respond!: (result: ReturnType<typeof json>) => void;
    const response = new Promise<ReturnType<typeof json>>((resolve) => {
      respond = resolve;
    });
    const user = userEvent.setup();
    await renderSettings(["/work/one"], null, () => response);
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
    const api = await renderSettings(["/work/one"], null, () =>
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
    const api = await renderSettings(["/work/one"], "/work/one");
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
    await userEvent.setup().click(screen.getByText("Advanced settings"));
    expect(
      await screen.findByText(/Registered without a workspace name.*Inaccessible/),
    ).toBeVisible();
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
    ["GET " + workspaceRoute + "/details"]: json(200, {}),
    [`GET ${workspaceRoute}`]: [
      json(500, { code: "registry_error", message: "The registry did not respond." }),
      json(200, ["/work/one"]),
    ],
  });
  renderWithProviders(<RegisteredWorkspaces disabled={false} />);
  await userEvent.setup().click(screen.getByText("Advanced settings"));
  expect(await screen.findByRole("alert")).toHaveTextContent("The registry did not respond.");
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByText("/work/one")).toBeInTheDocument();
  expect(api.calls("GET", workspaceRoute)).toHaveLength(2);
});

it("keeps system storage protected and disables removal if details fail", async () => {
  const user = userEvent.setup();
  const api = fakeApi({
    ["GET " + workspaceRoute]: json(200, ["/system"]),
    ["GET " + workspaceRoute + "/details"]: [
      json(500, { message: "Lookup failed" }),
      json(200, { "/system": { name: "", available: true, protected: "identity" } }),
    ],
  });
  renderWithProviders(<RegisteredWorkspaces disabled={false} />);
  expect(api.calls("GET", workspaceRoute)).toHaveLength(0);
  await user.click(screen.getByText("Advanced settings"));
  await screen.findByText("Details unavailable");
  expect(screen.getByRole("button", { name: /Remove registration for/ })).toBeDisabled();
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await screen.findByText(/Member information/);
  expect(screen.queryByRole("button", { name: /Remove registration for/ })).toBeNull();
});

it("confirms only the chosen name and submits its own path", async () => {
  const user = userEvent.setup();
  const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
  const path = "/-/guildbotics/api/workspace/storage";
  const api = fakeApi({
    "GET /-/guildbotics/api/config/status": ({ headers }) =>
      json(
        200,
        headers["X-GuildBotics-Workspace"] === "Beta"
          ? { workspace_name: "Beta", workspace: "/b" }
          : { workspace_name: "Alpha", workspace: "/a" },
      ),
    ["POST " + path]: json(409, { code: "config_busy", message: "Busy" }),
  });
  renderWithProviders(
    <ManageStorage names={["Alpha", "Beta", "Empty"]} close={vi.fn()} create={vi.fn()} />,
  );
  expect((await screen.findByText("In use")).closest('[role="listitem"]')).toHaveTextContent(
    "Alpha",
  );
  expect(screen.getAllByRole("listitem")).toHaveLength(3);
  expect(screen.queryByText("/a")).toBeNull();
  for (const n of [1, 2]) {
    await user.click(screen.getByRole("button", { name: "Actions for Beta" }));
    await user.click(await screen.findByRole("menuitem", { name: "Delete Beta" }));
    await waitFor(() => expect(confirm).toHaveBeenCalledTimes(n));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("Delete Beta?"));
    if (n === 1) expect(api.calls("POST", path)).toHaveLength(0);
  }
  await screen.findByText("Busy");
  expect(api.calls("POST", path)[0]?.headers["X-GuildBotics-Workspace"]).toBe("Beta");
  expect(api.calls("POST", path).map((c) => c.body)).toEqual([
    { name: "Beta", action: "delete", from: "/b" },
  ]);
  confirm.mockRestore();
});
