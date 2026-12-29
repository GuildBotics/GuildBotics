import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";

import {
  type CommandOption,
  type MemberConfig,
  type MemberConfigUpdateRequest,
} from "../api/client";
import { json } from "../test/http";
import { fill } from "../test/fill";
import {
  CODE_HOST_AND_SLACK,
  commandOption,
  configWriteResponse,
  environmentStatus,
  memberConfigDetail,
  mockSetupPageApi,
  paths,
  projectConfig,
  refusal,
  renderSetupPage,
  requests,
  routes,
  t,
  tabErrorMark,
  writes,
} from "../test/setupPage";
import { cliTerms, selectedTool } from "../test/cliTerms";

mockSetupPageApi();

const PATROL_COMMAND_OPTIONS: CommandOption[] = [
  commandOption({
    command: "workflows/ticket_driven_workflow",
    label: "Ticket workflow",
  }),
  commandOption({
    command: "report",
    label: "Report",
    source: "workspace",
    path: "report.md",
    arguments: [
      { name: "target", kind: "positional", required: true, default: "" },
      { name: "--format", kind: "keyword", required: false, default: "" },
    ],
  }),
];

// The routine selector reads its own catalog (commands that self-declare
// `routine: true`, discovered across workspace + template). A distinctive label
// proves the routine MultiSelect uses this catalog rather than the plain
// /commands/options list, and an ineligible entry proves declared-but-unrunnable
// routines stay visible instead of being dropped.
const PATROL_ROUTINE_OPTIONS: CommandOption[] = [
  commandOption({
    command: "workflows/ticket_driven_workflow",
    label: "Routine Ticket Workflow",
    source: "template",
    routine_eligible: true,
  }),
  commandOption({
    command: "workflows/needs_input",
    label: "Needs Input",
    source: "template",
    routine_eligible: false,
  }),
];

async function openPatrolTab(user: ReturnType<typeof userEvent.setup>) {
  renderSetupPage("/setup?section=members&tab=patrol");
  await user.click(await screen.findByRole("button", { name: /^Edit / }));
  await screen.findByText(t("setup.members.patrol.title"));
}

describe("PatrolSettingsEditor", () => {
  beforeEach(() => {
    // The loaded member has no GitHub linking, so the rest of the form stays
    // valid and save reflects only the patrol/schedule changes under test.
    routes[paths.member] = json(200, memberConfigDetail());
    routes[paths.commands] = json(200, { options: PATROL_COMMAND_OPTIONS });
    routes[paths.routines] = json(200, {
      options: PATROL_ROUTINE_OPTIONS,
      default_command: "workflows/ticket_driven_workflow",
    });
  });

  it("tells whose instruction and plan schedules use, and whether their tool is selected", async () => {
    routes[paths.environment] = json(
      200,
      environmentStatus({
        tools: [
          {
            name: "codex",
            label: "Codex",
            members: [],
            config_reference: "cli_agents/codex/default.yml",
            provisioned: true,
            credentials_saved: true,
            authentication_failed: false,
            usage_supported: false,
            usage_check: null,
            login_command: "",
            terms: cliTerms(),
            selection: { ...selectedTool, outdated: true },
            problem: "",
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openPatrolTab(user);
    expect(
      await screen.findByText(
        t("setup.members.patrol.tool", { tool: "Codex", method: "Plan login", billing: "Plan" }),
      ),
    ).toBeVisible();
    expect(
      screen.getByText(t("setup.members.patrol.toolNotSelected", { tool: "Codex" })),
    ).toBeVisible();
    expect(
      screen.getByRole("link", { name: t("setup.intelligence.environment.terms") }),
    ).toHaveAttribute("href", expect.stringContaining("focus=agent-environment-tool-codex"));
  });

  it("counts a tool that signs in by itself as selected without the Hub's machine", async () => {
    routes[paths.environment] = json(
      200,
      environmentStatus({
        tools: [
          {
            name: "codex",
            label: "Codex",
            members: [],
            config_reference: "cli_agents/codex/default.yml",
            provisioned: true,
            credentials: "own",
            machines: [{ machine: "runner-studio", state: "ready" }],
            credentials_saved: false,
            authentication_failed: false,
            usage_supported: false,
            usage_check: null,
            login_command: "",
            terms: cliTerms(),
            selection: { ...selectedTool, login: false, machines: ["runner-studio"] },
            problem: "",
          },
        ],
      }),
    );
    await openPatrolTab(userEvent.setup());
    expect(
      await screen.findByText(t("setup.members.patrol.toolSelected", { tool: "Codex" })),
    ).toBeVisible();
  });

  it.each(["routine-empty", "routine-ineligible", "command-empty", "cron-empty", "cron-invalid"])(
    "explains %s beside Save from Basic and clears the reason after repair",
    async (kind) => {
      const user = userEvent.setup();
      if (kind === "routine-ineligible") {
        routes[paths.member] = json(
          200,
          memberConfigDetail({ routine_commands: ["workflows/needs_input"] }),
        );
      }
      await openPatrolTab(user);
      let reason: string;
      if (kind === "routine-empty") {
        await user.click(screen.getByText(t("setup.members.patrol.overrideRoutine")));
        expect(
          screen.queryByText(t("setup.members.patrol.routineRequired")),
        ).not.toBeInTheDocument();
        const input = screen
          .getAllByLabelText(t("setup.members.patrol.routineCommands"))
          .find((element) => element instanceof HTMLInputElement && element.type !== "hidden");
        await user.click(input as HTMLElement);
        await user.keyboard("{Backspace}{Escape}");
        reason = t("setup.members.patrol.routineRequired");
      } else if (kind === "routine-ineligible") {
        reason = t("setup.members.patrol.routineIneligible");
      } else {
        await user.click(
          screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }),
        );
        if (kind === "command-empty") {
          await user.click(screen.getByRole("radio", { name: t("commands.modeCustom") }));
          reason = t("setup.members.patrol.commandRequired");
        } else {
          await user.click(
            screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.custom") }),
          );
          const input = screen.getByLabelText(t("setup.members.patrol.cron"));
          await user.clear(input);
          if (kind === "cron-invalid") await user.type(input, "0 9 * *");
          reason = t("setup.members.patrol.cronInvalid");
        }
      }
      await user.click(screen.getByRole("tab", { name: /Basic/ }));
      const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
      expect(save).toBeDisabled();
      expect(save).toHaveAccessibleDescription(expect.stringContaining(`Patrol: ${reason}`));
      const summary = document.getElementById(save.getAttribute("aria-describedby")!);
      expect(summary).toHaveTextContent(reason);
      expect(summary).not.toHaveAttribute("role", "alert");
      expect(summary).not.toHaveAttribute("aria-live");
      expect(tabErrorMark(screen.getByRole("tab", { name: "Patrol" }))).not.toBeNull();
      await user.click(screen.getByRole("tab", { name: /Patrol/ }));
      if (kind.startsWith("routine")) {
        await user.click(screen.getByText(t("setup.members.patrol.overrideRoutine")));
      } else {
        await user.click(
          screen.getByRole("button", { name: t("setup.members.patrol.removeSchedule") }),
        );
      }
      await user.click(screen.getByRole("tab", { name: /Basic/ }));
      expect(save).toBeEnabled();
      expect(save).not.toHaveAttribute("aria-describedby");
      expect(tabErrorMark(screen.getByRole("tab", { name: "Patrol" }))).toBeNull();
    },
  );

  it("lists routine candidates from the dedicated routine catalog", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    // Enabling the override seeds the default routine; the selected
    // value renders with the routine catalog's label rather than the plain
    // /commands/options entry, proving the routine selector reads its own
    // catalog.
    await user.click(await screen.findByText(t("setup.members.patrol.overrideRoutine")));
    expect(
      (await screen.findAllByText("Routine Ticket Workflow (workflows/ticket_driven_workflow)"))
        .length,
    ).toBeGreaterThan(0);
  });

  it("does not seed the default routine while editing an existing GitHub member with no patrol commands", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(200, projectConfig({ services: CODE_HOST_AND_SLACK }));
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        git_email: "bot@example.com",
        accounts: {
          github: {
            account_type: "machine_user",
            username: "bot",
            installation_id: null,
            app_id: null,
            has_private_key: false,
            has_access_token: true,
          },
        },
        routine_commands: [],
      }),
    );
    await openPatrolTab(user);

    expect(
      await screen.findByText(t("setup.members.patrol.noRoutineCommands")),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("Routine Ticket Workflow (workflows/ticket_driven_workflow)"),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.routine_commands).toEqual([]);
  });

  it("keeps an ineligible routine candidate visible with a reason", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    // Enable the override, then open the routine selector dropdown. The declared
    // but input-requiring candidate is shown with its ineligibility reason
    // rather than hidden.
    await user.click(await screen.findByText(t("setup.members.patrol.overrideRoutine")));
    const routineInput = screen
      .getAllByLabelText(t("setup.members.patrol.routineCommands"))
      .find((element) => element instanceof HTMLInputElement && element.type !== "hidden");
    await user.click(routineInput as HTMLElement);

    expect(
      await screen.findByText(t("setup.members.patrol.routineIneligible")),
    ).toBeInTheDocument();
  });

  it("shows a routine catalog loading error and disables patrol command editing", async () => {
    const user = userEvent.setup();
    routes[paths.routines] = refusal(new Error("routine catalog failed"));
    await openPatrolTab(user);

    expect(await screen.findByText(t("setup.members.patrol.routineLoadError"))).toBeInTheDocument();
    expect(
      screen.getByRole("switch", { name: new RegExp(t("setup.members.patrol.overrideRoutine")) }),
    ).toBeDisabled();
  });

  it("explains that patrol is skipped when no routine commands are configured", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    expect(
      await screen.findByText(t("setup.members.patrol.noRoutineCommands")),
    ).toBeInTheDocument();
    expect(
      screen.queryByLabelText(t("setup.members.patrol.routineCommands")),
    ).not.toBeInTheDocument();
  });

  it("adds and removes a scheduled command", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    expect(await screen.findByText(t("setup.members.patrol.noSchedules"))).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));

    // A freshly added schedule defaults to the first catalog command.
    expect(
      await screen.findByDisplayValue("Ticket workflow (workflows/ticket_driven_workflow)"),
    ).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", { name: t("setup.members.patrol.removeSchedule") }),
    );
    expect(await screen.findByText(t("setup.members.patrol.noSchedules"))).toBeInTheDocument();
  });

  it("links a workspace command's script to the command screen, keeping the path to copy", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));

    // A bundled template is not on the command screen: its path is only shown.
    expect(await screen.findByText("workflows/ticket_driven_workflow.md")).toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: "workflows/ticket_driven_workflow.md" }),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("commands.copyScriptPath") })).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: t("commands.command") }));
    await user.click(await screen.findByRole("option", { name: /Report \(report\)/ }));

    const link = await screen.findByRole("link", { name: "report.md" });
    expect(link).toHaveAttribute("href", "/commands?command=report");
    expect(screen.getByRole("button", { name: t("commands.copyScriptPath") })).toBeInTheDocument();
  });

  it("converts catalog command args into the task_schedules payload", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));
    // Switch the schedule's command to the catalog "report" command, which
    // exposes positional and keyword argument inputs.
    await user.click(await screen.findByRole("combobox", { name: t("commands.command") }));
    await user.click(await screen.findByRole("option", { name: /Report \(report\)/ }));

    await fill(user, await screen.findByLabelText("target *"), "weekly report");
    await fill(user, screen.getByLabelText("--format"), "pdf");

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.task_schedules).toEqual([
      { command: 'report "weekly report" --format=pdf', schedules: ["0 9 * * *"] },
    ]);
  });

  it("edits custom command raw args and converts them into task_schedules", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));
    await user.click(await screen.findByRole("radio", { name: t("commands.modeCustom") }));

    await fill(user, await screen.findByLabelText(t("commands.command")), "my/custom_command");
    await fill(user, screen.getByLabelText(t("commands.extraArgs")), "--verbose");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.task_schedules).toEqual([
      { command: "my/custom_command --verbose", schedules: ["0 9 * * *"] },
    ]);
  });

  it("switches schedule presets and converts each to a cron expression", async () => {
    const user = userEvent.setup();
    await openPatrolTab(user);

    await user.click(screen.getByRole("button", { name: t("setup.members.patrol.addSchedule") }));

    // Default is daily at 09:00.
    expect(await screen.findByDisplayValue("0 9 * * *")).toBeInTheDocument();

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.hourly") }),
    );
    await waitFor(() => expect(screen.getByDisplayValue("0 * * * *")).toBeInTheDocument());

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.weekly") }),
    );
    await waitFor(() => expect(screen.getByDisplayValue("0 9 * * 1")).toBeInTheDocument());

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.patrol.cronPresets.custom") }),
    );
    // The custom-cron input is seeded from the draft's stored cron string (the
    // original daily expression), independent of the preset-driven generated cron.
    const cronField = await screen.findByLabelText(t("setup.members.patrol.cron"));
    expect(cronField).toHaveValue("0 9 * * *");
  });

  it("keeps schedules the presets cannot express through load, edit, save and reload", async () => {
    const untouched = [
      "2,17,32,47 15-19 * * *",
      "*/15 10-14 * * *",
      "5,35 * * * *",
      "0 8-10 * * 1",
      "00 09 * * *",
    ];
    const advancedCrons = () =>
      screen
        .getAllByLabelText(t("setup.members.patrol.cron"))
        .map((input) => (input as HTMLInputElement).value);
    let member = memberConfigDetail({
      task_schedules: [{ command: "report", schedules: [...untouched, "30 8 * * *"] }],
    });
    routes[paths.member] = () => json(200, member);
    routes[paths.saveMember] = ({ body }) => {
      member = { ...member, ...(body as Pick<MemberConfig, "speaking_style" | "task_schedules">) };
      return json(200, configWriteResponse());
    };
    const user = userEvent.setup();
    const view = renderSetupPage("/setup?section=members&tab=patrol");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await screen.findByText(t("setup.members.patrol.title"));

    expect(advancedCrons()).toEqual(untouched);
    expect(screen.getByLabelText(t("setup.members.patrol.generatedCron"))).toHaveValue(
      "30 8 * * *",
    );

    // Another schedule of the same command and an unrelated field are edited.
    await user.type(screen.getByLabelText(t("setup.members.patrol.hour")), "10", {
      initialSelectionStart: 0,
      initialSelectionEnd: 1,
    });
    await user.click(screen.getByRole("tab", { name: /Basic/ }));
    const style = screen.getByLabelText("Speaking style");
    await user.clear(style);
    await fill(user, style, "Friendly");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.speaking_style).toBe("Friendly");
    expect(body.task_schedules).toEqual([
      { command: "report", schedules: [...untouched, "30 10 * * *"] },
    ]);

    view.unmount();
    await openPatrolTab(user);
    expect(advancedCrons()).toEqual(untouched);
    expect(screen.getByLabelText(t("setup.members.patrol.generatedCron"))).toHaveValue(
      "30 10 * * *",
    );
  });
});
