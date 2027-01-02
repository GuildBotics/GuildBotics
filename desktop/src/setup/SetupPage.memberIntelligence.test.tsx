import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";

import {
  type IntelligenceConfig,
  type IntelligenceConfigUpdateRequest,
  type MemberConfigUpdateRequest,
} from "../api/client";
import i18n from "../i18n";
import { json } from "../test/http";
import { fill } from "../test/fill";
import {
  answerOnce,
  configWriteResponse,
  environmentStatus,
  hold,
  memberConfigDetail,
  mockSetupPageApi,
  paths,
  projectConfig,
  readTerms,
  refusal,
  renderSetupPage,
  requests,
  routes,
  saveSection,
  t,
  teamIntelligenceConfig,
  termsButton,
  writes,
} from "../test/setupPage";
import { selectedTool } from "../test/cliTerms";

mockSetupPageApi();

function memberIntelligenceConfig(overrides: Partial<IntelligenceConfig> = {}): IntelligenceConfig {
  return teamIntelligenceConfig({
    person_id: "alice",
    inherited: false,
    model_mapping: {
      default: "models/openai.yml",
      openai: "models/openai.yml",
      gemini: "models/gemini.yml",
    },
    models: [
      {
        path: "models/openai.yml",
        provider: "openai",
        model_class: "OpenAIModel",
        parameters: { id: "gpt-5" },
        effort: {},
      },
      {
        path: "models/gemini.yml",
        provider: "gemini",
        model_class: "GeminiModel",
        parameters: { id: "gemini-2.5" },
        effort: {},
        effort_fields: [{ key: "id", type: "model_id", values: [], minimum: null, maximum: null }],
      },
    ],
    cli_agent_mapping: {
      default: "cli_agents/codex/default.yml",
      codex: "cli_agents/codex/codex.yml",
      claude: "cli_agents/claude/claude.yml",
    },
    cli_agents: [
      {
        path: "cli_agents/codex/default.yml",
        name: "codex",
        effort: {},
      },
      {
        path: "cli_agents/claude/default.yml",
        name: "claude",
        effort: {},
      },
    ],
    brain_mapping: [],
    ...overrides,
  });
}

async function openMemberIntelligenceTab(user: ReturnType<typeof userEvent.setup>) {
  renderSetupPage("/setup?section=members");
  await user.click(await screen.findByRole("button", { name: /^Edit / }));
  await user.click(await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }));
}

// The member intelligence tab mirrors the team layout: the friendly default
// provider/CLI cards on top, with the full editor behind a "詳細設定" accordion.
// Tests that drive the full editor must expand it first.
async function openMemberIntelligenceAdvanced(user: ReturnType<typeof userEvent.setup>) {
  await openMemberIntelligenceTab(user);
  await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));
  await screen.findByText(t("setup.intelligence.tabs.models"));
}

describe("IntelligenceEditor (member override)", () => {
  beforeEach(() => {
    routes[paths.lastTurns] = json(200, []);
    // Two providers and two AI CLI tools are available so the full editor offers
    // a non-default option to select for the member override.
    routes[paths.project] = json(
      200,
      projectConfig({
        description: "Demo project",
        provider_api_keys: { openai: true, gemini: true, anthropic: false },
      }),
    );
    routes[paths.environment] = json(
      200,
      environmentStatus({
        tools: [
          {
            name: "codex",
            label: "OpenAI Codex CLI",
            members: [],
            config_reference: "cli_agents/codex/default.yml",
            provisioned: true,
            credentials_saved: true,
            authentication_failed: false,
            usage_supported: false,
            usage_check: null,
            login_command: "/Users/me/.guildbotics/bin/guildbotics environment login codex",
            terms: null,
            selection: selectedTool,
            problem: "",
          },
          {
            name: "claude",
            label: "Claude Code",
            members: [],
            config_reference: "cli_agents/claude/default.yml",
            provisioned: true,
            credentials_saved: true,
            authentication_failed: false,
            usage_supported: false,
            usage_check: null,
            login_command: "/Users/me/.guildbotics/bin/guildbotics environment login claude",
            terms: null,
            selection: selectedTool,
            problem: "",
          },
        ],
      }),
    );
    routes[paths.member] = json(200, memberConfigDetail());
    routes[paths.intelligences] = json(200, memberIntelligenceConfig());
  });

  it.each(
    [
      { model: "actual-model", specified: true, key: "specified", effort: "high" },
      { model: "actual-model", specified: false, key: "default", effort: "xhigh" },
      { model: "actual-model", specified: false, key: "default", effort: "" },
      { model: "", specified: false, key: "defaultModelNotReported", effort: "" },
      { model: "", specified: true, key: "specified", effort: "high" },
      { model: null, specified: false, key: "noRecord", effort: "" },
    ].flatMap((entry) => [false, true].map((inherited) => ({ ...entry, inherited }))),
  )(
    "shows the member card's $key last turn on this machine (inherited=$inherited)",
    async ({ model, specified, key, inherited, effort }) => {
      routes[paths.intelligences] = async (req) => {
        const personId = new URLSearchParams(req.search).get("person_id");
        return json(
          200,
          personId ? memberIntelligenceConfig({ inherited }) : teamIntelligenceConfig(),
        );
      };
      const timestamp = "2026-09-29T10:02:00Z";
      routes[paths.lastTurns] = json(200, [
        {
          person_id: "another-member",
          agent: "codex",
          model: "other-model",
          effort: "other-effort",
          model_specified: true,
          timestamp,
        },
        ...(model === null
          ? []
          : [
              {
                person_id: "alice",
                agent: "codex",
                model,
                model_specified: specified,
                effort,
                timestamp,
              },
            ]),
      ]);
      await openMemberIntelligenceTab(userEvent.setup());
      const role = inherited ? "group" : "button";
      const card = await screen.findByRole(role, { name: "OpenAI Codex CLI" });
      const expectedSummary =
        model === null
          ? t("setup.intelligence.lastTurn.noRecord", { machine: "studio" })
          : model || specified
            ? t("setup.intelligence.lastTurn.modelWithSource", {
                model: model || t("setup.intelligence.lastTurn.modelNotReported"),
                source: t(`setup.intelligence.lastTurn.${key}`),
              })
            : t("setup.intelligence.lastTurn.defaultModelNotReported");
      await waitFor(() => expect(card).toHaveTextContent(expectedSummary));
      expect(card).not.toHaveTextContent("other-model");
      expect(card).not.toHaveTextContent("other-effort");
      if (model !== null) {
        const effortText = t("setup.intelligence.lastTurn.effort", {
          effort: effort || t("setup.intelligence.lastTurn.effortUnknown"),
        });
        expect(card).toHaveTextContent(effortText);
        expect(card).toHaveAccessibleDescription(new RegExp(effortText));
        expect(card).toHaveTextContent(
          t("setup.intelligence.lastTurn.time", {
            time: new Date(timestamp).toLocaleString(i18n.language),
            machine: "studio",
          }),
        );
      }
      if (model) expect(card).toHaveTextContent(model);
      expect(card).toHaveAccessibleDescription(
        new RegExp(t("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" })),
      );
      if (model) expect(card).toHaveAccessibleDescription(new RegExp(model));
      const noRecordCard = screen.getByRole(role, { name: "Claude Code" });
      const noRecord = t("setup.intelligence.lastTurn.noRecord", { machine: "studio" });
      expect(noRecordCard).toHaveTextContent(noRecord);
      expect(noRecordCard).toHaveAccessibleDescription(new RegExp(noRecord));
    },
  );

  it("shows the team tool while inheriting and preserves the editable member choice", async () => {
    routes[paths.intelligences] = async (req) => {
      const personId = new URLSearchParams(req.search).get("person_id");
      return json(
        200,
        personId
          ? memberIntelligenceConfig()
          : teamIntelligenceConfig({
              cli_agent_mapping: { default: "cli_agents/claude/default.yml" },
            }),
      );
    };
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);
    expect(await screen.findByRole("button", { name: "OpenAI Codex CLI" })).toHaveClass("active");
    const inherit = screen.getByRole("switch", {
      name: t("setup.intelligence.inheritTeamDefaults"),
    });
    await user.click(inherit);
    const teamCard = await screen.findByRole("group", { name: "Claude Code" });
    await waitFor(() => expect(teamCard).toHaveClass("active"));
    const codex = screen.getByRole("group", { name: "OpenAI Codex CLI" });
    expect(codex).not.toHaveClass("active");
    expect(screen.queryByRole("button", { name: "Claude Code" })).not.toBeInTheDocument();
    await user.click(codex);
    expect(teamCard).toHaveClass("active");
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await user.click(inherit);
    expect(await screen.findByRole("button", { name: "OpenAI Codex CLI" })).toHaveClass("active");
    await user.click(screen.getByRole("button", { name: "Claude Code" }));
    expect(screen.getByRole("button", { name: "Claude Code" })).toHaveClass("active");
  });

  it("saves the workspace Jev key from an inheriting member's save button", async () => {
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({
        inherited: true,
        brain_mapping: [
          {
            name: "chat_decision",
            brain_class: "guildbotics.intelligences.brains.jev.JevBrain",
            engine: "jev",
            target: "jev-latest",
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);
    const key = await screen.findByLabelText(t("decision.key"));
    await fill(user, key, "synthetic-member-key");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() =>
      expect(writes(paths.saveDecision)).toContainEqual({ value: "synthetic-member-key" }),
    );
    await waitFor(() => expect(key).toHaveValue(""));
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    expect(JSON.stringify(writes<MemberConfigUpdateRequest>(paths.saveMember))).not.toContain(
      "synthetic-member-key",
    );
  });

  it("carries the revisions its own save reported into the next one", async () => {
    // The editor stays open on the member it just saved. Sending the revision
    // that save replaced would report a conflict with another edit where
    // there is none, and discard the second round of edits.
    const user = userEvent.setup();
    routes[paths.saveMember] = json(
      200,
      configWriteResponse({ "team/members/alice/person.yml": "after-first-save" }),
    );
    renderSetupPage("/setup?section=members");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));

    const name = await screen.findByLabelText(t("setup.members.personName"));
    await user.clear(name);
    await fill(user, name, "First");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));

    await user.clear(name);
    await fill(user, name, "Second");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(2));
    expect(writes<MemberConfigUpdateRequest>(paths.saveMember)[1]).toMatchObject({
      expected_revisions: { "team/members/alice/person.yml": "after-first-save" },
    });
  });

  it("registers an external save callback and persists a member override on save", async () => {
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);

    // The member editor is the same full advanced editor as the team scope:
    // edit the default model slot's model id.
    const modelIds = await screen.findAllByLabelText(
      t("setup.intelligence.effort.modelAlwaysLabel"),
    );
    await user.clear(modelIds[0]);
    await fill(user, modelIds[0], "gpt-6");

    // External save mode: nothing persists until the member Save button is used.
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body).toMatchObject({ person_id: "alice", inherit_team_defaults: false });
    // The full editor state (definitions and assignments) is sent so the
    // backend can reduce it to a member diff.
    expect(body.models?.some((model) => model.parameters?.id === "gpt-6")).toBe(true);
    expect("brain_mapping" in body).toBe(true);
  });

  it("shows the member AI settings load failure beside the common Save button", async () => {
    routes[paths.intelligences] = json(500, { message: "Internal load detail" });
    await openMemberIntelligenceTab(userEvent.setup());

    const error = await screen.findByText(t("setup.intelligence.loadAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent("Internal load detail");
    expect(error.closest(".setting-editor-header")).toContainElement(
      screen.getByRole("button", { name: t("setup.members.saveButton") }),
    );
  });

  it("shows a failed member AI settings save beside Save and keeps the draft for retry", async () => {
    const user = userEvent.setup();
    answerOnce(paths.saveIntelligences, refusal(new Error("Internal write detail")));
    await openMemberIntelligenceAdvanced(user);

    const modelId = (
      await screen.findAllByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"))
    )[0];
    await user.clear(modelId);
    await fill(user, modelId, "member-retry-model");
    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    await user.click(save);

    const error = await screen.findByText(t("setup.intelligence.saveAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent("Internal write detail");
    expect(error.closest(".setting-editor-header")).toContainElement(save);
    expect(modelId).toHaveValue("member-retry-model");

    await user.click(save);
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(2));
    expect(writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[1].models).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          parameters: expect.objectContaining({ id: "member-retry-model" }),
        }),
      ]),
    );
    await waitFor(() => expect(error).not.toBeInTheDocument());
  });

  it("saves AI settings edited before moving to another tab", async () => {
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);
    const modelIds = await screen.findAllByLabelText(
      t("setup.intelligence.effort.modelAlwaysLabel"),
    );
    await user.clear(modelIds[0]);
    await fill(user, modelIds[0], "gpt-6");

    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.basic") }));
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.models?.some((model) => model.parameters?.id === "gpt-6")).toBe(true);
  });

  it("switches the member default provider via the simple card (no accordion)", async () => {
    const user = userEvent.setup();
    // The friendly default-provider cards are shared with the team scope and
    // restored on the member tab, above the "詳細設定" accordion.
    await openMemberIntelligenceTab(user);

    await user.click(await screen.findByRole("button", { name: "Google Gemini" }));
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].model_mapping?.default,
    ).toBe("models/gemini/default.yml");
  });

  it("opens the terms of what the member's saved settings do not use", async () => {
    routes[paths.project] = json(
      200,
      projectConfig({ provider_api_keys: { openai: true, gemini: true, anthropic: true } }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);
    await user.click(screen.getByRole("button", { name: "Google Gemini" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Anthropic Claude" }));
    await readTerms(user, "Anthropic API terms");
    await user.click(screen.getAllByRole("combobox", { name: t("setup.intelligence.engine") })[0]);
    await user.click(await screen.findByRole("option", { name: "Jev" }));
    await readTerms(user, "Jev terms");
    expect(termsButton("Jev terms")).toBeVisible();

    // The team's settings have the terms of what an inheriting member uses.
    expect(termsButton("OpenAI API / Anthropic API / Gemini API terms")).toBeVisible();
    await user.click(
      screen.getByRole("switch", { name: t("setup.intelligence.inheritTeamDefaults") }),
    );
    expect(termsButton("OpenAI API / Anthropic API / Gemini API terms")).not.toBeInTheDocument();
  });

  it("reads an inheriting member's settings again after the team's default is saved", async () => {
    let team = teamIntelligenceConfig();
    routes[paths.intelligences] = ({ search }) => {
      const person_id = new URLSearchParams(search).get("person_id");
      return json(200, { ...team, person_id, inherited: Boolean(person_id) });
    };
    routes[paths.saveProject] = () => {
      const path = "models/gemini/default.yml";
      const models = [{ ...team.models[0], path, provider: "gemini" }];
      team = teamIntelligenceConfig({ model_mapping: { default: path }, models });
      return json(200, configWriteResponse());
    };
    const user = userEvent.setup();
    const { queryClient } = renderSetupPage("/setup?section=members");
    // What was read counts as fresh for a while, as in the app.
    queryClient.setDefaultOptions({ queries: { retry: false, staleTime: 60_000 } });
    const openTab = async () => {
      await user.click(await screen.findByRole("button", { name: /^Edit / }));
      await user.click(
        await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }),
      );
    };
    await openTab();
    expect(await screen.findByRole("group", { name: "OpenAI" })).toHaveClass("active");

    await user.click(screen.getByRole("link", { name: t("setup.nav.project") }));
    await saveSection(user);
    expect(await screen.findByText(t("setup.save.saved"))).toBeVisible();
    const release = hold(paths.intelligences);
    await user.click(screen.getByRole("link", { name: t("setup.nav.members") }));
    await openTab();
    // The former default is not offered as the one in use meanwhile.
    expect(screen.queryByRole("group", { name: "OpenAI" })).not.toBeInTheDocument();
    await act(async () => release());
    await waitFor(() =>
      expect(screen.getByRole("group", { name: "Google Gemini" })).toHaveClass("active"),
    );
    await user.click(
      screen.getByRole("switch", { name: t("setup.intelligence.inheritTeamDefaults") }),
    );
    await user.click(screen.getByRole("button", { name: "OpenAI" }));
    await readTerms(user, "OpenAI API terms");
  });

  it("reads a member's settings again when the team's are saved after it was opened", async () => {
    let team = teamIntelligenceConfig();
    routes[paths.intelligences] = ({ search }) => {
      const person_id = new URLSearchParams(search).get("person_id");
      return json(200, { ...team, person_id, inherited: Boolean(person_id) });
    };
    routes[paths.saveProject] = () => {
      const path = "models/gemini/default.yml";
      const models = [{ ...team.models[0], path, provider: "gemini" }];
      team = teamIntelligenceConfig({ model_mapping: { default: path }, models });
      return json(200, configWriteResponse());
    };
    const release = hold(paths.saveProject);
    const user = userEvent.setup();
    renderSetupPage("/setup?section=project");
    await saveSection(user);
    await user.click(screen.getByRole("link", { name: t("setup.nav.members") }));
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await user.click(
      await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    );
    await waitFor(() =>
      expect(screen.getByRole("group", { name: "OpenAI" })).toHaveClass("active"),
    );
    await act(async () => release());
    await waitFor(() =>
      expect(screen.getByRole("group", { name: "Google Gemini" })).toHaveClass("active"),
    );
  });

  it("opens the terms of the member's former provider after it inherits", async () => {
    routes[paths.project] = json(
      200,
      projectConfig({ provider_api_keys: { openai: true, gemini: true, anthropic: true } }),
    );
    const team = teamIntelligenceConfig();
    const path = "models/anthropic/default.yml";
    const own = teamIntelligenceConfig({
      person_id: "alice",
      model_mapping: { default: path },
      models: [{ ...team.models[0], path, provider: "anthropic" }],
    });
    routes[paths.intelligences] = ({ search }) =>
      json(200, new URLSearchParams(search).get("person_id") ? own : team);
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);
    const inherit = screen.getByRole("switch", {
      name: t("setup.intelligence.inheritTeamDefaults"),
    });
    await user.click(inherit);
    await waitFor(() =>
      expect(screen.getByRole("group", { name: "OpenAI" })).toHaveClass("active"),
    );
    routes[paths.intelligences] = ({ search }) => {
      const person_id = new URLSearchParams(search).get("person_id");
      return json(200, { ...team, person_id, inherited: Boolean(person_id) });
    };
    const release = hold(paths.intelligences);
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    // Its former settings are not offered as the saved ones meanwhile.
    await waitFor(() => expect(inherit).not.toBeInTheDocument());
    await act(async () => release());
    await user.click(
      await screen.findByRole("switch", { name: t("setup.intelligence.inheritTeamDefaults") }),
    );
    expect(screen.getByRole("button", { name: "OpenAI" })).toHaveAttribute("aria-pressed", "true");
    await user.click(screen.getByRole("button", { name: "Anthropic Claude" }));
    await readTerms(user, "Anthropic API terms");
  });

  it("keeps the default CLI slot renderable after a simple-card switch", async () => {
    // Load a member config whose cli_agents does NOT yet include the tool we
    // pick, so the simple card must register its definition itself.
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({
        cli_agent_mapping: { default: "cli_agents/codex/default.yml" },
        cli_agents: [
          {
            path: "cli_agents/codex/default.yml",
            name: "codex",
            effort: {},
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);

    await user.click(await screen.findByRole("button", { name: "Claude Code" }));
    await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));

    const loginLinks = await screen.findAllByRole("link", {
      name: t("setup.intelligence.toolLoginLink", { tool: "Claude Code" }),
    });
    expect(loginLinks).toHaveLength(2);
    for (const link of loginLinks)
      expect(link).toHaveAttribute(
        "href",
        expect.stringContaining("/setup?section=environment&focus=agent-environment-tool-claude"),
      );
    expect(
      screen.queryByRole("combobox", { name: t("setup.intelligence.cliAgent") }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: t("setup.intelligence.defaultProvider") }),
    ).toBeVisible();
  });

  it("saves neither the member nor its advanced settings while an entry is invalid", async () => {
    // The effort JSON editor needs a model with effort levels to edit.
    const team = teamIntelligenceConfig();
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({ model_mapping: team.model_mapping, models: team.models }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);
    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.customize") }))[0],
    );
    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.showJson") }))[0],
    );
    const effortInput = await screen.findByLabelText(t("setup.intelligence.effortJson"));
    await user.click(effortInput);
    await user.paste("{not json");
    expect(await screen.findByText(t("setup.intelligence.effortJsonError"))).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    expect(await screen.findByText(t("setup.invalidSave.body"))).toBeInTheDocument();
    expect(requests(paths.saveMember)).toHaveLength(0);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("locks rename of team-owned slots but keeps member-added ones editable", async () => {
    routes[paths.intelligences] = json(
      200,
      memberIntelligenceConfig({
        model_mapping: {
          default: "models/openai.yml",
          translation: "models/gemini.yml",
          custom: "models/openai.yml",
        },
        // "custom" is member-added; "default"/"translation" are team-owned.
        inherited_model_slots: ["default", "translation"],
      }),
    );
    const user = userEvent.setup();
    await openMemberIntelligenceAdvanced(user);

    const slotInputs = await screen.findAllByLabelText(t("setup.intelligence.slot"));
    const byValue = (value: string) =>
      slotInputs.find((input) => (input as HTMLInputElement).value === value);
    expect(byValue("translation")).toBeDisabled();
    expect(byValue("custom")).not.toBeDisabled();
  });

  it("shows the member's own editor when inheriting is switched off", async () => {
    const user = userEvent.setup();
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({ person_id: "alice", inherited: true }),
    );
    await openMemberIntelligenceTab(user);
    expect(await screen.findByText(t("setup.intelligence.inheritingTitle"))).toBeInTheDocument();

    await user.click(
      screen.getByRole("switch", { name: t("setup.intelligence.inheritTeamDefaults") }),
    );

    expect(
      await screen.findByRole("button", { name: t("setup.intelligence.advanced") }),
    ).toBeInTheDocument();
    expect(screen.queryByText(t("setup.intelligence.inheritingTitle"))).not.toBeInTheDocument();
  });

  it("sends inherit_team_defaults when the inherit switch is enabled", async () => {
    const user = userEvent.setup();
    await openMemberIntelligenceTab(user);

    await user.click(
      await screen.findByRole("switch", {
        name: t("setup.intelligence.inheritTeamDefaults"),
      }),
    );
    expect(await screen.findByText(t("setup.intelligence.inheritingTitle"))).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0]).toEqual({
      config_dir: "/workspace/.guildbotics/config",
      expected_revisions: {},
      person_id: "alice",
      inherit_team_defaults: true,
    });
  });
});
