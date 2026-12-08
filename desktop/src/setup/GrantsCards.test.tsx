import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  type GrantEvaluation,
  type LocalGrants,
  type EnvironmentAccessStatus,
  type SharedGrants,
} from "../api/client";
import i18n from "../i18n";
import "../i18n";
import { DeviceAccessCard, DocumentsCard } from "./GrantsCards";
import { fakeApi, json } from "../test/http";
import { TestMantineProvider } from "../test/TestMantineProvider";

const evaluationRoute = "/-/guildbotics/api/intelligences/grant-evaluation";
let api: ReturnType<typeof fakeApi>;

const t = i18n.getFixedT("en");

/** How the device reports the saved grants: display form beside the grant file's spelling. */
const macStatus: EnvironmentAccessStatus = {
  documents: [
    {
      grant: "Documents/GuildBotics",
      access: "read_write",
      present: true,
      builtin: true,
    },
    { grant: "Documents", access: "read", present: true, builtin: false },
  ],
  paths: [{ grant: "/opt/nowhere", access: "read", present: false, builtin: false }],
  denied: [{ path: "$HOME/.ssh", builtin: true }],
};

function Harness({
  shared: initialShared = { documents: [] },
  local: initialLocal = { paths: [], deny: [] },
  prefill,
  onShared,
  onLocal,
}: {
  shared?: SharedGrants;
  local?: LocalGrants;
  prefill?: { card: string; path: string };
  onShared?: (shared: SharedGrants) => void;
  onLocal?: (local: LocalGrants) => void;
}) {
  const [shared, setShared] = useState(initialShared);
  const [local, setLocal] = useState(initialLocal);
  const [client] = useState(
    () => new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  );
  return (
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <DocumentsCard
          documents={shared.documents}
          status={macStatus}
          initialPath={prefill?.card === "grants-documents" ? prefill.path : undefined}
          onChange={(documents) => {
            const next = { ...shared, documents };
            setShared(next);
            onShared?.(next);
          }}
        />
        <DeviceAccessCard
          local={local}
          status={macStatus}
          initialPath={prefill?.card === "grants-device" ? prefill.path : undefined}
          onChange={(next) => {
            setLocal(next);
            onLocal?.(next);
          }}
        />
      </TestMantineProvider>
    </QueryClientProvider>
  );
}

const addLabel = t("setup.intelligence.grants.add");

async function openGrantDialog(
  user: ReturnType<typeof userEvent.setup>,
  scope: ReturnType<typeof within>,
) {
  await user.click(scope.getByRole("button", { name: addLabel }));
  return within(screen.getByRole("dialog", { name: addLabel }));
}

function evaluation(overrides: Partial<GrantEvaluation> = {}): GrantEvaluation {
  return {
    valid: true,
    reason: "",
    present: true,
    ...overrides,
  };
}

beforeEach(() => {
  api = fakeApi({
    "GET /-/guildbotics/api/health": json(200, { machine_name: "studio" }),
    [`GET ${evaluationRoute}`]: ({ search }) => {
      const params = new URLSearchParams(search);
      const path = params.get("path") ?? "";
      if (path === "..") {
        return json(200, evaluation({ valid: false, reason: "'..' must name a directory" }));
      }
      if (params.get("scope") === "deny") return json(200, evaluation());
      const protectedPath = path.startsWith(".ssh");
      return json(
        200,
        evaluation({
          present: path !== "Projects/new",
          valid: !protectedPath,
          reason: protectedPath ? "Protected path: ~/.ssh" : "",
        }),
      );
    },
  });
});

afterEach(() => {
  vi.useRealTimers();
});

/**
 * A user on a fake clock. A typed path is judged once the typing settles;
 * `settle` lets that debounce pass without waiting for it in real time.
 */
function userOnFakeClock() {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  return {
    user: userEvent.setup({ advanceTimers: vi.advanceTimersByTime }),
    settle: () => vi.advanceTimersByTimeAsync(1000),
  };
}

describe("directory access cards", () => {
  it("lists documents and, for this device, PATH directories, added paths, denies, and what stays closed", async () => {
    render(
      <Harness
        shared={{ documents: [{ path: "Documents", access: "read" }] }}
        local={{
          paths: [
            { path: ".cache/uv", access: "read_write" },
            { path: "/opt/nowhere", access: "read" },
          ],
          deny: ["/opt/homebrew/etc"],
        }}
      />,
    );

    const documents = screen.getByTestId("grants:document");
    expect(documents).toHaveTextContent("Documents");
    // Presence is on the server's machine, which the badge names.
    await waitFor(() =>
      expect(documents).toHaveTextContent(
        t("setup.intelligence.grants.presentHere", { machine: "studio" }),
      ),
    );
    expect(
      within(documents).getByRole("combobox", {
        name: t("setup.intelligence.grants.accessFor", { path: "Documents" }),
      }),
    ).toHaveValue(t("setup.intelligence.grants.accessLabels.read"));
    const device = screen.getByTestId("grants:device");
    expect(device).toHaveTextContent(".cache/uv");
    // A path this device lacks is marked on its row, where it can be fixed.
    expect(device).toHaveTextContent(
      `/opt/nowhere${t("setup.intelligence.grants.absentHere", { machine: "studio" })}`,
    );
    expect(device).toHaveTextContent("/opt/homebrew/etc");
    expect(device).toHaveTextContent(`$HOME/.ssh${t("setup.intelligence.deviceAccess.builtin")}`);
  });

  it("adds a typed path as read/write or as a deny once the keystrokes settle, and removes them", async () => {
    const { user, settle } = userOnFakeClock();
    const onLocal = vi.fn();
    render(<Harness onLocal={onLocal} />);
    const device = within(screen.getByTestId("grants:device"));
    const dialog = await openGrantDialog(user, device);
    const path = dialog.getByRole("textbox", { name: t("setup.intelligence.grants.path") });
    const kind = dialog.getByRole("combobox", { name: t("setup.intelligence.grants.access") });
    const add = dialog.getByRole("button", { name: t("setup.intelligence.grants.add") });

    await user.type(path, "..");
    await settle();
    await dialog.findByText("'..' must name a directory");
    expect(add).toBeDisabled();

    await user.clear(path);
    await user.type(path, ".cache/uv");
    await user.click(kind);
    await user.click(
      await screen.findByRole("option", {
        name: t("setup.intelligence.grants.accessLabels.read_write"),
      }),
    );
    await settle();
    await waitFor(() => expect(add).toBeEnabled());
    await user.click(add);
    expect(onLocal).toHaveBeenLastCalledWith({
      paths: [{ path: ".cache/uv", access: "read_write" }],
      deny: [],
    });
    expect(screen.queryByText(t("setup.intelligence.grants.duplicate"))).not.toBeInTheDocument();

    const denyDialog = await openGrantDialog(user, device);
    const denyAdd = denyDialog.getByRole("button", { name: addLabel });
    await user.type(
      denyDialog.getByRole("textbox", { name: t("setup.intelligence.grants.path") }),
      "/opt/homebrew/etc",
    );
    await user.click(
      denyDialog.getByRole("combobox", { name: t("setup.intelligence.grants.access") }),
    );
    await user.click(
      await screen.findByRole("option", { name: t("setup.intelligence.deviceAccess.deny") }),
    );
    await settle();
    await waitFor(() => expect(denyAdd).toBeEnabled());
    const judged = api.calls("GET", evaluationRoute).map(({ search }) => {
      const params = new URLSearchParams(search);
      return [params.get("scope"), params.get("path")];
    });
    expect(judged.filter(([, p]) => p?.startsWith("/opt"))).toEqual([
      ["deny", "/opt/homebrew/etc"],
    ]);
    await user.click(denyAdd);
    expect(onLocal).toHaveBeenLastCalledWith({
      paths: [{ path: ".cache/uv", access: "read_write" }],
      deny: ["/opt/homebrew/etc"],
    });

    // A deny row carries the same select: turning it into a read grant moves
    // it between the two lists in place.
    const etc = device.getByRole("combobox", {
      name: t("setup.intelligence.grants.accessFor", { path: "/opt/homebrew/etc" }),
    });
    expect(etc).toHaveValue(t("setup.intelligence.deviceAccess.deny"));
    await user.click(etc);
    await user.click(
      await screen.findByRole("option", { name: t("setup.intelligence.grants.accessLabels.read") }),
    );
    expect(onLocal).toHaveBeenLastCalledWith({
      paths: [
        { path: ".cache/uv", access: "read_write" },
        { path: "/opt/homebrew/etc", access: "read" },
      ],
      deny: [],
    });
    await user.click(
      device.getByRole("button", {
        name: t("setup.intelligence.grants.remove", { path: "/opt/homebrew/etc" }),
      }),
    );
    expect(onLocal).toHaveBeenLastCalledWith({
      paths: [{ path: ".cache/uv", access: "read_write" }],
      deny: [],
    });
    await user.click(
      device.getByRole("button", {
        name: t("setup.intelligence.grants.remove", { path: ".cache/uv" }),
      }),
    );
    expect(onLocal).toHaveBeenLastCalledWith({ paths: [], deny: [] });
  });

  it("starts the path field of the card another screen pointed at with the directory it sent", () => {
    render(<Harness prefill={{ card: "grants-device", path: "/Volumes/data" }} />);

    expect(screen.getAllByRole("dialog", { name: addLabel })).toHaveLength(1);
    const dialog = within(screen.getByRole("dialog", { name: addLabel }));
    expect(dialog.getByRole("textbox", { name: t("setup.intelligence.grants.path") })).toHaveValue(
      "/Volumes/data",
    );
  });

  it("changes a shared document's access in place", async () => {
    const user = userEvent.setup();
    const onShared = vi.fn();
    render(
      <Harness
        shared={{ documents: [{ path: "Documents", access: "read" }] }}
        onShared={onShared}
      />,
    );
    const access = within(screen.getByTestId("grants:document")).getByRole("combobox", {
      name: t("setup.intelligence.grants.accessFor", { path: "Documents" }),
    });

    await user.click(access);
    await user.click(
      await screen.findByRole("option", {
        name: t("setup.intelligence.grants.accessLabels.read_write"),
      }),
    );

    expect(onShared).toHaveBeenLastCalledWith({
      documents: [{ path: "Documents", access: "read_write" }],
    });
  });

  it("takes the server path as it is typed", async () => {
    const user = userEvent.setup();
    render(<Harness />);
    const device = within(screen.getByTestId("grants:device"));
    const dialog = await openGrantDialog(user, device);
    const path = dialog.getByRole("textbox", { name: t("setup.intelligence.grants.path") });

    await user.type(path, ".cache/pnpm");
    expect(path).toHaveValue(".cache/pnpm");
  });

  it("lists the exchange directory GuildBotics grants itself, fixed and not addable again", async () => {
    const user = userEvent.setup();
    render(<Harness />);
    const documents = within(screen.getByTestId("grants:document"));

    // Shown first in the device's spelling, with its access as a label rather
    // than a control, and no remove button.
    const row = within(
      documents.getByText("Documents/GuildBotics").closest(".setting-row") as HTMLElement,
    );
    expect(row.getByText(t("setup.intelligence.documents.builtin"))).toBeInTheDocument();
    expect(
      row.getByText(t("setup.intelligence.grants.accessLabels.read_write")),
    ).toBeInTheDocument();
    expect(
      documents.queryByRole("combobox", {
        name: t("setup.intelligence.grants.accessFor", { path: "Documents/GuildBotics" }),
      }),
    ).not.toBeInTheDocument();
    expect(
      documents.queryByRole("button", {
        name: t("setup.intelligence.grants.remove", { path: "Documents/GuildBotics" }),
      }),
    ).not.toBeInTheDocument();

    // Typing it again is a duplicate, not a second row.
    const dialog = await openGrantDialog(user, documents);
    await user.type(
      dialog.getByRole("textbox", { name: t("setup.intelligence.grants.path") }),
      "Documents/GuildBotics",
    );
    expect(await dialog.findByText(t("setup.intelligence.grants.duplicate"))).toBeInTheDocument();
    expect(dialog.getByRole("button", { name: addLabel })).toBeDisabled();
  });

  it("rejects a protected path and adds an ordinary document path", async () => {
    const { user, settle } = userOnFakeClock();
    const onShared = vi.fn();
    render(<Harness onShared={onShared} />);
    const documents = within(screen.getByTestId("grants:document"));
    const dialog = await openGrantDialog(user, documents);
    const path = dialog.getByRole("textbox", { name: t("setup.intelligence.grants.path") });
    const add = dialog.getByRole("button", { name: addLabel });

    await user.type(path, "..");
    await settle();
    await dialog.findByText("'..' must name a directory");

    await user.clear(path);
    await user.type(path, ".ssh");
    await settle();
    await dialog.findByText("Protected path: ~/.ssh");
    expect(add).toBeDisabled();
    expect(onShared).not.toHaveBeenCalled();
    await user.clear(path);
    await user.type(path, "Documents/notes");
    await settle();
    await waitFor(() => expect(add).toBeEnabled());
    await user.click(add);

    expect(onShared).toHaveBeenLastCalledWith({
      documents: [{ path: "Documents/notes", access: "read" }],
    });
    expect(screen.queryByRole("dialog", { name: addLabel })).not.toBeInTheDocument();
    const reopened = await openGrantDialog(user, documents);
    expect(
      reopened.getByRole("textbox", { name: t("setup.intelligence.grants.path") }),
    ).toHaveValue("");
    expect(screen.queryByText(t("setup.intelligence.grants.duplicate"))).not.toBeInTheDocument();
  });
});
