import { describe, expect, it } from "vitest";
import {
  CODE_HOST_AND_SLACK,
  commandOption,
  configStatus,
  projectConfig,
  t,
} from "../test/setupPage";
import {
  buildScheduledCommandExpression,
  buildTaskSchedules,
  createProjectSchema,
  createScheduledCommandDraft,
  draftToCron,
  getMemberFieldErrors,
  initialProjectValues,
  isValidCron,
  parseCommandExpression,
  parseCron,
  quoteCommandArg,
  splitCommandLine,
  toProjectSetupRequest,
  toProjectUpdateRequest,
  type ScheduledCommandDraft,
} from "./SetupPage";

type ProjectFormValues = Parameters<typeof toProjectSetupRequest>[0];
type MemberFormValues = Parameters<typeof getMemberFieldErrors>[0];

function baseProjectValues(overrides: Partial<ProjectFormValues> = {}): ProjectFormValues {
  return {
    workspaceDir: "/workspace",
    language: "en",
    description: "Demo project",
    llmApiType: "openai",
    cliAgent: "codex",
    providerApiKeys: {},
    services: {},
    ...overrides,
  };
}

function baseMemberValues(overrides: Partial<MemberFormValues> = {}): MemberFormValues {
  return {
    personType: "human",
    personId: "alice",
    personName: "Alice",
    chatChannels: [],
    isChatChannel: (reference) => reference.trim() !== "",
    speakingStyle: "Professional",
    existingPersonIds: [],
    originalPersonId: null,
    ...overrides,
  };
}

function firstError(
  result: ReturnType<ReturnType<typeof createProjectSchema>["safeParse"]>,
  path: string,
) {
  if (result.success) {
    return undefined;
  }
  return result.error.issues.find((issue) => issue.path.join(".") === path)?.message;
}

describe("createProjectSchema", () => {
  const schema = createProjectSchema(t);

  it("requires a workspace", () => {
    const result = schema.safeParse(baseProjectValues({ workspaceDir: "" }));
    expect(firstError(result, "workspaceDir")).toBe(t("setup.validation.workspaceRequired"));
  });

  it("requires a project description", () => {
    const result = schema.safeParse(baseProjectValues({ description: "   " }));
    expect(firstError(result, "description")).toBe(t("setup.validation.descriptionRequired"));
  });

  it("accepts a project that uses no service", () => {
    expect(schema.safeParse(baseProjectValues({ services: {} })).success).toBe(true);
  });

  it("accepts the code host without a second workspace selection", () => {
    expect(
      schema.safeParse(
        baseProjectValues({
          services: { ticket_service: { name: "branvil" } },
        }),
      ).success,
    ).toBe(true);
  });

  it("accepts every chosen provider with valid items", () => {
    expect(schema.safeParse(baseProjectValues({ services: CODE_HOST_AND_SLACK })).success).toBe(
      true,
    );
  });
});

describe("initialProjectValues", () => {
  it("ignores legacy browser-stored workspace when no config exists", () => {
    localStorage.setItem("guildbotics.workspace", "/legacy-workspace");
    const values = initialProjectValues(undefined, "ja", null, undefined);
    expect(values).toMatchObject({
      workspaceDir: "",
      language: "ja",
      description: "",
      llmApiType: "openai",
      cliAgent: "codex",
      services: {},
    });
  });

  it("derives workspace from config status", () => {
    const values = initialProjectValues(configStatus(), "en", null, undefined);
    expect(values.workspaceDir).toBe("/workspace");
    expect("envFileOption" in values).toBe(false);
  });

  it("uses the project language when the project file exists", () => {
    const values = initialProjectValues(
      configStatus({ project_file_exists: true }),
      "en",
      "ja",
      undefined,
    );
    expect(values.language).toBe("ja");
  });

  it("hydrates from an existing project config without exposing API keys", () => {
    const values = initialProjectValues(
      configStatus(),
      "en",
      null,
      projectConfig({
        language: "ja",
        description: "Existing",
        services: CODE_HOST_AND_SLACK,
      }),
    );
    expect(values.language).toBe("ja");
    expect(values.description).toBe("Existing");
    expect(values.services).toEqual(CODE_HOST_AND_SLACK);
    expect(values.providerApiKeys).toEqual({});
  });
});

describe("toProjectSetupRequest", () => {
  it("sends the chosen services as the form holds them", () => {
    const request = toProjectSetupRequest(baseProjectValues({ services: CODE_HOST_AND_SLACK }));
    expect(request).not.toHaveProperty("env_file_path");
    expect(request).not.toHaveProperty("env_file_option");
    expect(request.config_dir).toBe("/workspace/.guildbotics/config");
    expect(request.services).toEqual(CODE_HOST_AND_SLACK);
  });

  it("sends no service when none is chosen", () => {
    expect(toProjectSetupRequest(baseProjectValues()).services).toEqual({});
  });
});

describe("toProjectUpdateRequest", () => {
  const snapshot = projectConfig();

  it("omits empty API keys so existing secrets are preserved", () => {
    const request = toProjectUpdateRequest(
      baseProjectValues({ providerApiKeys: { openai: "", gemini: "" } }),
      configStatus(),
      snapshot,
    );
    expect(request.provider_api_keys).toEqual({});
  });

  it("forwards non-empty API keys", () => {
    const request = toProjectUpdateRequest(
      baseProjectValues({ providerApiKeys: { openai: "sk-new" } }),
      configStatus(),
      snapshot,
    );
    expect(request.provider_api_keys).toEqual({ openai: "sk-new" });
  });

  it("sends the chosen services against the revisions it was composed against", () => {
    const request = toProjectUpdateRequest(
      baseProjectValues({ services: CODE_HOST_AND_SLACK }),
      configStatus(),
      snapshot,
    );
    expect(request.services).toEqual(CODE_HOST_AND_SLACK);
    expect(request.expected_revisions).toEqual(snapshot.revisions);
  });
});

describe("getMemberFieldErrors", () => {
  it("returns no errors for a valid human member without GitHub auth", () => {
    const errors = getMemberFieldErrors(baseMemberValues({ personType: "human" }), t);
    expect(errors).toEqual({});
  });

  it("does not require agent profile fields for human members", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "human",
        speakingStyle: "",
      }),
      t,
    );
    expect(errors.speakingStyle).toBeUndefined();
  });

  it("flags missing core member fields", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "agent",
        personId: "",
        personName: "",
        speakingStyle: "",
      }),
      t,
    );
    expect(errors.personId).toBe(t("setup.validation.memberIdRequired"));
    expect(errors.personName).toBe(t("setup.validation.memberNameRequired"));
    expect(errors.speakingStyle).toBe(t("setup.validation.memberSpeakingStyleRequired"));
  });

  it("rejects invalid and duplicate member ids", () => {
    expect(getMemberFieldErrors(baseMemberValues({ personId: "Has Space" }), t).personId).toBe(
      t("setup.validation.memberIdInvalid"),
    );
    expect(
      getMemberFieldErrors(
        baseMemberValues({
          personId: "bob",
          existingPersonIds: ["bob"],
          originalPersonId: "alice",
        }),
        t,
      ).personId,
    ).toBe(t("setup.validation.memberIdDuplicate"));
  });

  it("rejects a chat channel the project's chat does not accept", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "agent",
        chatChannels: ["general", "not ok"],
        isChatChannel: (reference) => !reference.includes(" "),
      }),
      t,
    );
    expect(errors.chatChannels).toBe(t("setup.validation.chatChannelsInvalid"));
  });

  it("accepts chat channels the project's chat accepts", () => {
    const errors = getMemberFieldErrors(
      baseMemberValues({
        personType: "agent",
        chatChannels: ["general", "開発"],
        isChatChannel: () => true,
      }),
      t,
    );
    expect(errors.chatChannels).toBeUndefined();
  });
});

describe("patrol / schedule helpers", () => {
  it("creates a catalog draft when a command is supplied", () => {
    const draft = createScheduledCommandDraft("workflows/ticket_driven_workflow");
    expect(draft.commandMode).toBe("catalog");
    expect(draft.command).toBe("workflows/ticket_driven_workflow");
    expect(draft.scheduleMode).toBe("daily");
    expect(draft.cron).toBe("0 9 * * *");
  });

  it("creates a custom draft when no command is supplied", () => {
    expect(createScheduledCommandDraft().commandMode).toBe("custom");
  });

  it("converts schedule presets to cron expressions", () => {
    const base = createScheduledCommandDraft("cmd");
    expect(draftToCron({ ...base, scheduleMode: "hourly", minute: 15 })).toBe("15 * * * *");
    expect(draftToCron({ ...base, scheduleMode: "daily", minute: 30, hour: 8 })).toBe("30 8 * * *");
    expect(draftToCron({ ...base, scheduleMode: "weekly", minute: 0, hour: 9, weekday: "3" })).toBe(
      "0 9 * * 3",
    );
    expect(draftToCron({ ...base, scheduleMode: "custom", cron: " */5 * * * * " })).toBe(
      "*/5 * * * *",
    );
  });

  it("clamps out-of-range minute and hour values", () => {
    const base = createScheduledCommandDraft("cmd");
    expect(draftToCron({ ...base, scheduleMode: "daily", minute: 99, hour: 99 })).toBe(
      "59 23 * * *",
    );
  });

  it.each([
    ["15 * * * *", "hourly"],
    ["30 8 * * *", "daily"],
    ["0 9 * * 3", "weekly"],
    ["2,17 * * * *", "custom"],
    ["*/15 10-14 * * *", "custom"],
    ["0 9 * * 1-5", "custom"],
    ["0 9 * * 7", "custom"],
    ["0 * * * 1", "custom"],
    ["0 9 1 * *", "custom"],
    ["00 09 * * *", "custom"],
    ["? 9 * * *", "custom"],
    ["not valid", "custom"],
  ])("reads %s as %s and writes it back unchanged", (cron, mode) => {
    const draft = parseCron(cron);
    expect(draft.scheduleMode).toBe(mode);
    expect(draftToCron(draft)).toBe(cron);
  });

  it("validates cron field count", () => {
    expect(isValidCron("0 9 * * *")).toBe(true);
    expect(isValidCron("  0   9 * * *  ")).toBe(true);
    expect(isValidCron("0 9 * *")).toBe(false);
  });

  it("splits and quotes command-line arguments", () => {
    expect(splitCommandLine('foo "bar baz" qux')).toEqual(["foo", "bar baz", "qux"]);
    expect(splitCommandLine("a   b")).toEqual(["a", "b"]);
    expect(quoteCommandArg("simple")).toBe("simple");
    expect(quoteCommandArg("has space")).toBe('"has space"');
    expect(quoteCommandArg('quote"and\\slash here')).toBe('"quote\\"and\\\\slash here"');
  });

  it("builds a scheduled command expression with catalog args and raw args", () => {
    const option = commandOption({
      command: "report",
      arguments: [
        { name: "target", kind: "positional", required: true, default: "" },
        { name: "--format", kind: "keyword", required: false, default: "" },
      ],
    });
    const draft: ScheduledCommandDraft = {
      ...createScheduledCommandDraft("report"),
      argValues: { target: "weekly report", "--format": "pdf" },
      extraArgs: "--verbose",
    };
    const expression = buildScheduledCommandExpression(draft, new Map([[option.command, option]]));
    expect(expression).toBe('report "weekly report" --format=pdf --verbose');
  });

  it("uses the trimmed custom command for custom mode", () => {
    const draft: ScheduledCommandDraft = {
      ...createScheduledCommandDraft(),
      commandMode: "custom",
      customCommand: "  my/custom_command  ",
    };
    expect(buildScheduledCommandExpression(draft, new Map())).toBe("my/custom_command");
  });

  it("groups task schedules by command and skips invalid drafts", () => {
    const drafts: ScheduledCommandDraft[] = [
      { ...createScheduledCommandDraft("alpha"), scheduleMode: "daily", minute: 0, hour: 9 },
      { ...createScheduledCommandDraft("alpha"), scheduleMode: "hourly", minute: 30 },
      {
        ...createScheduledCommandDraft(),
        commandMode: "custom",
        customCommand: "",
        scheduleMode: "daily",
      },
    ];
    const schedules = buildTaskSchedules(drafts, new Map());
    expect(schedules).toEqual([{ command: "alpha", schedules: ["0 9 * * *", "30 * * * *"] }]);
  });

  it("parses catalog commands and falls back to custom commands", () => {
    const catalog = [
      commandOption({ command: "report" }),
      commandOption({ command: "report/weekly" }),
    ];
    const matched = parseCommandExpression("report/weekly arg1 arg2", catalog);
    expect(matched.option?.command).toBe("report/weekly");
    expect(matched.command).toBe("report/weekly");
    expect(matched.args).toBe("arg1 arg2");

    const custom = parseCommandExpression('my/cmd "a b" c', catalog);
    expect(custom.option).toBeNull();
    expect(custom.command).toBe("my/cmd");
    expect(custom.args).toBe("a b c");
  });

  it("round trips a catalog command through expression and parse", () => {
    const option = commandOption({ command: "report" });
    const draft: ScheduledCommandDraft = {
      ...createScheduledCommandDraft("report"),
      extraArgs: "alpha beta",
    };
    const expression = buildScheduledCommandExpression(draft, new Map([[option.command, option]]));
    const parsed = parseCommandExpression(expression, [option]);
    expect(parsed.option?.command).toBe("report");
    expect(parsed.args).toBe("alpha beta");
  });
});
