import type { QueryClient } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import {
  ApiRequestError,
  type MemberConfig,
  type MemberConfigUpdateRequest,
  type MemberSetupRequest,
  type ProjectServices,
} from "../api/client";
import i18n from "../i18n";
import { json } from "../test/http";
import { fill } from "../test/fill";
import {
  answerOnce,
  CODE_HOST_AND_SLACK,
  commandOption,
  configStatus,
  configWriteResponse,
  defaultTeam,
  environmentStatus,
  fillRequiredMemberBasics,
  openNewMember,
  lastMemberAddRequest,
  memberConfigDetail,
  mockMemberProject,
  mockSetupPageApi,
  paths,
  projectConfig,
  refusal,
  renderSetupPage,
  requests,
  routes,
  selectBasicMemberType,
  t,
  writes,
} from "../test/setupPage";

mockSetupPageApi();

describe("MembersSection", () => {
  beforeEach(mockMemberProject);

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("blocks saving a cached member when its settings become unreadable", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members");
    const edit = await screen.findByRole("button", { name: /^Edit / });
    await user.click(edit);
    await screen.findByLabelText("Display name");
    await user.click(edit);
    const message = "Cannot read team/members/alice/identity.yml (invalid YAML)";
    routes[paths.member] = json(400, { code: "member_config_invalid", message });
    await user.click(edit);
    expect(await screen.findByText(message)).toBeVisible();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeDisabled();
  });

  it("names missing Basic fields beside Save from another tab", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ person_name: "" }));
    renderSetupPage("/setup?section=members");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await user.click(
      await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    );
    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    expect(save).toBeDisabled();
    const summary = within(save.closest(".setting-editor-header") as HTMLElement).getByRole("note");
    expect(summary).toHaveTextContent(t("setup.members.tabs.basic"));
    expect(summary).toHaveTextContent(t("setup.validation.memberNameRequired"));
  });

  describe("member form busy state", () => {
    async function editAlice(user: ReturnType<typeof userEvent.setup>) {
      routes[paths.member] = json(200, memberConfigDetail());
      renderSetupPage("/setup?section=members");
      await user.click(await screen.findByRole("button", { name: /^Edit / }));
      await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });
    }

    function pending<T>() {
      let settle: (value: T) => void = () => {};
      const promise = new Promise<T>((done) => {
        settle = done;
      });
      return { promise, settle };
    }

    function expectFormHeld(held: boolean) {
      for (const name of [
        /^Edit /,
        t("setup.members.newButton"),
        t("setup.members.deleteButton"),
      ]) {
        const button = screen.getByRole("button", { name });
        if (held) {
          expect(button).toBeDisabled();
        } else {
          expect(button).not.toBeDisabled();
        }
      }
    }

    it("prevents new edits while the joining member loads", async () => {
      const user = userEvent.setup();
      routes[paths.identities] = json(200, [
        { person_id: "bob", name: "Bob", participating: false },
      ]);
      await editAlice(user);
      const read = pending<MemberConfig>();
      answerOnce(paths.member, () => read.promise.then((body) => json(200, body)));
      const name = screen.getByLabelText("Display name");
      await user.click(screen.getByRole("button", { name: t("setup.members.joinLabel") }));
      await waitFor(() => expect(name.closest("[inert]")).not.toBeNull());
      read.settle(memberConfigDetail({ person_id: "bob", person_name: "Bob" }));
      await screen.findByRole("dialog", { name: t("setup.members.addTitle") });
      expect(name).not.toBeInTheDocument();
    });

    it("keeps the form on its member until the save answers", async () => {
      const user = userEvent.setup();
      const save = pending<ReturnType<typeof configWriteResponse>>();
      answerOnce(paths.saveMember, () => save.promise.then((body) => json(200, body)));
      await editAlice(user);
      await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
      await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));

      expectFormHeld(true);
      save.settle(configWriteResponse());
      await waitFor(() => expectFormHeld(false));
    });

    it("keeps the form on its member until a reload answers", async () => {
      const user = userEvent.setup();
      await editAlice(user);
      const reload = pending<MemberConfig>();
      answerOnce(paths.member, () => reload.promise.then((body) => json(200, body)));
      answerOnce(
        paths.saveMember,
        refusal(
          new ApiRequestError({
            code: "config_changed",
            message: "changed since it was read",
            context: { path: "config/team/members/alice/person.yml", revisions: {} },
          }),
        ),
      );
      await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
      await screen.findByText(t("setup.staleSave.title"));

      expectFormHeld(true);
      reload.settle(memberConfigDetail());
      await waitFor(() => expectFormHeld(false));
    });

    it("keeps the form on its member until a deletion answers", async () => {
      const user = userEvent.setup();
      const deletion = pending<ReturnType<typeof configWriteResponse>>();
      answerOnce(paths.removeMember, () => deletion.promise.then((body) => json(200, body)));
      await editAlice(user);
      await user.click(screen.getByRole("button", { name: t("setup.members.removeButton") }));
      await user.click(
        within(screen.getByRole("dialog")).getByRole("button", {
          name: t("setup.members.removeButton"),
        }),
      );
      await waitFor(() => expect(requests(paths.removeMember)).toHaveLength(1));

      for (const name of [/^Edit /, t("setup.members.newButton")]) {
        expect(screen.getByRole("button", { name })).toBeDisabled();
      }
      deletion.settle(configWriteResponse());
    });
  });

  it("can reload a deep-linked member after StrictMode remounts the subscription", async () => {
    const path = "team/members/alice/person.yml";
    routes[paths.member] = json(200, memberConfigDetail({ revisions: { [path]: "before" } }));
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice", true);
    const name = await screen.findByLabelText(t("setup.members.personName"));
    await waitFor(() => expect(name).toHaveValue("Alice"));
    routes[paths.member] = json(
      200,
      memberConfigDetail({ person_name: "Adopted", revisions: { [path]: "adopted" } }),
    );
    await queryClient.invalidateQueries({ queryKey: ["member-config"] });
    expect(await screen.findByText(t("setup.members.changedTitle"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.reloadButton") })).toBeEnabled();
  });

  it("keeps entries when a reload leaves this member unchanged", async () => {
    const snapshot = memberConfigDetail({ revisions: { "team/members/alice/person.yml": "same" } });
    routes[paths.member] = json(200, snapshot);
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    const name = await screen.findByLabelText(t("setup.members.personName"));
    await waitFor(() => expect(name).toHaveValue("Alice"));
    fireEvent.change(name, { target: { value: "Unsaved name" } });

    await queryClient.invalidateQueries({ queryKey: ["member-config"] });

    expect(name).toHaveValue("Unsaved name");
    expect(screen.queryByText(t("setup.members.changedTitle"))).not.toBeInTheDocument();
    expect(screen.queryByText(t("setup.members.changedSaveHint"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeEnabled();
  });

  it("does not mark its own save stale when an older background read finishes", async () => {
    const user = userEvent.setup();
    const path = "team/members/alice/person.yml";
    const snapshot = memberConfigDetail({ revisions: { [path]: "before" } });
    let finishRead: (snapshot: MemberConfig) => void = () => {};
    const delayedRead = new Promise<MemberConfig>((resolve) => {
      finishRead = resolve;
    });
    answerOnce(paths.member, json(200, snapshot), () =>
      Promise.resolve(delayedRead).then((body) => json(200, body)),
    );
    routes[paths.saveMember] = json(200, configWriteResponse({ [path]: "saved" }));
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    const name = await screen.findByLabelText(t("setup.members.personName"));
    await waitFor(() => expect(name).toHaveValue("Alice"));
    fireEvent.change(name, { target: { value: "Own saved name" } });
    void queryClient.invalidateQueries({ queryKey: ["member-config"] });
    await waitFor(() => expect(requests(paths.member)).toHaveLength(2));

    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: t("setup.members.saveButton") }),
      ).not.toHaveAttribute("data-loading"),
    );
    finishRead(snapshot);
    await delayedRead;

    expect(name).toHaveValue("Own saved name");
    expect(screen.queryByText(t("setup.members.changedTitle"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeEnabled();
  });

  it.each(["en", "ja"] as const)(
    "refreshes the member list and explains reloading (%s)",
    async (language) => {
      await i18n.changeLanguage(language);
      const t = i18n.getFixedT(language);
      const user = userEvent.setup();
      const revisionPath = "team/members/alice/person.yml";
      routes[paths.member] = json(
        200,
        memberConfigDetail({ revisions: { [revisionPath]: "before" } }),
      );
      const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
      const name = await screen.findByLabelText(t("setup.members.personName"));
      await waitFor(() => expect(name).toHaveValue("Alice"));
      fireEvent.change(name, { target: { value: "Unsaved name" } });

      const adopted = memberConfigDetail({
        person_name: "Adopted name",
        revisions: { [revisionPath]: "adopted" },
      });
      routes[paths.member] = json(200, adopted);
      const team = defaultTeam();
      routes[paths.team] = json(200, {
        ...team,
        members: team.members.map((member) =>
          member.person_id === "alice" ? { ...member, name: "Adopted name" } : member,
        ),
      });
      // What the app does when the server reports a change it did not make.
      await queryClient.invalidateQueries();

      const list = screen.getByRole("list", { name: t("setup.members.title") });
      expect(
        await within(list).findByText("Adopted name", { selector: ".list-line", exact: true }),
      ).toBeInTheDocument();
      expect(await screen.findByText(t("setup.members.changedTitle"))).toBeInTheDocument();
      const body = screen.getByText(t("setup.members.changedBody"));
      expect(body).toHaveTextContent(language === "en" ? "all tabs" : "すべてのタブ");
      // It names the tabs neutrally, not the providers the project happens to use.
      expect(body).toHaveTextContent("AI");
      expect(body).not.toHaveTextContent("GitHub");
      expect(name).toHaveValue("Unsaved name");
      const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
      expect(save).toBeDisabled();
      expect(save).toHaveAccessibleDescription(t("setup.members.changedSaveHint"));
      expect(
        within(save.closest(".setting-editor-header") as HTMLElement).getByText(
          t("setup.members.changedSaveHint"),
        ),
      ).toBeInTheDocument();
      expect(requests(paths.saveMember)).toHaveLength(0);

      await user.click(screen.getByRole("button", { name: t("setup.members.reloadButton") }));
      await waitFor(() => expect(name).toHaveValue("Adopted name"));
      expect(screen.queryByText(t("setup.members.changedTitle"))).not.toBeInTheDocument();
      expect(screen.queryByText(t("setup.members.changedSaveHint"))).not.toBeInTheDocument();
      expect(save).not.toHaveAttribute("aria-describedby");
      await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
      await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
      expect(writes<MemberConfigUpdateRequest>(paths.saveMember)[0].expected_revisions).toEqual({
        [revisionPath]: "adopted",
      });
    },
  );

  it.each([
    ["a new member's", "/setup?section=members", []],
    ["an edited member's", "/setup?section=members&person_id=alice", undefined],
  ] as const)(
    "puts %s form away when the server opens another workspace",
    async (_, url, members) => {
      routes[paths.config] = json(200, configStatus({ project_file_exists: true }));
      if (members) {
        routes[paths.team] = json(200, {
          project: { language_code: "en" },
          default_person_id: "",
          members: [...members],
        });
      }
      const { queryClient } = renderSetupPage(url);
      if (members) await openNewMember();
      const name = await screen.findByLabelText(t("setup.members.personName"));
      if (!members) {
        await waitFor(() => expect(name).toHaveValue("Alice"));
      }
      // The form is composed once this workspace is open.
      await waitFor(() =>
        expect(queryClient.getQueryData(["config"])).toMatchObject({ workspace: "/workspace" }),
      );
      fireEvent.change(name, { target: { value: "Typed for this workspace" } });

      // The server opens another workspace, by way of none selected; the
      // member the page names reads differently there.
      routes[paths.member] = json(
        200,
        memberConfigDetail({
          config_dir: "/other/.guildbotics/config",
          person_name: "Alice in the other workspace",
        }),
      );
      for (const workspace of [null, "/other"]) {
        routes[paths.config] = json(
          200,
          configStatus({
            project_file_exists: true,
            workspace,
            config_dir: workspace && `${workspace}/.guildbotics/config`,
          }),
        );
        await queryClient.refetchQueries({ queryKey: ["config"] });
      }

      await waitFor(() =>
        expect(screen.queryByDisplayValue("Typed for this workspace")).not.toBeInTheDocument(),
      );
      // The member the page names is read again, in the workspace open now.
      if (members) await openNewMember();
      const rebuilt = await screen.findByLabelText(t("setup.members.personName"));
      await waitFor(() =>
        expect(rebuilt).toHaveValue(members ? "" : "Alice in the other workspace"),
      );
    },
  );

  async function openWorkspace(queryClient: QueryClient, workspace: string) {
    routes[paths.config] = json(
      200,
      configStatus({
        project_file_exists: true,
        workspace,
        config_dir: `${workspace}/.guildbotics/config`,
      }),
    );
    await queryClient.refetchQueries({ queryKey: ["config"] });
  }

  it("composes a member's form only from a read of the workspace it shows", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: true }));
    // The server has opened another workspace, which answers the read, while
    // this screen still shows the first one.
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        config_dir: "/other/.guildbotics/config",
        person_name: "Alice there",
        revisions: { "team/members/alice/member.yml": "read-there" },
      }),
    );
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    // The read is dropped, and the screen reads again which workspace is open.
    await waitFor(() => expect(requests(paths.member)).not.toHaveLength(0));
    await waitFor(() => expect(requests(paths.config).length).toBeGreaterThanOrEqual(2));
    expect(screen.queryByDisplayValue("Alice there")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("setup.members.saveButton") })).toBeDisabled();

    // Once the screen shows that workspace, the read composes the form there.
    await openWorkspace(queryClient, "/other");
    const name = await screen.findByDisplayValue("Alice there");
    fireEvent.change(name, { target: { value: "Alice B" } });
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    expect(writes<MemberConfigUpdateRequest>(paths.saveMember)[0]).toMatchObject({
      config_dir: "/other/.guildbotics/config",
      expected_revisions: { "team/members/alice/member.yml": "read-there" },
    });
  });

  it("never composes a rebuilt member form from a read begun in the previous workspace", async () => {
    routes[paths.config] = json(200, configStatus({ project_file_exists: true }));
    let answerFirst: (member: MemberConfig) => void = () => {};
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        config_dir: "/other/.guildbotics/config",
        person_name: "Alice there",
      }),
    );
    answerOnce(
      paths.member,
      async () => new Promise((resolve) => (answerFirst = (answer) => resolve(json(200, answer)))),
    );
    const { queryClient } = renderSetupPage("/setup?section=members&person_id=alice");
    await waitFor(() => expect(requests(paths.member)).toHaveLength(1));
    await waitFor(() =>
      expect(queryClient.getQueryData(["config"])).toMatchObject({ workspace: "/workspace" }),
    );

    await openWorkspace(queryClient, "/other");
    expect(await screen.findByDisplayValue("Alice there")).toBeInTheDocument();
    // The first workspace's read answers late; the form stays the new one's.
    await act(async () => {
      answerFirst(memberConfigDetail({ person_name: "Alice here" }));
      await new Promise((settled) => setTimeout(settled, 0));
    });
    expect(screen.queryByDisplayValue("Alice here")).not.toBeInTheDocument();
    expect(screen.getByDisplayValue("Alice there")).toBeInTheDocument();
  });

  it("opens the add dialog on request even when there are no members", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    expect(await screen.findByText(t("setup.members.requiredTitle"))).toBeInTheDocument();
    expect(await screen.findByLabelText("Member ID")).toBeInTheDocument();
    // The form header ("Add member") and the submit button share the same text;
    // assert on the submit button explicitly.
    expect(screen.getByRole("button", { name: t("setup.members.addButton") })).toBeInTheDocument();
    // The avatar controls are visible but disabled until the member is saved.
    expect(screen.getByRole("button", { name: "Upload File" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Import from Slack" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Import from Slack" })).toBeDisabled();
  });

  it("marks a member whose AI CLI slot cannot start on this device, with the reasons", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "kenji", name: "Kenji", person_type: "agent", is_active: true },
      ],
    });
    routes[paths.environment] = json(
      200,
      environmentStatus({
        members: [
          {
            person_id: "alice",
            slots: [
              {
                slot: "default",
                problems: [],
              },
            ],
          },
          {
            person_id: "kenji",
            slots: [
              {
                slot: "default",
                problems: [
                  {
                    reason: "local path '/opt/nowhere' does not exist on this device",
                  },
                ],
              },
            ],
          },
        ],
      }),
    );
    renderSetupPage("/setup?section=members");

    const badge = await screen.findByText(t("setup.members.blockedBadge"));
    expect(screen.getAllByText(t("setup.members.blockedBadge"))).toHaveLength(1);
    const reason = "local path '/opt/nowhere' does not exist on this device";
    expect(screen.queryByText(reason)).not.toBeInTheDocument();
    const row = badge.closest('[role="listitem"]') as HTMLElement;
    const edit = within(row).getByRole("button", { name: "Edit Kenji", expanded: false });
    await userEvent.click(edit);
    expect(await within(row).findByText(reason)).toBeVisible();
    expect(edit).toHaveAttribute("aria-expanded", "true");
    await userEvent.click(edit);
    expect(within(row).queryByText(reason)).not.toBeInTheDocument();
  });

  it("sorts members by name and shows the AI CLI tool badge only for agents", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        { person_id: "charlie", name: "Charlie", person_type: "agent", is_active: true },
        { person_id: "bob", name: "Bob", person_type: "human", is_active: false },
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
      ],
    });
    renderSetupPage("/setup?section=members");

    // Members are rendered in ascending name order (Alice, Bob, Charlie).
    const list = await screen.findByRole("list", { name: "Members" });
    const labels = within(list)
      .getAllByText(/^(Alice|Bob|Charlie)$/)
      .map((el) => el.textContent);
    expect(labels).toEqual(["Alice", "Bob", "Charlie"]);

    // Both agents show the effective AI CLI tool badge; the human member does not.
    expect(screen.getAllByText("OpenAI Codex CLI")).toHaveLength(2);
    // The human member is labelled "Human" instead of an AI CLI tool badge.
    expect(screen.getByText("Human")).toBeInTheDocument();
  });

  it("saves the picked default executor and marks that member in the list", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "alice",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "charlie", name: "Charlie", person_type: "agent", is_active: true },
      ],
    });
    renderSetupPage("/setup?section=members");

    expect(await screen.findByText(t("setup.members.defaultPersonBadge"))).toBeInTheDocument();

    await user.click(screen.getByDisplayValue("Alice"));
    await user.click(await screen.findByRole("option", { name: /^Charlie/ }));

    await waitFor(() =>
      expect(writes(paths.saveDefaultPerson)).toContainEqual({ person_id: "charlie" }),
    );
  });

  it("hides the default executor select when only one member can run commands", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "alice",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "bob", name: "Bob", person_type: "human", is_active: false },
        { person_id: "carol", name: "Carol", person_type: "agent", is_active: false },
      ],
    });
    renderSetupPage("/setup?section=members");

    // The sole active agent is the default without any configuration.
    expect(await screen.findByText(t("setup.members.defaultPersonBadge"))).toBeInTheDocument();
    expect(screen.queryByDisplayValue("Alice")).not.toBeInTheDocument();
  });

  it("keeps a deactivated default executor selectable so it can be changed", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "carol",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "carol", name: "Carol", person_type: "agent", is_active: false },
      ],
    });
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByDisplayValue("Carol"));
    await user.click(await screen.findByRole("option", { name: /^Alice/ }));

    await waitFor(() =>
      expect(writes(paths.saveDefaultPerson)).toContainEqual({ person_id: "alice" }),
    );
  });

  it("adds a member through addMemberConfig with the built payload", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await fillRequiredMemberBasics(user, { personId: "bob", personName: "Bob" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    const request = lastMemberAddRequest();
    expect(request).toMatchObject({
      person_id: "bob",
      person_name: "Bob",
      person_type: "agent",
      is_active: true,
      config_dir: "/workspace/.guildbotics/config",
      git_email: "",
      chat_channels: [],
      chat_channel_participation: {},
    });
    // The default add form links the agent to no provider: each account is
    // sent empty, with no credential. Branvil has no member account.
    expect(request.accounts).toEqual({ slack: { bot_token: "", app_token: "" } });
  });

  it.each([
    ["has a ticket service", CODE_HOST_AND_SLACK, ["workflows/ticket_driven_workflow"]],
    ["has no ticket service", { chat_service: { name: "slack" } }, []],
  ])(
    "preselects the ticket workflow for a new agent only when the project %s",
    async (_, services: ProjectServices, routine: string[]) => {
      const user = userEvent.setup();
      routes[paths.project] = json(200, projectConfig({ services }));
      routes[paths.team] = json(200, {
        project: { language_code: "en" },
        default_person_id: "",
        members: [],
      });
      renderSetupPage("/setup?section=members");
      await openNewMember();

      await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
      await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

      await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
      expect(lastMemberAddRequest().routine_commands).toEqual(routine);
    },
  );

  it("adds an agent while there is no default routine to offer yet", async () => {
    // Before the project is saved there are no commands to read a default
    // from; the form must not ask for a routine the save will seed itself.
    const user = userEvent.setup();
    routes[paths.routines] = json(200, { options: [], default_command: "" });
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(lastMemberAddRequest().routine_commands).toEqual([]);
  });

  it("does not touch the Agent field when the saved member has no GitHub link", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await fillRequiredMemberBasics(user, { personId: "bob", personName: "Bob" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
  });

  it("preselects patrol commands for a new agent when the project has a ticket service", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    routes[paths.routines] = json(200, {
      options: [
        commandOption({
          command: "workflows/ticket_driven_workflow",
          label: "Routine Ticket Workflow",
          routine_eligible: true,
        }),
      ],
      default_command: "workflows/ticket_driven_workflow",
    });
    renderSetupPage("/setup?section=members&tab=patrol");
    await openNewMember();

    expect(
      (await screen.findAllByText("Routine Ticket Workflow (workflows/ticket_driven_workflow)"))
        .length,
    ).toBeGreaterThan(0);
    expect(
      screen.getByRole("switch", { name: new RegExp(t("setup.members.patrol.overrideRoutine")) }),
    ).toBeChecked();
  });

  it("keeps a nested Slack registration draft until it is reverted", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members");
    const edit = await screen.findByRole("button", { name: /^Edit / });
    await user.click(edit);
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    const app = await screen.findByLabelText(t("setup.members.slackAppRegistration.appName"));
    await fill(user, app, "-custom");
    await user.click(screen.getByRole("button", { name: t("setup.members.newButton") }));
    const dialog = await screen.findByRole("dialog", { name: "Discard changes" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(app).toHaveValue("alice-custom");
    await user.clear(app);
    await fill(user, app, "alice");
    await user.click(edit);
    expect(app).not.toBeInTheDocument();
  });

  it("drops the previous account validation only after a successful join read", async () => {
    const user = userEvent.setup();
    routes["GET /api/v1/session"] = json(200, { me: { kind: "owner" } });
    routes["GET /api/v1/members"] = json(200, {
      items: [{ name: "alice", kind: "agent", accounts: [], reviewers: [] }],
      next_cursor: null,
    });
    routes[paths.identities] = json(200, [{ person_id: "bob", name: "Bob", participating: false }]);
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members", false, true, "acme");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await user.click(await screen.findByRole("tab", { name: "Review and authentication" }));
    await user.click(await screen.findByRole("radio", { name: "GitHub App" }));
    const app = screen.getByLabelText("App ID");
    await fill(user, app, "123");
    const join = async () => {
      await user.click(screen.getByRole("button", { name: t("setup.members.joinLabel") }));
      const dialog = await screen.findByRole("dialog", { name: "Discard changes" });
      await user.click(within(dialog).getByRole("button", { name: "Discard changes" }));
    };
    routes[paths.member] = refusal(new Error("failed"));
    await join();
    await screen.findByText(t("setup.members.loadError"));
    expect(app).toHaveValue("123");
    routes[paths.member] = json(200, memberConfigDetail({ person_id: "bob", person_name: "Bob" }));
    await join();
    const add = await screen.findByRole("dialog", { name: t("setup.members.addTitle") });
    expect(within(add).getByRole("button", { name: t("setup.members.addButton") })).toBeEnabled();
  });

  it.each(["newButton", "joinLabel"] as const)(
    "guards unsaved member edits before %s",
    async (action) => {
      const user = userEvent.setup();
      routes[paths.identities] = json(200, [
        { person_id: "bob", name: "Bob", participating: false },
      ]);
      routes[paths.member] = json(200, memberConfigDetail({ person_name: "Alice" }));
      renderSetupPage("/setup?section=members");
      await user.click(await screen.findByRole("button", { name: /^Edit / }));
      const name = await screen.findByLabelText("Display name");
      await fill(user, name, " Cooper");
      const reads = requests(paths.member).length;
      routes[paths.member] = json(
        200,
        memberConfigDetail({ person_id: "bob", person_name: "Bob" }),
      );
      const button = await screen.findByRole("button", { name: t(`setup.members.${action}`) });
      await user.click(button);
      const dialog = () => screen.findByRole("dialog", { name: "Discard changes" });
      await user.click(within(await dialog()).getByRole("button", { name: "Cancel" }));
      expect(name).toHaveValue("Alice Cooper");
      expect(requests(paths.member)).toHaveLength(reads);

      await user.click(button);
      await user.click(within(await dialog()).getByRole("button", { name: "Discard changes" }));
      const add = await screen.findByRole("dialog", { name: t("setup.members.addTitle") });
      expect(within(add).getByLabelText("Display name")).toHaveValue(
        action === "joinLabel" ? "Bob" : "",
      );
      expect(name).not.toBeInTheDocument();
    },
  );

  it("preserves unsaved input when closing a member is canceled", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ person_name: "Alice" }));
    renderSetupPage("/setup?section=members");
    const edit = await screen.findByRole("button", { name: /^Edit / });
    await user.click(edit);
    const name = await screen.findByLabelText("Display name");
    await fill(user, name, " Cooper");
    await user.click(edit);
    expect(name).toBeInTheDocument();
    const dialog = await screen.findByRole("dialog", { name: "Discard changes" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(name).toHaveValue("Alice Cooper");
    await user.clear(name);
    await user.type(name, "Alice");
    await user.click(edit);
    expect(name).not.toBeInTheDocument();
  });

  it("edits a persisted member and submits an update payload", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ person_name: "Alice" }));
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));

    const list = screen.getByRole("list", { name: t("setup.members.title") });
    const row = within(list).getByRole("listitem");
    expect(within(row).getByRole("heading", { name: "Alice" })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Upload File" })).toBeInTheDocument();

    const nameInput = await screen.findByLabelText("Display name");
    await waitFor(() => expect(nameInput).toHaveValue("Alice"));
    await user.clear(nameInput);
    await fill(user, nameInput, "Alice Cooper");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const personId = requests(paths.saveMember)[0].path.split("/").at(-1);
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(personId).toBe("alice");
    expect(body).toMatchObject({ person_id: "alice", person_name: "Alice Cooper" });
    expect(body).not.toHaveProperty("original_person_id");
    // Other workspaces know the member by its ID.
    expect(screen.getByLabelText("Member ID")).toBeDisabled();
  });

  it("keeps a rejected add in the dialog for correction and retry", async () => {
    const user = userEvent.setup();
    answerOnce(paths.addMember, refusal(new Error("rejected")));
    renderSetupPage("/setup?section=members");
    const dialog = await openNewMember(user);
    await fillRequiredMemberBasics(user);
    const submit = within(dialog).getByRole("button", { name: t("setup.members.addButton") });
    await user.click(submit);
    expect(await within(dialog).findByText(t("setup.members.addError"))).toBeVisible();
    const name = within(dialog).getByLabelText("Display name");
    expect(name).toHaveValue("Bob");
    await user.type(name, " Smith");
    await user.click(submit);
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(writes<MemberSetupRequest>(paths.addMember).map((body) => body.person_name)).toEqual([
      "Bob",
      "Bob Smith",
    ]);
  });

  it("reports a failed read on the row and discards both kinds of draft", async () => {
    const user = userEvent.setup();
    routes[paths.identities] = json(200, [{ person_id: "bob", name: "Bob", participating: false }]);
    routes[paths.member] = refusal(new Error("failed"));
    renderSetupPage("/setup?section=members");
    const join = await screen.findByRole("button", { name: t("setup.members.joinLabel") });
    await user.click(join);
    expect(
      await within(join.closest<HTMLElement>("[role=listitem]")!).findByText(
        t("setup.members.loadError"),
      ),
    ).toBeVisible();
    routes[paths.member] = json(200, memberConfigDetail({ person_id: "bob", person_name: "Bob" }));
    await user.click(join);
    expect(await screen.findByLabelText("Display name")).toHaveValue("Bob");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    const open = () =>
      user.click(screen.getByRole("button", { name: t("setup.members.newButton") }));
    await open();
    expect(screen.getByLabelText("Member ID")).toBeEnabled();
    await user.type(screen.getByLabelText("Display name"), "Draft");
    await user.click(screen.getByRole("button", { name: "Close" }));
    await open();
    expect(screen.getByLabelText("Display name")).toHaveValue("");
    expect(requests(paths.addMember)).toHaveLength(0);
    expect(requests(paths.saveMember)).toHaveLength(0);
  });

  it.each([
    ["remove", "new"],
    ["remove", "join"],
    ["remove", "edit"],
    ["join", "new"],
    ["join", "edit"],
    ["delete", "new"],
  ] as const)("continues without a discard prompt after %s then %s", async (first, next) => {
    const user = userEvent.setup();
    const team = defaultTeam();
    team.members.push({ ...team.members[0]!, person_id: "carol", name: "Carol" });
    routes[paths.team] = json(200, team);
    routes[paths.identities] = json(200, [{ person_id: "bob", name: "Bob", participating: false }]);
    routes[paths.member] = async (req) => {
      const id = req.path.split("/").at(-1)!;
      return json(200, memberConfigDetail({ person_id: id, person_name: id }));
    };
    renderSetupPage("/setup?section=members");
    const click = async (name: string) => user.click(await screen.findByRole("button", { name }));
    if (first === "join") {
      await click(t("setup.members.joinLabel"));
      await click(t("setup.members.addButton"));
    } else {
      await click("Edit Alice");
      const name = t(`setup.members.${first}Button`);
      await click(name);
      await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name }));
    }
    await waitFor(() => expect(screen.queryByLabelText("Display name")).not.toBeInTheDocument());
    await click(
      next === "edit"
        ? "Edit Carol"
        : t(next === "join" ? "setup.members.joinLabel" : "setup.members.newButton"),
    );
    expect(screen.queryByRole("dialog", { name: "Discard changes" })).not.toBeInTheDocument();
    expect(await screen.findByLabelText("Display name")).toHaveValue(
      next === "edit" ? "carol" : next === "join" ? "bob" : "",
    );
  });

  it("adds a member another workspace has, as its identity was read", async () => {
    const user = userEvent.setup();
    routes[paths.identities] = json(200, [{ person_id: "bob", name: "Bob", participating: false }]);
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        person_id: "bob",
        person_name: "Bob",
        revisions: { "team/members/bob/identity.yml": "rev-1" },
      }),
    );
    renderSetupPage("/setup?section=members");

    const join = await screen.findByRole("button", { name: t("setup.members.joinLabel") });
    await user.click(join);
    expect(requests(paths.addMember)).toHaveLength(0);
    await waitFor(() => expect(screen.getByLabelText("Display name")).toHaveValue("Bob"));
    expect(screen.getByLabelText("Member ID")).toBeDisabled();
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(writes<MemberSetupRequest>(paths.addMember)[0]).toMatchObject({
      person_id: "bob",
      person_name: "Bob",
      expected_revisions: { "team/members/bob/identity.yml": "rev-1" },
    });
  });

  it.each([
    ["removeButton", "removeConfirmTitle", paths.removeMember],
    ["deleteButton", "deleteConfirmTitle", paths.removeIdentity],
  ] as const)(
    "takes the member out after confirming %s in the modal",
    async (button, title, call) => {
      const user = userEvent.setup();
      routes[paths.member] = json(200, memberConfigDetail());
      renderSetupPage("/setup?section=members");

      await user.click(await screen.findByRole("button", { name: /^Edit / }));
      await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));

      // The footer button opens the confirmation modal; the modal's own
      // button performs it.
      await user.click(await screen.findByRole("button", { name: t(`setup.members.${button}`) }));
      expect(await screen.findByText(t(`setup.members.${title}`))).toBeInTheDocument();
      const modal = screen.getByRole("dialog");
      await user.click(within(modal).getByRole("button", { name: t(`setup.members.${button}`) }));

      await waitFor(() => expect(requests(call)).toHaveLength(1));
      expect(requests(call)[0]?.path.split("/").at(-1)).toBe("alice");
      expect(
        requests(button === "removeButton" ? paths.removeIdentity : paths.removeMember),
      ).toHaveLength(0);
    },
  );

  it("reloads a saved member after leaving the members section during first setup", async () => {
    const user = userEvent.setup();
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    let members: Array<{
      person_id: string;
      name: string;
      person_type: "agent";
      is_active: boolean;
    }> = [];
    routes[paths.team] = async () => {
      return json(200, {
        project: { name: "", language_code: "en", language_name: "English" },
        default_person_id: "",
        members,
      });
    };
    answerOnce(paths.addMember, async (req) => {
      const request = req.body as MemberSetupRequest;

      members = [
        {
          person_id: request.person_id,
          name: request.person_name,
          person_type: "agent",
          is_active: request.is_active,
        },
      ];
      return json(200, configWriteResponse());
    });
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: t("setup.members.newButton") }));
    await fillRequiredMemberBasics(user, { personId: "carol", personName: "Carol" });
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
    expect(screen.getByText("Input progress: 2 of 4 sections completed")).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "Workspace" }));
    expect(screen.queryByText("Carol", { exact: true })).not.toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "Members" }));

    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
  });

  it("loads saved members again after remounting first setup", async () => {
    routes[paths.config] = json(200, configStatus({ project_file_exists: false }));
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        {
          person_id: "carol",
          name: "Carol",
          person_type: "agent",
          is_active: true,
        },
      ],
    });

    const firstMount = renderSetupPage("/setup?section=members");
    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
    firstMount.unmount();

    renderSetupPage("/setup?section=members");

    expect(await screen.findByText("Carol", { exact: true })).toBeInTheDocument();
    expect(requests(paths.team)).toHaveLength(2);
  });

  it("offers no second person, and deletes one of another workspace", async () => {
    const user = userEvent.setup();
    const human = { person_type: "human", participating: false };
    routes[paths.identities] = json(200, [
      { ...human, person_id: "carol", name: "Carol" },
      { ...human, person_id: "dave", name: "Dave" },
    ]);
    renderSetupPage("/setup?section=members");
    await openNewMember();
    await user.click(screen.getByRole("combobox", { name: t("setup.members.type") }));
    expect(await screen.findByRole("option", { name: "Human" })).toHaveAttribute(
      "data-combobox-disabled",
    );
    expect(
      screen.getByText(t("setup.members.memberTypeTaken", { name: "Carol" })),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: t("setup.members.cancelButton") }));

    expect(screen.queryByRole("button", { name: t("setup.members.joinLabel") })).toBeNull();
    const row = (await screen.findByText("Dave")).closest('[role="listitem"]') as HTMLElement;
    await user.click(within(row).getByRole("button", { name: t("setup.members.deleteButton") }));
    const modal = await screen.findByRole("dialog", {
      name: t("setup.members.deleteConfirmTitle"),
    });
    expect(modal).toHaveTextContent("Dave");
    await user.click(within(modal).getByRole("button", { name: t("setup.members.deleteButton") }));
    await waitFor(() => expect(requests(paths.removeIdentity)).toHaveLength(1));
    expect(requests(paths.removeIdentity)[0]?.path.split("/").at(-1)).toBe("dave");
  });

  it("saves human members with agent execution settings cleared", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await fillRequiredMemberBasics(user, { personId: "bob", personName: "Bob" });
    await selectBasicMemberType(user, "Human");
    await fill(user, screen.getByLabelText(t("setup.members.gitEmail")), "bob@example.com");
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    await fill(user, await screen.findByLabelText(t("setup.members.slackUserId")), "U012345678");
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(lastMemberAddRequest()).toMatchObject({
      person_type: "human",
      is_active: false,
      git_email: "bob@example.com",
      speaking_style: "",
      routine_commands: [],
      task_schedules: [],
      chat_channels: [],
      chat_channel_participation: {},
      // A human's accounts are the human's own: no token of any provider.
      accounts: {
        slack: { user_id: "U012345678" },
      },
    });
  });

  it("matches presets to the current speaking style on the Basic tab", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    const style = screen.getByLabelText("Speaking style");
    for (const preset of ["friendly", "professional", "energetic"] as const) {
      const option = screen.getByLabelText(t(`setup.members.speakingStyleOptions.${preset}`));
      await user.click(option);
      expect(style).toHaveValue(t(`setup.members.speakingStyleDescriptions.${preset}`));
      expect(option).toBeChecked();
      await user.clear(style);
      expect(option).not.toBeChecked();
    }
  });

  it("runs member diagnostics from the diagnostics tab", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail());
    routes[paths.diagnostics] = json(200, {
      ok: false,
      checks: [
        {
          section: "github",
          code: "github_token_missing",
          status: "error",
          target: "alice",
          message: "Token missing",
          person_id: "alice",
          context: {},
        },
      ],
    });
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await waitFor(() => expect(requests(paths.member)[0]?.path.split("/").at(-1)).toBe("alice"));
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.diagnostics") }));
    await user.click(
      await screen.findByRole("button", { name: t("setup.members.diagnostics.run") }),
    );

    await waitFor(() =>
      expect(new URLSearchParams(requests(paths.diagnostics)[0]?.search).get("person_id")).toBe(
        "alice",
      ),
    );
    const panel = screen.getByRole("tabpanel", { name: t("setup.members.tabs.diagnostics") });
    const results = await within(panel).findByRole("list");
    expect(within(results).getByRole("listitem")).toHaveTextContent("Token missing");
    expect(within(results).queryByRole("alert")).not.toBeInTheDocument();
  });
});
