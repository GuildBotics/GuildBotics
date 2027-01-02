import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  ApiRequestError,
  type IntelligenceConfigUpdateRequest,
  type ProjectConfigUpdateRequest,
} from "../api/client";
import i18n from "../i18n";
import { cliTerms, selectedTool } from "../test/cliTerms";
import { json } from "../test/http";
import { fill } from "../test/fill";
import {
  answerOnce,
  configWriteResponse,
  environmentStatus,
  hold,
  LONGER_THAN_ANY_AUTOSAVE_MS,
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
  userOnFakeClock,
  writes,
} from "../test/setupPage";

mockSetupPageApi();

async function openTeamIntelligenceAdvanced(user: ReturnType<typeof userEvent.setup>) {
  renderSetupPage("/setup");
  // The intelligence section is reached through the sidebar nav (only the
  // members section is deep-linkable via the URL).
  await user.click(await screen.findByRole("link", { name: t("setup.nav.intelligence") }));
  await user.click(await screen.findByRole("button", { name: t("setup.intelligence.advanced") }));
  // Wait for the advanced panel to open.
  await screen.findByText(t("setup.intelligence.tabs.models"));
}

async function chooseGemini(user: ReturnType<typeof userEvent.setup>) {
  await user.click(
    screen.getByRole("button", {
      name: t("setup.intelligence.apiKeyButtonLabel", { provider: "Google Gemini" }),
    }),
  );
  expect(
    screen.getByLabelText(t("setup.intelligence.apiKeyLabel", { provider: "Google Gemini" })),
  ).toHaveAccessibleDescription(t("setup.intelligence.keyScope"));
  await user.type(
    screen.getByLabelText(t("setup.intelligence.apiKeyLabel", { provider: "Google Gemini" })),
    "synthetic-gemini-key",
  );
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: "Google Gemini" }));
}

it("rewords the terms of the tools when the display language changes", async () => {
  const [codex] = environmentStatus().tools;
  routes[paths.environment] = ({ headers }) =>
    json(
      200,
      environmentStatus({
        tools: [
          {
            ...codex,
            terms: cliTerms({
              title: headers["X-GuildBotics-Language"] === "ja" ? "ご自身の契約枠" : "Your plan",
            }),
          },
        ],
      }),
    );
  renderSetupPage("/setup?section=intelligence");
  expect(await screen.findByText("Your plan")).toBeVisible();
  await act(() => i18n.changeLanguage("ja"));
  try {
    expect(await screen.findByText("ご自身の契約枠")).toBeVisible();
  } finally {
    await act(() => i18n.changeLanguage("en"));
  }
});

const common = "What GuildBotics has reviewed";
const gemini = "Gemini API availability and the data sent";

describe("IntelligenceEditor (team default)", () => {
  beforeEach(() => {
    routes[paths.intelligences] = json(200, teamIntelligenceConfig());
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
        ],
      }),
    );
  });

  it("shows saved additional providers and their review dates before opening advanced settings", async () => {
    vi.stubGlobal("__TERMS_CHECKED__", { openai: "2026-12-28", gemini: "2027-01-05" });
    const user = userEvent.setup();
    const config = teamIntelligenceConfig();
    const path = "models/gemini/extra.yml";
    config.model_mapping.extra = path;
    config.models.push({ ...config.models[0], provider: "gemini", path });
    routes[paths.intelligences] = json(200, config);
    renderSetupPage("/setup?section=intelligence");
    await waitFor(() => expect(termsButton("OpenAI API / Gemini API terms")).toBeVisible());
    expect(screen.getByRole("button", { name: t("setup.intelligence.advanced") })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    await user.click(termsButton("OpenAI API / Gemini API terms")!);
    const both = await readTerms(user, "OpenAI API / Gemini API terms");
    expect(both.text).toContain("Terms checked on OpenAI API 2026-12-28 / Gemini API 2027-01-05");
    expect(both.links).toHaveLength(5);

    // The saved settings use it already, so its terms wait for the button.
    await chooseGemini(user);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(termsButton("Gemini API terms")!);
    expect((await readTerms(user, "Gemini API terms")).text).toContain(
      "Terms checked on 2027-01-05",
    );
    const reads = requests(paths.intelligences).length;
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await waitFor(() => expect(requests(paths.intelligences).length).toBeGreaterThan(reads));
  });

  it("shows and hides the advanced settings with the disclosure", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup?section=intelligence");
    const button = await screen.findByRole("button", { name: t("setup.intelligence.advanced") });
    expect(button).toHaveAttribute("aria-expanded", "false");
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    const models = await screen.findByText(t("setup.intelligence.tabs.models"));
    expect(models).toBeVisible();
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "false");
    await waitFor(() => expect(models).not.toBeVisible());
  });

  it("renames an LLM slot on blur and sends it on save, without losing focus while typing", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        model_mapping: {
          default: "models/openai/default.yml",
          custom_slot: "models/openai/custom.yml",
        },
        models: [
          {
            path: "models/openai/default.yml",
            provider: "openai",
            model_class: "OpenAIModel",
            parameters: { id: "gpt-5" },
            effort: {},
            inherited_effort: { high: { reasoning_effort: "high" } },
            effort_fields: [
              { key: "id", type: "model_id", values: [], minimum: null, maximum: null },
              {
                key: "reasoning_effort",
                type: "enum",
                values: ["low", "high"],
                minimum: null,
                maximum: null,
              },
            ],
          },
          {
            path: "models/openai/custom.yml",
            provider: "openai",
            model_class: "OpenAIModel",
            parameters: { id: "gpt-5" },
            effort: {},
            inherited_effort: { high: { reasoning_effort: "high" } },
            effort_fields: [
              { key: "id", type: "model_id", values: [], minimum: null, maximum: null },
              {
                key: "reasoning_effort",
                type: "enum",
                values: ["low", "high"],
                minimum: null,
                maximum: null,
              },
            ],
          },
        ],
      }),
    );

    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const inputs = await screen.findAllByLabelText(t("setup.intelligence.slot"));
    const slotInput = inputs.find((input) => (input as HTMLInputElement).value === "custom_slot");
    expect(slotInput).toBeInTheDocument();

    await user.click(slotInput!);
    await user.clear(slotInput!);
    await fill(user, slotInput!, "renamed-slot");

    expect(slotInput).toHaveFocus();
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    // The rename commits on blur; the save button is what sends it.
    fireEvent.blur(slotInput!);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.model_mapping).toHaveProperty("renamed-slot");
    expect(body.model_mapping).not.toHaveProperty("custom_slot");
  });

  it("gives a new CLI slot its own definition on the same tool", async () => {
    // Two slots sharing one definition could never differ, which is the whole
    // point of having slots.
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    await user.click(
      await screen.findByRole("button", { name: t("setup.intelligence.addCliSlot") }),
    );

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.cli_agent_mapping).toMatchObject({
      default: "cli_agents/codex/default.yml",
      new_cli_slot: "cli_agents/codex/new_cli_slot.yml",
    });
    // Same tool, separate definitions.
    const definitions = body.cli_agents?.map((agent) => agent.path) ?? [];
    expect(new Set(definitions).size).toBe(definitions.length);
  });

  it("renames a CLI slot on blur and sends it on save, without losing focus while typing", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        cli_agent_mapping: {
          default: "cli_agents/codex/default.yml",
          custom_cli: "cli_agents/codex/custom_cli.yml",
        },
        // The backend returns one definition per referenced path, so a slot
        // with its own definition on the same tool gets its own entry.
        cli_agents: [
          {
            path: "cli_agents/codex/default.yml",
            name: "codex",
            effort: {},
          },
          {
            path: "cli_agents/codex/custom_cli.yml",
            name: "codex",
            effort: {},
          },
        ],
      }),
    );

    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const inputs = await screen.findAllByLabelText(t("setup.intelligence.slot"));
    const slotInput = inputs.find((input) => (input as HTMLInputElement).value === "custom_cli");
    expect(slotInput).toBeInTheDocument();

    await user.click(slotInput!);
    await user.clear(slotInput!);
    await fill(user, slotInput!, "renamed-cli");

    expect(slotInput).toHaveFocus();
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    // The rename commits on blur; the save button is what sends it.
    fireEvent.blur(slotInput!);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.cli_agent_mapping).toHaveProperty("renamed-cli");
    expect(body.cli_agent_mapping).not.toHaveProperty("custom_cli");
  });

  it("only changes the defaults using the cards and keeps custom slots editable", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    expect(
      screen.queryByRole("combobox", { name: t("setup.intelligence.provider") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("combobox", { name: t("setup.intelligence.cliAgent") }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: t("setup.intelligence.addLlmSlot") }));
    await user.click(screen.getByRole("button", { name: t("setup.intelligence.addCliSlot") }));
    expect(
      screen.getAllByRole("combobox", { name: t("setup.intelligence.provider") }),
    ).toHaveLength(1);
    expect(
      screen.getAllByRole("combobox", { name: t("setup.intelligence.cliAgent") }),
    ).toHaveLength(1);
  });

  it("shows a localized advanced-load failure next to Save", async () => {
    routes[paths.intelligences] = json(500, { message: "Internal detail from the server" });
    renderSetupPage("/setup?section=intelligence&advanced=intelligence");

    const error = await screen.findByText(t("setup.intelligence.loadAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent(
      "Internal detail from the server",
    );
    expect(error.closest(".intelligence-settings-heading")).toContainElement(
      screen.getByRole("button", { name: t("setup.save.action") }),
    );
  });

  it.each([
    ["refused as stale", "config_changed"],
    ["refused because another writer holds the files", "config_busy"],
  ])("does not save the advanced half when the basic half is %s", async (_name, code) => {
    // One button, two writes. Applying only the second is worse than applying
    // neither, and it contradicts the message the user was just shown.
    const user = userEvent.setup();
    routes[paths.saveProject] = refusal(
      new ApiRequestError({ code, message: "refused", context: { revisions: {} } }),
    );
    await openTeamIntelligenceAdvanced(user);
    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("composes the advanced save against what the basic save just wrote", async () => {
    // One button saves both halves, and the basic half rewrites two of the
    // files the advanced half guards. Sending the revisions read before that
    // write would make the screen collide with itself on every provider
    // change, and report it as a conflict with another edit.
    const user = userEvent.setup();
    routes[paths.saveProject] = json(
      200,
      configWriteResponse({
        "team/project.yml": "p2",
        "intelligences/model_mapping.yml": "m2",
        "intelligences/cli_agent_mapping.yml": "c2",
      }),
    );
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].expected_revisions,
    ).toMatchObject({
      "intelligences/model_mapping.yml": "m2",
      "intelligences/cli_agent_mapping.yml": "c2",
    });
  });

  it("carries the revisions its own save reported into the next one", async () => {
    // The editor stays open after a save, so a second one composed against what
    // it was loaded with would collide with the first and be reported as a
    // conflict with another edit -- discarding the second edit.
    const user = userEvent.setup();
    // The refetch a save starts is held open, because that is the case the
    // reply has to cover: a save that overtakes it would otherwise send the
    // revision it has already replaced.
    let releaseRefetch = () => {};
    const refetched = new Promise<void>((resolve) => {
      releaseRefetch = resolve;
    });
    let loaded = false;
    routes[paths.intelligences] = async () => {
      if (loaded) {
        await refetched;
      }
      loaded = true;
      return json(200, teamIntelligenceConfig({ revisions: { "intelligences/": "tree-1" } }));
    };
    routes[paths.saveIntelligences] = json(
      200,
      configWriteResponse({ "intelligences/": "tree-2" }),
    );
    await openTeamIntelligenceAdvanced(user);
    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));

    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-7");
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(2));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].expected_revisions,
    ).toMatchObject({
      "intelligences/": "tree-1",
    });
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[1].expected_revisions,
    ).toMatchObject({
      "intelligences/": "tree-2",
    });
    releaseRefetch();
  });

  it("sends a model definition edit through updateIntelligenceConfig on save", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "gpt-6");

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body).toMatchObject({ person_id: null, inherit_team_defaults: false });
    expect(body.models?.[0]).toMatchObject({
      path: "models/openai/default.yml",
      parameters: { id: "gpt-6" },
    });
  });

  it("writes nothing until the save button is pressed", async () => {
    const user = userOnFakeClock();
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await fill(user, modelId, "X");

    await vi.advanceTimersByTimeAsync(LONGER_THAN_ANY_AUTOSAVE_MS);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
  });

  it("does not offer Jev for ordinary command assignments", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const engine = screen.getAllByRole("combobox", { name: t("setup.intelligence.engine") })[0];
    await user.click(engine);
    expect(screen.getByRole("option", { name: "LLM" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "CLI" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Jev" })).not.toBeInTheDocument();
  });

  it.each(["LLM", "Jev"])("creates an absent chat assignment by selecting %s", async (label) => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(
      screen.getByText(t("decision.title")).closest(".mantine-Card-root")! as HTMLElement,
    );
    const engine = card.getByRole("combobox", { name: t("setup.intelligence.engine") });
    expect(engine).toHaveValue("");
    expect(card.getByRole("combobox", { name: t("setup.intelligence.target") })).toBeDisabled();
    await user.click(engine);
    await user.click(await screen.findByRole("option", { name: label }));
    if (label === "Jev") {
      expect(
        card.queryByRole("combobox", { name: t("setup.intelligence.target") }),
      ).not.toBeInTheDocument();
      expect(card.getByText(t("decision.jevLatest"))).toBeInTheDocument();
      expect((await readTerms(user, "Jev terms")).links).toContain("https://typesafe.ai/legal/mca");
    }
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    expect(
      writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0].brain_mapping,
    ).toEqual([
      teamIntelligenceConfig().brain_mapping[0],
      expect.objectContaining({
        name: "chat_decision",
        engine: label.toLowerCase(),
        target: label === "Jev" ? "jev-latest" : "default",
      }),
    ]);
  });

  it("shows an existing CLI chat assignment as unresolved", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
        brain_mapping: [
          {
            name: "chat_decision",
            brain_class: "guildbotics.guest.cli_agent.CliAgentBrain",
            engine: "cli",
            target: "default",
          },
        ],
      }),
    );
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(document.getElementById("decision-settings")!);
    const engine = card.getByRole("combobox", { name: t("setup.intelligence.engine") });
    expect(engine).toHaveValue("");
    await user.click(engine);
    expect(screen.getByRole("option", { name: "LLM" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Jev" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "CLI" })).not.toBeInTheDocument();
  });

  it("saves a Jev key through the section save without including it in config", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(document.getElementById("decision-settings")!);
    expect(card.queryByLabelText(t("decision.key"))).not.toBeInTheDocument();
    await user.click(card.getByRole("combobox", { name: t("setup.intelligence.engine") }));
    await user.click(screen.getByRole("option", { name: "Jev" }));
    const key = card.getByLabelText(t("decision.key"));
    await fill(user, key, "synthetic-new-key");
    expect(requests(paths.saveDecision)).toHaveLength(0);
    await saveSection(user);
    await waitFor(() =>
      expect(writes(paths.saveDecision)).toContainEqual({ value: "synthetic-new-key" }),
    );
    await waitFor(() => expect(key).toHaveValue(""));
    expect(
      JSON.stringify(writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)),
    ).not.toContain("synthetic-new-key");
    expect(JSON.stringify(writes<ProjectConfigUpdateRequest>(paths.saveProject))).not.toContain(
      "synthetic-new-key",
    );
  });

  it.each(["blank", "hidden"])(
    "keeps the registered Jev key when the input is %s",
    async (kind) => {
      const user = userEvent.setup();
      await openTeamIntelligenceAdvanced(user);
      const card = within(document.getElementById("decision-settings")!);
      await user.click(card.getByRole("combobox", { name: t("setup.intelligence.engine") }));
      await user.click(screen.getByRole("option", { name: "Jev" }));
      if (kind === "hidden") {
        await fill(user, card.getByLabelText(t("decision.key")), "do-not-save-hidden-key");
        await user.click(card.getByRole("combobox", { name: t("setup.intelligence.engine") }));
        await user.click(screen.getByRole("option", { name: "LLM" }));
        expect(card.queryByLabelText(t("decision.key"))).not.toBeInTheDocument();
      }
      await saveSection(user);
      await waitFor(() => expect(requests(paths.saveIntelligences)).not.toHaveLength(0));
      expect(requests(paths.saveDecision)).toHaveLength(0);
    },
  );

  it("retries a key-only save after failure without losing the input", async () => {
    routes[paths.intelligences] = json(
      200,
      teamIntelligenceConfig({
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
    answerOnce(paths.saveDecision, refusal(new Error("save failed")));
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const card = within(document.getElementById("decision-settings")!);
    const key = card.getByLabelText(t("decision.key"));
    await fill(user, key, "synthetic-retry-key");
    await saveSection(user);
    await screen.findByText(t("setup.intelligence.saveAdvancedError"));
    expect(key).toHaveValue("synthetic-retry-key");
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
    await saveSection(user);
    await waitFor(() => expect(key).toHaveValue(""));
    expect(requests(paths.saveDecision)).toHaveLength(2);
  });

  it("edits the brain feature-to-engine mapping and sends the new assignment", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    const engineSelect = (
      await screen.findAllByRole("combobox", {
        name: t("setup.intelligence.engine"),
      })
    )[0];
    await user.click(engineSelect);
    await user.click(await screen.findByRole("option", { name: "CLI" }));

    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    expect(body.brain_mapping?.[0]).toMatchObject({
      name: "writer",
      engine: "cli",
      target: "default",
    });
  });

  it("sends a typed effort edit through the API on save", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    await user.click(
      (await screen.findAllByRole("button", { name: t("setup.intelligence.effort.customize") }))[0],
    );
    await user.click(screen.getByLabelText("low reasoning_effort"));
    await user.click(await screen.findByRole("option", { name: "low" }));
    await saveSection(user);

    await waitFor(() => expect(requests(paths.saveIntelligences)).toHaveLength(1));
    const body = writes<IntelligenceConfigUpdateRequest>(paths.saveIntelligences)[0];
    // Customizing one level keeps the inherited settings of the other, instead
    // of saving a mapping that silently drops `high`.
    expect(body.models?.[0].effort).toEqual({
      high: { reasoning_effort: "high" },
      low: { reasoning_effort: "low" },
    });
  });

  it("saves neither half while the advanced settings hold an invalid entry", async () => {
    // One button, two writes: an invalid advanced draft must stop the button
    // as a whole. Saving the basic half and reporting success while the
    // advanced half is dropped would contradict what the screen says.
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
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

    await saveSection(user);

    expect(await screen.findByText(t("setup.invalidSave.body"))).toBeInTheDocument();
    expect(requests(paths.saveProject)).toHaveLength(0);
    expect(requests(paths.saveIntelligences)).toHaveLength(0);
  });

  it("reseeds the model effort editor when the slot switches provider", async () => {
    // The editor seeds its state once per mount. Switching provider replaces
    // what the slot inherits, so a field that did not remount would keep
    // showing the previous provider's settings.
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    expect(await screen.findByText(/reasoning_effort = high/)).toBeInTheDocument();
    await chooseGemini(user);

    expect(screen.queryByText(/reasoning_effort = high/)).not.toBeInTheDocument();
  });

  it("opens the terms of a default provider that is not saved yet, once", async () => {
    const user = userEvent.setup();
    renderSetupPage("/setup?section=intelligence");
    await screen.findByRole("button", { name: "Google Gemini" });
    expect(termsButton("OpenAI API terms")).toBeVisible();
    expect(screen.queryByText(common)).not.toBeInTheDocument();
    await chooseGemini(user);
    const terms = await readTerms(user, "Gemini API terms");
    expect(terms.text).toContain(common);
    expect(terms.text).toContain(gemini);
    expect(terms.links).toContain("https://ai.google.dev/gemini-api/docs/available-regions");
    expect(terms.links).not.toContain("https://openai.com/policies/service-terms/");

    // Neither the saved provider nor the one just read opens by itself.
    await user.click(screen.getByRole("button", { name: "OpenAI" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Google Gemini" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(termsButton("Gemini API terms")).toBeVisible();
  });

  it("opens the terms of the former default as soon as another section saved the new one", async () => {
    const user = userEvent.setup();
    let release = () => {};
    routes[paths.saveProject] = ({ body }) => {
      const { llm_api_type } = body as ProjectConfigUpdateRequest;
      routes[paths.project] = json(
        200,
        projectConfig({ llm_api_type, provider_api_keys: { openai: true, gemini: true } }),
      );
      release = hold(paths.project);
      return json(200, configWriteResponse());
    };
    renderSetupPage("/setup?section=intelligence");
    await screen.findByRole("button", { name: "Google Gemini" });
    await chooseGemini(user);
    await readTerms(user, "Gemini API terms");

    await user.click(screen.getByRole("link", { name: t("setup.nav.integrations") }));
    const reads = requests(paths.project).length;
    await saveSection(user);
    expect(await screen.findByText(t("setup.save.saved"))).toBeVisible();
    await user.click(screen.getByRole("link", { name: t("setup.nav.intelligence") }));
    await user.click(await screen.findByRole("button", { name: "OpenAI" }));
    await readTerms(user, "OpenAI API terms");

    // Reading the settings again leaves the choice made meanwhile.
    expect(requests(paths.project).length).toBeGreaterThan(reads);
    await act(async () => release());
    expect(screen.getByRole("button", { name: "OpenAI" })).toHaveAttribute("aria-pressed", "true");
  });

  it("offers the providers once the saved slots are read, and saves none before its terms", async () => {
    const user = userEvent.setup();
    const config = teamIntelligenceConfig();
    const path = "models/gemini/extra.yml";
    config.model_mapping.extra = path;
    config.models.push({ ...config.models[0], provider: "gemini", path });
    routes[paths.intelligences] = json(200, config);
    routes[paths.project] = json(
      200,
      projectConfig({ provider_api_keys: { openai: true, gemini: true, anthropic: true } }),
    );
    const release = hold(paths.intelligences);
    renderSetupPage("/setup?section=intelligence");
    await user.click(await screen.findByRole("group", { name: "Anthropic Claude" }));
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    expect(writes<ProjectConfigUpdateRequest>(paths.saveProject)[0].llm_api_type).toBe("openai");
    await act(async () => release());

    // OpenAI is the saved default, and a saved slot uses Gemini.
    await user.click(await screen.findByRole("button", { name: "Google Gemini" }));
    await user.click(screen.getByRole("button", { name: "OpenAI" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Anthropic Claude" }));
    await readTerms(user, "Anthropic API terms");
    expect(requests(paths.saveProject)).toHaveLength(1);
  });

  it("opens the terms of a slot's provider as soon as the slot was removed and saved", async () => {
    routes[paths.project] = json(
      200,
      projectConfig({ provider_api_keys: { openai: true, anthropic: true } }),
    );
    const config = teamIntelligenceConfig();
    const path = "models/anthropic/extra.yml";
    config.model_mapping.extra = path;
    config.models.push({ ...config.models[0], provider: "anthropic", path });
    routes[paths.intelligences] = json(200, config);
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    const removal = t("setup.intelligence.removeSlot", { slot: "" }).trim();
    await user.click(screen.getByRole("button", { name: new RegExp(`^${removal}`) }));
    hold(paths.intelligences);
    await saveSection(user);
    expect(await screen.findByText(t("setup.save.saved"))).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Anthropic Claude" }));
    await readTerms(user, "Anthropic API terms");
  });

  it("names the service on the button in Japanese too", async () => {
    await act(() => i18n.changeLanguage("ja"));
    try {
      const user = userEvent.setup();
      renderSetupPage("/setup?section=intelligence");
      const button = await screen.findByRole("button", { name: "OpenAI API の利用条件の表示" });
      expect(button).toHaveTextContent("OpenAI API の利用条件の表示");
      await user.click(button);
      const dialog = await screen.findByRole("dialog", { name: "OpenAI API の利用条件" });
      expect(within(dialog).getByRole("link", { name: "サービス別の条件" })).toBeVisible();
    } finally {
      await act(() => i18n.changeLanguage("en"));
    }
  });

  it("shows a provider's terms when only a slot of its own uses it", async () => {
    routes[paths.project] = json(
      200,
      projectConfig({ provider_api_keys: { openai: true, anthropic: true } }),
    );
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);
    await user.click(screen.getByRole("button", { name: t("setup.intelligence.addLlmSlot") }));
    // It starts with the saved provider.
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    const provider = screen.getByRole("combobox", { name: t("setup.intelligence.provider") });
    await user.click(provider);
    await user.click(await screen.findByRole("option", { name: /Anthropic/ }));
    // It opens with the new provider alone, the button with all in use.
    const anthropic = "https://www.anthropic.com/legal/commercial-terms";
    expect((await readTerms(user, "Anthropic API terms")).links).toEqual([anthropic]);
    await user.click(termsButton("OpenAI API / Anthropic API terms")!);
    const all = await readTerms(user, "OpenAI API / Anthropic API terms");
    expect(all.links).toEqual([
      "https://openai.com/policies/services-agreement/",
      "https://openai.com/policies/service-terms/",
      anthropic,
    ]);
    expect(all.text).not.toContain(gemini);
    // What was read for the slot does not open again for the default.
    await user.click(screen.getByRole("button", { name: "Anthropic Claude" }));
    expect(termsButton("Anthropic API terms")).toBeVisible();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "OpenAI" }));
    // A slot that is removed takes its terms with it.
    const removal = t("setup.intelligence.removeSlot", { slot: "" }).trim();
    await user.click(screen.getByRole("button", { name: new RegExp(`^${removal}`) }));
    expect(termsButton("OpenAI API terms")).toBeVisible();
  });

  it("shows each slot's tool as this device can run it", async () => {
    const user = userEvent.setup();
    await openTeamIntelligenceAdvanced(user);

    await screen.findByText(t("setup.intelligence.tabs.cli"));
    const configuredLabels = screen
      .getAllByText(t("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" }))
      .filter((label) => label.classList.contains("detection"));
    expect(configuredLabels.length).toBeGreaterThan(0);
    for (const label of configuredLabels) {
      expect(label).toHaveStyle({ color: "var(--color-text-subtle)" });
    }
  });

  it("surfaces a save error returned by updateIntelligenceConfig", async () => {
    const user = userEvent.setup();
    answerOnce(paths.saveIntelligences, refusal(new Error("write blew up")));
    await openTeamIntelligenceAdvanced(user);

    const modelId = await screen.findByLabelText(t("setup.intelligence.effort.modelAlwaysLabel"));
    await user.clear(modelId);
    await fill(user, modelId, "broken-model");
    await saveSection(user);

    const error = await screen.findByText(t("setup.intelligence.saveAdvancedError"));
    expect(error.closest('[role="alert"]')).not.toHaveTextContent("write blew up");
    expect(error.closest(".intelligence-settings-heading")).toContainElement(
      screen.getByRole("button", { name: t("setup.save.action") }),
    );
  });
});
