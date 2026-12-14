import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { fakeApi, json } from "../test/http";
import i18n from "../i18n";
import { DeviceSettings } from "./DeviceSettings";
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
  renderWithProviders(<DeviceSettings onSelect={() => undefined} />);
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
        name: t("setup.device.registeredWorkspaces.remove", { path: "/work/one" }),
      }),
    );
    await user.click(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.confirmLabel") }),
    );
    await user.keyboard("{Escape}");
    await user.click(document.body);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.cancel") }),
    ).toBeDisabled();
    respond(json(500, { code: "registry_error", message: "Removal failed" }));
    const error = await screen.findByText("Removal failed");
    expect(error.closest('[role="dialog"]')).not.toBeNull();
    expect(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.cancel") }),
    ).toBeEnabled();
  });
  it("allows cancellation and displays mutation failures inside the confirmation", async () => {
    const user = userEvent.setup();
    const api = renderSettings(["/work/one"], null, () =>
      json(500, { code: "registry_error", message: "Registry is locked" }),
    );
    const open = await screen.findByRole("button", {
      name: t("setup.device.registeredWorkspaces.remove", { path: "/work/one" }),
    });
    await user.click(open);
    await user.click(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.cancel") }),
    );
    expect(api.calls("DELETE", workspaceRoute)).toHaveLength(0);
    await user.click(open);
    await user.click(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.confirmLabel") }),
    );
    const error = await screen.findByText("Registry is locked");
    expect(error.closest('[role="dialog"]')).not.toBeNull();
    await user.click(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.cancel") }),
    );
    await user.click(open);
    expect(screen.queryByText("Registry is locked")).not.toBeInTheDocument();
  });
  it("marks the selected workspace and disables its removal", async () => {
    const api = renderSettings(["/work/one"], "/work/one");
    expect(
      await screen.findByText(t("setup.device.registeredWorkspaces.active")),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", {
        name: t("setup.device.registeredWorkspaces.remove", { path: "/work/one" }),
      }),
    ).toBeDisabled();
    expect(api.calls("DELETE", workspaceRoute)).toHaveLength(0);
  });
  it("lists every location and removes only the requested registration", async () => {
    const user = userEvent.setup();
    let workspaces = ["/work/one", "/work/two"];
    const api = fakeApi({
      [`GET ${workspaceRoute}`]: () => json(200, workspaces),
      [`DELETE ${workspaceRoute}`]: ({ body }) => {
        const { workspace_dir } = body as { workspace_dir: string };
        workspaces = workspaces.filter((path) => path !== workspace_dir);
        return json(200, workspaces);
      },
    });
    renderWithProviders(<DeviceSettings onSelect={() => undefined} />);
    await user.click(
      await screen.findByRole("button", {
        name: t("setup.device.registeredWorkspaces.remove", { path: "/work/one" }),
      }),
    );
    expect(api.calls("DELETE", workspaceRoute)).toHaveLength(0);
    await user.click(
      screen.getByRole("button", { name: t("setup.device.registeredWorkspaces.confirmLabel") }),
    );
    expect(api.calls("DELETE", workspaceRoute).map(({ body }) => body)).toEqual([
      { workspace_dir: "/work/one" },
    ]);
    await waitFor(() => expect(screen.queryByText("/work/one")).not.toBeInTheDocument());
    expect(screen.getByText("/work/two")).toBeInTheDocument();
  });
});

it.each([
  ["clientDownload", "x86_64-pc-windows-gnu", "guildbotics.exe"],
  ["macClientDownload", "aarch64-apple-darwin", "guildbotics"],
  ["linuxClientDownload", "x86_64-unknown-linux-gnu", "guildbotics"],
])("downloads the client through the authenticated Hub session (%s)", (label, target, file) => {
  renderSettings();
  const link = screen.getByRole("link", { name: t(`setup.device.${label}`) });
  expect(link).toHaveAttribute("href", `/-/guildbotics/api/clients/${target}/binary`);
  expect(link).toHaveAttribute("download", file);
});

it("keeps the workspace and Git loading and failure states in their cards", async () => {
  let complete!: (result: ReturnType<typeof json>) => void;
  const response = new Promise<ReturnType<typeof json>>((resolve) => {
    complete = resolve;
  });
  fakeApi({
    [`GET ${workspaceRoute}`]: () => response,
    "GET /-/guildbotics/api/config/status": json(200, { workspace: null }),
    "POST /-/guildbotics/api/config/providers/branvil/git_config": () => response,
  });
  renderWithProviders(<DeviceSettings gitAvailable onSelect={() => undefined} />);
  const card = (key: string) =>
    within(
      screen
        .getByRole("heading", { name: t(key), level: 4 })
        .closest(".mantine-Card-root")! as HTMLElement,
    );
  const registry = card("setup.device.registeredWorkspaces.title");
  const git = card("setup.device.git.title");
  expect(registry.getByRole("status")).toBeVisible();
  expect(git.getByRole("status")).toBeVisible();
  complete(json(500, { code: "test_error", message: "The device did not respond." }));
  expect(await registry.findByRole("alert")).toBeVisible();
  expect(await git.findByRole("alert")).toBeVisible();
});
