import { unavailable } from "./retry";
import { en } from "../i18n/en";
import type { Member } from "../api/types";
import { ja } from "../i18n/ja";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { fakeApi, json, ME, renderApp, SESSION } from "../test/fakeApi";
import { fill } from "../../test/fill";
import { choose } from "../test/mantine";

const page = (items: unknown[]) => json(200, { items, next_cursor: null });

/** What every page reads: the session, the workspaces, the warnings. */
const SHELL = {
  "GET /api/v1/session": json(200, SESSION),
  "GET /api/v1/workspaces": page([{ name: "acme", lanes: [] }]),
  "GET /api/v1/admin/diagnostics": json(200, {}),
};

/** The members settings, of a team whose one member is the owner's human. */
const MEMBERS_PATH = "/workspaces/acme/setup?section=members";
const MEMBERS = {
  ...SHELL,
  "GET /-/guildbotics/api/config/status": json(200, {
    branvil_available: true,
    project_file_exists: true,
    workspace_name: "acme",
  }),
  "GET /-/guildbotics/api/team": json(200, {
    project: { name: "Demo", language_code: "en", language_name: "English" },
    default_person_id: "",
    members: [{ person_id: "otota", name: "Otota", person_type: "human", is_active: false }],
  }),
};

const REPO = {
  path: "acme/demo",
  default_branch: "main",
  clone_url: "http://127.0.0.1:7878/git/acme/demo.git",
  url: "",
  protected_branches: ["main"],
  required_approvals: 1,
  auto_land: false,
  hold_while_failing: false,
  review_rounds: 3,
  ci_network: false,
  responder: { member: "aiko", chosen: false, automatic: "aiko" },
  labels: ["bug"],
  upstream: null,
  revision: 4,
};

/** Adds `values` to the pill input labelled `label`, one Enter each. */
async function addPills(
  user: ReturnType<typeof userEvent.setup>,
  label: string | RegExp,
  values: string[],
) {
  const input = screen.getByLabelText(label, { selector: "input:not([type=hidden])" });
  for (const v of values) await user.type(input, `${v}{Enter}`);
}

describe("settings", () => {
  it.each([false, true])(
    "selects only agents and preserves the automatic candidate after saving (chosen=%s)",
    async (chosen) => {
      let current = {
        ...REPO,
        responder: { member: chosen ? "ken" : "aiko", chosen, automatic: "aiko" },
      };
      const fake = fakeApi({
        ...SHELL,
        "GET /api/v1/repos": () => page([current]),
        "GET /api/v1/members": page([
          ME,
          { name: "aiko", kind: "agent", accounts: [], reviewers: [] },
          { name: "ken", display_name: "Ken", kind: "agent", accounts: [], reviewers: [] },
          { name: "runner", display_name: "runner", kind: "runner", accounts: [], reviewers: [] },
        ]),
        "PATCH /api/v1/repos/acme/demo": (req) => {
          const body = req.body as { responder: string | null; revision: number };
          current = {
            ...current,
            responder: {
              member: body.responder ?? "aiko",
              chosen: body.responder !== null,
              automatic: "aiko",
            },
            revision: body.revision + 1,
          };
          return json(200, current);
        },
      });
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/settings");
      const selector = await screen.findByRole(
        "combobox",
        { name: "Default responder" },
        { timeout: 5000 },
      );
      await waitFor(() => expect(selector).toHaveValue(chosen ? "Ken" : "Automatic"));
      await user.click(screen.getByRole("combobox", { name: "Default responder" }));
      expect(screen.getAllByRole("option")).toHaveLength(3);
      expect(
        screen.getByRole("option", { name: "Ken" }).querySelector(".person-avatar"),
      ).toBeVisible();
      const next = chosen ? "aiko" : "Ken";
      await user.click(screen.getByRole("option", { name: next }));
      await user.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() => expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1));
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
        revision: 4,
        responder: chosen ? "aiko" : "ken",
      });
      await waitFor(() =>
        expect(screen.getByRole("combobox", { name: "Default responder" })).toHaveValue(next),
      );
      await choose(user, "Default responder", "Automatic");
      await user.click(screen.getAllByRole("button", { name: "Save" })[0]!);
      await waitFor(() => expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(2));
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[1]?.body).toMatchObject({
        revision: 5,
        responder: null,
      });
    },
  );
  it.each(["/settings/repositories", "/settings/repositories/display"])(
    "shows the workspace settings at %s",
    async (path) => {
      fakeApi({
        ...SHELL,
        "GET /api/v1/repos": page([REPO, { ...REPO, path: "beta/x" }]),
      });
      renderApp(path);
      const sections = await screen.findByRole("navigation", { name: "Settings sections" });
      expect(await within(sections).findByRole("link", { name: "Repositories" })).toHaveAttribute(
        "aria-current",
        "page",
      );
      expect(within(sections).getByRole("link", { name: "Members" })).toHaveAttribute(
        "href",
        "/workspaces/acme/setup?section=members",
      );
      expect(within(sections).queryByRole("link", { name: "Display" })).not.toBeInTheDocument();
      // Only this workspace's repositories.
      const list = await screen.findByRole("list", { name: "Repositories" });
      expect(
        within(list)
          .getAllByRole("listitem")
          .map((li) => within(li).getByText(/\//).textContent),
      ).toEqual(["acme/demo"]);
    },
  );

  it("lists the code host's members outside the team apart, without runners", async () => {
    const aiko = { name: "aiko", display_name: "Aiko", kind: "agent", accounts: [], reviewers: [] };
    const ken = { ...aiko, name: "ken", display_name: "Ken" };
    const ci = { name: "ci", display_name: "CI", kind: "runner", accounts: [], reviewers: [] };
    fakeApi({ ...MEMBERS, "GET /api/v1/members": page([ME, aiko, ken, ci]) });
    renderApp(MEMBERS_PATH);

    const rows = (list: HTMLElement) =>
      within(list)
        .getAllByRole("listitem")
        .map((li) => li.textContent);
    const others = await screen.findByRole("list", { name: "Members outside this workspace" });
    expect(rows(others)).toEqual([expect.stringContaining("Aiko"), expect.stringContaining("Ken")]);
    // The owner is the team's human.
    expect(rows(screen.getByRole("list", { name: "Members" }))).toEqual([
      expect.stringContaining("Otota"),
    ]);
  });

  it("creates a workspace from the sidebar's switcher and shows its task flow", async () => {
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([]),
      "POST /-/guildbotics/api/workspace/storage": json(200, { workspace_name: "beta" }),
      "GET /api/v1/workspaces/beta": json(200, { name: "beta", lanes: ["new"] }),
      "GET /api/v1/workspaces/beta/board/cards": page([]),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await choose(user, "Workspace", "+ New workspace…");
    const dialog = await screen.findByRole("dialog", { name: "New workspace" });
    await fill(user, within(dialog).getByRole("textbox", { name: "Name" }), "beta");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(fake.calls("POST", "/-/guildbotics/api/workspace/storage")).toHaveLength(1),
    );
    expect(fake.calls("POST", "/-/guildbotics/api/workspace/storage")[0]?.body).toEqual({
      name: "beta",
      action: "create",
    });
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/beta/task-flow"));
  });

  it("creates a repository in the shown workspace with the labels its tickets may carry", async () => {
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([]),
      "POST /api/v1/repos": json(201, {}),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Create repository" }));
    const form = await screen.findByRole("form", { name: "Create repository" });
    await fill(user, within(form).getByRole("textbox", { name: "Name" }), "demo");
    await addPills(user, "Ticket labels", ["bug", "ui"]);
    await user.click(within(form).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(fake.calls("POST", "/api/v1/repos")).toHaveLength(1));
    expect(fake.calls("POST", "/api/v1/repos")[0]?.body).toEqual({
      path: "acme/demo",
      default_branch: "main",
      labels: ["bug", "ui"],
    });
  });

  it("shows the server's reason when a repository setting is refused", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([REPO]),
      "PATCH /api/v1/repos/acme/demo": json(400, {
        error: { code: "invalid", message: "'x y' is not a valid label." },
      }),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    await user.click(screen.getByRole("tab", { name: "Labels" }));
    await addPills(user, "Ticket labels", ["x y"]);
    await user.click(screen.getAllByRole("button", { name: "Save" })[0] as HTMLElement);
    expect((await screen.findAllByText("'x y' is not a valid label.")).length).toBeGreaterThan(0);
  });

  it("archives a repository once confirmed, keeps it listed as archived, and unarchives it", async () => {
    let current = { ...REPO, archived: false, ci_network: true };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": () => page([current]),
      "PATCH /api/v1/repos/acme/demo": (rec) => {
        const { archived } = rec.body as { archived: boolean };
        current = { ...current, archived, revision: current.revision + 1 };
        return json(200, current);
      },
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    await user.click(screen.getByRole("button", { name: "Archive" }));
    expect(await screen.findByRole("dialog", { name: "Archive" })).toHaveTextContent(
      "Archive acme/demo?",
    );
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Cancel" }),
    );
    // Declined, nothing is sent.
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Archive" }));
    await user.click(
      within(await screen.findByRole("dialog")).getByRole("button", { name: "Archive" }),
    );
    // The row stays, marked; its editor offers only to unarchive.
    const row = (await screen.findByText("Archived")).closest('[role="listitem"]') as HTMLElement;
    expect(within(row).getByText("acme/demo")).toBeInTheDocument();
    expect(within(row).queryByText("Network allowed")).not.toBeInTheDocument();
    expect(within(row).queryByRole("tab")).not.toBeInTheDocument();
    expect(within(row).getByText(en["settings.archivedHelp"])).toBeInTheDocument();
    await user.click(within(row).getByRole("button", { name: "Unarchive" }));
    await waitFor(() => expect(within(row).queryByText("Archived")).not.toBeInTheDocument());
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo").map((c) => c.body)).toEqual([
      { revision: 4, archived: true },
      { revision: 5, archived: false },
    ]);
    expect(within(row).getByRole("tab", { name: "Basics" })).toBeInTheDocument();
    // The editor starts from the unarchived revision, not the one it was opened at.
    expect(within(row).queryByText(en["settings.changedElsewhere"])).not.toBeInTheDocument();
  });

  it("saves a repository's branches, CI and approvals, and labels with the revision the form was filled from", async () => {
    const saved = { ...REPO, ci_network: true, revision: 5 };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": [page([REPO]), page([saved])],
      "PATCH /api/v1/repos/acme/demo": json(200, saved),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    expect(screen.getByText("http://127.0.0.1:7878/git/acme/demo.git")).toBeInTheDocument();
    // Approvals live on the CI tab, with the network for jobs.
    const basics = screen.getByRole("tabpanel", { name: "Basics" });
    expect(
      within(basics).getByLabelText("Protected branches", { selector: "input:not([type=hidden])" }),
    ).toBeInTheDocument();
    expect(
      within(basics).queryByLabelText("Required checks", { selector: "input:not([type=hidden])" }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "CI" }));
    // Required and post-merge only jobs live in .guildbotics-ci.toml.
    for (const name of ["Required checks", "Post-merge only jobs"]) {
      expect(
        screen.queryByLabelText(name, { selector: "input:not([type=hidden])" }),
      ).not.toBeInTheDocument();
    }
    const network = screen.getByRole("switch", { name: /^Network for jobs/ });
    expect(network).not.toBeChecked();
    expect(
      screen.getByText(/public destinations only, never the Hub or private networks/),
    ).toBeInTheDocument();
    await user.click(network);
    await user.click(screen.getByRole("button", { name: "Edit acme/demo" }));
    const discard = await screen.findByRole("dialog", { name: "Discard changes" });
    await user.click(within(discard).getByRole("button", { name: "Cancel" }));
    expect(network).toBeChecked();
    const approvals = screen.getByRole("textbox", { name: "Required approvals" });
    expect(approvals).toHaveValue("1");
    expect(
      screen.getByText(
        /must have approved the current head before a merge \(a later comment keeps an approval\); 0 needs none/,
      ),
    ).toBeInTheDocument();
    await user.clear(approvals);
    await user.type(approvals, "2");
    await user.click(screen.getByRole("tab", { name: "Labels" }));
    await addPills(user, "Ticket labels", ["ui"]);
    await user.click(screen.getAllByRole("button", { name: "Save" })[0] as HTMLElement);
    await waitFor(() => expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1));
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toEqual({
      revision: 4,
      required_approvals: 2,
      auto_land: false,
      hold_while_failing: false,
      review_rounds: 3,
      ci_network: true,
      responder: null,
      labels: ["bug", "ui"],
    });
    await screen.findByText("Saved.");
    const toggle = screen.getByRole("button", { name: "Edit acme/demo" });
    await user.click(toggle);
    expect(screen.queryByText("Network allowed")).not.toBeInTheDocument();
    await user.click(toggle);
    await user.click(screen.getByRole("tab", { name: "CI" }));
    expect(screen.getByRole("switch", { name: /^Network for jobs/ })).toBeChecked();
  });

  it.each([
    {
      lang: "en",
      upstream: false,
      help: "During a verification failure, only repair PRs can merge into the affected default or collection branch.",
    },
    {
      lang: "ja",
      upstream: false,
      help: "確認が失敗している間は、その既定ブランチまたは集約ブランチへの手動・自動マージを修復 PR に限ります。",
    },
    {
      lang: "en",
      upstream: true,
      help: "PRs without a repair ticket stay unpublished to GitHub until main verification passes. Merges on GitHub of PRs already published to GitHub cannot be stopped from here. Those PRs are shown as held. Local merges into failing collection branches are also held except for their repair PRs.",
    },
    {
      lang: "ja",
      upstream: true,
      help: "修復チケットにつながっていない PR は、main の確認が通るまで GitHub に出しません。すでに GitHub に出ている PR の GitHub でのマージは、ここからは止められません。その PR は保留中と表示します。確認が失敗している集約ブランチへのマージも、その修復 PR に限ります。",
    },
  ] as const)(
    "explains hold behavior ($lang, upstream=$upstream)",
    async ({ lang, upstream, help }) => {
      const words = lang === "ja" ? ja : en;
      const repo = {
        ...REPO,
        upstream: upstream
          ? {
              provider: "github",
              host: "GitHub",
              repository: "octo/demo",
              url: "",
              reader: { member: "aiko", chosen: false },
              following: {},
            }
          : null,
      };
      const fake = fakeApi({
        ...SHELL,
        "GET /api/v1/repos": page([repo]),
        "GET /api/v1/members": page([]),
        "PATCH /api/v1/repos/acme/demo": json(200, {
          ...repo,
          hold_while_failing: true,
          revision: 5,
        }),
      });
      const user = userEvent.setup();
      renderApp("/settings/repositories", lang);
      await user.click(
        await screen.findByRole("button", {
          name: lang === "ja" ? "acme/demo を編集" : "Edit acme/demo",
        }),
      );
      await user.click(screen.getByRole("tab", { name: "CI" }));
      const ci = screen.getByRole("tabpanel", { name: "CI" });
      expect(within(ci).getByText(help)).toBeInTheDocument();
      const hold = within(ci).getByRole("switch", {
        name: (name) => name.startsWith(words["settings.holdWhileFailing"]),
      });
      expect(hold).not.toBeChecked();
      await user.click(hold);
      await user.click(screen.getByRole("button", { name: words["common.save"] }));
      await waitFor(() =>
        expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
          revision: 4,
          hold_while_failing: true,
        }),
      );
    },
  );

  it.each([
    { upstream: null, says: /it is merged automatically/ },
    {
      upstream: {
        provider: "github",
        host: "GitHub",
        repository: "octo/demo",
        url: "",
        reader: { member: "aiko", chosen: false },
        following: {},
      },
      says: /it is published to GitHub automatically in its author's name/,
    },
  ])(
    "turns automatic landing on from the CI tab and says what it does ($says)",
    async ({ upstream, says }) => {
      const repo = { ...REPO, upstream };
      const fake = fakeApi({
        ...SHELL,
        "GET /api/v1/repos": page([repo]),
        "GET /api/v1/members": page([]),
        "PATCH /api/v1/repos/acme/demo": json(200, { ...repo, auto_land: true, revision: 5 }),
      });
      const user = userEvent.setup();
      renderApp("/settings/repositories");
      await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
      await user.click(screen.getByRole("tab", { name: "CI" }));
      const ci = screen.getByRole("tabpanel", { name: "CI" });
      const auto = within(ci).getByRole("switch", { name: /^Land automatically/ });
      expect(auto).not.toBeChecked();
      expect(within(ci).getByText(says)).toBeInTheDocument();
      expect(within(ci).getByText(/keep it a draft to hold it/i)).toBeInTheDocument();
      await user.click(auto);
      await user.click(
        within(ci).getByRole("switch", {
          name: /^Hold regular PRs while base verification is failing/,
        }),
      );
      await user.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() => expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1));
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
        revision: 4,
        auto_land: true,
        hold_while_failing: true,
      });
    },
  );

  it("saves release times and zone together and reopens the saved plan", async () => {
    const release_plan = { schedule: ["09:00", "*:30"], time_zone: "Asia/Tokyo" };
    let current = REPO;
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": () => page([current]),
      "GET /api/v1/members": page([]),
      "PATCH /api/v1/repos/acme/demo": () => {
        current = { ...REPO, revision: 5, ...{ release_plan } };
        return json(200, current);
      },
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    await user.click(screen.getByRole("tab", { name: "CI" }));
    await user.click(screen.getByRole("switch", { name: "Automatic releases" }));
    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toBeDisabled();
    const times = screen.getByLabelText("Release times");
    expect(times).toBeValid();
    for (const invalid of ["9:00", "09:00,", Array(25).fill("*:30").join(",")]) {
      await fill(user, times, invalid);
      expect(times).toBeInvalid();
      expect(save).toBeDisabled();
      await user.clear(times);
      expect(times).toBeValid();
      expect(save).toBeDisabled();
    }
    await fill(user, times, "09:00, *:30");
    expect(times).toBeValid();
    const zone = screen.getByLabelText("Release time zone");
    await user.clear(zone);
    await fill(user, zone, "Asia/Tokyo");
    await user.click(save);
    await waitFor(() =>
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
        revision: 4,
        release_plan,
      }),
    );
    await screen.findByText("Saved.");
    const toggle = screen.getByRole("button", { name: "Edit acme/demo" });
    await user.click(toggle);
    await user.click(toggle);
    await user.click(screen.getByRole("tab", { name: "CI" }));
    expect(screen.getByLabelText("Release times")).toHaveValue("09:00, *:30");
    expect(screen.getByLabelText("Release time zone")).toHaveValue("Asia/Tokyo");
  });
  it("sets the notification webhook, shows only its host, and removes it", async () => {
    const secret = "https://hooks.example.test/services/T0/hook-71c2";
    const set = {
      set: true,
      host: "hooks.example.test",
      problem: "the webhook answered 500 Internal Server Error",
    };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/members": page([]),
      "GET /api/v1/admin/webhook": json(200, { set: false, host: null, problem: null }),
      "PUT /api/v1/admin/webhook": json(200, set),
      "DELETE /api/v1/admin/webhook": json(200, { set: false, host: null, problem: null }),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("link", { name: "Notifications" }));
    expect(await screen.findByText("Not set")).toBeInTheDocument();
    const form = screen.getByRole("form", { name: "Webhook URL" });
    expect(within(form).getByLabelText("Webhook URL")).not.toHaveAttribute("placeholder");
    await fill(user, within(form).getByLabelText("Webhook URL"), secret);
    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toHaveAttribute("form", form.id);
    expect(form).not.toContainElement(save);
    await user.click(save);
    await waitFor(() => expect(fake.calls("PUT", "/api/v1/admin/webhook")).toHaveLength(1));
    expect(fake.calls("PUT", "/api/v1/admin/webhook")[0]?.body).toEqual({ url: secret });
    expect(await screen.findByText("Set (hooks.example.test)")).toBeInTheDocument();
    expect(screen.getByText(/The last notification could not be sent/)).toBeInTheDocument();
    expect(screen.queryByText(/500 Internal Server Error/)).not.toBeInTheDocument();
    // The URL is gone from the page once saved; the field shows that one is saved.
    expect(within(form).getByLabelText("Webhook URL")).toHaveValue("");
    expect(within(form).getByLabelText("Webhook URL")).toHaveAttribute(
      "placeholder",
      "••••••••••••",
    );
    expect(document.body.innerHTML).not.toContain("hook-71c2");
    await user.click(screen.getByRole("button", { name: "Remove" }));
    expect(await screen.findByText("Not set")).toBeInTheDocument();
    expect(within(form).getByLabelText("Webhook URL")).not.toHaveAttribute("placeholder");
    expect(fake.calls("DELETE", "/api/v1/admin/webhook")).toHaveLength(1);
  });

  it("does not save a repository while its required approvals are empty", async () => {
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([REPO]),
      "PATCH /api/v1/repos/acme/demo": json(200, { ...REPO, required_approvals: 0, revision: 5 }),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    await user.click(screen.getByRole("tab", { name: "CI" }));
    const approvals = screen.getByRole("textbox", { name: "Required approvals" });
    await user.clear(approvals);
    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toBeDisabled();
    await user.click(save);
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(0);
    // 0, typed, is a number and is saved.
    await user.type(approvals, "0");
    expect(save).toBeEnabled();
    await user.click(save);
    await waitFor(() => expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1));
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
      required_approvals: 0,
    });
  });

  it.each([
    { lang: "en", help: /a new push no longer starts its re-review/ },
    { lang: "ja", help: /新しい push で再レビューを始めず/ },
  ] as const)(
    "saves the automatic re-review limit from the CI tab ($lang)",
    async ({ lang, help }) => {
      const words = lang === "ja" ? ja : en;
      const fake = fakeApi({
        ...SHELL,
        "GET /api/v1/repos": page([REPO]),
        "GET /api/v1/members": page([]),
        "PATCH /api/v1/repos/acme/demo": json(200, { ...REPO, review_rounds: 5, revision: 5 }),
      });
      const user = userEvent.setup();
      renderApp("/settings/repositories", lang);
      await user.click(
        await screen.findByRole("button", {
          name: lang === "ja" ? "acme/demo を編集" : "Edit acme/demo",
        }),
      );
      await user.click(screen.getByRole("tab", { name: "CI" }));
      const ci = screen.getByRole("tabpanel", { name: "CI" });
      expect(within(ci).getByText(help)).toBeInTheDocument();
      const rounds = within(ci).getByRole("textbox", { name: words["settings.reviewRounds"] });
      expect(rounds).toHaveValue("3");
      await user.clear(rounds);
      const save = screen.getByRole("button", { name: words["common.save"] });
      // An empty limit cannot be saved.
      expect(save).toBeDisabled();
      await user.type(rounds, "5");
      await user.click(save);
      await waitFor(() => expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1));
      expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
        revision: 4,
        review_rounds: 5,
      });
    },
  );

  it("sets an agent's code host account with a token that is sent once and never shown", async () => {
    const aiko = { name: "aiko", display_name: "Aiko", kind: "agent", accounts: [], reviewers: [] };
    const withAccount = {
      ...aiko,
      accounts: [
        { provider: "github", login: "aiko-bot", kind: "token", set_at: "2026-10-16T00:00:00Z" },
      ],
    };
    const fake = fakeApi({
      ...MEMBERS,
      "GET /api/v1/members": [page([ME, aiko]), page([ME, withAccount])],
      "PUT /api/v1/members/aiko/accounts/github": json(200, withAccount),
      "GET /api/v1/members/aiko/tokens": page([]),
    });
    const user = userEvent.setup();
    renderApp(MEMBERS_PATH);
    const row = (await screen.findByText("Aiko", { exact: true })).closest(
      "[role=listitem]",
    ) as HTMLElement;
    await user.click(within(row).getByRole("button", { name: "Edit Aiko" }));
    await fill(user, within(row).getByLabelText("GitHub token"), "gh-secret");
    await user.click(within(row).getByRole("button", { name: "Edit Aiko" }));
    const discard = await screen.findByRole("dialog", { name: "Discard changes" });
    await user.click(within(discard).getByRole("button", { name: "Cancel" }));
    expect(within(row).getByLabelText("GitHub token")).toHaveValue("gh-secret");
    await user.click(within(row).getByRole("button", { name: "Save account" }));
    await waitFor(() =>
      expect(fake.calls("PUT", "/api/v1/members/aiko/accounts/github")).toHaveLength(1),
    );
    expect(fake.calls("PUT", "/api/v1/members/aiko/accounts/github")[0]?.body).toEqual({
      token: "gh-secret",
    });
    expect((await within(row).findAllByText("aiko-bot", { exact: false })).length).toBeGreaterThan(
      0,
    );
    expect(screen.queryByDisplayValue("gh-secret")).not.toBeInTheDocument();
  });

  it("saves default reviewers for a member outside the workspace only when Save is pressed", async () => {
    const aiko: Member = {
      name: "aiko",
      display_name: "Aiko",
      kind: "agent",
      accounts: [],
      reviewers: [],
    };
    const ken = { name: "ken", display_name: "Ken", kind: "agent", accounts: [], reviewers: [] };
    const ci = { name: "ci", display_name: "CI", kind: "runner", accounts: [], reviewers: [] };
    let saved = aiko;
    const reviewerPath = "/api/v1/members/aiko/reviewers/ken";
    const fake = fakeApi({
      ...MEMBERS,
      "GET /api/v1/members": () => page([ME, saved, ken, ci]),
      ["PUT " + reviewerPath]: () => {
        saved = { ...aiko, reviewers: ["ken"] };
        return json(200, saved);
      },
      ["DELETE " + reviewerPath]: () => {
        saved = aiko;
        return json(200, saved);
      },
      "GET /api/v1/members/aiko/tokens": page([]),
    });
    const user = userEvent.setup();
    renderApp(MEMBERS_PATH);
    const row = (await screen.findByText("Aiko", { exact: true })).closest(
      "[role=listitem]",
    ) as HTMLElement;
    await user.click(within(row).getByRole("button", { name: "Edit Aiko" }));
    expect(within(row).getByText("No one is asked yet.")).toBeInTheDocument();
    await user.click(
      within(row).getByRole("button", {
        name: "Reviewers of Aiko's pull requests: no one — click to change",
      }),
    );
    // The member itself and runners are not offered.
    expect(await screen.findByRole("menuitem", { name: /^owner/i })).toHaveAttribute(
      "aria-checked",
      "false",
    );
    expect(screen.queryByRole("menuitem", { name: /^aiko/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: /^ci/i })).not.toBeInTheDocument();
    const kenOption = () => screen.getByRole("menuitem", { name: /^ken/i });
    const save = within(row).getByRole("button", { name: "Save account" });
    await user.click(kenOption());
    expect(kenOption()).toHaveAttribute("aria-checked", "true");
    expect(fake.calls("PUT", reviewerPath)).toHaveLength(0);
    await user.keyboard("{Escape}");
    await user.click(save);
    await waitFor(() => expect(fake.calls("PUT", reviewerPath)).toHaveLength(1));
    expect(fake.calls("PUT", reviewerPath)[0]?.headers["X-GuildBotics-CSRF"]).toBe("csrf-123");
    await waitFor(() => expect(save).toBeEnabled());

    await user.click(
      within(row).getByRole("button", {
        name: "Reviewers of Aiko's pull requests: Ken — click to change",
      }),
    );
    expect(kenOption()).toHaveAttribute("aria-checked", "true");
    await user.click(kenOption());
    expect(kenOption()).toHaveAttribute("aria-checked", "false");
    expect(fake.calls("DELETE", reviewerPath)).toHaveLength(0);
    await user.keyboard("{Escape}");
    await user.click(save);
    await waitFor(() => expect(fake.calls("DELETE", reviewerPath)).toHaveLength(1));
    await waitFor(() => expect(save).toBeEnabled());
    expect(within(row).getByText("No one is asked yet.")).toBeInTheDocument();
    expect(fake.calls("PUT", reviewerPath)).toHaveLength(1);

    // A runner is not a member of this list: it is on Settings → Machines.
    expect(screen.queryByText("CI (ci)")).not.toBeInTheDocument();
  });

  it("switches an account between a token and a GitHub App and sends each form's credential", async () => {
    const aiko = {
      name: "aiko",
      display_name: "Aiko",
      kind: "agent",
      accounts: [
        { provider: "github", login: "aiko-bot", kind: "token", set_at: "2026-10-16T00:00:00Z" },
      ],
      reviewers: [],
    };
    const asApp = {
      ...aiko,
      accounts: [
        { provider: "github", login: "octo-app[bot]", kind: "app", set_at: "2026-10-16T01:00:00Z" },
      ],
    };
    const fake = fakeApi({
      ...MEMBERS,
      "GET /api/v1/members": [page([ME, aiko]), page([ME, asApp])],
      "PUT /api/v1/members/aiko/accounts/github": json(200, asApp),
      "GET /api/v1/members/aiko/tokens": page([]),
    });
    const user = userEvent.setup();
    renderApp(MEMBERS_PATH);
    const row = (await screen.findByText("Aiko", { exact: true })).closest(
      "[role=listitem]",
    ) as HTMLElement;
    await user.click(within(row).getByRole("button", { name: "Edit Aiko" }));
    // The account's kind is shown and the form starts on it.
    expect(within(row).getAllByText("Token").length).toBeGreaterThan(0);
    expect(within(row).getByRole("radio", { name: "Token" })).toBeChecked();
    // The saved token is never shown; its field says one is saved.
    expect(within(row).getByLabelText("Replace the GitHub token")).toHaveAttribute(
      "placeholder",
      "••••••••••••",
    );

    // The app form: nothing is sent until every field is filled.
    await user.click(within(row).getByRole("radio", { name: "GitHub App" }));
    expect(within(row).queryByLabelText("Replace the GitHub token")).not.toBeInTheDocument();
    expect(within(row).getByLabelText("Private key (PEM)")).not.toHaveAttribute("placeholder");
    const save = within(row).getByRole("button", { name: "Save account" });
    await fill(user, within(row).getByLabelText("App ID"), " 4242 ");
    await fill(user, within(row).getByLabelText("Installation ID"), "777");
    expect(save).toBeDisabled();
    // The key comes from a chosen file (or is pasted).
    const pem = "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----\n";
    await user.upload(
      within(row).getByLabelText("Choose the key file"),
      new File([pem], "app.pem"),
    );
    await waitFor(() => expect(within(row).getByLabelText("Private key (PEM)")).toHaveValue(pem));
    await user.click(save);
    await waitFor(() =>
      expect(fake.calls("PUT", "/api/v1/members/aiko/accounts/github")).toHaveLength(1),
    );
    expect(fake.calls("PUT", "/api/v1/members/aiko/accounts/github")[0]?.body).toEqual({
      app: { app_id: "4242", installation_id: "777", private_key: pem },
    });
    // Saved: the login is the app's bot, and the key is gone from the page.
    expect((await within(row).findAllByText("octo-app[bot]")).length).toBeGreaterThan(0);
    expect(within(row).getByLabelText("Private key (PEM)")).toHaveValue("");
    expect(within(row).getByLabelText("Private key (PEM)")).toHaveAttribute(
      "placeholder",
      "••••••••••••",
    );
    expect(screen.queryByDisplayValue(pem)).not.toBeInTheDocument();

    // Back to a token: no token is saved now, and the token form sends only the token.
    await user.click(within(row).getByRole("radio", { name: "Token" }));
    expect(within(row).getByLabelText("Replace the GitHub token")).not.toHaveAttribute(
      "placeholder",
    );
    await fill(user, within(row).getByLabelText("Replace the GitHub token"), "gh-new");
    await user.click(within(row).getByRole("button", { name: "Save account" }));
    await waitFor(() =>
      expect(fake.calls("PUT", "/api/v1/members/aiko/accounts/github")).toHaveLength(2),
    );
    expect(fake.calls("PUT", "/api/v1/members/aiko/accounts/github")[1]?.body).toEqual({
      token: "gh-new",
    });
  });

  it("saves labels after the repository is cleared from a new upstream draft", async () => {
    const saved = { ...REPO, labels: ["bug", "ui"], revision: 5 };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/members": page([]),
      "GET /api/v1/repos": [page([REPO]), page([saved])],
      "PATCH /api/v1/repos/acme/demo": json(200, saved),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    await user.click(screen.getByRole("tab", { name: "Upstream" }));
    const repository = screen.getByRole("textbox", { name: "Repository there" });
    await fill(user, repository, "octo/demo");
    await choose(user, "Change the reading account", "Pick again");
    expect(screen.getByRole("tab", { name: "Upstream Unsaved" })).toBeVisible();
    await user.clear(repository);
    await fill(user, repository, " ");
    await user.click(screen.getByRole("tab", { name: "Labels" }));
    await addPills(user, "Ticket labels", ["ui"]);

    const save = screen.getByRole("button", { name: "Save" });
    expect(save).toBeEnabled();
    expect(screen.getByRole("tab", { name: /^Upstream$/ })).toBeVisible();
    await user.click(save);
    expect(await screen.findByText("Saved.")).toBeVisible();
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1);
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toEqual({
      revision: 4,
      labels: ["bug", "ui"],
    });
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")).toHaveLength(0);
  });

  it("saves edits across tabs, retries only the upstream after a partial save, and changes the reader", async () => {
    const repo = { ...REPO, labels: [] };
    const changed = {
      ...repo,
      protected_branches: ["main", "release"],
      ci_network: true,
      labels: ["ui"],
      revision: 5,
    };
    const following = {
      ...changed,
      upstream: {
        provider: "github",
        host: "GitHub",
        repository: "octo/demo",
        url: "https://github.com/octo/demo",
        reader: { member: "reader", chosen: false },
        following: {
          tip: "a".repeat(40),
          checked_at: "2026-10-16T00:00:00Z",
          followed_at: null,
          error: null,
          stopped: null,
        },
      },
      revision: 6,
    };
    const account = { provider: "github", login: "x", set_at: "2026-10-16T00:00:00Z" };
    const kenReads = {
      ...following,
      upstream: { ...following.upstream, reader: { member: "ken", chosen: true } },
      revision: 7,
    };
    let current: object = repo;
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": () => page([current]),
      "PATCH /api/v1/repos/acme/demo": () => {
        current = changed;
        return json(200, current);
      },
      "GET /api/v1/members": page([
        { name: "reader", display_name: "River", kind: "agent", accounts: [account] },
        { name: "ken", display_name: "Ken", kind: "agent", accounts: [account] },
        { name: "mia", display_name: "Mia", kind: "agent", accounts: [], reviewers: [] },
      ]),
      "PUT /api/v1/repos/acme/demo/upstream": [
        {
          status: 409,
          body: { error: { code: "no_account", message: "No member has an account." } },
        },
        () => {
          current = following;
          return json(200, current);
        },
        () => {
          current = kenReads;
          return json(200, current);
        },
      ],
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories");
    await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
    await user.click(screen.getByRole("tab", { name: "Upstream" }));
    expect(screen.getByText("No upstream: pull requests are merged here.")).toBeInTheDocument();
    await fill(user, screen.getByRole("textbox", { name: "Repository there" }), "octo/demo");
    await user.click(screen.getByRole("tab", { name: "Basics" }));
    await addPills(user, "Protected branches", ["release"]);
    await user.click(screen.getByRole("tab", { name: "CI" }));
    await user.click(screen.getByRole("switch", { name: /^Network for jobs/ }));
    await user.click(screen.getByRole("tab", { name: "Labels" }));
    await addPills(user, "Ticket labels", ["ui"]);
    const save = screen.getByRole("button", { name: "Save" });
    for (const tab of ["Basics", "CI", "Labels", "Upstream"]) {
      expect(screen.getByRole("tab", { name: `${tab} Unsaved` })).toBeVisible();
    }
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(0);
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")).toHaveLength(0);
    await user.click(save);
    expect(
      await screen.findByText(
        "Set a member's GitHub account under Members first (an agent's bot account is enough): it reads the upstream.",
      ),
    ).toBeInTheDocument();
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
      revision: 4,
      protected_branches: ["main", "release"],
      ci_network: true,
      labels: ["ui"],
    });
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")[0]?.body).toMatchObject({
      revision: 5,
    });
    expect(screen.getByRole("tab", { name: "Upstream Unsaved" })).toBeVisible();
    expect(screen.getAllByText("Unsaved")).toHaveLength(1);
    await user.click(save);
    await waitFor(() =>
      expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")).toHaveLength(2),
    );
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")[1]?.body).toEqual({
      provider: "github",
      repository: "octo/demo",
      revision: 5,
    });
    expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")).toHaveLength(1);
    await user.click(screen.getByRole("tab", { name: "Upstream" }));
    expect(await screen.findByRole("link", { name: "GitHub octo/demo" })).toHaveAttribute(
      "href",
      "https://github.com/octo/demo",
    );
    expect(screen.getByText("main follows")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "a".repeat(10) })).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${following.upstream.following.tip}`,
    );
    await user.click(screen.getByRole("tab", { name: "Basics" }));
    expect(screen.getByRole("textbox", { name: "Default branch" })).toHaveAttribute("readonly");
    await user.click(screen.getByRole("tab", { name: "Upstream" }));

    // Who reads it, and changing it explicitly (only members with an account are offered).
    const currentReader = screen.getByText("(picked)");
    expect(currentReader).toBeVisible();
    expect(within(currentReader.parentElement!).getByText("River", { exact: true })).toBeVisible();
    expect(save).toBeDisabled();
    await user.click(screen.getByRole("combobox", { name: "Change the reading account" }));
    expect(await screen.findAllByRole("option")).toHaveLength(3);
    expect(screen.getByRole("option", { name: "Pick again" })).toBeVisible();
    expect(
      screen.getByRole("option", { name: "Ken" }).querySelector(".person-avatar"),
    ).toBeVisible();
    expect(screen.queryByRole("option", { name: "Mia" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Ken" }));
    await user.click(save);
    await waitFor(() =>
      expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")).toHaveLength(3),
    );
    expect(fake.calls("PUT", "/api/v1/repos/acme/demo/upstream")[2]?.body).toEqual({
      provider: "github",
      repository: "octo/demo",
      reader: "ken",
      revision: 6,
    });
    expect(await screen.findByText("(chosen)")).toBeInTheDocument();
    await user.clear(screen.getByRole("textbox", { name: "Repository there" }));
    expect(screen.getByRole("tab", { name: "Upstream Unsaved" })).toBeVisible();
    expect(save).toBeDisabled();
  });
});

it("explains repair-ticket creation notices in both languages", () => {
  expect(en["notifications.help"]).toContain("Creating a repair ticket");
  expect(ja["notifications.help"]).toContain("修復チケットを作ると");
  expect(en["notifications.help"].indexOf("Creating a repair ticket")).toBeLessThan(
    en["notifications.help"].indexOf("The webhook URL"),
  );
  expect(ja["notifications.help"].indexOf("修復チケットを作ると")).toBeLessThan(
    ja["notifications.help"].indexOf("webhookのURLは"),
  );
  expect(ja["notifications.help"]).not.toContain("。 ");
});

it.each(["Default responder", "Change the reading account"])(
  "retries unavailable members for %s",
  async (label) => {
    const read = unavailable({
      items: [
        {
          ...ME,
          name: "ken",
          display_name: "Ken",
          kind: "agent",
          accounts: [{ provider: "github", login: "x", set_at: "2026-10-16T00:00:00Z" }],
        },
      ],
      next_cursor: null,
    });
    fakeApi({ ...SHELL, "GET /api/v1/repos": page([REPO]), "GET /api/v1/members": read.reply });
    renderApp("/workspaces/acme/repos/demo/settings");
    const user = userEvent.setup();
    if (label === "Change the reading account") {
      await user.click(await screen.findByRole("tab", { name: "Upstream" }));
      await fill(user, screen.getByRole("textbox", { name: "Repository there" }), "octo/demo");
    }
    await read.retry();
    await choose(user, label, "Ken");
    expect(screen.getByRole("combobox", { name: label })).toHaveValue("Ken");
  },
);

it("retries unavailable reviewers when refreshing an open member editor", async () => {
  const ken = { ...ME, name: "ken", display_name: "Ken", kind: "agent" };
  const read = unavailable({ items: [ME, ken], next_cursor: null });
  fakeApi({
    ...MEMBERS,
    "GET /api/v1/members": [page([ken]), read.reply],
    "GET /api/v1/members/ken/tokens": page([]),
  });
  const { client } = renderApp(MEMBERS_PATH);
  const row = (await screen.findByText("Ken", { exact: true })).closest<HTMLElement>(
    "[role=listitem]",
  ) as HTMLElement;
  await userEvent.click(within(row).getByRole("button", { name: "Edit Ken" }));
  await act(async () => {
    await client.invalidateQueries({ queryKey: ["members"], exact: true });
  });
  await read.retry(row);
  await userEvent.click(await within(row).findByRole("button", { name: /^Reviewers of Ken/ }));
  expect(await screen.findByRole("menuitem", { name: /^owner/i })).toBeVisible();
});

it("requires a dedicated app before enabling GitHub releases", async () => {
  const upstream = {
    provider: "github",
    host: "GitHub",
    repository: "octo/demo",
    url: "",
    reader: { member: "alex", chosen: false },
    following: {},
  };
  const repo = { ...REPO, upstream };
  const fake = fakeApi({
    ...SHELL,
    "GET /api/v1/repos": page([repo]),
    "GET /api/v1/members": page([]),
    "PATCH /api/v1/repos/acme/demo": json(200, {
      ...repo,
      revision: 5,
      publish_previews: true,
      preview_registered: true,
    }),
  });
  const user = userEvent.setup();
  renderApp("/settings/repositories");
  await user.click(await screen.findByRole("button", { name: "Edit acme/demo" }));
  await user.click(screen.getByRole("tab", { name: "CI" }));
  await user.click(screen.getByRole("switch", { name: /^Publish releases to GitHub/ }));
  const save = screen.getByRole("button", { name: "Save" });
  expect(save).toBeDisabled();
  await fill(user, screen.getByLabelText("App ID"), "101");
  await fill(user, screen.getByLabelText("Installation ID"), "42");
  const file = new File(["fixture"], "app.pem");
  await user.upload(document.querySelector<HTMLInputElement>('input[accept=".pem"]')!, file);
  await user.click(save);
  expect(await screen.findByText("Private key registered")).toBeVisible();
  expect(fake.calls("PATCH", "/api/v1/repos/acme/demo")[0]?.body).toMatchObject({
    publish_previews: true,
    preview_app: { app_id: "101", installation_id: "42", private_key: "fixture" },
  });
});
