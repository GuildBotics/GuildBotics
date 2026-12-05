import { focusManager } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { App } from "./App";
import {
  getConfigStatus,
  getMemberPullRequests,
  getSchedulerStatus,
  getServiceSettings,
  getTeam,
  request,
  resetChatReceiveState,
  startScheduler,
  stopScheduler,
  updateServiceSettings,
  type RuntimeStatus,
  type ServiceSettings,
} from "./api/client";
import i18n from "./i18n";
import { configStatus, runtimeStatus as baseRuntimeStatus, runtimeUnit } from "./test/factories";
import { renderWithProviders } from "./test/render";
import "./i18n";

const t = i18n.getFixedT("en");

// jsdom lacks scrollIntoView, which Mantine's Combobox calls when opening a Select.
if (!Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = vi.fn();
}

vi.mock("./setup/SetupPage", () => ({ SetupPage: () => <div>Setup Mock</div> }));

vi.mock("./api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api/client")>();
  return {
    ...actual,
    getConfigStatus: vi.fn(),
    request: vi.fn(actual.request),
    getTeam: vi.fn(),
    getMemberStatus: vi.fn(async () => ({
      active_works: [],
      member_routines: [],
      rate_limits: {},
    })),
    getSchedulerStatus: vi.fn(),
    getMemberPullRequests: vi.fn(),
    getServiceSettings: vi.fn(),
    updateServiceSettings: vi.fn(),
    getCommandOptions: vi.fn(async () => ({ options: [] })),
    getRoutineCommandOptions: vi.fn(async () => ({ options: [] })),
    startScheduler: vi.fn(),
    stopScheduler: vi.fn(),
    resetChatReceiveState: vi.fn(),
  };
});

const getConfigStatusMock = vi.mocked(getConfigStatus);
const getTeamMock = vi.mocked(getTeam);
const getMemberPullRequestsMock = vi.mocked(getMemberPullRequests);
const getSchedulerStatusMock = vi.mocked(getSchedulerStatus);
const startSchedulerMock = vi.mocked(startScheduler);
const stopSchedulerMock = vi.mocked(stopScheduler);
const resetChatReceiveStateMock = vi.mocked(resetChatReceiveState);
const getServiceSettingsMock = vi.mocked(getServiceSettings);
const updateServiceSettingsMock = vi.mocked(updateServiceSettings);

// The server's saved settings: every screen reads them, each change is merged
// into them, and every start runs with them.
let saved: ServiceSettings;

beforeEach(() => {
  saved = {
    start_with_server: false,
    keep_awake: false,
    scheduled: true,
    routine: true,
    event_queue: true,
    routine_interval_minutes: 10,
    max_consecutive_errors: 3,
    max_open_pull_requests: 2,
  };
  getConfigStatusMock.mockReset().mockResolvedValue(configStatus());
  getTeamMock.mockReset().mockResolvedValue({
    project: { name: "Demo", language_code: "en", language_name: "English" },
    members: [
      { person_id: "alice", name: "Alice", is_active: true, roles: ["developer"] },
      { person_id: "bob", name: " ", is_active: true, roles: [] },
      { person_id: "carol", name: "Carol", is_active: true, roles: [] },
    ],
    default_person_id: "alice",
  });
  getMemberPullRequestsMock.mockReset().mockResolvedValue({});
  getSchedulerStatusMock.mockReset().mockResolvedValue(runtimeStatus());
  startSchedulerMock.mockReset().mockResolvedValue(runtimeStatus());
  stopSchedulerMock.mockReset().mockResolvedValue(runtimeStatus());
  resetChatReceiveStateMock.mockReset().mockResolvedValue({ members_reset: 1, channels_reset: 3 });
  getServiceSettingsMock.mockReset().mockImplementation(async () => structuredClone(saved));
  updateServiceSettingsMock.mockReset().mockImplementation(async (change) => {
    saved = { ...saved, ...change };
    return structuredClone(saved);
  });
});

describe("Service Runtime screen", () => {
  it.each(["starting", "running", "stopping", "stopped", "failed"] as const)(
    "shows the shared activity indicator only while active or transitioning (%s)",
    async (state) => {
      const running = state === "running";
      const transitioning = state === "starting" || state === "stopping";
      getSchedulerStatusMock.mockResolvedValue(
        runtimeStatus({
          scheduler: runtimeUnit("scheduler", { running, state, event_queue_source_enabled: true }),
          events: runtimeUnit("events", { state, running }),
        }),
      );

      renderApp("/service");
      await screen.findByRole("heading", { name: t("overview.eventsCard.title") });
      const events = within(panelFor(t("overview.eventsCard.title")));
      await waitFor(() => expect(eventsSwitch()).toBeChecked());
      const dot =
        state === "stopped"
          ? panelFor(t("overview.eventsCard.title")).querySelector(".activity-dot")
          : (await events.findByText(t(`overview.runtimeStates.${state}`))).querySelector(
              ".activity-dot",
            );
      expect(Boolean(dot)).toBe(running || transitioning);
      expect(dot?.hasAttribute("data-transition") ?? false).toBe(transitioning);

      const sidebar = screen.getByRole("link", { name: /^Service/ });
      expect(Boolean(sidebar.querySelector(".activity-dot"))).toBe(running || transitioning);
      if (transitioning) {
        expect(within(sidebar).getByText(t(`overview.runtimeStates.${state}`))).toBeVisible();
      }
    },
  );

  it("puts the route switches in the card headers and global settings in plain rows", async () => {
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    const routeTitles = [
      t("overview.routineSourceCard.title"),
      t("overview.eventsCard.title"),
      t("overview.scheduledSourceCard.title"),
      t("overview.workerCard.title"),
    ];
    const settingTitles = [t("service.startWithServer.title"), t("service.keepAwake.title")];
    for (const title of routeTitles) {
      const panel = panelFor(title);
      expect(panel).toHaveClass("mantine-Card-root");
      expect(panel.parentElement?.closest(".mantine-Card-root")).toBeNull();
    }
    for (const title of routeTitles.slice(0, 3)) {
      const panel = within(panelFor(title));
      const heading = panel.getByRole("heading");
      const target = panel.getByRole("switch", { name: t("service.sourceTarget") });
      expect(panel.getAllByRole("switch")).toEqual([target]);
      expect(target.closest(".mantine-Group-root")).toContainElement(heading);
    }
    expect(
      within(panelFor(t("overview.workerCard.title"))).getByRole("textbox", {
        name: t("service.openPullRequestLimit"),
      }),
    ).toBeInTheDocument();
    for (const title of settingTitles) {
      const row = panelFor(title);
      expect(row.closest(".mantine-Card-root")).toBeNull();
      expect(within(row).getByRole("switch", { name: title })).toBeInTheDocument();
    }
  });

  it.each(["release/2026-11-27-1", null])(
    "shows the running build below the language picker on the service screen: %s",
    async (tag) => {
      const sha = "0123456789abcdef0123456789abcdef01234567";
      const subject = "Ship the Hub build";
      vi.mocked(request).mockResolvedValueOnce({
        current: { tag, sha, subject, url: null },
        operation: null,
        target: null,
        releases: {
          running: tag,
          pending: [{ name: "release/2026-11-28-1" }],
          url: "https://example.test/releases",
        },
      });
      const user = userEvent.setup();
      renderApp("/service");
      await screen.findByRole("heading", { name: t("app.nav.service") });
      const sidebar = within(screen.getByRole("complementary"));
      const language = sidebar.getByRole("combobox", { name: t("app.language.label") });
      const name = tag ?? sha.slice(0, 8);
      const version = await sidebar.findByText(name);
      expect(
        language.compareDocumentPosition(version) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
      expect(screen.queryByText(/Hub version|release\/2026-11-28-1/)).toBeNull();
      expect(screen.queryByText(subject)).toBeNull();

      await user.hover(version);
      const tooltip = await screen.findByRole("tooltip");
      expect(within(tooltip).getByText("Running Hub")).toBeInTheDocument();
      const identity = t("hub.versionLabel", { sha, subject });
      expect(tooltip).toHaveTextContent(identity);

      await user.unhover(version);
      await user.click(sidebar.getByRole("button", { name: "Collapse the menu" }));
      expect(sidebar.getByText(`Running Hub ${name}`)).toBeInTheDocument();
      act(() => sidebar.getByRole("button", { name: t("app.language.label") }).focus());
      await user.tab();
      const compactTooltip = await screen.findByRole("tooltip", { name: /^Running Hub/ });
      expect(within(compactTooltip).getByText("Running Hub")).toBeInTheDocument();
      expect(within(compactTooltip).getByText(name)).toBeInTheDocument();
      expect(compactTooltip).toHaveTextContent(identity);
    },
  );

  it("keeps sidebar runtime indicators hidden while stopped", async () => {
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    expect(
      screen.queryByRole("status", { name: t("app.navStatus.service.running") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("status", { name: t("app.navStatus.commands.running") }),
    ).not.toBeInTheDocument();
  });

  it("shows solid sidebar indicators for running service and manual command", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "running", running: true }),
        active_works: [
          {
            id: "manual-1",
            source: "manual",
            person_id: "alice",
            command: "demo",
            started_at: "2026-07-05T00:00:00Z",
          },
        ],
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    for (const name of [t("app.navStatus.service.running"), t("app.navStatus.commands.running")]) {
      const indicator = await screen.findByRole("status", { name });
      expect(within(indicator).queryByRole("img")).not.toBeInTheDocument();
      const dot = indicator.querySelector(".activity-dot:not([data-transition])");
      expect(dot).toBeVisible();
      expect(dot).toHaveAttribute("aria-hidden", "true");
      expect(dot).toHaveAttribute("title", name);
    }
  });

  it("shows the stopping label next to both sidebar indicators", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "stopping", running: true }),
        active_works: [
          {
            id: "manual-1",
            source: "manual",
            person_id: "alice",
            command: "demo",
            started_at: "2026-07-05T00:00:00Z",
          },
        ],
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    for (const kind of ["service", "commands"]) {
      const indicator = await screen.findByRole("status", {
        name: t(`app.navStatus.${kind}.stopping`),
      });
      const transition = indicator.querySelector(".activity-indicator");
      expect(transition).toHaveAttribute("aria-hidden", "true");
      expect(transition).toHaveTextContent(t("overview.runtimeStates.stopping"));
      expect(indicator.querySelector(".activity-dot[data-transition]")).toBeVisible();
    }
  });

  it("saves each change on the server and starts with what is saved", async () => {
    const user = userEvent.setup();
    renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());

    await user.click(eventsSwitch());
    await waitFor(() =>
      expect(saved).toMatchObject({ scheduled: true, routine: true, event_queue: false }),
    );
    await user.click(screen.getByRole("button", { name: t("overview.start") }));

    await waitFor(() => expect(startSchedulerMock).toHaveBeenCalledTimes(1));
    // Only the change is sent, so what another screen saved stays.
    expect(updateServiceSettingsMock).toHaveBeenCalledWith({ event_queue: false });
    // The start sends nothing of its own: the backend reads the saved settings.
    expect(startSchedulerMock).toHaveBeenCalledWith();
  });

  it("waits to start until the last change is saved", async () => {
    let finishSave: () => void = () => undefined;
    updateServiceSettingsMock.mockImplementation(
      (change) =>
        new Promise((resolve) => {
          finishSave = () => {
            saved = { ...saved, ...change };
            resolve(structuredClone(saved));
          };
        }),
    );
    const user = userEvent.setup();
    renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());
    const start = screen.getByRole("button", { name: t("overview.start") });

    await user.click(eventsSwitch());

    await waitFor(() => expect(start).toBeDisabled());
    act(() => finishSave());
    await waitFor(() => expect(start).toBeEnabled());
  });

  it("waits to start for a change made before the screen was opened again", async () => {
    let finishSave: () => void = () => undefined;
    updateServiceSettingsMock.mockImplementation(
      (change) =>
        new Promise((resolve) => {
          finishSave = () => {
            saved = { ...saved, ...change };
            resolve(structuredClone(saved));
          };
        }),
    );
    const user = userEvent.setup();
    const { rerender } = renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());
    await user.click(eventsSwitch());

    // Away to another screen and back, on the same client, while it saves.
    rerender(appTree("/commands"));
    rerender(appTree("/service"));

    const start = await screen.findByRole("button", { name: t("overview.start") });
    // The server still has what the change replaces, so it is not read back.
    await act(async () => new Promise((resolve) => setTimeout(resolve, 50)));
    expect(getServiceSettingsMock).toHaveBeenCalledTimes(1);
    expect(eventsSwitch()).not.toBeChecked();
    expect(start).toBeDisabled();
    act(() => finishSave());
    await waitFor(() => expect(start).toBeEnabled());
    await waitFor(() => expect(getServiceSettingsMock).toHaveBeenCalledTimes(2));
    expect(eventsSwitch()).not.toBeChecked();
  });

  it("says why a change failed, also after the screen was opened again", async () => {
    let failSave: () => void = () => undefined;
    updateServiceSettingsMock.mockImplementation(
      () => new Promise((_resolve, reject) => (failSave = () => reject(new Error("disk full")))),
    );
    const user = userEvent.setup();
    const { rerender } = renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());
    await user.click(eventsSwitch());

    rerender(appTree("/commands"));
    act(() => failSave());
    rerender(appTree("/service"));

    const events = within(
      await screen.findByRole("region", { name: t("overview.eventsCard.title") }),
    );
    expect(await events.findByText(t("service.saveError"))).toBeInTheDocument();
    expect(events.getByText("disk full")).toBeInTheDocument();
    await waitFor(() => expect(eventsSwitch()).toBeChecked());
  });

  it("keeps a failed save beside its field after another field saves", async () => {
    updateServiceSettingsMock.mockRejectedValueOnce(new Error("save failed"));
    const user = userEvent.setup();
    renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());
    await user.click(eventsSwitch());
    const events = within(panelFor(t("overview.eventsCard.title")));
    expect(await events.findByText("save failed")).toBeInTheDocument();

    const keepAwake = screen.getByRole("switch", { name: t("service.keepAwake.title") });
    await user.click(keepAwake);
    await waitFor(() => expect(saved.keep_awake).toBe(true));
    expect(events.getByText("save failed")).toBeInTheDocument();
    expect(within(panelFor(t("service.keepAwake.title"))).queryByRole("alert")).toBeNull();

    await user.click(eventsSwitch());
    await waitFor(() => expect(saved.event_queue).toBe(false));
    expect(events.queryByText("save failed")).toBeNull();
  });

  it("does not let a read already under way undo a change", async () => {
    let answerRead: () => void = () => undefined;
    let finishSave: () => void = () => undefined;
    updateServiceSettingsMock.mockImplementation(
      (change) =>
        new Promise((resolve) => {
          finishSave = () => {
            saved = { ...saved, ...change };
            resolve(structuredClone(saved));
          };
        }),
    );
    const user = userEvent.setup();
    renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());
    // A read that started before the change answers with what was saved then.
    const before = structuredClone(saved);
    getServiceSettingsMock.mockImplementationOnce(
      () => new Promise((resolve) => (answerRead = () => resolve(before))),
    );
    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await waitFor(() => expect(getServiceSettingsMock).toHaveBeenCalledTimes(2));

    await user.click(eventsSwitch());
    await act(async () => {
      answerRead();
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    expect(eventsSwitch()).not.toBeChecked();
    act(() => finishSave());
    await waitFor(() => expect(getServiceSettingsMock).toHaveBeenCalledTimes(3));
    expect(eventsSwitch()).not.toBeChecked();
    focusManager.setFocused(undefined);
  });

  it("starts the services with the server once switched on", async () => {
    const user = userEvent.setup();
    renderApp("/service");
    const startWithServer = await screen.findByRole("switch", {
      name: t("service.startWithServer.title"),
    });
    await waitFor(() => expect(startWithServer).toBeEnabled());
    expect(startWithServer).not.toBeChecked();
    expect(screen.getByText(t("service.startWithServer.description"))).toBeInTheDocument();

    await user.click(startWithServer);

    await waitFor(() => expect(startWithServer).toBeChecked());
    expect(updateServiceSettingsMock).toHaveBeenCalledWith({ start_with_server: true });
    expect(saved.start_with_server).toBe(true);
  });

  it("shows that the services start with the server when that is saved", async () => {
    saved.start_with_server = true;
    renderApp("/service");
    const startWithServer = await screen.findByRole("switch", {
      name: t("service.startWithServer.title"),
    });
    await waitFor(() => expect(startWithServer).toBeChecked());
    expect(screen.getByRole("switch", { name: t("service.keepAwake.title") })).not.toBeChecked();
  });

  it("keeps this machine awake during the service once switched on, even while running", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({ scheduler: runtimeUnit("scheduler", { state: "running", running: true }) }),
    );
    const user = userEvent.setup();
    renderApp("/service");
    const keepAwake = await screen.findByRole("switch", { name: t("service.keepAwake.title") });
    await waitFor(() => expect(keepAwake).toBeEnabled());
    expect(keepAwake).not.toBeChecked();

    await user.click(keepAwake);

    await waitFor(() => expect(keepAwake).toBeChecked());
    expect(updateServiceSettingsMock).toHaveBeenCalledWith({ keep_awake: true });
  });

  it("shows the saved setting again and why saving a change failed", async () => {
    saved.keep_awake = true;
    updateServiceSettingsMock.mockRejectedValue(new Error("disk full"));
    const user = userEvent.setup();
    renderApp("/service");
    const keepAwake = await screen.findByRole("switch", { name: t("service.keepAwake.title") });
    await waitFor(() => expect(keepAwake).toBeChecked());

    await user.click(keepAwake);

    const keepAwakeSection = within(panelFor(t("service.keepAwake.title")));
    expect(await keepAwakeSection.findByText(t("service.saveError"))).toBeInTheDocument();
    expect(keepAwakeSection.getByText("disk full")).toBeInTheDocument();
    await waitFor(() => expect(keepAwake).toBeChecked());
  });

  it("says why it cannot read the settings and does not start", async () => {
    getServiceSettingsMock.mockRejectedValue(new Error("service.yml: broken"));
    renderApp("/service");

    const error = await screen.findByText(t("service.loadError"));
    expect(error.closest(".mantine-Card-root")).toBeNull();
    expect(error.compareDocumentPosition(panelFor(t("overview.routineSourceCard.title")))).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
    expect(routineSourceSwitch()).toBeDisabled();
    expect(eventsSwitch()).toBeDisabled();
    expect(screen.getByText("service.yml: broken")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("overview.start") })).toBeDisabled();
  });

  it("keeps diagnostics settings off the service screen", async () => {
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    expect(screen.queryByText(t("diagnostics.runtimeDebug.title"))).not.toBeInTheDocument();
    expect(screen.queryByText(t("diagnostics.transcripts.title"))).not.toBeInTheDocument();
  });

  it("keeps the last source on, so there is always something to start", async () => {
    const user = userEvent.setup();
    renderApp("/service");
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());

    await user.click(routineSourceSwitch());
    await user.click(scheduledSourceSwitch());

    await waitFor(() =>
      expect(saved).toMatchObject({ scheduled: false, routine: false, event_queue: true }),
    );
    expect(eventsSwitch()).toBeChecked();
    expect(eventsSwitch()).toBeDisabled();
    expect(routineSourceSwitch()).toBeEnabled();
    expect(screen.getByRole("button", { name: t("overview.start") })).toBeEnabled();
  });

  it("disables start and shows a setup link when project config is missing", async () => {
    getConfigStatusMock.mockResolvedValue(configStatus({ project_file_exists: false }));
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await waitFor(() =>
      expect(screen.getByRole("button", { name: t("overview.start") })).toBeDisabled(),
    );
    expect(screen.getByText(t("overview.setupRequiredTitle"))).toBeInTheDocument();
    expect(screen.getByRole("link", { name: t("overview.openSetup") })).toHaveAttribute(
      "href",
      "/setup",
    );
  });

  it("saves the patrol interval and the failure limit", async () => {
    const user = userEvent.setup();
    renderApp("/service");
    const interval = await screen.findByRole("textbox", {
      name: t("overview.routineIntervalMinutes"),
    });
    await waitFor(() => expect(interval).toHaveValue("10"));

    await user.clear(interval);
    await user.type(interval, "30");
    const maxErrors = screen.getByRole("textbox", { name: t("overview.maxConsecutiveErrors") });
    await user.clear(maxErrors);
    await user.type(maxErrors, "7");

    await waitFor(() =>
      expect(saved).toMatchObject({ routine_interval_minutes: 30, max_consecutive_errors: 7 }),
    );
  });

  it("shows another screen's saved settings", async () => {
    Object.assign(saved, { scheduled: false, routine: true, event_queue: false });
    saved.routine_interval_minutes = 3;
    renderApp("/service");

    await waitFor(() => expect(routineSourceSwitch()).toBeChecked());
    expect(eventsSwitch()).not.toBeChecked();
    expect(scheduledSourceSwitch()).not.toBeChecked();
    expect(screen.getByRole("textbox", { name: t("overview.routineIntervalMinutes") })).toHaveValue(
      "3",
    );
  });

  it("keeps the settings editable while the service runs, for its next start", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({ scheduler: runtimeUnit("scheduler", { state: "running", running: true }) }),
    );
    const user = userEvent.setup();
    renderApp("/service");
    await screen.findByRole("button", { name: t("overview.stop") });
    expect(screen.getByText(t("service.settingsApplyAtNextStart"))).toBeInTheDocument();
    await waitFor(() => expect(eventsSwitch()).toBeEnabled());

    await user.click(eventsSwitch());

    await waitFor(() => expect(saved.event_queue).toBe(false));
  });

  it("renders the running state and offers a stop action", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", {
          state: "running",
          running: true,
          scheduled_source_enabled: true,
          routine_source_enabled: true,
        }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await screen.findByRole("button", { name: t("overview.stop") });
    expect(screen.getAllByText(t("overview.runtimeStates.running")).length).toBeGreaterThan(0);
  });

  it("shows active manual work as a stop target", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        active_works: [
          {
            id: "work-1",
            source: "manual",
            person_id: "alice",
            command: "demo",
            started_at: "2026-07-05T00:00:00Z",
          },
        ],
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    expect(await screen.findByRole("button", { name: t("overview.stop") })).toBeEnabled();
    expect(screen.getByText(t("overview.activeWork.title"))).toBeInTheDocument();
    expect(
      screen.getByText(
        t("overview.activeWork.item", {
          source: t("overview.activeWork.sources.manual"),
          command: "demo",
        }),
      ),
    ).toBeInTheDocument();
    const person = await screen.findByText("Alice");
    expect(person.parentElement?.querySelector("img")).toHaveAttribute(
      "src",
      expect.stringContaining("/alice"),
    );
    expect(
      screen.getByText(t("overview.activeWork.title")).closest("section")?.querySelector("time"),
    ).toHaveAttribute("datetime", "2026-07-05T00:00:00Z");
    expect(screen.queryByText("alice", { exact: true })).toBeNull();
  });

  it("keeps next-start settings separate from the sources running now", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", {
          state: "running",
          running: true,
          worker_count: 1,
          active_member_count: 1,
          scheduled_source_enabled: false,
          routine_source_enabled: false,
          event_queue_source_enabled: true,
        }),
        events: runtimeUnit("events", { state: "running", running: true }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    const running = t("overview.runtimeStates.running");
    await waitFor(() => expect(routineSourceSwitch()).toBeChecked());
    expect(scheduledSourceSwitch()).toBeChecked();
    for (const source of ["routineSourceCard", "scheduledSourceCard"]) {
      const panel = within(panelFor(t(`overview.${source}.title`)));
      expect(panel.queryByText(running)).not.toBeInTheDocument();
      expect(panel.queryByText(t("overview.disabled"))).not.toBeInTheDocument();
    }
    expect(
      await within(panelFor(t("overview.eventsCard.title"))).findByText(running),
    ).toBeVisible();
    await waitFor(() =>
      expect(
        within(panelFor(t("overview.eventsCard.title"))).getByText(
          t("overview.eventsCard.workerValue", { workers: 1 }),
        ),
      ).toBeInTheDocument(),
    );
  });

  it("renders the failed state with the runtime error message", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "failed", error: "worker crashed" }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await waitFor(() =>
      expect(screen.getAllByText(t("overview.runtimeStates.failed")).length).toBeGreaterThan(0),
    );
    expect(screen.getAllByText("worker crashed").length).toBeGreaterThan(0);
  });

  it("surfaces a chat auth failure with the affected member name in the events card", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        events: runtimeUnit("events", {
          state: "running",
          running: true,
          events_auth_failed_count: 1,
          events_auth_failed_persons: ["alice"],
          events_chat_provider: "slack",
          member_routines: [],
        }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    const events = within(panelFor(t("overview.eventsCard.title")));
    expect(
      await events.findByRole("heading", {
        name: t("overview.eventsCard.authFailedTitle"),
        level: 5,
      }),
    ).toBeInTheDocument();
    expect(events.getByText(t("overview.eventsCard.authFailedBody"))).toBeInTheDocument();
    expect(await events.findByText("Alice")).toBeInTheDocument();
    expect(events.queryByText("alice", { exact: true })).toBeNull();
  });

  it("surfaces missing chat credentials with the affected member name in the events card", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        events: runtimeUnit("events", {
          state: "running",
          running: true,
          events_missing_credential_count: 1,
          events_missing_credential_persons: ["alice"],
          events_chat_provider: "slack",
          member_routines: [],
        }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    expect(
      await screen.findByText(t("overview.eventsCard.missingCredentialTitle")),
    ).toBeInTheDocument();
    const events = within(panelFor(t("overview.eventsCard.title")));
    expect(events.getByText(t("overview.eventsCard.missingCredentialBody"))).toBeInTheDocument();
    expect(await events.findByText("Alice")).toBeInTheDocument();
    expect(events.queryByText("alice", { exact: true })).toBeNull();
    expect(screen.queryByText(t("overview.eventsCard.authFailedTitle"))).not.toBeInTheDocument();
  });

  it("identifies members by ID throughout the service screen when the team cannot load", async () => {
    getTeamMock.mockRejectedValue(new Error("team unavailable"));
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "running", running: true }),
        events: runtimeUnit("events", {
          state: "running",
          running: true,
          events_auth_failed_count: 1,
          events_auth_failed_persons: ["chat-auth"],
          events_missing_credential_count: 1,
          events_missing_credential_persons: ["chat-token"],
        }),
        active_works: [
          {
            id: "work-1",
            source: "manual",
            person_id: "working-agent",
            command: "demo",
            started_at: "2026-07-05T00:00:00Z",
          },
          {
            id: "work-2",
            source: "manual",
            person_id: "",
            command: "anonymous-demo",
            started_at: "2026-07-05T00:00:00Z",
          },
        ],
      }),
    );
    renderApp("/service");

    const activeWork = (await screen.findByText(t("overview.activeWork.title"))).closest("section");
    const eventSection = within(panelFor(t("overview.eventsCard.title")));
    expect.soft(eventSection.queryByText("chat-auth")).toBeInTheDocument();
    expect.soft(eventSection.queryByText("chat-token")).toBeInTheDocument();
    expect.soft(activeWork).toContainElement(screen.queryByText("working-agent"));
    expect(within(activeWork!).getAllByText(t("overview.unknown"))).toHaveLength(1);
  });

  it("shows the stop-timeout pending warning instead of an error", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", {
          state: "failed",
          running: true,
          error: "worker did not stop before timeout",
        }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await waitFor(() =>
      expect(screen.getAllByText(t("overview.stopDelayHint")).length).toBeGreaterThan(0),
    );
    expect(screen.getAllByText(t("overview.runtimeStates.stopping")).length).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: t("overview.forceStop") })).toBeInTheDocument();
  });

  it("sends a force stop request from the stopping state", async () => {
    const user = userEvent.setup();
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "stopping", running: true }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await user.click(await screen.findByRole("button", { name: t("overview.forceStop") }));

    await waitFor(() => expect(stopSchedulerMock).toHaveBeenCalledWith({ force: true }));
  });

  it("shows an alert when the start mutation fails", async () => {
    const user = userEvent.setup();
    startSchedulerMock.mockRejectedValue(new Error("start blew up"));
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await user.click(screen.getByRole("button", { name: t("overview.start") }));

    const error = await screen.findByText(t("overview.startError"));
    const heading = screen.getByRole("heading", { name: t("app.nav.service") });
    expect(heading.closest(".mantine-Stack-root")).toContainElement(error);
    expect(error.closest(".mantine-Card-root")).toBeNull();
    expect(screen.getByText("start blew up")).toBeInTheDocument();
  });

  it("shows an alert when the stop mutation fails", async () => {
    const user = userEvent.setup();
    stopSchedulerMock.mockRejectedValue(new Error("stop blew up"));
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "running", running: true }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await user.click(await screen.findByRole("button", { name: t("overview.stop") }));

    const error = await screen.findByText(t("overview.stopError"));
    const heading = screen.getByRole("heading", { name: t("app.nav.service") });
    expect(heading.closest(".mantine-Stack-root")).toContainElement(error);
    expect(error.closest(".mantine-Card-root")).toBeNull();
    expect(screen.getByText("stop blew up")).toBeInTheDocument();
  });

  it("resets chat receive state after confirming while stopped", async () => {
    const user = userEvent.setup();
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    const resetButton = await screen.findByRole("button", {
      name: t("overview.eventsCard.chatReset.action"),
    });
    expect(resetButton).toBeEnabled();
    expect(resetButton).toHaveAccessibleDescription(t("overview.eventsCard.chatReset.description"));
    await user.click(resetButton);

    await user.click(
      await screen.findByRole("button", { name: t("overview.eventsCard.chatReset.confirm") }),
    );

    await waitFor(() => expect(resetChatReceiveStateMock).toHaveBeenCalledTimes(1));
    expect(
      await screen.findByText(
        t("overview.eventsCard.chatReset.successBody", { members: 1, channels: 3 }),
      ),
    ).toBeInTheDocument();
  });

  it("disables the chat receive reset while the runtime is running", async () => {
    getSchedulerStatusMock.mockResolvedValue(
      runtimeStatus({
        scheduler: runtimeUnit("scheduler", { state: "running", running: true }),
        events: runtimeUnit("events", { state: "running", running: true }),
      }),
    );
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    const resetButton = await screen.findByRole("button", {
      name: t("overview.eventsCard.chatReset.action"),
    });
    expect(resetButton).toBeDisabled();
    expect(resetChatReceiveStateMock).not.toHaveBeenCalled();

    const description = t("overview.eventsCard.chatReset.description");
    const reason = t("overview.eventsCard.chatReset.stoppedOnlyHint");
    expect(screen.getByText(description)).toBeVisible();
    expect(screen.getByText(reason)).toBeVisible();
    expect(resetButton).toHaveAccessibleDescription(`${description} ${reason}`);
    const subscriptions = screen.getByText(t("overview.eventsCard.subscriptions"));
    expect(subscriptions.compareDocumentPosition(resetButton)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
  });
});

describe("App routing and layout", () => {
  it("redirects to /setup when the project config is missing", async () => {
    getConfigStatusMock.mockResolvedValue(configStatus({ project_file_exists: false }));
    renderApp("/");

    expect(await screen.findByText("Setup Mock")).toBeInTheDocument();
  });

  it("redirects to /members when the project config exists", async () => {
    renderApp("/");

    expect(
      await screen.findByRole("heading", { name: t("memberStatus.title") }),
    ).toBeInTheDocument();
  });

  it("redirects /overview to /service", async () => {
    renderApp("/overview");

    expect(await screen.findByRole("heading", { name: t("app.nav.service") })).toBeInTheDocument();
  });

  it("marks the active nav item based on the current route", async () => {
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    const serviceLink = screen.getByRole("link", { name: new RegExp(t("app.nav.service")) });
    expect(serviceLink).toHaveAttribute("aria-current", "page");
    const setupLink = screen.getByRole("link", { name: new RegExp(t("app.nav.setup")) });
    expect(setupLink).not.toHaveAttribute("aria-current");
  });

  it("calls setAppLanguage when the language select changes", async () => {
    const user = userEvent.setup();
    const changeSpy = vi.spyOn(i18n, "changeLanguage");
    renderApp("/service");
    await screen.findByRole("heading", { name: t("app.nav.service") });

    await user.click(screen.getByRole("combobox", { name: t("app.language.label") }));
    await user.click(await screen.findByRole("option", { name: "日本語" }));

    await waitFor(() => expect(changeSpy).toHaveBeenCalledWith("ja"));
    changeSpy.mockRestore();
    await i18n.changeLanguage("en");
  });
});

function appTree(path: string) {
  return (
    <MemoryRouter key={path} initialEntries={[path]}>
      <App />
    </MemoryRouter>
  );
}

function renderApp(initialPath: string) {
  return renderWithProviders(appTree(initialPath));
}

function routineSourceSwitch() {
  return within(panelFor(t("overview.routineSourceCard.title"))).getByRole("switch", {
    name: t("service.sourceTarget"),
  });
}

function scheduledSourceSwitch() {
  return within(panelFor(t("overview.scheduledSourceCard.title"))).getByRole("switch", {
    name: t("service.sourceTarget"),
  });
}

function eventsSwitch() {
  return within(panelFor(t("overview.eventsCard.title"))).getByRole("switch", {
    name: t("service.sourceTarget"),
  });
}

function panelFor(title: string): HTMLElement {
  return screen.getByRole("region", { name: title });
}

function runtimeStatus(overrides: Partial<RuntimeStatus> = {}): RuntimeStatus {
  const status = baseRuntimeStatus(overrides);
  // What the backend reports for this state; the app reads it, never derives it.
  return {
    ...status,
    has_active_work:
      overrides.has_active_work ??
      (status.scheduler.running || status.events.running || (status.active_works ?? []).length > 0),
  };
}

it("saves the shared PR limit without fetching member counts while running", async () => {
  getSchedulerStatusMock.mockResolvedValue(
    runtimeStatus({
      scheduler: runtimeUnit("scheduler", { state: "running", running: true }),
    }),
  );
  const user = userEvent.setup();
  renderApp("/service");
  await screen.findByRole("button", { name: t("overview.stop") });
  const card = within(panelFor(t("overview.workerCard.title")));
  const input = card.getByRole("textbox", { name: t("service.openPullRequestLimit") });
  expect(input).toHaveAccessibleDescription(t("service.openPullRequestLimitDescription"));
  await user.clear(input);
  await user.type(input, "4");
  await waitFor(() => expect(saved.max_open_pull_requests).toBe(4));
  expect(getMemberPullRequestsMock).not.toHaveBeenCalled();
});
it("does not fetch PR counts while the service is stopped", async () => {
  renderApp("/service");
  await screen.findByRole("textbox", { name: t("service.openPullRequestLimit") });
  expect(getMemberPullRequestsMock).not.toHaveBeenCalled();
});

it("does not fetch PR counts on other pages while the service is running", async () => {
  getSchedulerStatusMock.mockResolvedValue(
    runtimeStatus({
      scheduler: runtimeUnit("scheduler", { state: "running", running: true }),
    }),
  );
  renderApp("/setup");
  await screen.findByRole("status", { name: t("app.navStatus.service.running") });
  expect(getMemberPullRequestsMock).not.toHaveBeenCalled();
});
