import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";

import { type MemberConfigUpdateRequest, type ProjectConfigUpdateRequest } from "../api/client";
import { ME, SESSION, apiError, json } from "../repository/test/fakeApi";
import { fill } from "../test/fill";
import {
  PROVIDERS,
  answerOnce,
  apiRoot,
  chooseSlack,
  configWriteResponse,
  defaultTeam,
  fillRequiredMemberBasics,
  openNewMember,
  http,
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
  saveSection,
  selectBasicMemberType,
  t,
  tabErrorMark,
  writes,
} from "../test/setupPage";

mockSetupPageApi();

describe("MembersSection", () => {
  beforeEach(mockMemberProject);

  it("explains missing Slack tokens beside Save while editing another tab", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(200, memberConfigDetail({ chat_channels: ["general"] }));
    renderSetupPage("/setup?section=members");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await user.click(
      await screen.findByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    );

    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    expect(save).toBeDisabled();
    const footer = save.closest(".setting-editor-header") as HTMLElement;
    const summary = within(footer).getByRole("note");
    expect(summary).toHaveTextContent("Slack");
    expect(summary).toHaveTextContent(t("setup.validation.slackBotTokenRequired"));
    expect(summary).toHaveTextContent(t("setup.validation.slackAppTokenRequired"));
    expect(save).toHaveAccessibleDescription(expect.stringContaining("Slack"));

    await user.click(screen.getByRole("tab", { name: /Slack/ }));
    await fill(
      user,
      await screen.findByLabelText(t("setup.members.slackBotToken")),
      "xoxb-testtoken",
    );
    await fill(user, screen.getByLabelText(t("setup.members.slackAppToken")), "xapp-testtoken");
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.intelligence") }));
    expect(within(footer).queryByRole("note")).not.toBeInTheDocument();
    expect(save).toBeEnabled();
  });

  it("saves the member, reviewers and account together and retries a refused credential", async () => {
    const user = userEvent.setup();
    const alice = {
      name: "alice",
      display_name: "Alice",
      kind: "agent",
      accounts: [{ provider: "github", login: "alice-bot", kind: "token", set_at: "" }],
      reviewers: ["owner"],
    };
    const bob = { ...alice, name: "bob", display_name: "Bob", accounts: [] };
    const items = (found: unknown[]) => json(200, { items: found, next_cursor: null });
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": items([ME, alice, bob]),
      "GET /api/v1/members/alice/tokens": items([]),
      "DELETE /api/v1/members/alice/reviewers/owner": json(200, { ...alice, reviewers: [] }),
      "PUT /api/v1/members/alice/accounts/github": json(200, alice),
    });
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members", false, true, "demo");

    const members = await screen.findByRole("list", { name: t("setup.members.title") });
    expect(await within(members).findByText("alice-bot")).toBeInTheDocument();
    const outside = () => screen.queryByRole("list", { name: "Members outside this workspace" });
    expect(outside()).toHaveTextContent("Bob");

    await user.click(within(members).getByRole("button", { name: /^Edit / }));
    await user.click(screen.getByRole("tab", { name: "Review and authentication" }));
    expect(
      await screen.findByRole("button", {
        name: "Reviewers of Alice's pull requests: Owner — click to change",
      }),
    ).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Accounts on code hosts" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Tokens" })).toBeInTheDocument();

    const save = { name: t("setup.members.saveButton") };
    const reviewerPath = "/api/v1/members/alice/reviewers/owner";
    const accountPath = "/api/v1/members/alice/accounts/github";
    await user.click(screen.getByRole("button", { name: /Reviewers of Alice's pull requests/ }));
    await user.click(screen.getByRole("menuitem", { name: /Owner/ }));
    await user.keyboard("{Escape}");
    await fill(user, screen.getByLabelText("Replace the GitHub token"), "example-credential");
    expect(http.calls("DELETE", reviewerPath)).toHaveLength(0);
    expect(http.calls("PUT", accountPath)).toHaveLength(0);
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.basic") }));
    expect(screen.getByRole("button", save)).toBeEnabled();
    await user.click(screen.getByRole("tab", { name: "Review and authentication" }));
    expect(screen.getByLabelText("Replace the GitHub token")).toHaveValue("example-credential");

    answerOnce("PUT " + accountPath, apiError(400, "invalid_account", "Check the credentials."));
    await user.click(screen.getByRole("button", save));
    const controls = screen
      .getByRole("button", save)
      .closest(".setting-editor-header") as HTMLElement;
    expect(await within(controls).findByText("Check the credentials.")).toBeVisible();
    expect(http.calls("DELETE", reviewerPath)).toHaveLength(1);
    expect(requests(paths.saveMember)).toHaveLength(1);
    const credential = screen.getByLabelText("Replace the GitHub token");
    expect(credential).toHaveValue("example-credential");

    await user.click(screen.getByRole("button", save));
    await waitFor(() => expect(credential).toHaveValue(""));
    expect(http.calls("PUT", accountPath).map((request) => request.body)).toEqual([
      { token: "example-credential" },
      { token: "example-credential" },
    ]);
    expect(http.calls("DELETE", reviewerPath)).toHaveLength(1);

    // The others stay at hand: an open form has no way back to the list alone.
    expect(outside()).toHaveTextContent("Bob");

    // A member being added has nothing on the code host yet.
    await user.click(screen.getByRole("button", { name: t("setup.members.newButton") }));
    await user.click(screen.getByRole("tab", { name: "Review and authentication" }));
    expect(screen.getByText(/Save the member first/)).toBeInTheDocument();
  });

  it("puts the one-time token and an issuance failure beside the issuance button", async () => {
    const user = userEvent.setup();
    const tokenPath = "/api/v1/members/alice/tokens";
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": json(200, {
        items: [ME, { ...ME, name: "alice", display_name: "Alice", kind: "agent" }],
        next_cursor: null,
      }),
      ["GET " + tokenPath]: json(200, { items: [], next_cursor: null }),
      ["POST " + tokenPath]: json(201, { token: "example-token" }),
    });
    routes[paths.member] = json(200, memberConfigDetail());
    answerOnce("POST " + tokenPath, apiError(403, "forbidden", "Issuance refused."));
    renderSetupPage("/setup?section=members", false, true, "demo");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await user.click(await screen.findByRole("tab", { name: "Review and authentication" }));
    const issue = await screen.findByRole("button", { name: "Issue token" });
    const form = issue.closest("form");
    await user.click(issue);
    const failure = await screen.findByText(/Issuance refused/);
    expect(failure.closest('[role="alert"]')).toBe(form?.nextElementSibling);
    expect(http.calls("POST", tokenPath)).toHaveLength(1);

    await user.click(issue);
    const result = (await screen.findByText("example-token")).closest('[role="status"]');
    expect(result).toBe(form?.nextElementSibling);
    expect(screen.queryByText(/Issuance refused/)).not.toBeInTheDocument();
  });

  it("says that the code host cannot be read, not that a saved member is to be saved", async () => {
    const user = userEvent.setup();
    let answer!: (reply: ReturnType<typeof apiError>) => void;
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": () => new Promise((resolve) => (answer = resolve)),
    });
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members", false, true, "demo");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await user.click(await screen.findByRole("tab", { name: "Review and authentication" }));
    expect(screen.queryByText(/Save the member first/)).not.toBeInTheDocument();
    await waitFor(() => expect(answer).toBeDefined());
    answer(apiError(403, "forbidden", "Not readable."));
    const panel = screen.getByRole("tabpanel", { name: "Review and authentication" });
    expect(await within(panel).findByText(/Not readable/)).toBeInTheDocument();
    expect(screen.queryByText(/Save the member first/)).not.toBeInTheDocument();
  });

  it.each([
    ["the team is empty", { members: [] }],
    ["the team cannot be read", null],
  ])("lets the owner revoke what members left on the code host when %s", async (_, team) => {
    const user = userEvent.setup();
    const items = (found: unknown[]) => json(200, { items: found, next_cursor: null });
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": items([
        ME,
        { ...ME, name: "bob", display_name: "Bob", kind: "agent" },
      ]),
      "GET /api/v1/members/bob/tokens": items([
        { id: "tok1", label: "left", created_at: "2026-11-01T00:00:00Z", last_used_at: null },
      ]),
      "DELETE /api/v1/members/bob/tokens/tok1": json(204, null),
    });
    if (team) {
      const read = defaultTeam();
      routes[paths.team] = json(200, { ...read, ...team });
    } else {
      routes[paths.team] = refusal(new Error("unreadable"));
    }
    renderSetupPage("/setup?section=members", false, true, "demo");

    const others = await screen.findByRole("list", { name: "Members outside this workspace" });
    const [owner, bob] = within(others).getAllByRole("listitem");
    expect(owner).toHaveTextContent("Owner");
    const toggle = within(bob).getByRole("button", { name: "Edit Bob", expanded: false });
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    await user.click(await within(bob).findByRole("button", { name: "Revoke" }));
    const dialog = await screen.findByRole("dialog", { name: "Revoke" });
    await user.click(within(dialog).getByRole("button", { name: "Revoke" }));
    await waitFor(() =>
      expect(http.calls("DELETE", "/api/v1/members/bob/tokens/tok1")).toHaveLength(1),
    );
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(bob).queryByRole("button", { name: "Save account" })).not.toBeInTheDocument();
  });

  it("does not take the team for members outside the workspace before it is read", async () => {
    Object.assign(routes, {
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/members": json(200, { items: [ME], next_cursor: null }),
    });
    routes[paths.team] = () =>
      Promise.resolve(new Promise(() => {})).then((body) => json(200, body));
    renderSetupPage("/setup?section=members", false, true, "demo");
    await waitFor(() => expect(http.calls("GET", "/api/v1/members")).toHaveLength(1));
    await openNewMember();
    await userEvent.setup().click(screen.getByRole("button", { name: "Cancel" }));
    expect(
      screen.queryByRole("list", { name: "Members outside this workspace" }),
    ).not.toBeInTheDocument();
  });

  it("offers nothing of the code host to a viewer other than its owner", async () => {
    Object.assign(routes, {
      "GET /api/v1/session": json(200, { ...SESSION, me: { ...ME, name: "a", kind: "agent" } }),
    });
    renderSetupPage("/setup?section=members", false, true, "demo");
    await screen.findByRole("list", { name: t("setup.members.title") });
    await waitFor(() => expect(http.calls("GET", "/api/v1/session")).toHaveLength(1));
    await userEvent.setup().click(screen.getByRole("button", { name: /^Edit / }));
    expect(
      screen.queryByRole("tab", { name: "Review and authentication" }),
    ).not.toBeInTheDocument();
    expect(http.calls("GET", "/api/v1/members")).toHaveLength(0);
  });

  it("sends each provider's account and the neutral chat channels of a new agent", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
    await fill(user, screen.getByLabelText(t("setup.members.gitEmail")), " bot@example.com ");
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    await user.click(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    );
    const verify = screen.getByRole("button", { name: t("setup.members.slackTokenVerify.button") });
    const appToken = screen.getByLabelText(t("setup.members.slackAppToken"));
    const channel = screen.getByLabelText(t("setup.members.chatChannelAdd"));
    expect(
      appToken.compareDocumentPosition(verify) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(verify.compareDocumentPosition(channel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await fill(user, screen.getByLabelText(t("setup.members.chatChannelAdd")), "#general");
    await user.click(screen.getByRole("button", { name: t("setup.members.chatChannelAddButton") }));
    await fill(user, screen.getByLabelText(t("setup.members.slackBotToken")), "xoxb-0123456789");
    await fill(user, screen.getByLabelText(t("setup.members.slackAppToken")), "xapp-0123456789");
    await user.click(screen.getByRole("button", { name: t("setup.members.addButton") }));

    await waitFor(() => expect(requests(paths.addMember)).toHaveLength(1));
    expect(lastMemberAddRequest()).toMatchObject({
      git_email: "bot@example.com",
      chat_channels: ["#general"],
      chat_channel_participation: { general: "strict" },
      accounts: {
        slack: { bot_token: "xoxb-0123456789", app_token: "xapp-0123456789" },
      },
    });
  });

  it("offers the account tabs of the providers the project uses only", async () => {
    routes[paths.project] = json(
      200,
      projectConfig({ services: { chat_service: { name: "slack" } } }),
    );
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    expect(await screen.findByRole("tab", { name: "Slack" })).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "GitHub" })).not.toBeInTheDocument();
  });

  it("offers no account tab for Branvil", async () => {
    routes[paths.providers] = json(200, PROVIDERS);
    routes[paths.project] = json(
      200,
      projectConfig({ services: { ticket_service: { name: "branvil" } } }),
    );
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    expect(
      await screen.findByRole("tab", { name: t("setup.members.tabs.basic") }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Branvil" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "GitHub" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Slack" })).not.toBeInTheDocument();
  });

  it("offers the account tabs of the integrations once they are saved", async () => {
    const user = userEvent.setup();
    const saved = projectConfig({ services: {} });
    routes[paths.project] = json(200, saved);
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=integrations");
    await chooseSlack(user);

    // Chosen but not saved: a member's save would not reach Slack yet.
    await user.click(screen.getByRole("link", { name: t("setup.nav.members") }));
    await openNewMember(user);
    expect(
      await screen.findByRole("tab", { name: t("setup.members.tabs.basic") }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Slack" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    // Stand in for the project file the save changes.
    routes[paths.saveProject] = async (req) => {
      const request = req.body as ProjectConfigUpdateRequest;

      routes[paths.project] = json(200, { ...saved, services: request.services });
      return json(200, configWriteResponse());
    };
    await user.click(screen.getByRole("link", { name: t("setup.nav.integrations") }));
    await saveSection(user);
    await waitFor(() => expect(requests(paths.saveProject)).toHaveLength(1));
    await user.click(screen.getByRole("link", { name: t("setup.nav.members") }));
    await openNewMember(user);
    expect(await screen.findByRole("tab", { name: "Slack" })).toBeInTheDocument();
  });

  it("keeps the chat channels in a tab of their own for a chat without an account", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(
      200,
      projectConfig({ services: { chat_service: { name: "local" } } }),
    );
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await user.click(await screen.findByRole("tab", { name: t("setup.integrations.chat") }));

    expect(
      await screen.findByRole("textbox", { name: t("setup.members.chatChannelAdd") }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Slack" })).not.toBeInTheDocument();
  });

  it("blocks saving while a chat channel is one the chat does not accept", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
        chat_channels: ["general"],
        chat_channel_participation: { general: "strict" },
      }),
    );
    renderSetupPage("/setup?section=members&tab=slack");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    const channel = await screen.findByDisplayValue("general");
    const save = screen.getByRole("button", { name: t("setup.members.saveButton") });
    await waitFor(() => expect(save).toBeEnabled());

    await user.clear(channel);
    await fill(user, channel, "Not A Channel");

    expect(await screen.findByText(t("setup.validation.chatChannelsInvalid"))).toBeInTheDocument();
    expect(save).toBeDisabled();
    expect(tabErrorMark(screen.getByRole("tab", { name: "Slack" }))).not.toBeNull();
    await user.click(screen.getByRole("tab", { name: "Basic" }));
    expect(save).toHaveAccessibleDescription(
      expect.stringContaining(t("setup.validation.chatChannelsInvalid")),
    );
  });

  it("marks the account tab and blocks saving while the account is incomplete", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();
    await fillRequiredMemberBasics(user, { personId: "bot", personName: "Bot" });
    const add = screen.getByRole("button", { name: t("setup.members.addButton") });
    await waitFor(() => expect(add).toBeEnabled());
    const tab = await screen.findByRole("tab", { name: "Slack" });
    expect(tabErrorMark(tab)).toBeNull();
    await user.click(tab);
    await user.click(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    );
    await fill(user, screen.getByLabelText(t("setup.members.slackBotToken")), "invalid-token");
    expect(await screen.findByText(t("setup.validation.slackBotTokenInvalid"))).toBeInTheDocument();
    expect(add).toBeDisabled();
    const mark = tabErrorMark(tab);
    expect(mark).not.toBeNull();
    await user.hover(mark!);
    expect(await screen.findByText(t("setup.members.tabHasError"))).toBeInTheDocument();
  });

  it("imports an avatar from a configured provider and uploads a replacement", async () => {
    const user = userEvent.setup();
    routes[paths.project] = json(
      200,
      projectConfig({ services: { chat_service: { name: "slack" } } }),
    );
    routes[paths.member] = json(200, memberConfigDetail());
    renderSetupPage("/setup?section=members");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    const slack = await screen.findByRole("button", {
      name: t("setup.members.avatar.importFrom", { provider: "Slack" }),
    });
    expect(
      screen.queryByRole("button", {
        name: t("setup.members.avatar.importFrom", { provider: "GitHub" }),
      }),
    ).not.toBeInTheDocument();

    await user.click(slack);

    await waitFor(() =>
      expect(requests(paths.avatar).map(({ path }) => path)).toContain(
        apiRoot + "/config/members/alice/avatar/slack",
      ),
    );
    await waitFor(() =>
      expect(
        within(screen.getByRole("list", { name: t("setup.members.title") }))
          .getByRole("listitem")
          .querySelector('img[src$="?t=2"]'),
      ).toBeInTheDocument(),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    const avatarPath = apiRoot + "/config/members/alice/avatar";
    routes["POST " + avatarPath] = json(200, { avatar_timestamp: 3 });
    const image = new File(["small picture"], "avatar.png", { type: "image/png" });
    await user.upload(document.querySelector<HTMLInputElement>('input[type="file"]')!, image);
    await waitFor(() => expect(http.calls("POST", avatarPath)).toHaveLength(1));
    await waitFor(() =>
      expect(
        within(screen.getByRole("list", { name: t("setup.members.title") }))
          .getByRole("listitem")
          .querySelector('img[src$="?t=3"]'),
      ).toBeInTheDocument(),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    const uploads = http.calls("POST", avatarPath);
    expect(uploads).toHaveLength(1);
    expect((uploads[0].body as FormData).get("file")).toEqual(image);
  });

  it("offers no avatar import until the member is saved", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    expect(
      await screen.findByRole("button", {
        name: t("setup.members.avatar.importFrom", { provider: "Slack" }),
      }),
    ).toBeDisabled();
  });

  it("defaults a new member to registering a Slack app and can switch to an existing one", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members&tab=slack");
    await openNewMember();

    expect(
      await screen.findByRole("button", {
        name: t("setup.members.slackAppRegistration.register"),
      }),
    ).toBeInTheDocument();
    // The token fields stay available in both modes.
    expect(screen.getByLabelText(t("setup.members.slackBotToken"))).toBeInTheDocument();

    await user.click(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    );

    expect(
      screen.queryByRole("button", { name: t("setup.members.slackAppRegistration.register") }),
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText(t("setup.members.slackBotToken"))).toBeInTheDocument();
  });

  it("defaults a member that already has Slack tokens to the existing-app mode", async () => {
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
      }),
    );
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members&tab=slack");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });

    expect(
      screen.getByRole("radio", { name: t("setup.members.slackAppsSetupMode.existing") }),
    ).toBeChecked();
    expect(
      screen.queryByRole("button", { name: t("setup.members.slackAppRegistration.register") }),
    ).not.toBeInTheDocument();
  });

  it("keeps the Slack registration name when moving between tabs", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();
    await fillRequiredMemberBasics(user);
    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    const label = t("setup.members.slackAppRegistration.appName");
    await user.clear(await screen.findByLabelText(label));
    await fill(user, await screen.findByLabelText(label), "edited-app");
    await user.click(screen.getByRole("tab", { name: t("setup.members.tabs.basic") }));
    await user.click(screen.getByRole("tab", { name: "Slack" }));
    expect(screen.getByLabelText(label)).toHaveValue("edited-app");
  });

  it("resets the Slack app registration panel when switching members", async () => {
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [
        { person_id: "alice", name: "Alice", person_type: "agent", is_active: true },
        { person_id: "bob", name: "Bob", person_type: "agent", is_active: true },
      ],
    });
    routes[paths.member] = async (req) => {
      const personId = req.path.split("/").at(-1)!;
      return json(200, memberConfigDetail({ person_id: personId, person_name: personId }));
    };
    const user = userEvent.setup();
    renderSetupPage("/setup?section=members&tab=slack");

    const [aliceEdit, bobEdit] = await screen.findAllByRole("button", {
      name: /^Edit /,
    });
    await user.click(aliceEdit);
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });

    const appNameField = () =>
      screen.getByRole("textbox", { name: t("setup.members.slackAppRegistration.appName") });
    expect(appNameField()).toHaveValue("alice");

    // Hand-editing the name must not make the next member inherit it.
    await user.clear(appNameField());
    await fill(user, appNameField(), "custom-app");

    await user.click(bobEdit);
    const dialog = () => screen.findByRole("dialog", { name: "Discard changes" });
    await user.click(within(await dialog()).getByRole("button", { name: "Cancel" }));
    expect(appNameField()).toHaveValue("custom-app");

    await user.click(bobEdit);
    await user.click(within(await dialog()).getByRole("button", { name: "Discard changes" }));
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });
    expect(appNameField()).toHaveValue("bob");
  });

  it("verifies the entered Slack tokens and reports the resolved bot", async () => {
    routes[paths.verifySlack] = json(200, {
      bot_ok: true,
      bot_user_id: "U0BOT",
      bot_display_name: "alice-bot",
      workspace: "GuildBotics HQ",
      bot_error: "",
      bot_source: "input",
      scopes_ok: true,
      scope_error: "",
      scope_needed: "",
      app_token_ok: true,
      app_token_error: "",
      app_token_source: "input",
      channels: [],
    });
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members&tab=slack");
    await openNewMember();

    await fill(user, await screen.findByLabelText(t("setup.members.slackBotToken")), "xoxb-1");
    await fill(user, screen.getByLabelText(t("setup.members.slackAppToken")), "xapp-1");
    await user.click(
      screen.getByRole("button", { name: t("setup.members.slackTokenVerify.button") }),
    );

    await waitFor(() =>
      expect(writes(paths.verifySlack)).toContainEqual({
        bot_token: "xoxb-1",
        app_token: "xapp-1",
        // A member being added has no saved tokens to fall back to.
        person_id: "",
        channels: [],
      }),
    );
    const botLabel = t("setup.members.slackTokenVerify.labels.bot");
    const botDetail = t("setup.members.slackTokenVerify.ok.bot", {
      displayName: "alice-bot",
      userId: "U0BOT",
      workspace: "GuildBotics HQ",
    });
    expect(await screen.findByText(`${botLabel}: ${botDetail}`)).toBeInTheDocument();
  });

  it("edits Slack channel participation policies", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
        chat_channels: ["general", "random"],
        chat_channel_participation: { general: "strict", random: "social" },
      }),
    );
    renderSetupPage("/setup?section=members&tab=slack");

    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    await screen.findByRole("tab", { name: t("setup.members.tabs.basic") });
    await screen.findByDisplayValue("general");
    await screen.findByDisplayValue("random");

    // Mantine 9 labels the Select listbox as well as its input, so query by
    // the combobox role to get the inputs alone.
    const policyInputs = screen.getAllByRole("combobox", {
      name: t("setup.members.chatParticipationPolicy"),
    });
    expect(policyInputs[0]).toHaveValue("Join when needed");
    expect(policyInputs[1]).toHaveValue("Join actively");

    await user.click(policyInputs[1]);
    expect(
      (await screen.findAllByText(t("setup.members.chatParticipationDescriptions.social"))).length,
    ).toBeGreaterThan(0);
    await user.keyboard("{ArrowDown}{ArrowDown}{Enter}");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));

    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.chat_channels).toEqual(["general", "random"]);
    expect(body.chat_channel_participation).toEqual({
      general: "strict",
      random: "muted",
    });
  });

  it("keeps participation choices on their own rows while both names are empty", async () => {
    const user = userEvent.setup();
    routes[paths.member] = json(
      200,
      memberConfigDetail({
        accounts: { slack: { user_id: "", has_bot_token: true, has_app_token: true } },
        chat_channels: ["general", "random"],
        chat_channel_participation: { general: "strict", random: "muted" },
      }),
    );
    renderSetupPage("/setup?section=members&tab=slack");
    await user.click(await screen.findByRole("button", { name: /^Edit / }));
    const first = await screen.findByDisplayValue("general");
    const second = screen.getByDisplayValue("random");
    await user.clear(first);
    await user.clear(second);
    await user.type(second, "ops");
    await user.type(first, "general");
    await user.click(screen.getByRole("button", { name: t("setup.members.saveButton") }));
    await waitFor(() => expect(requests(paths.saveMember)).toHaveLength(1));
    const body = writes<MemberConfigUpdateRequest>(paths.saveMember)[0];
    expect(body.chat_channel_participation).toEqual({ general: "strict", ops: "muted" });
  });

  it("locks human members inactive and uses Slack User ID settings", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await screen.findByLabelText("Member ID");
    await selectBasicMemberType(user, "Human");

    expect(
      screen.queryByRole("tab", { name: t("setup.members.tabs.intelligence") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("tab", { name: t("setup.members.tabs.patrol") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("tab", { name: t("setup.members.tabs.diagnostics") }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("setup.members.diagnostics.run") }),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.speakingStyle"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterTraits"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterInterests"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterArchetype"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterJoinWhen"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.characterAvoidWhen"))).not.toBeInTheDocument();
    expect(
      screen.queryByLabelText(t("setup.members.characterContributionStyle")),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.relationships"))).not.toBeInTheDocument();

    const activeSwitch = screen.getByRole("switch", {
      name: new RegExp(t("setup.members.activeSwitch")),
    });
    expect(activeSwitch).toBeDisabled();
    await waitFor(() => expect(activeSwitch).not.toBeChecked());
    expect(screen.getByText(t("setup.members.activeHumanHint"))).toBeInTheDocument();

    await user.click(await screen.findByRole("tab", { name: "Slack" }));
    expect(await screen.findByLabelText(t("setup.members.slackUserId"))).toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.chatChannelAdd"))).not.toBeInTheDocument();
    expect(
      screen.queryByLabelText(t("setup.members.chatParticipationPolicy")),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.slackBotToken"))).not.toBeInTheDocument();
    expect(screen.queryByLabelText(t("setup.members.slackAppToken"))).not.toBeInTheDocument();
  });

  it("validates Slack channels and tokens", async () => {
    const user = userEvent.setup();
    routes[paths.team] = json(200, {
      project: { language_code: "en" },
      default_person_id: "",
      members: [],
    });
    renderSetupPage("/setup?section=members");
    await openNewMember();

    await screen.findByLabelText("Member ID");
    await user.click(await screen.findByRole("tab", { name: "Slack" }));

    const channelInput = await screen.findByLabelText(t("setup.members.chatChannelAdd"));
    await user.type(channelInput, "Dev");
    await user.click(screen.getByRole("button", { name: t("setup.members.chatChannelAddButton") }));
    expect(await screen.findByText(t("setup.validation.chatChannelsInvalid"))).toBeInTheDocument();
    expect(screen.queryAllByLabelText(t("setup.members.chatParticipationPolicy"))).toHaveLength(0);

    await user.clear(channelInput);
    await user.type(channelInput, "開発");
    fireEvent.keyDown(channelInput, { key: "Enter", isComposing: true });
    expect(screen.queryAllByLabelText(t("setup.members.chatParticipationPolicy"))).toHaveLength(0);
    fireEvent.keyDown(channelInput, { key: "Enter", isComposing: false });
    await screen.findByDisplayValue("開発");

    await fill(user, screen.getByLabelText(t("setup.members.slackBotToken")), "not-a-token");
    expect(await screen.findByText(t("setup.validation.slackBotTokenInvalid"))).toBeInTheDocument();
  });
});
