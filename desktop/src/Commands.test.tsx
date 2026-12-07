import { Notifications, notifications } from "@mantine/notifications";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fill } from "./test/fill";

import {
  ApiRequestError,
  applyCommandAuthoring,
  authorCommand,
  createCommandFile,
  deleteCommandFile,
  getCommandFile,
  getCommandFileExecutionStatus,
  getConfigStatus,
  getTeam,
  getTraceDetail,
  getTraces,
  listCommandFiles,
  runCommand,
  uploadCommandInputFile,
  updateCommandFile,
  type CommandFileDetail,
  type CommandFileExecutionStatus,
  type CommandFileSummary,
  type TeamSummary,
  type TraceDetailResponse,
  type TraceRecord,
} from "./api/client";
import i18n from "./i18n";
import "./i18n";
import { configStatus, makeTraceRecord } from "./test/factories";
import { applyChange } from "./repository/query/events";
import { TestMantineProvider } from "./test/TestMantineProvider";

const t = i18n.getFixedT("en");

// Replace the CodeMirror editor with a plain textarea + save button so the
// page's dirty/save wiring is testable without driving CodeMirror in jsdom.
vi.mock("./commands/CommandEditor", () => ({
  CommandEditor: ({
    value,
    onChange,
    onSave,
  }: {
    value: string;
    onChange: (value: string) => void;
    onSave: () => void;
  }) => (
    <div>
      <textarea aria-label="editor" value={value} onChange={(e) => onChange(e.target.value)} />
      <button type="button" onClick={onSave}>
        mock-save-shortcut
      </button>
    </div>
  ),
}));

vi.mock("./setup/SetupPage", () => ({ SetupPage: () => <div>Setup Mock</div> }));

vi.mock("./api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api/client")>();
  return {
    ...actual,
    getRunFiles: vi.fn(async () => ({ files: [] })),
    applyCommandAuthoring: vi.fn(),
    authorCommand: vi.fn(),
    getConfigStatus: vi.fn(),
    getServerMachineName: vi.fn(async () => "studio"),
    getTeam: vi.fn(),
    getTraceDetail: vi.fn(),
    getTraces: vi.fn(),
    listCommandFiles: vi.fn(),
    getCommandFile: vi.fn(),
    createCommandFile: vi.fn(),
    deleteCommandFile: vi.fn(),
    updateCommandFile: vi.fn(),
    getCommandFileExecutionStatus: vi.fn(),
    runCommand: vi.fn(),
    uploadCommandInputFile: vi.fn(),
  };
});

const getConfigStatusMock = vi.mocked(getConfigStatus);
const applyCommandAuthoringMock = vi.mocked(applyCommandAuthoring);
const authorCommandMock = vi.mocked(authorCommand);
const getTeamMock = vi.mocked(getTeam);
const getTraceDetailMock = vi.mocked(getTraceDetail);
const getTracesMock = vi.mocked(getTraces);

// The runs the server recorded, newest first: what every screen reads.
let runs: TraceDetailResponse[];

function run(
  traceId: string,
  status: string,
  records: Partial<TraceRecord>[] = [],
): TraceDetailResponse {
  return {
    summary: {
      trace_id: traceId,
      source: "manual",
      person_id: "bot",
      command: "greet",
      workflow: "",
      title: "",
      started_at: "2026-06-04T01:00:00Z",
      updated_at: "2026-06-04T01:00:00Z",
      status,
      event_count: records.length,
      log_count: 0,
      error_count: 0,
      span_count: 0,
      attributes: { "run.entry": "command" },
    },
    records: records.map((record) => makeTraceRecord({ trace_id: traceId, ...record })),
    transcript_available: true,
  };
}

function printed(output: string): Partial<TraceRecord> {
  return { kind: "io", type: "command.output", payload: { output } };
}
const listCommandFilesMock = vi.mocked(listCommandFiles);
const getCommandFileMock = vi.mocked(getCommandFile);
const createCommandFileMock = vi.mocked(createCommandFile);
const deleteCommandFileMock = vi.mocked(deleteCommandFile);
const updateCommandFileMock = vi.mocked(updateCommandFile);
const executionStatusMock = vi.mocked(getCommandFileExecutionStatus);
const runCommandMock = vi.mocked(runCommand);

function team(overrides: Partial<TeamSummary> = {}): TeamSummary {
  return {
    project: { language_code: "en" },
    members: [{ person_id: "bot", name: "Bot", is_active: true }],
    default_person_id: "bot",
    ...overrides,
  };
}

function summary(overrides: Partial<CommandFileSummary> = {}): CommandFileSummary {
  return {
    id: "greet-id",
    command: "greet",
    label: "Greet",
    description: "",
    relative_path: "greet.md",
    format: "markdown",
    ...overrides,
  };
}

function detail(overrides: Partial<CommandFileDetail> = {}): CommandFileDetail {
  return {
    ...summary(),
    content: "---\nname: Greet\n---\nHi\n",
    revision: "rev-1",
    arguments: [],
    inputs: { defined_args: "auto", extra_args: "hidden", message: "optional" },
    ...overrides,
  };
}

function status(overrides: Partial<CommandFileExecutionStatus> = {}): CommandFileExecutionStatus {
  return {
    requirements: [],
    blocking_code: null,
    blocking_context: {},
    ...overrides,
  };
}

beforeEach(() => {
  notifications.clean();
  window.localStorage.clear();
  getConfigStatusMock.mockReset().mockResolvedValue(configStatus());
  authorCommandMock.mockReset().mockResolvedValue({
    trace_id: "author-trace-1",
    message: "This is possible.",
    action: "answer",
    changes: [],
  });
  applyCommandAuthoringMock.mockReset().mockResolvedValue({
    files: [
      detail({
        content: "---\nname: Friendly greet\nbrain: none\n---\nHello there!\n",
        revision: "rev-2",
      }),
    ],
  });
  getTeamMock.mockReset().mockResolvedValue(team());
  runs = [];
  getTracesMock
    .mockReset()
    .mockImplementation(async () => ({ traces: runs.flatMap((item) => item.summary ?? []) }));
  getTraceDetailMock.mockReset().mockImplementation(
    async (traceId) =>
      runs.find((item) => item.summary?.trace_id === traceId) ?? {
        summary: null,
        records: [],
      },
  );
  listCommandFilesMock.mockReset().mockResolvedValue({ files: [summary()] });
  getCommandFileMock.mockReset().mockResolvedValue(detail());
  createCommandFileMock
    .mockReset()
    .mockResolvedValue(detail({ id: "new-id", command: "reports/weekly" }));
  deleteCommandFileMock.mockReset().mockResolvedValue({ files: [] });
  updateCommandFileMock
    .mockReset()
    .mockImplementation((_id, body) =>
      Promise.resolve(detail({ revision: "rev-2", content: body.content })),
    );
  executionStatusMock.mockReset().mockResolvedValue(status());
  runCommandMock.mockReset().mockImplementation(async () => {
    runs.unshift(run("run-1", "success", [printed("done")]));
  });
});

async function renderPage(entry = "/commands") {
  const { CommandsPage } = await import("./commands/CommandsPage");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <TestMantineProvider>
      <Notifications />
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[entry]}>
          <CommandsPage />
        </MemoryRouter>
      </QueryClientProvider>
    </TestMantineProvider>,
  );
  return { ...view, client };
}

/**
 * Open the AI assistant drawer, which hosts the authoring conversation the way
 * the diagnostics screen hosts troubleshooting.
 */
async function openAssistant(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole("button", { name: t("commands.authoring.open") }));
  return await screen.findByRole("textbox", { name: t("commands.authoring.inputLabel") });
}

describe("Command editor screen", () => {
  it("shows the empty state when there are no commands", async () => {
    listCommandFilesMock.mockResolvedValue({ files: [] });
    await renderPage();

    expect(await screen.findByText(t("commands.emptyTitle"))).toBeInTheDocument();
  });

  it("loads the selected command source and path into the editor", async () => {
    await renderPage();

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    expect(editor).toHaveValue("---\nname: Greet\n---\nHi\n");
    expect(screen.getByTitle("/workspace/.guildbotics/config/commands/greet.md")).toBeVisible();
  });

  it("keeps the assistant out of the way until it is asked for", async () => {
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    // The conversation is a drawer, as on the diagnostics screen, so the editor
    // owns the full width until the user opens it.
    expect(
      screen.queryByRole("textbox", { name: t("commands.authoring.inputLabel") }),
    ).not.toBeInTheDocument();

    await openAssistant(user);

    expect(
      screen.getByRole("textbox", { name: t("commands.authoring.inputLabel") }),
    ).toBeInTheDocument();
  });

  it("keeps the path by the command selection and the state by Save", async () => {
    const { container } = await renderPage();
    await screen.findByLabelText("editor");

    const bar = container.querySelector<HTMLElement>(".command-bar");
    expect(bar).not.toBeNull();
    const inBar = within(bar as HTMLElement);
    expect(inBar.getByRole("combobox", { name: t("commands.editSelectLabel") })).toHaveValue(
      "Greet (greet)",
    );
    const save = screen.getByRole("button", { name: t("commands.save") });
    expect(save.parentElement).toContainElement(screen.getByText(t("commands.saveState.clean")));
    expect(inBar.getByTitle("/workspace/.guildbotics/config/commands/greet.md")).toBeVisible();
    expect(inBar.getByRole("button", { name: t("commands.copyScriptPath") })).toBeEnabled();
  });

  it("shows the command a link names", async () => {
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "weekly-id", command: "reports/weekly", label: "Weekly" })],
    });
    await renderPage("/commands?command=reports%2Fweekly");

    await waitFor(() => expect(getCommandFileMock).toHaveBeenCalledWith("weekly-id"));
    expect(screen.queryByText(t("commands.linkedCommandMissing.title"))).not.toBeInTheDocument();
  });

  it("says so when a link names a command the workspace does not have", async () => {
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "weekly-id", command: "reports/weekly", label: "Weekly" })],
    });
    await renderPage("/commands?command=workflows%2Fticket_driven_workflow");

    expect(await screen.findByText(t("commands.linkedCommandMissing.title"))).toBeInTheDocument();
    expect(
      screen.getByText(
        t("commands.linkedCommandMissing.body", { command: "workflows/ticket_driven_workflow" }),
      ),
    ).toBeInTheDocument();
    // The usual selection stays: the first command, as with no link.
    await waitFor(() => expect(getCommandFileMock).toHaveBeenCalledWith(summary().id));
    expect(getCommandFileMock).not.toHaveBeenCalledWith("weekly-id");
  });

  it("hydrates the persisted per-workspace state after the config resolves", async () => {
    // storageDir arrives asynchronously; a value stored under that workspace key
    // must still be restored even though the first render had no storageDir.
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "other-id", command: "other", label: "Other" })],
    });
    getCommandFileMock.mockImplementation((id) =>
      Promise.resolve(id === "other-id" ? detail({ id: "other-id", command: "other" }) : detail()),
    );
    window.localStorage.setItem(
      "guildbotics.commands.editorState:/workspace/.guildbotics",
      JSON.stringify({ selectedFileId: "other-id" }),
    );
    await renderPage();

    // The restored selection wins over the default first file.
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: t("commands.editSelectLabel") })).toHaveValue(
        "Other (other)",
      ),
    );
  });

  it("marks the buffer dirty on edit and enables save", async () => {
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");

    expect(screen.getByText(t("commands.saveState.clean"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.save") })).toBeDisabled();

    await fill(user, editor, "!");

    expect(await screen.findByText(t("commands.saveState.dirty"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.save") })).toBeEnabled();
  });

  it("does not change the editor when the AI answers a question", async () => {
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");

    await fill(
      user,
      await openAssistant(user),
      "Can this be done? Just tell me whether it is possible.",
    );
    await user.click(screen.getByRole("button", { name: t("commands.authoring.send") }));

    await waitFor(() =>
      expect(authorCommandMock).toHaveBeenCalledWith({
        mode: "edit",
        conversation_id: expect.any(String),
        command: "greet",
        format: "markdown",
        content: "---\nname: Greet\n---\nHi\n",
        file_id: "greet-id",
        revision: "rev-1",
        message: "Can this be done? Just tell me whether it is possible.",
        person: "bot",
      }),
    );
    expect(editor).toHaveValue("---\nname: Greet\n---\nHi\n");
    expect(screen.getByText("This is possible.")).toBeInTheDocument();
    expect(screen.getByText(t("commands.saveState.clean"))).toBeInTheDocument();
    expect(applyCommandAuthoringMock).not.toHaveBeenCalled();
  });

  it("changes the editor only after the user applies an AI proposal", async () => {
    const proposed = "---\nname: Friendly greet\nbrain: none\n---\nHello there!\n";
    const helperChange = {
      operation: "create" as const,
      command: "helpers/greet-input",
      format: "python" as const,
      relative_path: "helpers/greet-input.py",
      content: "def main(context):\n    return context.pipe\n",
      file_id: "",
      expected_revision: "",
    };
    const updateChange = {
      operation: "update" as const,
      command: "greet",
      format: "markdown" as const,
      relative_path: "greet.md",
      content: proposed,
      file_id: "greet-id",
      expected_revision: "rev-1",
    };
    authorCommandMock.mockResolvedValue({
      trace_id: "author-trace-1",
      message: "Review the proposed change.",
      action: "propose_changes",
      changes: [helperChange, updateChange],
    });
    applyCommandAuthoringMock.mockResolvedValue({
      files: [
        detail({
          id: "helper-id",
          command: "helpers/greet-input",
          format: "python",
          relative_path: "helpers/greet-input.py",
          content: helperChange.content,
          revision: "helper-rev",
        }),
        detail({ content: proposed, revision: "rev-2" }),
      ],
    });
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText<HTMLTextAreaElement>("editor");

    await fill(user, await openAssistant(user), "Make it friendlier");
    await user.click(screen.getByRole("button", { name: t("commands.authoring.send") }));

    const assistant = screen.getByRole("region", { name: t("commands.authoring.title") });
    await waitFor(() =>
      expect(assistant).toHaveTextContent(t("commands.authoringProposal.ready", { count: 2 })),
    );
    expect(assistant).toHaveTextContent("Review the proposed change.");
    expect(within(assistant).queryByDisplayValue(helperChange.content)).not.toBeInTheDocument();

    const review = within(screen.getByRole("dialog")).getByRole("region", {
      name: t("commands.authoringProposal.reviewRegion"),
    });
    expect(within(review).getByRole("tab", { name: /Current.*greet\.md/ })).toBeInTheDocument();
    expect(
      within(review).getByRole("tab", { name: /Create.*helpers\/greet-input\.py/ }),
    ).toBeInTheDocument();
    expect(within(review).getByRole("tab", { name: /Update.*greet\.md/ })).toBeInTheDocument();
    expect(
      within(review).getByRole("region", {
        name: t("commands.authoringProposal.sourceLabel", {
          path: "/workspace/.guildbotics/config/commands/helpers/greet-input.py",
        }),
      }),
    ).toHaveTextContent("return context.pipe");

    await user.click(within(review).getByRole("tab", { name: /Current.*greet\.md/ }));
    expect(
      within(review).getByRole("region", {
        name: t("commands.authoringProposal.sourceLabel", {
          path: "/workspace/.guildbotics/config/commands/greet.md",
        }),
      }),
    ).toHaveTextContent("name: Greet");
    await user.click(within(review).getByRole("tab", { name: /Update.*greet\.md/ }));
    const diff = within(review).getByRole("table", {
      name: t("commands.authoringProposal.diffLabel", {
        path: "/workspace/.guildbotics/config/commands/greet.md",
      }),
    });
    expect(diff.querySelector('[data-diff-kind="deletion"]')).toHaveTextContent("name: Greet");
    expect(diff.querySelector('[data-diff-kind="addition"]')).toHaveTextContent(
      "name: Friendly greet",
    );
    expect(applyCommandAuthoringMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: t("commands.authoringProposal.apply") }));

    await waitFor(() =>
      expect(applyCommandAuthoringMock).toHaveBeenCalledWith([helperChange, updateChange]),
    );
    expect(await screen.findByLabelText<HTMLTextAreaElement>("editor")).toHaveValue(proposed);
    expect(screen.getByText(t("commands.saveState.clean"))).toBeInTheDocument();
  });

  it("keeps the open command selected when a proposal only creates another file", async () => {
    const helperChange = {
      operation: "create" as const,
      command: "helpers/greet-input",
      format: "python" as const,
      relative_path: "helpers/greet-input.py",
      content: "def main(context):\n    return context.pipe\n",
      file_id: "",
      expected_revision: "",
    };
    authorCommandMock.mockResolvedValue({
      trace_id: "author-trace-1",
      message: helperChange.content,
      action: "propose_changes",
      changes: [helperChange],
    });
    applyCommandAuthoringMock.mockResolvedValue({
      files: [
        detail({
          id: "helper-id",
          command: helperChange.command,
          format: helperChange.format,
          relative_path: helperChange.relative_path,
          content: helperChange.content,
          revision: "helper-rev",
        }),
      ],
    });
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await fill(user, await openAssistant(user), "Create a helper instead of changing this command");
    await user.click(screen.getByRole("button", { name: t("commands.authoring.send") }));

    const assistant = screen.getByRole("region", { name: t("commands.authoring.title") });
    expect(within(assistant).queryByText(helperChange.content)).not.toBeInTheDocument();
    expect(within(assistant).queryByDisplayValue(helperChange.content)).not.toBeInTheDocument();
    const review = await screen.findByRole("region", {
      name: t("commands.authoringProposal.reviewRegion"),
    });
    expect(
      within(review).getByRole("region", {
        name: t("commands.authoringProposal.sourceLabel", {
          path: "/workspace/.guildbotics/config/commands/helpers/greet-input.py",
        }),
      }),
    ).toHaveTextContent("return context.pipe");

    await user.click(
      within(review).getByRole("button", { name: t("commands.authoringProposal.apply") }),
    );

    await waitFor(() => expect(applyCommandAuthoringMock).toHaveBeenCalledWith([helperChange]));
    expect(screen.getByLabelText("editor")).toHaveValue("---\nname: Greet\n---\nHi\n");
    expect(screen.getByTitle("/workspace/.guildbotics/config/commands/greet.md")).toBeVisible();
  });

  it("switches the member used by the AI assistant", async () => {
    getTeamMock.mockResolvedValue(
      team({
        members: [
          { person_id: "bot", name: "Bot", is_active: true },
          { person_id: "aiko", name: "Aiko", is_active: true },
        ],
      }),
    );
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    // The assistant's member lives in the drawer title; the run member stays on
    // the run bar, so the two selectors can no longer be confused.
    await openAssistant(user);
    await user.click(
      screen.getByRole("button", {
        name: t("commands.authoring.runner", { member: "Bot" }),
      }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Aiko" }));
    // Switching members starts a new conversation, so the input is re-mounted.
    await fill(
      user,
      screen.getByRole("textbox", { name: t("commands.authoring.inputLabel") }),
      "Make it friendlier",
    );
    await user.click(screen.getByRole("button", { name: t("commands.authoring.send") }));

    await waitFor(() =>
      expect(authorCommandMock).toHaveBeenCalledWith(expect.objectContaining({ person: "aiko" })),
    );
    expect(
      screen.getByRole("button", { name: t("commands.runner", { member: "Bot" }) }),
    ).toBeInTheDocument();
  });

  it("shows AI authoring errors in the assistant panel", async () => {
    authorCommandMock.mockRejectedValue(new Error("Agent unavailable"));
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await fill(user, await openAssistant(user), "Update it");
    await user.click(screen.getByRole("button", { name: t("commands.authoring.send") }));

    expect(await screen.findByText(t("commands.authoring.errorTitle"))).toBeInTheDocument();
    expect(screen.getByText("Agent unavailable")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: t("commands.authoring.inputLabel") })).toHaveValue(
      "Update it",
    );
  });

  it("leaves an AI authoring failure behind when another command is opened", async () => {
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "other-id", command: "other", label: "Other" })],
    });
    getCommandFileMock.mockImplementation((id) =>
      Promise.resolve(id === "other-id" ? detail({ id: "other-id", command: "other" }) : detail()),
    );
    authorCommandMock.mockRejectedValue(new Error("Agent unavailable"));
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await fill(user, await openAssistant(user), "Update it");
    await user.click(screen.getByRole("button", { name: t("commands.authoring.send") }));
    expect(await screen.findByText("Agent unavailable")).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: t("commands.editSelectLabel") }));
    await user.click(await screen.findByText("Other (other)"));

    // The failure belonged to the previous command's conversation.
    await waitFor(() => expect(screen.queryByText("Agent unavailable")).not.toBeInTheDocument());
    expect(screen.queryByText(t("commands.authoring.errorTitle"))).not.toBeInTheDocument();
  });

  it("saves via the editor shortcut and returns to a clean state", async () => {
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await fill(user, editor, "X");

    await user.click(screen.getByRole("button", { name: "mock-save-shortcut" }));

    await waitFor(() =>
      expect(updateCommandFileMock).toHaveBeenCalledWith("greet-id", {
        content: "---\nname: Greet\n---\nHi\nX",
        expected_revision: "rev-1",
      }),
    );
    expect(await screen.findByText(t("commands.saveState.clean"))).toBeInTheDocument();
  });

  it("saves invalid source but blocks execution until it is corrected", async () => {
    executionStatusMock.mockImplementation((_fileId, params) =>
      Promise.resolve(
        params.expected_revision === "rev-2"
          ? status({
              blocking_code: "command_file_invalid_source",
              blocking_context: { message: "Command 'args' must be a mapping." },
            })
          : status(),
      ),
    );
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await fill(user, editor, "X");
    await user.click(screen.getByRole("button", { name: t("commands.save") }));

    expect(await screen.findByText(t("commands.saveState.clean"))).toBeInTheDocument();
    expect(screen.queryByText(t("commands.saveErrorTitle"))).not.toBeInTheDocument();
    expect(await screen.findByText(t("commands.runBlockedTitle"))).toBeInTheDocument();
    expect(screen.getByText(t("commands.errors.command_file_invalid_source"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.saveAndRun") })).toBeDisabled();
    expect(editor).toHaveValue("---\nname: Greet\n---\nHi\nX");
  });

  it("shows a save-and-run failure once beside the run action without starting a run", async () => {
    const user = userEvent.setup();
    updateCommandFileMock.mockRejectedValue(new Error("The source could not be written."));
    await renderPage();
    const editor = await screen.findByLabelText("editor");
    const select = screen.getByRole("combobox", { name: t("commands.editSelectLabel") });
    const save = screen.getByRole("button", { name: t("commands.save") });
    const run = screen.getByRole("button", { name: t("commands.saveAndRun") });
    const input = screen.getByRole("textbox", { name: t("commands.message") });

    expect(select.compareDocumentPosition(save) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(input.compareDocumentPosition(run) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    fireEvent.change(editor, { target: { value: "changed" } });
    await user.click(run);

    const error = await screen.findByText("The source could not be written.");
    expect(error.closest("section")).toContainElement(run);
    expect(screen.getAllByText("The source could not be written.")).toHaveLength(1);
    expect(screen.queryByText(t("commands.runFailed"))).not.toBeInTheDocument();
    expect(runCommandMock).not.toHaveBeenCalled();
    expect(editor).toHaveValue("changed");
  });

  it("shows a conflict alert on a stale revision", async () => {
    updateCommandFileMock.mockRejectedValue(
      new ApiRequestError({
        code: "command_file_changed",
        message: "changed",
        context: {},
      }),
    );
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await fill(user, editor, "X");
    await user.click(screen.getByRole("button", { name: t("commands.save") }));

    expect(await screen.findByText(t("commands.conflictTitle"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.conflictReload") })).toBeInTheDocument();
  });

  it("guards a command switch when there are unsaved changes", async () => {
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "other-id", command: "other", label: "Other" })],
    });
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await fill(user, editor, "X");

    await user.click(screen.getByRole("combobox", { name: t("commands.editSelectLabel") }));
    await user.click(await screen.findByText("Other (other)"));

    expect(
      await screen.findByRole("heading", { name: t("commands.unsavedTitle"), level: 2 }),
    ).toBeInTheDocument();
  });

  it("creates a new command through the dialog and selects it in the editor", async () => {
    const created = detail({
      id: "new-id",
      command: "reports/weekly",
      label: "Weekly",
      content: "NEW COMMAND SOURCE",
    });
    createCommandFileMock.mockResolvedValue(created);
    getCommandFileMock.mockImplementation((id) =>
      Promise.resolve(id === "new-id" ? created : detail()),
    );
    // After creation the backend list includes the new file; the selection must
    // survive the refetch rather than snapping back to the first file.
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "new-id", command: "reports/weekly", label: "Weekly" })],
    });
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.newFile") }));
    await user.click(await screen.findByText(t("commands.createMethodManual")));
    await fill(
      user,
      await screen.findByRole("textbox", { name: t("commands.createNameLabel") }),
      "reports/weekly",
    );
    await user.click(screen.getByRole("button", { name: t("commands.createSubmit") }));

    await waitFor(() =>
      expect(createCommandFileMock).toHaveBeenCalledWith({
        command: "reports/weekly",
        format: "markdown",
      }),
    );
    // The created file is now the loaded, selected file.
    await waitFor(() =>
      expect(screen.getByLabelText<HTMLTextAreaElement>("editor")).toHaveValue(
        "NEW COMMAND SOURCE",
      ),
    );
  });

  it("reviews and applies an AI-created command explicitly", async () => {
    const source = "def main(context) -> str:\n    return 'weekly'\n";
    const created = detail({
      id: "ai-created-id",
      command: "reports/weekly",
      format: "python",
      relative_path: "reports/weekly.py",
      content: source,
      revision: "ai-rev-1",
    });
    const change = {
      operation: "create" as const,
      command: "reports/weekly",
      format: "python" as const,
      relative_path: "reports/weekly.py",
      content: source,
      file_id: "",
      expected_revision: "",
    };
    authorCommandMock.mockResolvedValue({
      trace_id: "author-create-trace",
      message: "Review the new Python command.",
      action: "propose_changes",
      changes: [change],
    });
    applyCommandAuthoringMock.mockResolvedValue({ files: [created] });
    listCommandFilesMock.mockResolvedValue({
      files: [
        summary(),
        summary({
          id: created.id,
          command: created.command,
          label: created.label,
          relative_path: created.relative_path,
          format: created.format,
        }),
      ],
    });
    getCommandFileMock.mockImplementation((id) =>
      Promise.resolve(id === created.id ? created : detail()),
    );
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");

    await user.click(screen.getByRole("button", { name: t("commands.newFile") }));
    await fill(
      user,
      await screen.findByRole("textbox", { name: t("commands.createAiRequestLabel") }),
      "Create a weekly report command",
    );
    await user.click(screen.getByRole("button", { name: t("commands.createAiSubmit") }));

    const dialog = screen.getByRole("dialog");
    expect(
      await within(dialog).findByText(t("commands.authoringProposal.ready", { count: 1 })),
    ).toBeInTheDocument();
    expect(within(dialog).getByText("Review the new Python command.")).toBeInTheDocument();
    expect(
      within(dialog).getByRole("tab", { name: /Create.*reports\/weekly\.py/ }),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByRole("region", {
        name: t("commands.authoringProposal.sourceLabel", {
          path: "/workspace/.guildbotics/config/commands/reports/weekly.py",
        }),
      }),
    ).toHaveTextContent("return 'weekly'");
    expect(editor).toHaveValue("---\nname: Greet\n---\nHi\n");
    expect(applyCommandAuthoringMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: t("commands.authoringProposal.apply") }));

    await waitFor(() => expect(applyCommandAuthoringMock).toHaveBeenCalledWith([change]));
    expect(editor).toHaveValue(source);
    expect(
      screen.getByTitle("/workspace/.guildbotics/config/commands/reports/weekly.py"),
    ).toBeVisible();
    expect(createCommandFileMock).not.toHaveBeenCalled();
  });

  it("keeps a failed AI proposal available for review", async () => {
    const change = {
      operation: "create" as const,
      command: "greet",
      format: "markdown" as const,
      relative_path: "greet.md",
      content: "---\nbrain: none\n---\nHello.\n",
      file_id: "",
      expected_revision: "",
    };
    authorCommandMock.mockResolvedValue({
      trace_id: "author-create-trace",
      message: "Review the greeting command.",
      action: "propose_changes",
      changes: [change],
    });
    applyCommandAuthoringMock.mockRejectedValue(
      new ApiRequestError({
        code: "command_file_exists",
        message: "Command 'greet' already exists.",
        context: {},
      }),
    );
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.newFile") }));
    await fill(
      user,
      await screen.findByRole("textbox", { name: t("commands.createAiRequestLabel") }),
      "Create a greeting command",
    );
    await user.click(screen.getByRole("button", { name: t("commands.createAiSubmit") }));
    await user.click(
      await screen.findByRole("button", { name: t("commands.authoringProposal.apply") }),
    );

    expect(await screen.findByText("Command 'greet' already exists.")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("commands.authoringProposal.apply") }),
    ).toBeEnabled();
  });

  it("blocks the run with a member-shadow message and disables save-and-run", async () => {
    executionStatusMock.mockResolvedValue(
      status({
        blocking_code: "command_file_shadowed",
        blocking_context: { shadow_source: "member" },
      }),
    );
    await renderPage();
    await screen.findByLabelText("editor");

    expect(await screen.findByText(t("commands.shadow.member"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.saveAndRun") })).toBeDisabled();
  });

  it("names each missing requirement and the environment's reason when blocked", async () => {
    const reason = "The agent environment snapshot is being built.";
    executionStatusMock.mockResolvedValue(
      status({
        blocking_code: "command_requirement_missing",
        requirements: [
          { kind: "cli_agent", satisfied: false, message: reason },
          { kind: "chat_service", satisfied: false, message: "" },
          { kind: "llm", satisfied: true, message: "" },
        ],
      }),
    );
    await renderPage();
    await screen.findByLabelText("editor");

    expect(
      await screen.findByText(t("commands.errors.command_requirement_missing")),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        t("commands.requirementUnmet", {
          requirement: t("commands.requirements.cli_agent"),
          reason,
        }),
      ),
    ).toBeInTheDocument();
    expect(screen.getByText(t("commands.requirements.chat_service"))).toBeInTheDocument();
    expect(screen.queryByText(t("commands.requirements.llm"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.saveAndRun") })).toBeDisabled();
  });

  it("saves before running and builds the payload from the saved response", async () => {
    // The pre-save file accepts a message; the saved response changes inputs to
    // hidden. The run payload must follow the saved definition, not the stale
    // one, so the typed message is dropped.
    updateCommandFileMock.mockImplementation((_id, body) =>
      Promise.resolve(
        detail({
          revision: "rev-2",
          content: body.content,
          inputs: { defined_args: "auto", extra_args: "hidden", message: "hidden" },
        }),
      ),
    );
    const user = userEvent.setup();
    await renderPage();
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await fill(user, editor, "X");
    await fill(user, screen.getByRole("textbox", { name: t("commands.message") }), "hello");

    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));

    await waitFor(() => expect(updateCommandFileMock).toHaveBeenCalled());
    await waitFor(() =>
      expect(runCommandMock).toHaveBeenCalledWith(
        expect.objectContaining({
          command: "greet",
          message: "",
          input_ids: [],
          expected_command_file_id: "greet-id",
          expected_command_file_revision: "rev-2",
        }),
      ),
    );
  });

  it("sends only uploads whose paths remain in the message", async () => {
    vi.mocked(uploadCommandInputFile)
      .mockResolvedValueOnce({
        id: "first",
        guest_path: "/inputs/first/a.txt",
      })
      .mockResolvedValueOnce({
        id: "second",
        guest_path: "/inputs/second/b.txt",
      });
    const user = userEvent.setup();
    await renderPage();
    const message = await screen.findByRole("textbox", { name: t("commands.message") });
    for (const name of ["a.txt", "b.txt"]) {
      fireEvent.paste(message, {
        clipboardData: {
          items: [
            {
              kind: "file",
              type: "image/png",
              getAsFile: () => new File(["input"], name, { type: "image/png" }),
            },
          ],
        },
      });
    }
    await waitFor(() => expect(message).toHaveValue("/inputs/first/a.txt\n/inputs/second/b.txt"));
    fireEvent.change(message, { target: { value: "/inputs/second/b.txt" } });
    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));
    await waitFor(() =>
      expect(runCommandMock).toHaveBeenCalledWith(
        expect.objectContaining({ input_ids: ["second"] }),
      ),
    );
  });

  it("runs without a person when no member is picked and shows the default avatar", async () => {
    getTeamMock.mockResolvedValue(
      team({
        members: [
          { person_id: "bot", name: "Bot", is_active: true },
          { person_id: "aiko", name: "Aiko", is_active: true },
        ],
        default_person_id: "aiko",
      }),
    );
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    expect(
      screen.getByRole("button", { name: t("commands.runner", { member: "Aiko" }) }),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));

    await waitFor(() => expect(runCommandMock).toHaveBeenCalled());
    expect(runCommandMock.mock.calls[0][0].person).toBeUndefined();
  });

  it("sends the member picked from the run heading", async () => {
    getTeamMock.mockResolvedValue(
      team({
        members: [
          { person_id: "bot", name: "Bot", is_active: true },
          { person_id: "aiko", name: "Aiko", is_active: true },
        ],
        default_person_id: "aiko",
      }),
    );
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(
      screen.getByRole("button", { name: t("commands.runner", { member: "Aiko" }) }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Bot" }));
    // Picking a run member leaves the assistant's own member alone.
    await openAssistant(user);
    expect(
      screen.getByRole("button", {
        name: t("commands.authoring.runner", { member: "Aiko" }),
      }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));

    await waitFor(() => expect(runCommandMock).toHaveBeenCalled());
    expect(runCommandMock.mock.calls[0][0].person).toBe("bot");
  });

  it("disables save-and-run when no member can execute commands", async () => {
    // A human member cannot run commands, so the backend reports no default.
    getTeamMock.mockResolvedValue(
      team({
        members: [{ person_id: "hana", name: "Hana", person_type: "human", is_active: true }],
        default_person_id: "",
      }),
    );
    await renderPage();
    await screen.findByLabelText("editor");

    expect(screen.getByRole("button", { name: t("commands.saveAndRun") })).toBeDisabled();
  });

  it("keeps only the cwd input inside the collapsed advanced section", async () => {
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    expect(
      screen.getByRole("button", { name: t("commands.runner", { member: "Bot" }) }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: t("commands.cwd") })).not.toBeInTheDocument();
    await user.click(screen.getByText(t("commands.advanced")));
    expect(screen.getByRole("textbox", { name: t("commands.cwd") })).toBeInTheDocument();
  });

  it("shows the latest command run, also one that ended while no screen was open", async () => {
    runs = [run("run-0", "success", [printed("report written")])];
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    expect(await screen.findByText(t("diagnostics.executions.status.success"))).toBeVisible();
    await user.click(screen.getByRole("tab", { name: t("commands.output") }));
    expect(await screen.findByText("report written")).toBeVisible();
    // Only command runs are asked for: an assistant answering through a
    // command is not a run of this console.
    expect(getTracesMock).toHaveBeenCalledWith({
      source: "manual",
      command: "greet",
      attrKey: "run.entry",
      attrValue: "command",
      limit: 1,
      preferRunning: true,
    });
  });

  it("shows a previous server instance's unfinished command as interrupted", async () => {
    runs = [run("earlier", "interrupted")];
    getTraceDetailMock.mockResolvedValue(run("earlier", "running"));
    await renderPage();
    await screen.findByLabelText("editor");

    expect(await screen.findByText(t("diagnostics.executions.status.interrupted"))).toBeVisible();
    expect(screen.queryByText(t("diagnostics.executions.status.running"))).toBeNull();
  });

  it("follows the workspace run list when a command starts on another screen", async () => {
    const { client } = await renderPage();
    await screen.findByLabelText("editor");
    expect(await screen.findByText(t("commands.noRunsYet"))).toBeVisible();

    runs = [run("evt-1", "running")];
    act(() => applyChange({ kind: "command", path: "commands" }, client));
    expect(await screen.findByText(t("diagnostics.executions.status.running"))).toBeVisible();

    runs = [run("evt-1", "success")];
    act(() => applyChange({ kind: "command", path: "commands" }, client));
    expect(await screen.findByText(t("diagnostics.executions.status.success"))).toBeVisible();
  });

  it("keeps showing the current workspace run if another workspace changes", async () => {
    runs = [run("run-0", "success", [printed("this workspace")])];
    const user = userEvent.setup();
    const { client } = await renderPage();
    await screen.findByLabelText("editor");
    await screen.findByText(t("diagnostics.executions.status.success"));

    act(() => applyChange({ kind: "command", path: "commands" }, client));
    await user.click(await screen.findByRole("tab", { name: t("commands.output") }));
    expect(await screen.findByText("this workspace")).toBeVisible();
    expect(new Set(getTraceDetailMock.mock.calls.map(([traceId]) => traceId))).toEqual(
      new Set(["run-0"]),
    );
  });

  it("shows the run timeline without the diagnostics record filter", async () => {
    runs = [run("run-0", "success")];
    await renderPage();
    await screen.findByLabelText("editor");

    await screen.findByText(t("diagnostics.executions.status.success"));
    // A single run is already scoped to one command, so the kind filter that
    // the diagnostics timeline offers is not rendered here.
    expect(
      screen.queryByText(t("diagnostics.executions.recordFilters.ai")),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(t("diagnostics.executions.recordFilters.memory")),
    ).not.toBeInTheDocument();
  });

  it("shows the run it started, from the server's record of it", async () => {
    runs = [run("run-0", "success", [printed("older")])];
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));

    expect(await screen.findByText("done")).toBeVisible();
    expect(screen.queryByText("older")).not.toBeInTheDocument();
  });

  it("shows how a started run failed from its trace", async () => {
    runCommandMock.mockImplementation(async () => {
      runs.unshift(
        run("run-2", "failed", [
          {
            type: "command.failed",
            payload: { message: "agent failed" },
            presentation: {
              label_key: "",
              label_fallback: "command.failed",
              message_key: "",
              message: "agent failed",
              message_params: {},
              tone: "danger",
              effort: "",
            },
          },
        ]),
      );
      throw new ApiRequestError({
        code: "command_error",
        message: "agent failed",
        context: { trace_id: "run-2" },
      });
    });
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));

    expect(await screen.findByText(t("diagnostics.executions.status.failed"))).toBeVisible();
    // The output tab is opened on the failure the trace recorded.
    expect(screen.getByRole("tab", { name: t("commands.output") })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    const output = screen.getByRole("tabpanel", { name: t("commands.output") });
    expect(within(output).getByText("agent failed")).toBeVisible();
    const details = screen.getByText(t("commands.runFailureDetails")).closest("details");
    expect(details).not.toHaveAttribute("open");
    expect(details?.querySelector("pre")).toHaveTextContent('"trace_id": "run-2"');
    await user.click(screen.getByText(t("commands.runFailureDetails")));
    expect(details).toHaveAttribute("open");
    expect(screen.queryByText(t("commands.runFailed"))).not.toBeInTheDocument();
  });

  it("says why a run request failed until another run starts", async () => {
    runCommandMock.mockRejectedValue(
      new ApiRequestError({
        code: "work_rejected",
        message: "Another command is running.",
        context: {},
      }),
    );
    const user = userEvent.setup();
    const { client } = await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.saveAndRun") }));

    expect(await screen.findByText(t("commands.runFailed"))).toBeVisible();
    expect(screen.getByText("Another command is running.")).toBeVisible();
    expect(screen.getByText(t("commands.noRunsYet"))).toBeVisible();

    // A run started elsewhere takes the console over, without that failure.
    runs = [run("evt-2", "running")];
    act(() => applyChange({ kind: "command", path: "commands" }, client));
    expect(await screen.findByText(t("diagnostics.executions.status.running"))).toBeVisible();
    expect(screen.queryByText(t("commands.runFailed"))).not.toBeInTheDocument();
  });

  it("deletes the selected command after confirmation and selects what remains", async () => {
    listCommandFilesMock.mockResolvedValue({
      files: [summary(), summary({ id: "other-id", command: "other", label: "Other" })],
    });
    deleteCommandFileMock.mockResolvedValue({
      files: [summary({ id: "other-id", command: "other", label: "Other" })],
    });
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.deleteFile") }));
    const dialog = await screen.findByRole("dialog");
    // The confirm dialog names the command that is about to be removed.
    expect(within(dialog).getByText(/greet/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: t("commands.deleteFile") }));

    // The loaded revision travels with the request so a file changed elsewhere
    // is refused by the backend instead of being discarded.
    await waitFor(() => expect(deleteCommandFileMock).toHaveBeenCalledWith("greet-id", "rev-1"));
    await waitFor(() => expect(getCommandFileMock).toHaveBeenCalledWith("other-id"));
  });

  it("explains a delete refused because the file changed elsewhere", async () => {
    deleteCommandFileMock.mockRejectedValue(
      new ApiRequestError({
        code: "command_file_changed",
        message: "The command file changed since it was loaded.",
        context: {},
      }),
    );
    const user = userEvent.setup();
    await renderPage();
    await screen.findByLabelText("editor");

    await user.click(screen.getByRole("button", { name: t("commands.deleteFile") }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: t("commands.deleteFile") }));

    expect(await within(dialog).findByText(t("commands.deleteConflictBody"))).toBeInTheDocument();
    // The command stays selected so the latest version can be reviewed.
    expect(screen.getByLabelText("editor")).toBeInTheDocument();
  });

  it("offers only page actions when no command exists", async () => {
    listCommandFilesMock.mockResolvedValue({ files: [] });
    await renderPage();

    await screen.findByText(t("commands.emptyTitle"));
    expect(
      screen.queryByRole("button", { name: t("commands.deleteFile") }),
    ).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: t("commands.newFile") })).toHaveLength(1);
  });

  it("lets the input text box be resized vertically", async () => {
    await renderPage();
    await screen.findByLabelText("editor");

    const messageBox = screen.getByRole("textbox", { name: t("commands.message") });
    expect(messageBox.style.getPropertyValue("--input-resize")).toBe("vertical");
  });

  it("defines both English and Japanese labels for the editor", () => {
    expect(i18n.getFixedT("en")("commands.title")).toBe("Edit Command");
    expect(i18n.getFixedT("ja")("commands.title")).toBe("コマンド編集");
    expect(i18n.getFixedT("ja")("commands.shadow.member")).not.toBe("commands.shadow.member");
  });
});
