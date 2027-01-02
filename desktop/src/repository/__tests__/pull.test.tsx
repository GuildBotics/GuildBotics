import i18n from "../../i18n";
import { href } from "../router/routes";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { Check, Checks } from "../api/types";
import { dictionaries } from "../test/words";
import { applyChange } from "../query/events";
import { apiError, fakeApi, json, renderApp, SESSION } from "../test/fakeApi";
import { BASE, HEAD, NEW_HEAD, card, landing, pull } from "./fixtures";

const P = "/api/v1/repos/acme/demo/pulls/3";
const SUCCESS: Check = { name: "test", status: "completed", conclusion: "success", runner: null };
const CHECKS: Checks = {
  conflicts: [],
  head_sha: HEAD,
  base_sha: BASE,
  behind_by: 0,
  checks: [SUCCESS],
  checks_expected: true,
  base_failure: null,
  required_names: [],
};

it("keeps the server's queue order and reloads it when another PR changes priority", async () => {
  const queued = (name: string): Check => ({
    name,
    status: "queued",
    conclusion: null,
    runner: null,
  });
  let checks = [queued("z-first"), queued("a-second")];
  const fake = fakeApi(pullRoutes({ [`GET ${P}/checks`]: () => json(200, { ...CHECKS, checks }) }));
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
  const region = await screen.findByRole("region", { name: "Checks" });
  const names = () =>
    within(region)
      .getAllByRole("listitem")
      .map((li) => li.querySelector(".check-name .list-line")?.textContent);
  await waitFor(() => expect(names()).toEqual(["z-first", "a-second"]));
  checks = [queued("a-second"), queued("z-first")];
  act(() => applyChange({ kind: "pull", path: "acme/other", id: "12" }, client));
  await waitFor(() => expect(names()).toEqual(["a-second", "z-first"]));
  act(() => applyChange({ kind: "pull", path: "acme/demo", id: "4" }, client));
  act(() => applyChange({ kind: "ticket", path: "acme/web", id: "99" }, client));
  expect(fake.calls("GET", P)).toHaveLength(1);
});

it("refreshes both the PR and checks when a notification has no path", async () => {
  const fake = fakeApi(
    pullRoutes({ [`GET ${P}`]: [json(200, pull()), json(200, pull({ title: "Changed" }))] }),
  );
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
  await screen.findByRole("heading", { name: "!3 Fix login" });
  act(() => applyChange({ kind: "upstream" }, client));
  await screen.findByRole("heading", { name: "!3 Changed" });
  expect(fake.calls("GET", `${P}/checks`)).toHaveLength(2);
});

it("rechecks landing after a change to an ancestor of a linked ticket in another repository", async () => {
  const tickets = [{ url: card("1", "ready", { repository: "acme/web" }).url, closes: true }];
  const blocked = landing({
    next: "conditions",
    blockers: [{ code: "unanswered", message: "", jobs: [], files: [] }],
  });
  fakeApi(
    pullRoutes({
      [`GET ${P}`]: [
        json(200, pull({ tickets, landing: blocked })),
        json(200, pull({ tickets, landing: landing({ next: "owner_merge" }) })),
      ],
    }),
  );
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
  expect(await screen.findByRole("button", { name: "Merge" })).toBeDisabled();
  act(() => applyChange({ kind: "ticket", path: "acme/web", id: "99" }, client));
  await waitFor(() => expect(screen.getByRole("button", { name: "Merge" })).toBeEnabled());
});

it("refreshes a PR after a push without reloading the unchanged diff", async () => {
  const fake = fakeApi(
    pullRoutes({
      [`GET ${P}`]: [json(200, pull()), json(200, pull({ base_sha: NEW_HEAD, title: "Rebased" }))],
    }),
  );
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
  await waitFor(() => expect(fake.calls("GET", `${P}/files`)).toHaveLength(1));
  act(() => applyChange({ kind: "repo", path: "acme/demo" }, client));
  await screen.findByRole("heading", { name: "!3 Rebased" });
  expect(fake.calls("GET", `${P}/files`)).toHaveLength(1);
});

it("leaves a failed PR read alone when a check changes", async () => {
  const fake = fakeApi(pullRoutes({ [`GET ${P}`]: apiError(404, "not_found", "PR not found.") }));
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
  await screen.findByText(/PR not found/);
  await act(async () => applyChange({ kind: "check", path: "acme/demo", id: HEAD }, client));
  expect(fake.calls("GET", P)).toHaveLength(1);
});

it("reads landing again when a check finishes before the PR first loads", async () => {
  let answer!: (value: ReturnType<typeof json>) => void;
  const fake = fakeApi(
    pullRoutes({
      [`GET ${P}`]: [
        () =>
          new Promise<ReturnType<typeof json>>((resolve) => {
            answer = resolve;
          }),
        json(200, pull({ title: "After checks" })),
      ],
    }),
  );
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
  await waitFor(() => expect(fake.calls("GET", P)).toHaveLength(1));
  act(() => applyChange({ kind: "check", path: "acme/demo", id: HEAD }, client));
  await act(async () => answer(json(200, pull())));
  expect(await screen.findByRole("heading", { name: "!3 After checks" })).toBeVisible();
});

describe.each(["en", "ja"] as const)("base branch guidance (%s)", (language) => {
  it.each([
    { state: "open", merged: false, draft: false, behind: 1, visible: true },
    { state: "open", merged: false, draft: true, behind: 3, visible: true },
    { state: "open", merged: false, draft: false, behind: 0, visible: false },
    { state: "closed", merged: false, draft: false, behind: 3, visible: false },
  ] as const)(
    "state=$state merged=$merged draft=$draft behind=$behind",
    async ({ state, merged, draft, behind, visible }) => {
      const base = "release/next";
      fakeApi(
        pullRoutes({
          [`GET ${P}`]: json(200, pull({ state, merged, draft, base })),
          [`GET ${P}/checks`]: json(200, { ...CHECKS, behind_by: behind }),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      const checks = within(
        await screen.findByRole("region", { name: dictionaries[language]["pull.checks"] }),
      );
      // Wait for the checks response before asserting absence; historical CI remains visible.
      expect(await checks.findByText("test")).toBeInTheDocument();
      const message = i18n.getFixedT(language, "repository")("pull.behindBy", {
        base,
        count: behind,
      });
      if (visible) expect(checks.getByText(message)).toBeInTheDocument();
      else expect(checks.queryByText(message)).not.toBeInTheDocument();
    },
  );
});

it.each(["en", "ja"] as const)(
  "shows base failure and conflicts once, in the landing conditions (%s)",
  async (language) => {
    const branch = "ticket/42";
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(
          200,
          pull({
            base: branch,
            landing: landing({
              next: "conditions",
              blockers: [
                {
                  code: "base_checks_failed",
                  message: "",
                  jobs: ["rust"],
                  files: [],
                  held: { number: 17, assignee: "agent" },
                },
                { code: "conflict", message: "", jobs: [], files: ["src/login.rs"] },
              ],
            }),
          }),
        ),
        [`GET ${P}/checks`]: json(200, {
          ...CHECKS,
          conflicts: ["src/login.rs"],
          base_failure: {
            branch,
            sha: BASE,
            failed_jobs: [{ name: "rust", attempt_id: "att_failed", details: null }],
            repair: {
              number: 17,
              assignee: "agent",
              url: "/workspaces/acme/repos/demo/tickets/17",
            },
          },
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const t = i18n.getFixedT(language, "repository");
    const title = t("pull.baseFailure", { base: branch });
    const conditions = await screen.findByRole("group", { name: t("landing.stop.conditions") });
    await within(conditions).findByText(title);
    const report = within(conditions);
    const conflict = t("landing.detail.conflict", { files: "src/login.rs" });
    expect(report.getByText(conflict)).toBeInTheDocument();
    expect(screen.getAllByText(conflict)).toHaveLength(1);
    expect(screen.getAllByText(title)).toHaveLength(1);
    const checks = within(screen.getByRole("region", { name: t("pull.checks") }));
    expect(await checks.findByRole("link", { name: t("landing.viewConditions") })).toHaveAttribute(
      "href",
      `#${conditions.id}`,
    );
    expect(await report.findByRole("link", { name: "rust" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_failed",
    );
    expect(
      screen.getByRole("link", {
        name: t("landing.repairLink", { number: 17 }),
      }),
    ).toHaveAttribute("href", "/workspaces/acme/repos/demo/tickets/17");
  },
);

it.each([
  { case: "landing does not block on the base", landingJobs: null, landingVisible: true },
  { case: "landing reports a different failed job", landingJobs: ["lint"], landingVisible: true },
  { case: "repository details are unavailable", landingJobs: ["rust"], landingVisible: false },
])("keeps base failure details in Checks when $case", async ({ landingJobs, landingVisible }) => {
  const base = "ticket/42";
  const failedCommit = "c".repeat(40);
  fakeApi(
    pullRoutes({
      ...(!landingVisible && {
        "GET /api/v1/repos/acme/demo": apiError(404, "not_found", "Repository unavailable"),
      }),
      [`GET ${P}`]: json(
        200,
        pull({
          base,
          landing: landing({
            next: landingJobs ? "conditions" : "owner_merge",
            blockers: landingJobs
              ? [{ code: "base_checks_failed", message: "", jobs: landingJobs, files: [] }]
              : [],
            met: [{ code: "conflict", message: "", jobs: [], files: [] }],
          }),
        }),
      ),
      [`GET ${P}/checks`]: json(200, {
        ...CHECKS,
        base_failure: {
          branch: base,
          sha: failedCommit,
          failed_jobs: [{ name: "rust", attempt_id: "att_failed", details: null }],
          repair: { number: 17, assignee: "agent", url: "/workspaces/acme/repos/demo/tickets/17" },
        },
      }),
    }),
  );
  renderApp("/workspaces/acme/repos/demo/pulls/3");
  const checks = within(await screen.findByRole("region", { name: "Checks" }));
  const summary = await checks.findByText("Required checks failed on ticket/42");
  await userEvent.setup().click(summary);
  expect(summary.closest("details")).toHaveAttribute("open");
  expect(checks.getByRole("link", { name: "rust" })).toHaveAttribute(
    "href",
    "/workspaces/acme/repos/demo/jobs/att_failed",
  );
  expect(checks.getByRole("link", { name: failedCommit.slice(0, 10) })).toBeInTheDocument();
  expect(
    checks.getByRole("link", {
      name: i18n.getFixedT("en", "repository")("landing.repairLink", { number: 17 }),
    }),
  ).toBeInTheDocument();
  if (landingVisible) {
    const conditions = await screen.findByRole("group", { name: "Requirements" });
    expect(within(conditions).getByText("No conflicts")).toBeInTheDocument();
    if (landingJobs) {
      expect(within(conditions).getByText("lint")).toBeInTheDocument();
      expect(checks.getByRole("link", { name: "View landing conditions" })).toHaveAttribute(
        "href",
        `#${conditions.id}`,
      );
      expect(screen.getByText("1 of 2 met")).toBeInTheDocument();
    } else {
      expect(
        checks.queryByRole("link", { name: "View landing conditions" }),
      ).not.toBeInTheDocument();
      expect(screen.getByText("1 of 1 met")).toBeInTheDocument();
    }
  } else {
    expect(screen.queryByRole("group", { name: "Requirements" })).not.toBeInTheDocument();
    expect(checks.queryByRole("link", { name: "View landing conditions" })).not.toBeInTheDocument();
  }
});

describe("merged check evidence", () => {
  const language = "ja";
  const words = dictionaries[language];
  it.each([
    {
      branch: "ticket/10",
      pullNumbers: [289],
      destination: "!289",
      path: "/workspaces/acme/repos/demo/pulls/289",
    },
    {
      branch: "main",
      pullNumbers: [],
      destination: "main",
      path: `/workspaces/acme/repos/demo/commits/${NEW_HEAD}`,
    },
  ])("links the confirmation for $branch and keeps the decision", async (target) => {
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(200, pull({ state: "closed", merged: true, base: target.branch })),
        [`GET ${P}/checks`]: json(200, {
          ...CHECKS,
          checks: [],
          behind_by: 3,
          merge_checks: {
            source: "merge",
            required_checks: "passed",
            head_sha: HEAD,
            base_sha: BASE,
            checks: [
              {
                name: "rust",
                status: "completed",
                conclusion: "skipped",
                attempt: 1,
                path_skip: { reason: "paths", paths: ["src/**"], bases: [] },
              },
            ],
          },
          post_merge_checks: {
            status: "pending",
            sha: NEW_HEAD,
            branch: target.branch,
            pulls: target.pullNumbers,
            checks: [
              { name: "rust", status: "in_progress", conclusion: null, attempt: 2, runner: null },
            ],
            checks_expected: true,
          },
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const decision = within(await screen.findByRole("region", { name: words["ci.mergeDecision"] }));
    expect(await decision.findByText("rust")).toBeInTheDocument();
    expect(decision.getByText(words["ci.passing"])).toBeInTheDocument();
    expect(decision.getByText(words["ci.required"])).toBeInTheDocument();
    expect(decision.getByText(words["ci.pathsSkipped"])).toBeInTheDocument();
    expect(decision.getByText("#1")).toBeInTheDocument();
    expect(
      decision.queryByText(
        i18n.getFixedT(language, "repository")("pull.behindBy", {
          base: target.branch,
          count: 3,
        }),
      ),
    ).not.toBeInTheDocument();
    const region = screen.getByRole("region", { name: words["ci.postMergeConfirmation"] });
    expect(region).toHaveAttribute("id", "post-merge-checks");
    const follow = within(region);
    expect(follow.getByRole("link", { name: target.destination })).toHaveAttribute(
      "href",
      target.path,
    );
    expect(
      follow.getByText(
        words[target.pullNumbers.length ? "ci.postMergePullReason" : "ci.postMergeBranchReason"],
      ),
    ).toBeInTheDocument();
    expect(follow.getByText(words["ci.status.in_progress"])).toBeInTheDocument();
    expect(
      follow.getByText(i18n.getFixedT(language, "repository")("ci.rerunAttempt", { attempt: 2 })),
    ).toBeInTheDocument();
    expect(follow.queryByText(words["ci.required"])).not.toBeInTheDocument();
  });

  it("keeps the cancelled attempt of a previous tip without a failing summary", async () => {
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(200, pull({ state: "closed", merged: true, base: "ticket/10" })),
        [`GET ${P}/checks`]: json(200, {
          ...CHECKS,
          checks: [],
          post_merge_checks: {
            status: null,
            sha: NEW_HEAD,
            branch: "ticket/10",
            pulls: [289],
            checks: [{ name: "rust", status: "completed", conclusion: "cancelled" }],
            checks_expected: true,
          },
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const follow = within(
      await screen.findByRole("region", { name: words["ci.postMergeConfirmation"] }),
    );
    expect(await follow.findByText(words["ci.conclusion.cancelled"])).toBeInTheDocument();
    expect(follow.queryByText(words["ci.failing"])).not.toBeInTheDocument();
  });

  it.each([
    ["main", "ci.postMergeDefaultReason"],
    ["ticket/10", "ci.postMergeCollectingReason"],
  ] as const)("explains when post-merge-only jobs run on %s", async (base, key) => {
    const user = userEvent.setup();
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(200, pull({ base })),
        [`GET ${P}/checks`]: json(200, {
          ...CHECKS,
          checks: [
            {
              ...SUCCESS,
              conclusion: "skipped",
              path_skip: { reason: "post_merge", paths: [], bases: [] },
            },
          ],
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const region = within(await screen.findByRole("region", { name: words["pull.checks"] }));
    await user.click(
      await region.findByRole("button", { name: words["ci.open"].replace("{{name}}", "test") }),
    );
    const drawer = await screen.findByRole("dialog", { name: /test/ });
    expect(
      await within(drawer).findByText(
        i18n.getFixedT(language, "repository")(key, { branch: "main" }),
      ),
    ).toBeInTheDocument();
  });
});

it("shows the observed Branvil checks for an upstream revision that was still running", async () => {
  const words = dictionaries.en;
  fakeApi(
    pullRoutes({
      [`GET ${P}`]: json(200, pull({ state: "closed", merged: true })),
      [`GET ${P}/checks`]: json(200, {
        ...CHECKS,
        checks: [],
        merge_checks: {
          source: "upstream_merge",
          required_checks: "running",
          head_sha: HEAD,
          base_sha: BASE,
          checks: [{ name: "unit", status: "in_progress", conclusion: null, attempt: 2 }],
        },
      }),
    }),
  );
  renderApp("/workspaces/acme/repos/demo/pulls/3", "en");
  const decision = within(
    await screen.findByRole("region", { name: words["ci.upstreamMergeHeadChecks"] }),
  );
  expect(screen.queryByRole("region", { name: words["ci.mergeDecision"] })).not.toBeInTheDocument();
  expect(await decision.findByText(words["ci.upstreamMergeHeadChecksReason"])).toBeInTheDocument();
  expect(decision.getByText(words["ci.status.in_progress"])).toBeInTheDocument();
  expect(decision.getByText(words["ci.pending"])).toBeInTheDocument();
  expect(
    decision.getByText(i18n.getFixedT("en", "repository")("ci.rerunAttempt", { attempt: 2 })),
  ).toBeInTheDocument();
});

it("follows a waiting merge into the verification of a later commit", async () => {
  let waiting = true;
  fakeApi(
    pullRoutes({
      [`GET ${P}`]: json(200, pull({ state: "closed", merged: true })),
      [`GET ${P}/checks`]: () =>
        json(200, {
          ...CHECKS,
          checks: [],
          post_merge_checks: {
            sha: HEAD,
            branch: "main",
            checks: [],
            pulls: [],
            status: "pending",
            verification: waiting
              ? { mark: "waiting" }
              : { mark: null, covered_by: { sha: NEW_HEAD, mark: "verifying" } },
          },
        }),
    }),
  );
  const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
  const section = within(await screen.findByRole("region", { name: "マージ後の確認" }));
  expect(await section.findByText("確認待ち")).toBeInTheDocument();
  waiting = false;
  act(() => applyChange({ kind: "verification", path: "acme/demo", id: NEW_HEAD }, client));
  const link = await section.findByRole("link", { name: NEW_HEAD.slice(0, 8) });
  expect(link).toHaveAttribute("href", href.commit("acme/demo", NEW_HEAD));
  expect(link.closest("p")).toHaveTextContent("でまとめて確認します");
  expect(section.queryByText("確認待ち")).not.toBeInTheDocument();
  expect(section.queryByRole("list")).not.toBeInTheDocument();
});

it("shows unavailable evidence on merges that predate merge check recording", async () => {
  fakeApi(
    pullRoutes({
      [`GET ${P}`]: json(200, pull({ state: "closed", merged: true })),
      [`GET ${P}/checks`]: json(200, {
        ...CHECKS,
        checks: [],
        merge_checks: null,
        post_merge_checks: null,
      }),
    }),
  );
  renderApp("/workspaces/acme/repos/demo/pulls/3", "en");
  expect(
    await screen.findByText(dictionaries.en["ci.mergeDecisionUnavailable"]),
  ).toBeInTheDocument();
  expect(screen.getByText(dictionaries.en["ci.postMergeUnavailable"])).toBeInTheDocument();
});

describe("pull request detail actions", () => {
  it.each([
    { action: "markDraft", method: "PATCH", suffix: "", state: "open" },
    { action: "close", method: "POST", suffix: "/close", state: "open" },
    { action: "reopen", method: "POST", suffix: "/reopen", state: "closed" },
  ] as const)(
    "runs $action from the header's actions menu and shows its error below the menu",
    async (scenario) => {
      const { action, method, suffix, state } = scenario;
      fakeApi(
        pullRoutes({
          [`GET ${P}`]: json(200, pull({ state, draft: false, body: "Details" })),
          [`${method} ${P}${suffix}`]: apiError(409, "conflict", "Could not change the PR."),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      const menu = await screen.findByRole("button", {
        name: dictionaries.en["pull.otherActions"],
      });
      const description = screen.getByRole("region", { name: "Description" });
      expect(menu.compareDocumentPosition(description)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
      // No action that sets the pull request back or closes it is one click away.
      expect(
        screen.queryByRole("button", { name: dictionaries.en[`pull.${action}`] }),
      ).not.toBeInTheDocument();
      await user.click(menu);
      await user.click(
        await screen.findByRole("menuitem", { name: dictionaries.en[`pull.${action}`] }),
      );
      const error = await screen.findByRole("alert");
      expect(error).toHaveTextContent("Could not change the PR.");
      expect(menu.nextElementSibling).toBe(error);
    },
  );

  it.each(["title", "body", "reviewer"] as const)(
    "saves an open text editor after changing the %s on the same page",
    async (first) => {
      let current = pull({ body: "Original description", revision: 3 });
      const fake = fakeApi(
        pullRoutes({
          "GET /api/v1/members": json(200, {
            items: [
              { name: "ken", display_name: "Ken", kind: "agent", accounts: [], reviewers: [] },
            ],
            next_cursor: null,
          }),
          [`GET ${P}`]: () => json(200, current),
          [`PUT ${P}/reviewers/ken`]: () => {
            current = {
              ...current,
              revision: current.revision + 1,
              review_states: [{ member: "ken", requested: true, verdict: null, outdated: false }],
            };
            return json(200, current);
          },
          [`PATCH ${P}`]: (req) => {
            const patch = req.body as { title?: string; body?: string; revision: number };
            if (patch.revision !== current.revision) {
              return apiError(409, "conflict", "Revision mismatch.");
            }
            current = { ...current, ...patch, revision: current.revision + 1 };
            return json(200, current);
          },
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      const heading = await screen.findByRole("heading", { name: "!3 Fix login" });
      const description = within(screen.getByRole("region", { name: "Description" }));
      const changes = { title: "Fix session expiry", body: "New description" };
      await user.click(screen.getByRole("button", { name: "Edit the body" }));
      const body = description.getByRole("textbox");
      await user.clear(body);
      await user.type(body, changes.body);
      const bodySave = description.getByRole("button", { name: "Save" });

      if (first === "reviewer") {
        await user.click(screen.getByRole("button", { name: /^Reviewers:/ }));
        await user.click(await screen.findByRole("menuitem", { name: /^ken/i }));
        await screen.findByRole("button", { name: /^Reviewers: ken/i });
        await user.keyboard("{Escape}");
        await user.click(bodySave);
      } else {
        await user.click(heading);
        const title = screen.getByRole("textbox", { name: "Title" });
        await user.clear(title);
        await user.type(title, changes.title);
        const titleSave = within(title.closest("form")!).getByRole("button", { name: "Save" });
        if (first === "title") {
          await user.click(titleSave);
          await screen.findByRole("heading", { name: `!3 ${changes.title}` });
          await user.click(bodySave);
        } else {
          await user.click(bodySave);
          await waitFor(() => expect(body).not.toBeInTheDocument());
          await user.click(titleSave);
        }
        expect(await screen.findByRole("heading", { name: `!3 ${changes.title}` })).toBeVisible();
      }

      await waitFor(() => expect(body).not.toBeInTheDocument());
      expect(description.getByText(changes.body)).toBeVisible();
      const field = first === "body" ? "title" : "body";
      expect(fake.calls("PATCH", P).map((r) => r.body)).toEqual([
        ...(first === "reviewer" ? [] : [{ [first]: changes[first], revision: 3 }]),
        { [field]: changes[field], revision: 3 },
        { [field]: changes[field], revision: 4 },
      ]);
    },
  );

  it.each(["title", "body"] as const)(
    "retains a %s draft when someone else changed the same field",
    async (field) => {
      const original = pull({ body: "Initial description", revision: 3 });
      const fake = fakeApi(
        pullRoutes({
          [`GET ${P}`]: [
            json(200, original),
            json(200, { ...original, [field]: "Another edit", revision: 4 }),
          ],
          [`PATCH ${P}`]: apiError(409, "conflict", "Revision mismatch."),
        }),
      );
      const user = userEvent.setup();
      const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
      const heading = await screen.findByRole("heading", { name: "!3 Fix login" });
      await user.click(
        field === "title" ? heading : screen.getByRole("button", { name: "Edit the body" }),
      );
      act(() => applyChange({ kind: "pull", path: "acme/demo", id: "3" }, client));
      await waitFor(() =>
        expect(client.getQueryData(["repo", "acme/demo", "pull", 3])).toMatchObject({
          revision: 4,
        }),
      );
      const editor = screen.getByRole("textbox", {
        name: field === "title" ? "Title" : "Description",
      });
      await user.clear(editor);
      await user.type(editor, "Retained edit");
      await user.click(screen.getByRole("button", { name: "Save" }));
      expect(await screen.findByRole("alert")).toHaveTextContent(
        dictionaries.en["settings.conflict"],
      );
      expect(editor).toHaveValue("Retained edit");
      expect(fake.calls("PATCH", P).map((r) => r.body)).toEqual([
        { [field]: "Retained edit", revision: 3 },
      ]);
    },
  );

  it("opens the review composer and a failed check from their reasons, and marks the draft ready", async () => {
    const failedCheck = { ...SUCCESS, conclusion: "failure", attempt: 1, attempt_id: "failed" };
    const draft = pull({
      draft: true,
      landing: landing({
        next: "conditions",
        blockers: [
          { code: "draft", message: "", jobs: [], files: [] },
          { code: "approvals", message: "", jobs: [], files: [], count: 0, required: 1 },
          { code: "head_checks", message: "", jobs: ["test"], files: [] },
        ],
      }),
    });
    const ready = { ...draft, draft: false, landing: landing({ next: "conditions" }) };
    const fake = fakeApi(
      pullRoutes({
        [`GET ${P}`]: [json(200, draft), json(200, ready)],
        [`PATCH ${P}`]: json(200, ready),
        [`GET ${P}/checks`]: json(200, { ...CHECKS, checks: [failedCheck] }),
        "GET /api/v1/repos/acme/demo/jobs/failed": json(200, {
          id: "failed",
          job: "test",
          attempt: 1,
          sha: HEAD,
          status: "completed",
          conclusion: "failure",
          artifact_names: [],
          retry_supported: true,
        }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const status = await screen.findByRole("region", { name: "On the way into main" });
    const description = screen.getByRole("region", { name: "Description" });
    expect(status.compareDocumentPosition(description)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    const journey = within(status);
    const review = journey.getByRole("link", { name: "Write a review" });
    expect(document.getElementById(review.getAttribute("href")!.slice(1))).toContainElement(
      screen.getByRole("button", { name: "Approve" }),
    );
    await user.click(await journey.findByRole("button", { name: "Open check test" }));
    const job = within(await screen.findByRole("dialog", { name: /test/ }));
    expect(await job.findByRole("button", { name: dictionaries.en["ci.retry"] })).toBeEnabled();
    await user.click(job.getByRole("button", { name: "Close" }));
    await user.click(journey.getByRole("button", { name: dictionaries.en["pull.markReady"] }));
    await waitFor(() => expect(fake.calls("PATCH", P)[0]?.body).toEqual({ draft: false }));
    expect(screen.queryByRole("button", { name: dictionaries.en["pull.markReady"] })).toBeNull();
  });

  it("names the linked tickets and shows their repository when it differs", async () => {
    const local = card("12", "ready");
    const other = card("7", "done", { repository: "acme/other", title: "Follow up elsewhere" });
    const reference = {
      ...other,
      url: new URL(href.ticket(other.repository, other.key), local.url).href,
    };
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(
          200,
          pull({
            tickets: [
              { url: local.url, closes: true },
              { url: reference.url, closes: false },
            ],
          }),
        ),
        "GET /api/v1/repos/acme/demo/tickets/12": json(200, local),
        "GET /api/v1/repos/acme/other/tickets/7": json(200, reference),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const tickets = within(
      await screen.findByRole("region", { name: dictionaries.en["pull.tickets"] }),
    );
    expect(await tickets.findByRole("link", { name: `#12 ${local.title}` })).toHaveAttribute(
      "href",
      href.ticket(local.repository, local.key),
    );
    expect(
      await tickets.findByRole("link", { name: "acme/other#7 Follow up elsewhere" }),
    ).toBeInTheDocument();
  });
});

describe("related ticket editor", () => {
  it.each(["en", "ja"] as const)(
    "adds, removes and switches links with the opened revision (%s)",
    async (language) => {
      const words = dictionaries[language];
      const local = card("12", "ready");
      const other = card("7", "done", { repository: "acme/other", state: "closed" });
      const removed = card("1", "ready");
      // The service's URL can differ from the browser's dev proxy origin.
      const service = "http://127.0.0.1:7878";
      for (const c of [local, other, removed]) c.url = service + href.ticket(c.repository, c.key);
      const original = pull({
        url: `${service}/workspaces/acme/repos/demo/pulls/3`,
        tickets: [{ url: removed.url, closes: true }],
        revision: 4,
      });
      const tickets = [
        { url: local.url, closes: true },
        { url: other.url, closes: false },
      ];
      const edited = { ...original, tickets, revision: 5 };
      const fake = fakeApi(
        pullRoutes({
          [`GET ${P}`]: [json(200, original), json(200, edited)],
          "GET /api/v1/workspaces/acme/board/cards": json(200, {
            items: [local, other, removed],
            next_cursor: null,
          }),
          [`PATCH ${P}`]: json(200, edited),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      await user.click(await screen.findByRole("button", { name: words["pull.editTickets"] }));
      const form = screen.getByRole("form", { name: words["pull.editTickets"] });
      expect(
        await within(form).findByRole("link", { name: `#1 ${removed.title}` }),
      ).toBeInTheDocument();
      await user.click(
        within(form).getByRole("button", {
          name: words["pull.removeTicket"].replace("{{ticket}}", "#1"),
        }),
      );
      for (const c of [local, other]) {
        await user.click(
          await within(form).findByRole("combobox", { name: words["pull.addTicket"] }),
        );
        const name = `${c.repository}#${c.key} ${c.title}`;
        await user.click(
          await screen.findByRole("option", {
            name: c.state === "closed" ? `${name} (${words["ticket.closed"]})` : name,
          }),
        );
        expect(
          within(form).getByRole("link", {
            name: c.repository === original.repository ? `#${c.key} ${c.title}` : name,
          }),
        ).toBeInTheDocument();
      }
      const localRow = within(form).getByRole("group", { name: "#12" });
      await user.click(
        within(localRow).getByRole("checkbox", { name: words["pull.closeOnMerge"] }),
      );
      const otherRow = within(form).getByRole("group", { name: "acme/other#7" });
      expect(within(otherRow).getByRole("checkbox")).toBeDisabled();
      expect(within(otherRow).getByText(words["pull.referenceOnly"])).toBeInTheDocument();
      await user.click(within(form).getByRole("button", { name: words["common.save"] }));
      await waitFor(() =>
        expect(fake.calls("PATCH", P)[0]?.body).toEqual({ tickets, revision: 4 }),
      );
      await waitFor(() =>
        expect(
          screen.queryByRole("form", { name: words["pull.editTickets"] }),
        ).not.toBeInTheDocument(),
      );
      expect(screen.getByText(words["pull.closesTicket"])).toBeInTheDocument();
      expect(allCardReads(fake)).not.toHaveLength(0);
    },
  );

  it.each(["en", "ja"] as const)(
    "keeps the opened revision across events, explains a conflict, and reopens on the latest state (%s)",
    async (language) => {
      const words = dictionaries[language];
      const tk = card("12", "ready");
      const original = pull({ tickets: [{ url: tk.url, closes: false }], revision: 3 });
      const latest = pull({ tickets: [{ url: tk.url, closes: true }], revision: 4 });
      const fake = fakeApi(
        pullRoutes({
          [`GET ${P}`]: [json(200, original), json(200, latest)],
          "GET /api/v1/workspaces/acme/board/cards": json(200, { items: [tk], next_cursor: null }),
          [`PATCH ${P}`]: apiError(409, "conflict", "Revision mismatch."),
        }),
      );
      const user = userEvent.setup();
      const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      await user.click(await screen.findByRole("button", { name: words["pull.editTickets"] }));
      applyChange({ kind: "pull", path: "acme/demo", id: "3" }, client);
      await waitFor(() =>
        expect(client.getQueryData(["repo", "acme/demo", "pull", 3])).toMatchObject({
          revision: 4,
        }),
      );
      const form = screen.getByRole("form", { name: words["pull.editTickets"] });
      expect(within(form).getByRole("checkbox")).not.toBeChecked();
      await user.click(within(form).getByRole("button", { name: words["common.save"] }));
      const alert = await within(form).findByRole("alert");
      expect(alert).toHaveTextContent(
        language === "ja" ? "編集中の変更は破棄されます" : "Canceling discards your edits",
      );
      expect(alert).toHaveTextContent(
        language === "ja" ? "もう一度変更してください" : "reapply your changes",
      );
      expect(fake.calls("PATCH", P)[0]?.body).toEqual({ tickets: original.tickets, revision: 3 });
      expect(within(form).getByRole("button", { name: words["common.save"] })).toBeDisabled();
      await user.click(within(form).getByRole("button", { name: words["common.cancel"] }));
      await user.click(screen.getByRole("button", { name: words["pull.editTickets"] }));
      expect(
        within(screen.getByRole("form", { name: words["pull.editTickets"] })).getByRole("checkbox"),
      ).toBeChecked();
    },
  );

  it("can remove every link, including a foreign reference", async () => {
    const url = "https://example.com/tickets/4";
    const original = pull({ tickets: [{ url, closes: false }] });
    const fake = fakeApi(
      pullRoutes({
        [`GET ${P}`]: [json(200, original), json(200, pull({ revision: 2 }))],
        "GET /api/v1/workspaces/acme/board/cards": json(200, { items: [], next_cursor: null }),
        [`PATCH ${P}`]: json(200, pull({ revision: 2 })),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    await user.click(
      await screen.findByRole("button", { name: dictionaries.en["pull.editTickets"] }),
    );
    const form = screen.getByRole("form", { name: dictionaries.en["pull.editTickets"] });
    expect(within(form).getByRole("checkbox")).toBeDisabled();
    expect(within(form).getByRole("link", { name: url })).toHaveAttribute("href", url);
    await user.click(within(form).getByRole("button", { name: `Remove ${url}` }));
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(fake.calls("PATCH", P)[0]?.body).toEqual({ tickets: [], revision: 1 }),
    );
    expect(await screen.findByText(dictionaries.en["pull.noTickets"])).toBeInTheDocument();
  });

  it.each(["en", "ja"] as const)(
    "keeps a noncanonical loopback alias as a reference (%s)",
    async (language) => {
      const words = dictionaries[language];
      fakeApi(
        pullRoutes({
          [`GET ${P}`]: json(
            200,
            pull({
              url: "http://127.0.0.1:7878/workspaces/acme/repos/demo/pulls/3",
              tickets: [
                {
                  url: "http://localhost:7878/workspaces/acme/repos/demo/tickets/12",
                  closes: false,
                },
              ],
            }),
          ),
          "GET /api/v1/workspaces/acme/board/cards": json(200, { items: [], next_cursor: null }),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      await user.click(await screen.findByRole("button", { name: words["pull.editTickets"] }));
      const form = screen.getByRole("form", { name: words["pull.editTickets"] });
      expect(within(form).getByRole("checkbox")).toBeDisabled();
      expect(
        within(form).getByText(
          language === "ja"
            ? "参照のみ（このリンクはマージで閉じられません）"
            : "Reference only (this link cannot be closed on merge)",
        ),
      ).toBeInTheDocument();
    },
  );

  it("waits for the conflict refresh before allowing the editor to reopen", async () => {
    const tk = card("12", "ready");
    let refresh!: (value: ReturnType<typeof json>) => void;
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: [
          json(200, pull()),
          () =>
            new Promise((resolve) => {
              refresh = resolve;
            }),
        ],
        "GET /api/v1/workspaces/acme/board/cards": json(200, { items: [tk], next_cursor: null }),
        [`PATCH ${P}`]: apiError(409, "conflict", "Revision mismatch."),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    await user.click(
      await screen.findByRole("button", { name: dictionaries.en["pull.editTickets"] }),
    );
    const form = screen.getByRole("form", { name: dictionaries.en["pull.editTickets"] });
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(refresh).toBeTypeOf("function"));
    expect(within(form).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await act(async () =>
      refresh(json(200, pull({ revision: 5, tickets: [{ url: tk.url, closes: true }] }))),
    );
    await within(form).findByRole("alert");
    await user.click(within(form).getByRole("button", { name: "Cancel" }));
    await user.click(screen.getByRole("button", { name: dictionaries.en["pull.editTickets"] }));
    expect(
      within(screen.getByRole("form", { name: dictionaries.en["pull.editTickets"] })).getByRole(
        "checkbox",
      ),
    ).toBeChecked();
  });

  it("shows a candidate load failure while allowing existing links to be removed", async () => {
    const tk = card("12", "ready");
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(200, pull({ tickets: [{ url: tk.url, closes: false }] })),
        "GET /api/v1/workspaces/acme/board/cards": apiError(
          403,
          "forbidden",
          "Cannot list tickets.",
        ),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    await user.click(
      await screen.findByRole("button", { name: dictionaries.en["pull.editTickets"] }),
    );
    const form = screen.getByRole("form", { name: dictionaries.en["pull.editTickets"] });
    expect(await within(form).findByRole("alert")).toHaveTextContent("Cannot list tickets.");
    expect(within(form).getByRole("button", { name: "Remove #12" })).toBeEnabled();
  });

  describe.each(["en", "ja"] as const)("closed PR tickets (%s)", (language) => {
    it.each([
      { merged: false, linked: false },
      { merged: false, linked: true },
      { merged: true, linked: false },
      { merged: true, linked: true },
    ])(
      "shows links but hides the empty section and editing (merged=$merged, linked=$linked)",
      async ({ merged, linked }) => {
        const words = dictionaries[language];
        const tk = card("12", "ready");
        const fake = fakeApi(
          pullRoutes({
            [`GET ${P}`]: json(
              200,
              pull({
                state: "closed",
                merged,
                tickets: linked ? [{ url: tk.url, closes: false }] : [],
              }),
            ),
          }),
        );
        renderApp("/workspaces/acme/repos/demo/pulls/3", language);
        await screen.findByRole("heading", { name: /Fix login/ });
        expect(
          screen.queryByRole("button", { name: words["pull.editTickets"] }),
        ).not.toBeInTheDocument();
        const section = screen.queryByRole("region", { name: words["pull.tickets"] });
        if (linked) expect(within(section!).getByRole("link", { name: "#12" })).toBeInTheDocument();
        else expect(section).not.toBeInTheDocument();
        expect(allCardReads(fake)).toHaveLength(0);
      },
    );
  });
});

/** Reads of closed tickets too, which only choosing a ticket needs (the sidebar reads the open ones). */
const allCardReads = (fake: ReturnType<typeof fakeApi>) =>
  fake
    .calls("GET", "/api/v1/workspaces/acme/board/cards")
    .filter((read) => read.search.includes("state=all"));

function pullRoutes(extra: Record<string, Parameters<typeof fakeApi>[0][string]> = {}) {
  return {
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": json(200, {
      items: [{ name: "acme", lanes: [] }],
      next_cursor: null,
    }),
    "GET /api/v1/admin/diagnostics": json(200, {}),
    "GET /api/v1/members": json(200, { items: [], next_cursor: null }),
    "GET /api/v1/repos/acme/demo": json(200, {
      path: "acme/demo",
      default_branch: "main",
      clone_url: "",
      url: "",
      protected_branches: ["main"],
      required_approvals: 0,
      revision: 1,
    }),
    [`GET ${P}`]: json(200, pull({ landing: landing({ next: "owner_merge" }) })),
    [`GET ${P}/activity`]: json(200, {
      comments: [
        {
          id: "cmt_1",
          author: "aiko",
          body: "Workflow failed",
          meta: { routing: "suppress", kind: "workflow_error" },
          created_at: "2026-10-14T10:01:00.000Z",
          reactions: [],
          url: "",
        },
      ],
      reviews: [],
      threads: [],
    }),
    [`GET ${P}/threads`]: json(200, {
      items: [
        {
          id: "ic_1",
          resolved: false,
          outdated: false,
          path: "src/login.rs",
          line: 12,
          side: "RIGHT",
          commit: HEAD,
          comments: [
            {
              id: "ic_1",
              author: "owner",
              body: "Why?",
              meta: null,
              created_at: "2026-10-14T10:02:00.000Z",
              reactions: [],
              url: "",
              reply_to_id: null,
            },
          ],
        },
      ],
      next_cursor: null,
    }),
    [`GET ${P}/commits`]: json(200, { items: [], next_cursor: null }),
    [`GET ${P}/files`]: json(200, {
      items: [
        {
          path: "src/login.rs",
          previous_path: null,
          status: "modified",
          additions: 2,
          deletions: 1,
          patch: "@@ -1,2 +1,3 @@\n-old\n+new\n+more",
          patch_complete: true,
        },
      ],
      next_cursor: null,
    }),
    [`GET ${P}/checks`]: json(200, {
      head_sha: HEAD,
      base_sha: BASE,
      behind_by: 0,
      checks: [
        {
          name: "test",
          status: "completed",
          conclusion: "failure",
          attempt_id: "att_1",
          attempt: 1,
        },
      ],
      checks_expected: true,
      base_checks: 1,
      base_failure: null,
      required_names: [],
    }),
    "GET /api/v1/repos/acme/demo/jobs/att_1": json(200, {
      id: "att_1",
      job: "test",
      attempt: 1,
      sha: HEAD,
      status: "completed",
      conclusion: "failure",
      started_at: null,
      finished_at: null,
      details: "exit code 101",
      artifact_names: [],
    }),
    "GET /api/v1/repos/acme/demo/jobs/att_1/attempts": json(200, [
      {
        id: "att_1",
        attempt: 1,
        runner: null,
        status: "completed",
        conclusion: "failure",
        started_at: null,
        finished_at: null,
        url: "",
      },
    ]),
    "GET /api/v1/repos/acme/demo/jobs/att_1/log": json(200, {
      log: "test login ... FAILED",
      log_bytes: 90000,
      truncated: true,
    }),
    ...extra,
  };
}

describe("pull request review", () => {
  // Each held source has a post earlier than every target, so it lands above the target when it arrives.
  it.each(
    ["cmt_link", "rev_link", "ic_reply"].flatMap((id) =>
      (["activity", "threads", "commits"] as const).map((held) => [id, held] as const),
    ),
  )(
    "opens and copies a permanent link to %s once the whole timeline has loaded (%s last), including a resolved thread's reply",
    async (id, held) => {
      const at = (minute: number) => `2026-10-14T10:0${minute}:00.000Z`;
      const comment = (id: string, minute = 3) => ({
        id,
        author: "review-agent",
        body: id,
        meta: null,
        created_at: at(minute),
        reactions: [],
        url: "",
      });
      const activity = {
        comments: [comment("cmt_early", 0), comment("cmt_link")],
        reviews: [
          {
            id: "rev_link",
            author: "review-agent",
            body: "Review text",
            verdict: "approve",
            commit: HEAD,
            submitted_at: at(3),
            reactions: [],
          },
        ],
        threads: [],
      };
      const threads = {
        items: [
          {
            id: "ic_first",
            resolved: true,
            outdated: true,
            path: "src/login.rs",
            line: 12,
            side: "RIGHT",
            commit: HEAD,
            comments: [comment("ic_first", 1), { ...comment("ic_reply"), reply_to_id: "ic_first" }],
          },
        ],
        next_cursor: null,
      };
      const commits = {
        items: [
          { sha: HEAD, author: "review-agent", committed_at: at(2), subject: "Early commit" },
        ],
        next_cursor: null,
      };
      const sources = { activity, threads, commits };
      let answer!: (value: ReturnType<typeof json>) => void;
      const route = (source: keyof typeof sources) =>
        held === source
          ? () =>
              new Promise<ReturnType<typeof json>>((resolve) => {
                answer = resolve;
              })
          : json(200, sources[source]);
      fakeApi(
        pullRoutes({
          [`GET ${P}/activity`]: route("activity"),
          [`GET ${P}/threads`]: route("threads"),
          [`GET ${P}/commits`]: route("commits"),
        }),
      );
      // Whether the whole timeline was there each time the target scrolled into view.
      const whole: boolean[] = [];
      vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
        if (this.id === id)
          whole.push(
            ["cmt_early", "ic_first", "cmt_link", "rev_link"].every((post) =>
              document.getElementById(post),
            ) && screen.queryByText("Early commit") !== null,
          );
      });
      const user = userEvent.setup();
      const path = `/workspaces/acme/repos/demo/pulls/3#${id}`;
      const { client } = renderApp(path);
      for (const loaded of (["activity", "threads", "commits"] as const).filter(
        (s) => s !== held,
      )) {
        await waitFor(() =>
          expect(client.getQueryData(["repo", "acme/demo", "pull", 3, loaded])).toBeDefined(),
        );
      }
      expect(document.getElementById(id)).not.toBeInTheDocument();
      await act(async () => answer(json(200, sources[held])));
      await waitFor(() => expect(document.getElementById(id)).toBeInTheDocument());
      const target = document.getElementById(id)!;
      await waitFor(() => expect(whole).not.toHaveLength(0));
      expect(whole).toEqual([true]);
      expect(target).toHaveAttribute("data-target", "true");
      expect(within(target).getByTitle("Link to this comment")).toHaveAttribute("href", path);
      await user.click(within(target).getByRole("button", { name: "Copy the comment's URL" }));
      expect(await navigator.clipboard.readText()).toBe(`${window.location.origin}${path}`);
      if (id === "ic_reply") {
        const thread = target.closest("details")!;
        expect(thread.open).toBe(true);
        await user.click(thread.querySelector("summary")!);
        await waitFor(() => expect(thread.open).toBe(false));
      }
    },
  );

  it.each(["activity", "threads", "commits"] as const)(
    "shows the rest of the conversation and the error when %s fails to load",
    async (failed) => {
      fakeApi(pullRoutes({ [`GET ${P}/${failed}`]: apiError(404, "not_found", `No ${failed}.`) }));
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      expect(await screen.findByText(`No ${failed}.`)).toBeInTheDocument();
      const timeline = screen.getByText(`No ${failed}.`).closest(".timeline") as HTMLElement;
      await waitFor(() => expect(within(timeline).queryByText("Loading…")).not.toBeInTheDocument());
      expect(within(timeline).queryByText("Workflow failed") !== null).toBe(failed !== "activity");
      expect(within(timeline).queryByText("Why?") !== null).toBe(failed !== "threads");
    },
  );

  it("shows the description (or 'Not provided'), the files in a drawer, checks with reason and a log in a drawer, and status notices", async () => {
    const fake = fakeApi(
      pullRoutes({
        "POST /api/v1/repos/acme/demo/jobs/att_1/retry": apiError(409, "conflict", "Retry failed"),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");

    expect(await screen.findByRole("heading", { name: /Fix login/ })).toBeInTheDocument();
    const description = screen.getByRole("region", { name: "Description" });
    expect(within(description).getByText("Not provided")).toBeInTheDocument();
    expect(await screen.findByLabelText("Status notice")).toHaveTextContent("Workflow failed");
    expect(screen.getByText("Why?")).toBeInTheDocument();

    // The changed files open in a drawer from the facts line; one file opens at once.
    await user.click(await screen.findByRole("button", { name: /^1 file\(s\)/ }));
    const files = await screen.findByRole("dialog", { name: /Changed files/ });
    expect(within(files).getByRole("link", { name: HEAD.slice(0, 10) })).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${HEAD}`,
    );
    expect(within(files).getByRole("link", { name: BASE.slice(0, 10) })).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${BASE}`,
    );
    expect(await within(files).findByText("+more")).toBeInTheDocument();
    await user.click(within(files).getByRole("button", { name: "Close" }));

    // A check row says why it failed and opens its job in a drawer.
    expect(await screen.findByText("Reason: exit code 101")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Open check test" }));
    const check = await screen.findByRole("dialog", { name: /test/ });
    expect(await within(check).findByText("test login ... FAILED")).toBeInTheDocument();
    expect(fake.calls("GET", "/api/v1/repos/acme/demo/jobs/att_1/log")[0]?.search).toBe(
      "?tail_bytes=16384",
    );
    const header = check.querySelector<HTMLElement>(".mantine-Drawer-header")!;
    expect(within(header).getByRole("button", { name: "Retry" })).toBeEnabled();
    expect(within(header).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await user.click(within(header).getByRole("button", { name: "Retry" }));
    expect(await within(header).findByRole("alert")).toHaveTextContent("Retry failed");
  });

  const retryJob = { key: "retry_job", params: {} };
  const disabled = { ci_disabled_runners: ["worker"], notices: [retryJob] };
  const disabledRequeued = {
    ci_disabled_runners: ["worker"],
    notices: [{ key: "queued_again", params: { attempt: "att_2" } }],
  };
  const missingImage = {
    notices: [
      { key: "image_unavailable", params: { image: "alpine:3.22" } },
      { key: "runner_image_missing", params: { runner: "worker", cpu: "amd64" } },
      { key: "register_windows_image", params: { image: "alpine:3.22" } },
      retryJob,
    ],
  };
  const missingNetwork = {
    notices: [
      { key: "image_unavailable", params: { image: "win:1" } },
      { key: "runner_ci_off", params: { runner: "worker", cpu: "amd64" } },
      { key: "check_windows_network", params: { runners: "worker" } },
      retryJob,
    ],
  };
  const retried = {
    notices: [
      { key: "runners_never_seen", params: { image: "alpine:3.22", last: "", secs: "120" } },
      { key: "automatic_retry_queued", params: { attempt: "att_2", number: "1", max: "3" } },
    ],
  };
  it.each([
    [
      "the disabled runner",
      "en",
      disabled,
      "CI is off on every runner that can take this job (worker). Turn CI on in Settings → Machines. Retry the job.",
    ],
    [
      "the disabled runner",
      "ja",
      disabled,
      "このジョブを取れるランナー（worker）はすべて CI が OFF です。設定 → マシンで ON にしてください。 ジョブをやり直してください。",
    ],
    [
      "the disabled runner of a job queued again",
      "en",
      disabledRequeued,
      "CI is off on every runner that can take this job (worker). Turn CI on in Settings → Machines. The job is queued again as att_2.",
    ],
    [
      "the disabled runner of a job queued again",
      "ja",
      disabledRequeued,
      "このジョブを取れるランナー（worker）はすべて CI が OFF です。設定 → マシンで ON にしてください。 このジョブは att_2 としてキューに入り直しています。",
    ],
    [
      "the missing image",
      "en",
      missingImage,
      "No connected CI runner can use the image alpine:3.22 of this job. Runner worker (CPU amd64): the image is not registered. Register the Windows image alpine:3.22 on a Windows runner as the hub-operations skill describes. Retry the job.",
    ],
    [
      "the missing image",
      "ja",
      missingImage,
      "このジョブのイメージ alpine:3.22 を使える CI のランナーが、接続中のランナーにありません。 ランナー worker（CPU amd64）: イメージが登録されていません。 hub-operations スキルの手順で、Windows のランナーに Windows 用のイメージ alpine:3.22 を登録してください。 ジョブをやり直してください。",
    ],
    [
      "the missing Windows network",
      "en",
      missingNetwork,
      "No connected CI runner can use the image win:1 of this job. Runner worker (CPU amd64): it has the image, but its CI is off. To use it, turn CI on in Settings → Machines. The image is registered, but the dedicated CI network of the Windows runner (worker) is not ready. Check it as the hub-operations skill describes. Retry the job.",
    ],
    [
      "the missing Windows network",
      "ja",
      missingNetwork,
      "このジョブのイメージ win:1 を使える CI のランナーが、接続中のランナーにありません。 ランナー worker（CPU amd64）: イメージはありますが、CI が OFF です。使うには、設定 → マシンで ON にしてください。 イメージは登録されていますが、Windows のランナー（worker）の CI 専用ネットワークが使えません。hub-operations スキルの手順で確認してください。 ジョブをやり直してください。",
    ],
    [
      "the absent runners of a job retried automatically",
      "en",
      retried,
      "No CI runner has contacted the Hub since it started, so the job for the image alpine:3.22 could not start. Start a runner on a machine that has the image. Automatic retry 1/3 queued as att_2.",
    ],
    [
      "the absent runners of a job retried automatically",
      "ja",
      retried,
      "Hub の起動後、CI のランナーから連絡がなく、イメージ alpine:3.22 のジョブを開始できませんでした。イメージのあるマシンでランナーを起動してください。 自動再試行 1/3 が att_2 としてキューに入っています。",
    ],
  ] as const)("shows %s and recovery action in %s", async (_, language, why, reason) => {
    const failed = {
      status: "completed",
      conclusion: "startup_failure",
      attempt: 1,
      runner: null,
      ...why,
      details: "diagnostic fallback",
    };
    fakeApi(
      pullRoutes({
        [`GET ${P}/checks`]: json(200, {
          ...CHECKS,
          checks: [{ ...failed, name: "test", attempt_id: "att_1" }],
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_1": json(200, {
          ...failed,
          id: "att_1",
          job: "test",
          sha: HEAD,
          artifact_names: [],
        }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const words = dictionaries[language];
    const region = await screen.findByRole("region", { name: words["pull.checks"] });
    const check = within(region).getByRole("button", {
      name: words["ci.open"].replace("{{name}}", "test"),
    });
    expect(await within(region).findByText(`${words["ci.reason"]}: ${reason}`)).toBeInTheDocument();
    await user.click(check);
    const drawer = await screen.findByRole("dialog", { name: /test/ });
    expect(await within(drawer).findByText(reason)).toBeInTheDocument();
  });

  it("names the disconnected machine a queued check waits for", async () => {
    const queued = {
      status: "queued",
      conclusion: null,
      attempt: 1,
      runner: null,
      awaited_runners: ["macbook"],
    };
    fakeApi(
      pullRoutes({
        [`GET ${P}/checks`]: json(200, {
          ...CHECKS,
          checks: [{ ...queued, name: "test", attempt_id: "att_1" }],
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_1": json(200, {
          ...queued,
          id: "att_1",
          job: "test",
          sha: HEAD,
          artifact_names: [],
        }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const region = await screen.findByRole("region", { name: "チェック" });
    const check = within(region).getByRole("button", { name: /test/ });
    expect(check).toHaveTextContent("待機中");
    expect(check).toHaveTextContent("理由: macbook の再接続を待っています");
    await user.click(check);
    const drawer = await screen.findByRole("dialog", { name: /test/ });
    expect(await within(drawer).findByText("macbook の再接続を待っています")).toBeInTheDocument();
  });

  it.each([
    ["en", "3m 12s", "1m 05s", "1m 07s", "Over estimate", "About 1 min", "Under 1 min"],
    ["ja", "3分12秒", "1分05秒", "1分07秒", "目安を超過", "約1分", "1分未満"],
  ] as const)(
    "says how long each check ran, and while one runs how long so far and what is left (%s)",
    async (language, took, running, later, past, minute, under) => {
      // The page's clock stands still but for the timers advanced below.
      vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
      vi.setSystemTime(new Date("2026-10-24T10:00:00Z"));
      const ago = (secs: number) => new Date(Date.now() - secs * 1000).toISOString();
      const times = { started_at: "2026-10-24T09:50:00Z", finished_at: "2026-10-24T09:53:12Z" };
      const unfinished = { conclusion: null, attempt: 1 } as const;
      fakeApi(
        pullRoutes({
          // The owner named one runner; the other keeps its name.
          "GET /api/v1/members": json(200, {
            items: [
              {
                name: "linux-runner",
                display_name: "Linux box",
                kind: "runner",
                accounts: [],
                reviewers: [],
              },
            ],
            next_cursor: null,
          }),
          [`GET ${P}/checks`]: json(200, {
            ...CHECKS,
            checks: [
              {
                name: "test",
                status: "completed",
                conclusion: "failure",
                attempt_id: "att_1",
                attempt: 1,
                runner: "linux-runner",
                ...times,
              },
              {
                name: "lint",
                status: "in_progress",
                attempt_id: "att_2",
                runner: "windows-runner",
                started_at: ago(65),
                expected_secs: 126,
                ...unfinished,
              },
              {
                name: "web",
                status: "in_progress",
                attempt_id: "att_3",
                runner: "windows-runner",
                started_at: ago(60),
                expected_secs: 30,
                ...unfinished,
              },
              {
                name: "fmt",
                status: "queued",
                attempt_id: "att_4",
                runner: null,
                expected_secs: 30,
                ...unfinished,
              },
            ],
          }),
          "GET /api/v1/repos/acme/demo/jobs/att_1": json(200, {
            id: "att_1",
            job: "test",
            attempt: 1,
            sha: HEAD,
            status: "completed",
            conclusion: "failure",
            runner: "linux-runner",
            details: "exit code 101",
            artifact_names: [],
            ...times,
          }),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      const words = dictionaries[language];
      const region = await screen.findByRole("region", { name: words["pull.checks"] });
      expect(await within(region).findByText(took)).toBeInTheDocument();
      expect(
        within(region).getByRole("button", { name: words["ci.open"].replace("{{name}}", "test") }),
      ).toHaveTextContent(`${words["ci.runner"]}: Linux box`);
      const row = within(region).getByRole("button", {
        name: words["ci.open"].replace("{{name}}", "lint"),
      });
      expect(row).toHaveTextContent(`${words["ci.runner"]}: windows-runner`);
      expect(row).toHaveAccessibleDescription(expect.stringContaining(words["ci.elapsed"]));
      expect(row).toHaveAccessibleDescription(expect.stringContaining(words["ci.remaining"]));
      expect(within(row).getByText(minute)).toHaveAttribute(
        "title",
        expect.stringContaining(language === "ja" ? "2分06秒" : "2m 06s"),
      );
      expect(within(region).getByText(past)).toBeInTheDocument();
      // A running check counts each second.
      const lint = within(region).getByText(running);
      act(() => {
        vi.advanceTimersByTime(2000);
      });
      expect(lint).toHaveTextContent(later);
      expect(within(row).getByText(under)).toBeInTheDocument();
      act(() => {
        vi.advanceTimersByTime(59000);
      });
      expect(within(row).getByText(past)).toBeInTheDocument();
      // A queued one has no time yet.
      const queued = within(region).getByRole("button", {
        name: words["ci.open"].replace("{{name}}", "fmt"),
      });
      expect(queued).not.toHaveTextContent(/\d+(s|秒)/);
      expect(queued).not.toHaveTextContent(words["ci.runner"]);
      // The job's drawer says how long it took.
      await user.click(
        within(region).getByRole("button", { name: words["ci.open"].replace("{{name}}", "test") }),
      );
      const drawer = await screen.findByRole("dialog", { name: /test/ });
      expect(within(drawer).getByText(words["ci.duration"])).toBeInTheDocument();
      expect(within(drawer).getByText(took)).toBeInTheDocument();
      expect(within(drawer).getByText("Linux box (linux-runner)")).toBeInTheDocument();
    },
  );

  it("attaches no images to a pull request's comments: only tickets keep them", async () => {
    const fake = fakeApi(pullRoutes());
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const field = await screen.findByRole("textbox", {
      name: "Write a comment or a review (Markdown)",
    });
    expect(screen.queryByRole("button", { name: "Attach files" })).not.toBeInTheDocument();
    fireEvent.paste(field, {
      clipboardData: {
        files: [new File(["x"], "shot.png", { type: "image/png" })],
        types: ["Files"],
      },
    });
    expect(field).toHaveValue("");
    expect(
      fake.requests.filter((r) => r.method === "POST" && r.path.endsWith("/attachments")),
    ).toEqual([]);
  });

  it("opens the changed files at a thread's file from the thread", async () => {
    fakeApi(pullRoutes());
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    await user.click(await screen.findByRole("button", { name: "src/login.rs:12" }));
    const files = await screen.findByRole("dialog", { name: /Changed files/ });
    expect(await within(files).findByText("+more")).toBeInTheDocument();
  });

  it("places each thread at the time its first comment was posted and each commit at the time it was committed", async () => {
    const at = (minute: number) => `2026-10-14T10:0${minute}:00.000Z`;
    const post = (id: string, body: string, minute: number) => ({
      id,
      author: "owner",
      body,
      meta: null,
      created_at: at(minute),
      reactions: [],
      url: "",
    });
    const thread = (id: string, line: number, minute: number) => ({
      id,
      resolved: false,
      outdated: false,
      path: "src/login.rs",
      line,
      side: "RIGHT",
      commit: HEAD,
      comments: [
        { ...post(id, `Line ${line}?`, minute), reply_to_id: null },
        { ...post(`${id}_reply`, "Later reply", 9), reply_to_id: id },
      ],
    });
    fakeApi(
      pullRoutes({
        [`GET ${P}/activity`]: json(200, {
          comments: [post("cmt_1", "First comment", 1), post("cmt_2", "Last comment", 5)],
          reviews: [
            {
              id: "rev_1",
              author: "aiko",
              verdict: "comment",
              body: "Review body",
              commit: HEAD,
              submitted_at: at(3),
              reactions: [],
            },
          ],
          threads: [],
        }),
        [`GET ${P}/threads`]: json(200, {
          items: [thread("ic_2", 20, 4), thread("ic_1", 12, 2)],
          next_cursor: null,
        }),
        [`GET ${P}/commits`]: json(200, {
          items: [
            { sha: BASE, author: "aiko", committed_at: at(0), subject: "Initial change" },
            {
              sha: HEAD,
              author: "aiko",
              committed_at: "2026-10-14T10:03:30.000Z",
              subject: "Address the review",
            },
          ],
          next_cursor: null,
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const timeline = (await screen.findByText("Review body")).closest(".timeline") as HTMLElement;
    const order = [
      "Initial change",
      "First comment",
      "src/login.rs:12",
      "Review body",
      "Address the review",
      "src/login.rs:20",
      "Last comment",
    ].map((text) => within(timeline).getByText(text));
    order.reduce((earlier, later) => {
      expect(
        earlier.compareDocumentPosition(later) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
      return later;
    });
    const commit = within(timeline)
      .getByText("Address the review")
      .closest(".timeline-commit") as HTMLElement;
    expect(within(commit).getByText("aiko", { exact: true })).toBeInTheDocument();
    expect(within(commit).getByRole("link", { name: HEAD.slice(0, 10) })).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${HEAD}`,
    );
  });

  it.each(["en", "ja"] as const)(
    "sends the displayed head with a review and handles head_moved by reloading (%s)",
    async (language) => {
      const fake = fakeApi(
        pullRoutes({
          [`GET ${P}`]: [json(200, pull()), json(200, pull({ head_sha: NEW_HEAD }))],
          [`POST ${P}/reviews`]: apiError(409, "head_moved", "The head moved."),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      await screen.findByRole("heading", { name: /Fix login/ });

      await user.click(
        screen.getByRole("button", { name: dictionaries[language]["verdict.approve"] }),
      );

      const message = i18n.getFixedT(language, "repository")("pull.headMoved", {
        sha: HEAD.slice(0, 10),
      });
      const refusal = await screen.findByRole("alert");
      expect(refusal).toHaveTextContent(message);
      expect(refusal.parentElement).toContainElement(
        screen.getByRole("button", { name: dictionaries[language]["verdict.approve"] }),
      );
      expect(within(refusal).getByRole("link", { name: HEAD.slice(0, 10) })).toHaveAttribute(
        "href",
        `/workspaces/acme/repos/demo/commits/${HEAD}`,
      );
      const review = fake.calls("POST", `${P}/reviews`)[0];
      expect(review?.body).toEqual({ verdict: "approve", body: "", commit: HEAD });
      expect(review?.headers["X-GuildBotics-CSRF"]).toBe("csrf-123");
      // The pull request is reloaded and now shows the new head.
      await waitFor(() => expect(fake.calls("GET", P).length).toBeGreaterThanOrEqual(2));
      expect(await screen.findAllByTitle(NEW_HEAD)).not.toHaveLength(0);
    },
  );

  it("keeps a failed comment by its submit button and shows a successful review in the conversation", async () => {
    const user = userEvent.setup();
    const submitted = {
      id: "review_sent",
      author: "reviewer",
      commit: HEAD,
      verdict: "approve",
      body: "Works as expected",
      submitted_at: "2026-10-14T10:03:00.000Z",
      reactions: [],
    };
    let reviews: unknown[] = [];
    fakeApi(
      pullRoutes({
        [`GET ${P}/activity`]: () => json(200, { comments: [], reviews }),
        [`POST ${P}/comments`]: apiError(409, "conflict", "Comment failed"),
        [`POST ${P}/reviews`]: () => {
          reviews = [submitted];
          return json(200, submitted);
        },
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const input = await screen.findByRole("textbox", {
      name: "Write a comment or a review (Markdown)",
    });
    await user.type(input, submitted.body);
    const comment = screen.getByRole("button", { name: "Comment" });
    await user.click(comment);
    const error = await screen.findByRole("alert");
    expect(error).toHaveTextContent("Comment failed");
    expect(error.parentElement).toContainElement(comment);
    await user.click(screen.getByRole("button", { name: "Approve" }));
    const review = await screen.findByRole("article", { name: /Review by reviewer/ });
    expect(within(review).getByText(submitted.body)).toBeInTheDocument();
    expect(within(review).getAllByText("Approve", { exact: true })).toHaveLength(1);
    expect(review).toHaveClass("comment");
    expect(review.classList).toHaveLength(1);
    expect(input).toHaveValue("");
    expect(screen.queryByText("Review submitted.")).not.toBeInTheDocument();
    expect(screen.queryByText("Comment failed")).not.toBeInTheDocument();
  });

  it("opens merge revisions on demand", async () => {
    fakeApi(pullRoutes());
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const card = within(await screen.findByRole("region", { name: "Merge" }));
    const summary = card.getByText("Merge revisions");
    expect(summary.closest("details")).not.toHaveAttribute("open");
    await user.click(summary);
    expect(summary.closest("details")).toHaveAttribute("open");
    expect(card.getByRole("link", { name: HEAD.slice(0, 10) })).toBeVisible();
    expect(card.getByRole("link", { name: BASE.slice(0, 10) })).toBeVisible();
  });

  it("shows each reviewer's state from the server on their avatar, and requests and withdraws reviews from the menu", async () => {
    const fake = fakeApi(
      pullRoutes({
        "GET /api/v1/members": json(200, {
          items: [
            { name: "owner", display_name: "Owner", kind: "owner", accounts: [], reviewers: [] },
            { name: "aiko", display_name: "Aiko", kind: "agent", accounts: [], reviewers: [] },
            { name: "ken", display_name: "Ken", kind: "agent", accounts: [], reviewers: [] },
            { name: "mia", display_name: "Mia", kind: "agent", accounts: [], reviewers: [] },
            { name: "ci", display_name: "CI", kind: "runner", accounts: [], reviewers: [] },
          ],
          next_cursor: null,
        }),
        [`GET ${P}`]: json(
          200,
          pull({
            review_states: [
              { member: "ken", requested: false, verdict: "approve", outdated: false },
              { member: "mia", requested: false, verdict: "comment", outdated: true },
              { member: "owner", requested: true, verdict: null, outdated: false },
            ],
          }),
        ),
        [`PUT ${P}/reviewers/mia`]: json(200, {}),
        [`DELETE ${P}/reviewers/owner`]: json(200, {}),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    // An open request, the last verdict on the head, and a verdict on an older revision, as the
    // server decided them: the page reads no reviews for them.
    const trigger = await screen.findByRole("button", {
      name: "Reviewers: Ken (ken) · Approved, Mia (mia) · Commented (older revision), Owner (owner) · Requested — click to request or withdraw",
    });
    expect(trigger.querySelector(".review-mark.approve:not(.stale)")).not.toBeNull();
    expect(trigger.querySelector(".review-mark.comment.stale")).not.toBeNull();
    expect(trigger.querySelector(".review-mark.pending")).not.toBeNull();
    await user.click(trigger);
    // The author and runners are not offered.
    expect(await screen.findByRole("menuitem", { name: /^owner/i })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    expect(screen.getByRole("menuitem", { name: /^ken/i })).toHaveAttribute(
      "aria-checked",
      "false",
    );
    expect(screen.queryByRole("menuitem", { name: /^aiko/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: /^ci/i })).not.toBeInTheDocument();

    await user.click(screen.getByRole("menuitem", { name: /^mia/i }));
    await waitFor(() => expect(fake.calls("PUT", `${P}/reviewers/mia`)).toHaveLength(1));
    await user.click(screen.getByRole("menuitem", { name: /^owner/i }));
    await waitFor(() => expect(fake.calls("DELETE", `${P}/reviewers/owner`)).toHaveLength(1));
    expect(fake.calls("DELETE", `${P}/reviewers/owner`)[0]?.headers["X-GuildBotics-CSRF"]).toBe(
      "csrf-123",
    );
  });

  it.each([
    { state: "open", merged: false },
    { state: "closed", merged: true },
    { state: "closed", merged: false },
  ] as const)(
    "shows the author once and keeps reviewers by the review outcome (state=$state merged=$merged)",
    async ({ state, merged }) => {
      fakeApi(
        pullRoutes({
          "GET /api/v1/members": json(200, {
            items: [
              { name: "aiko", display_name: "Aiko", kind: "agent", accounts: [], reviewers: [] },
              { name: "ken", display_name: "Ken", kind: "agent", accounts: [], reviewers: [] },
            ],
            next_cursor: null,
          }),
          [`GET ${P}`]: json(
            200,
            pull({
              state,
              merged,
              review_states: [
                { member: "ken", requested: false, verdict: "approve", outdated: false },
              ],
            }),
          ),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      await screen.findByText("Fix login");
      const meta = document.querySelector<HTMLElement>(".page-meta")!;
      const postHead = document.querySelector<HTMLElement>(".post > .post-head")!;
      expect(await within(postHead).findByText("Aiko")).toBeInTheDocument();
      expect(postHead.querySelector(".mantine-Avatar-root")).not.toBeNull();
      expect(within(meta).queryByText("Aiko")).not.toBeInTheDocument();
      expect(document.querySelector(".page-lead")).toBeNull();
      const actions = screen.queryByRole("region", { name: "Pull request actions" });
      if (actions)
        expect(within(actions).queryByRole("button", { name: /^Reviewers:/ })).toBeNull();
      if (state === "open") {
        const conditions = within(
          await screen.findByRole("region", { name: "On the way into main" }),
        )
          .getByRole("group", { name: "Requirements" })
          .querySelector("li")!;
        expect(conditions.querySelector("p")).toHaveTextContent("Approvals");
        expect(
          within(conditions).getByRole("button", { name: /^Reviewers: Ken \(ken\) · Approved/ }),
        ).toBeInTheDocument();
        expect(within(meta).queryByRole("img", { name: /Approved/ })).toBeNull();
      } else {
        expect(screen.queryByRole("button", { name: /^Reviewers:/ })).toBeNull();
        expect(within(meta).getByRole("img", { name: "Ken (ken) · Approved" })).toBeInTheDocument();
      }
    },
  );

  it.each(["en", "ja"] as const)(
    "uses a reviewer-specific empty label in the picker in %s",
    async (language) => {
      fakeApi(pullRoutes({ [`GET ${P}`]: json(200, pull({ review_states: [] })) }));
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      expect(
        await screen.findByRole("button", {
          name:
            language === "ja"
              ? "レビュアー: なし — クリックで依頼を変更"
              : "Reviewers: no one — click to request or withdraw",
        }),
      ).toBeInTheDocument();
    },
  );

  it("merges or squashes with the expected head and base and shows the refusal", async () => {
    const fake = fakeApi(
      pullRoutes({
        [`GET ${P}/checks`]: json(200, CHECKS),
        [`POST ${P}/merge`]: apiError(409, "not_mergeable", "Required check test did not succeed."),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const merge = await screen.findByRole("button", { name: "Merge" });
    await waitFor(() => expect(merge).toBeEnabled());
    await user.click(merge);

    expect(
      await screen.findByText("Not mergeable: Required check test did not succeed."),
    ).toBeInTheDocument();
    expect(fake.calls("POST", `${P}/merge`)[0]?.body).toEqual({
      expected_head: HEAD,
      expected_base: BASE,
      method: "merge",
    });

    await user.click(screen.getByRole("button", { name: "Squash and merge" }));
    await waitFor(() => expect(fake.calls("POST", `${P}/merge`)).toHaveLength(2));
    expect(fake.calls("POST", `${P}/merge`)[1]?.body).toEqual({
      expected_head: HEAD,
      expected_base: BASE,
      method: "squash",
    });
  });

  const UPSTREAM_REPOSITORY = {
    path: "acme/demo",
    default_branch: "main",
    clone_url: "",
    url: "",
    protected_branches: ["main"],
    required_approvals: 0,
    auto_land: false,
    hold_while_failing: false,
    review_rounds: 3,
    labels: [],
    upstream: {
      provider: "github",
      host: "GitHub",
      repository: "octo/demo",
      url: "https://github.com/octo/demo",
      reader: { member: "aiko", chosen: false },
      following: { tip: BASE, checked_at: null, followed_at: null, error: null, stopped: null },
    },
    revision: 1,
  };

  it("merges feature-base pulls locally in an upstream repository", async () => {
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(
          200,
          pull({ base: "ticket/parent", landing: landing({ next: "owner_merge" }) }),
        ),
        "GET /api/v1/repos/acme/demo": json(200, {
          ...UPSTREAM_REPOSITORY,
          required_approvals: 0,
        }),
        [`POST ${P}/merge`]: json(
          200,
          pull({ base: "ticket/parent", state: "closed", merged: true }),
        ),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", "en");
    const button = await screen.findByRole("button", { name: dictionaries.en["merge.submit"] });
    expect(button).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Publish to GitHub" })).not.toBeInTheDocument();
  });

  const UPSTREAM_REPO = json(200, UPSTREAM_REPOSITORY);
  const PREVIEW = {
    host: "GitHub",
    repository: "octo/demo",
    head: "ticket/3",
    base: "main",
    title: "Fix login",
    body: "Fixes the login.\n\nCloses #7",
    account: "aiko",
    login: "aiko-bot",
  };

  it.each(["en", "ja"] as const)(
    "marks only required check names in the check list (%s)",
    async (language) => {
      fakeApi(
        pullRoutes({
          [`GET ${P}/checks`]: json(200, {
            ...CHECKS,
            required_names: ["test"],
            checks: [SUCCESS, { ...SUCCESS, name: "test-optional" }],
          }),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      const checks = await screen.findByRole("region", {
        name: dictionaries[language]["pull.checks"],
      });
      const required = (await within(checks).findByText("test")).closest("li")!;
      const optional = within(checks).getByText("test-optional").closest("li")!;
      expect(within(required).getByText(dictionaries[language]["ci.required"])).toBeInTheDocument();
      expect(
        within(optional).queryByText(dictionaries[language]["ci.required"]),
      ).not.toBeInTheDocument();
    },
  );

  for (const upstream of [false, true]) {
    const action = upstream ? "Publish to GitHub" : "Merge";
    const repository = {
      ...UPSTREAM_REPOSITORY,
      upstream: upstream ? UPSTREAM_REPOSITORY.upstream : null,
    };
    const ready = landing({ next: upstream ? "owner_publish" : "owner_merge" });
    const waiting = (code: string) =>
      landing({
        next: "conditions",
        blockers: [{ code, message: `Waiting: ${code}`, jobs: [], files: [] }],
      });
    const routes = {
      [`GET ${P}`]: json(200, pull({ landing: ready })),
      "GET /api/v1/repos/acme/demo": json(200, repository),
      [`GET ${P}/publish`]: json(200, PREVIEW),
    };

    it.each(["en", "ja"] as const)(
      `${action}: is enabled when no checks are required (%s)`,
      async (language) => {
        fakeApi(
          pullRoutes({
            ...routes,
            "GET /api/v1/repos/acme/demo": json(200, {
              ...repository,
            }),
          }),
        );
        renderApp("/workspaces/acme/repos/demo/pulls/3", language);
        // The default check fixture fails, but is optional in this repository.
        expect(
          await screen.findByText(`${dictionaries[language]["ci.reason"]}: exit code 101`),
        ).toBeInTheDocument();
        const label = dictionaries[language][upstream ? "publish.submit" : "merge.submit"].replace(
          "{{host}}",
          "GitHub",
        );
        expect(screen.getByRole("button", { name: label })).toBeEnabled();
        expect(
          screen.queryByText(dictionaries[language]["ci.required"], { exact: true }),
        ).not.toBeInTheDocument();
      },
    );

    const unsuccessful: { label: string; checks: Check[]; head_sha?: string }[] = [
      { label: "not registered", checks: [] },
      { label: "queued", checks: [{ ...SUCCESS, status: "queued", conclusion: null }] },
      { label: "running", checks: [{ ...SUCCESS, status: "in_progress", conclusion: null }] },
      ...(["failure", "cancelled", "timed_out", "skipped", "startup_failure", null] as const).map(
        (conclusion) => ({
          label: `completed/${conclusion}`,
          checks: [{ ...SUCCESS, conclusion }],
        }),
      ),
      { label: "success for another head", checks: [SUCCESS], head_sha: NEW_HEAD },
    ];
    it.each(unsuccessful)(
      `${action}: follows the server blocker for $label`,
      async ({ checks, head_sha }) => {
        const fake = fakeApi(
          pullRoutes({
            ...routes,
            [`GET ${P}`]: json(200, pull({ landing: waiting("head_checks") })),
            "GET /api/v1/repos/acme/demo": json(200, {
              ...repository,
            }),
            [`GET ${P}/checks`]: json(200, {
              ...CHECKS,
              head_sha: head_sha ?? HEAD,
              checks: [...checks, { ...SUCCESS, name: "lint" }],
            }),
          }),
        );
        const user = userEvent.setup();
        renderApp("/workspaces/acme/repos/demo/pulls/3");
        // Wait for the check read as well, so an initial loading state cannot satisfy this test.
        await within(await screen.findByRole("region", { name: "Checks" })).findByTitle(
          head_sha ?? HEAD,
        );
        const button = screen.getByRole("button", { name: action });
        expect(button).toBeDisabled();
        await user.click(button);
        if (!upstream) {
          const squash = screen.getByRole("button", { name: "Squash and merge" });
          expect(squash).toBeDisabled();
          await user.click(squash);
        }
        expect(fake.calls("POST", `${P}/${upstream ? "publish" : "merge"}`)).toHaveLength(0);
      },
    );

    it(`${action}: waits for the server landing refresh after a check event`, async () => {
      let answer!: (value: ReturnType<typeof json>) => void;
      fakeApi(
        pullRoutes({
          ...routes,
          [`GET ${P}`]: [
            json(200, pull({ landing: waiting("checking") })),
            json(200, pull({ landing: ready })),
          ],
          [`GET ${P}/checks`]: () =>
            new Promise((resolve) => {
              answer = resolve;
            }),
        }),
      );
      const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
      expect(await screen.findByRole("button", { name: action })).toBeDisabled();
      await waitFor(() => expect(answer).toBeTypeOf("function"));
      answer(json(200, CHECKS));
      applyChange({ kind: "check", path: "acme/demo", id: HEAD }, client);
      await waitFor(() => expect(screen.getByRole("button", { name: action })).toBeEnabled());
    });

    it(`${action}: preserves the server action when the check list cannot be read`, async () => {
      fakeApi(
        pullRoutes({
          ...routes,
          [`GET ${P}/checks`]: apiError(403, "forbidden", "Cannot read checks."),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      expect(await screen.findByText(/Cannot read checks\./)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: action })).toBeEnabled();
    });

    it(`${action}: enables on success after a check event and ignores optional failures`, async () => {
      fakeApi(
        pullRoutes({
          ...routes,
          [`GET ${P}`]: [
            json(200, pull({ landing: waiting("head_checks") })),
            json(200, pull({ landing: ready })),
          ],
          "GET /api/v1/repos/acme/demo": json(200, {
            ...repository,
          }),
          [`GET ${P}/checks`]: [
            json(200, { ...CHECKS, checks: [] }),
            json(200, {
              ...CHECKS,
              checks: [
                SUCCESS,
                { ...SUCCESS, name: "lint" },
                { ...SUCCESS, name: "optional", conclusion: "failure" },
              ],
            }),
          ],
        }),
      );
      const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
      expect(await screen.findByRole("button", { name: action })).toBeDisabled();
      await screen.findByText("Checks are expected for this commit but none are registered yet.");
      applyChange({ kind: "check", path: "acme/demo", id: HEAD }, client);
      await waitFor(() => expect(screen.getByRole("button", { name: action })).toBeEnabled());
    });

    // Each filled green check is one approval; requested again or on an older head is not.
    const states = [
      { member: "ken", requested: false, verdict: "approve", outdated: false },
      { member: "mia", requested: false, verdict: "approve", outdated: true },
      { member: "li", requested: true, verdict: "approve", outdated: false },
      { member: "owner", requested: false, verdict: "request_changes", outdated: false },
    ] as const;
    it.each([
      { approvals: 1, required: 2, enabled: false },
      { approvals: 2, required: 2, enabled: true },
    ])(
      `${action}: is enabled only when $approvals / $required approvals suffice`,
      async ({ approvals, required, enabled }) => {
        const reviewStates =
          approvals === 1 ? [...states] : [...states, { ...states[0], member: "zoe" }];
        const fake = fakeApi(
          pullRoutes({
            ...routes,
            "GET /api/v1/repos/acme/demo": json(200, {
              ...repository,
              required_approvals: required,
            }),
            [`GET ${P}/checks`]: json(200, CHECKS),
            [`GET ${P}`]: json(
              200,
              pull({
                review_states: reviewStates,
                landing: enabled ? ready : waiting("approvals"),
              }),
            ),
          }),
        );
        const user = userEvent.setup();
        renderApp("/workspaces/acme/repos/demo/pulls/3");
        const trigger = await screen.findByRole("button", { name: /^Reviewers:/ });
        expect(trigger.querySelectorAll(".review-mark.approve:not(.stale)")).toHaveLength(
          approvals,
        );
        const button = screen.getByRole("button", { name: action });
        await within(await screen.findByRole("region", { name: "Checks" })).findByTitle(HEAD);
        if (enabled) {
          expect(button).toBeEnabled();
          return;
        }
        expect(button).toBeDisabled();
        await user.click(button);
        expect(fake.calls("POST", `${P}/${upstream ? "publish" : "merge"}`)).toHaveLength(0);
      },
    );
  }

  it("publishes to the upstream host as the author after showing exactly what is posted", async () => {
    const published = pull({
      upstream: {
        provider: "github",
        host: "GitHub",
        repository: "octo/demo",
        account: "aiko",
        number: 42,
        url: "https://github.com/octo/demo/pull/42",
        state: "open",
        error: null,
        stopped: null,
        auto: false,
      },
    });
    const fake = fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}`]: [
          json(
            200,
            pull({
              landing: landing({ next: "owner_publish" }),
              public_text: { title: PREVIEW.title, body: "Retain the result count." },
            }),
          ),
          json(200, published),
        ],
        [`GET ${P}/publish`]: json(200, PREVIEW),
        [`GET ${P}/checks`]: json(200, CHECKS),
        [`POST ${P}/publish`]: json(200, published),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const preview = await screen.findByRole("figure", { name: "What will be posted" });
    expect(within(preview).getByText(/Closes #7/)).toBeInTheDocument();
    expect(within(preview).getByText("Posted on GitHub as aiko-bot.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Merge" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "GitHub octo/demo#42" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Publish to GitHub" }));
    await waitFor(() => expect(fake.calls("POST", `${P}/publish`)).toHaveLength(1));
    expect(fake.calls("POST", `${P}/publish`)[0]?.body).toEqual({
      expected_head: HEAD,
      expected_base: BASE,
    });
    const upstreamLink = await screen.findByRole("link", { name: "GitHub octo/demo#42" });
    expect(upstreamLink.closest(".page-meta")).toBeInTheDocument();
    expect(upstreamLink).toHaveAttribute("href", "https://github.com/octo/demo/pull/42");
    expect(upstreamLink).toHaveAttribute("target", "_blank");
    expect(upstreamLink).toHaveAttribute("rel", "noopener noreferrer");
    expect(
      within(screen.getByRole("region", { name: "Publish to GitHub" })).queryByRole("link", {
        name: /octo\/demo#42/,
      }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByText(
        "Published. People review and merge it on GitHub; the merge is brought back here.",
      ),
    ).toBeInTheDocument();
  });

  it.each(["open", "closed", "merged"] as const)(
    "keeps the previously published PR in the heading when its state is %s",
    async (state) => {
      fakeApi(
        pullRoutes({
          [`GET ${P}`]: json(
            200,
            pull({
              state: state === "merged" ? "closed" : state,
              merged: state === "merged",
              upstream: {
                provider: "github",
                host: "GitHub",
                repository: "octo/previous",
                account: "aiko",
                number: 7,
                url: "https://github.com/octo/previous/pull/7",
                state,
                error: null,
                stopped: null,
                auto: false,
              },
            }),
          ),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      const link = await screen.findByRole("link", { name: "GitHub octo/previous#7" });
      expect(link.closest(".page-meta")).toBeInTheDocument();
      expect(link).toHaveAttribute("href", "https://github.com/octo/previous/pull/7");
    },
  );

  it("shows that the branch was pushed while the upstream PR has no URL", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}/publish`]: json(200, PREVIEW),
        [`GET ${P}`]: json(
          200,
          pull({
            upstream: {
              provider: "github",
              host: "GitHub",
              repository: "octo/demo",
              account: "aiko",
              number: null,
              url: null,
              state: "none",
              error: null,
              stopped: null,
              auto: false,
            },
          }),
        ),
        [`GET ${P}/checks`]: json(200, CHECKS),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    expect(await screen.findByText("branch pushed, pull request not opened yet")).toBeVisible();
    expect(screen.queryByRole("link", { name: /GitHub octo\/demo/ })).not.toBeInTheDocument();
  });

  it("does not publish when the author has no account there, and says where to set it", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}/publish`]: json(200, { ...PREVIEW, login: null }),
        [`GET ${P}/checks`]: json(200, CHECKS),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    expect(
      await screen.findByText("aiko has no GitHub account; set it under Members."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Publish to GitHub" })).toBeDisabled();
  });

  it("shows why sending to the host stopped and offers to publish directly", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}`]: json(
          200,
          pull({
            landing: landing({ next: "owner_publish" }),
            upstream: {
              provider: "github",
              host: "GitHub",
              repository: "octo/demo",
              account: "aiko",
              number: 42,
              url: "https://github.com/octo/demo/pull/42",
              state: "open",
              error: null,
              stopped: "The host refused the branch ticket/3: [rejected] (stale info).",
              auto: true,
            },
          }),
        ),
        [`GET ${P}/publish`]: json(200, PREVIEW),
        [`GET ${P}/checks`]: json(200, CHECKS),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Sending stopped: The host refused the branch ticket/3",
    );
    expect(screen.getByRole("button", { name: "Publish again to GitHub" })).toBeEnabled();
    expect(screen.getByText("published automatically")).toBeInTheDocument();
  });

  it.each([
    {
      repository: { ...UPSTREAM_REPOSITORY, auto_land: true },
      says: "This repository publishes it to GitHub automatically when its head checks, approvals and other landing conditions are met.",
    },
    {
      repository: { ...UPSTREAM_REPOSITORY, upstream: null, auto_land: true },
      says: "This repository merges it automatically when its head checks, approvals and other landing conditions are met.",
    },
  ])(
    "says that a repository landing automatically acts by itself: $says",
    async ({ repository, says }) => {
      fakeApi(
        pullRoutes({
          "GET /api/v1/repos/acme/demo": json(200, repository),
          [`GET ${P}/publish`]: json(200, PREVIEW),
          [`GET ${P}/checks`]: json(200, CHECKS),
        }),
      );
      renderApp("/workspaces/acme/repos/demo/pulls/3");
      expect(await screen.findByText(says)).toBeInTheDocument();
    },
  );

  it("says nothing of landing by itself when the repository does not", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}/publish`]: json(200, PREVIEW),
        [`GET ${P}/checks`]: json(200, CHECKS),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    expect(await screen.findByRole("button", { name: "Publish to GitHub" })).toBeInTheDocument();
    expect(screen.queryByText(/by itself/)).not.toBeInTheDocument();
    expect(screen.queryByText("published automatically")).not.toBeInTheDocument();
  });

  it("shows a check of the upstream host with its page there and its summary, without a Branvil job", async () => {
    const fake = fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}/publish`]: json(200, PREVIEW),
        [`GET ${P}/checks`]: json(200, {
          head_sha: HEAD,
          base_sha: BASE,
          behind_by: 0,
          checks: [
            {
              name: "github/test-windows (remainder)",
              status: "completed",
              conclusion: "failure",
              attempt_id: "github-41",
              details_url: "https://github.com/octo/demo/actions/runs/1/job/41",
              details: "test-windows (remainder): failure",
            },
          ],
          checks_expected: true,
          base_checks: 1,
          base_failure: null,
          required_names: [],
        }),
        "GET /api/v1/repos/acme/demo/jobs/github-41/log": json(200, {
          log: "boom on Windows",
          log_bytes: 15,
          truncated: false,
        }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    expect(
      await screen.findByText("Reason: test-windows (remainder): failure"),
    ).toBeInTheDocument();
    await user.click(
      screen.getByRole("button", { name: "Open check github/test-windows (remainder)" }),
    );
    const drawer = await screen.findByRole("dialog", { name: /github\/test-windows/ });
    expect(within(drawer).getByRole("link", { name: "Open on the host" })).toHaveAttribute(
      "href",
      "https://github.com/octo/demo/actions/runs/1/job/41",
    );
    expect(await within(drawer).findByText("boom on Windows")).toBeInTheDocument();
    expect(fake.calls("GET", "/api/v1/repos/acme/demo/jobs/github-41")).toHaveLength(0);
  });

  it.each([
    { kind: "unchanged", compose: (body: string) => body },
    { kind: "composed", compose: (body: string) => body.replace("!21", "#9") + "\n\nCloses #7" },
  ])("shows one $kind publication preview and edits the saved text", async ({ compose }) => {
    const public_text = { title: "Public title", body: "Follow-up to !21." };
    const rawText = { normalizer: (text: string) => text };
    let current = pull({ public_text });
    const fake = fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}`]: () => json(200, current),
        [`GET ${P}/publish`]: () =>
          json(200, {
            ...PREVIEW,
            title: current.public_text!.title,
            body: compose(current.public_text!.body),
          }),
        [`PATCH ${P}`]: (req) => {
          current = {
            ...current,
            ...(req.body as Partial<typeof current>),
            revision: current.revision + 1,
          };
          return json(200, current);
        },
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const preview = await screen.findByRole("figure", { name: "What will be posted" });
    const card = within(screen.getByRole("region", { name: "Publish to GitHub" }));
    expect(card.getAllByText(public_text.title, { exact: true })).toHaveLength(1);
    expect(card.getAllByText(compose(public_text.body), rawText)).toHaveLength(1);
    expect(within(preview).getByText("Posted on GitHub as aiko-bot.")).toBeVisible();
    if (compose(public_text.body) !== public_text.body) {
      expect(card.queryByText(public_text.body, { exact: true })).not.toBeInTheDocument();
    }
    const pencil = within(preview).getByRole("button", { name: "Edit public PR text" });
    await user.click(screen.getByRole("button", { name: "Edit the body" }));
    const description = within(screen.getByRole("region", { name: "Description" }));
    await user.type(description.getByRole("textbox"), "Team notes.");
    await user.click(description.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(description.queryByRole("textbox")).not.toBeInTheDocument());
    expect(within(preview).getByText(compose(public_text.body), rawText)).toBeInTheDocument();

    await user.click(pencil);
    expect(card.getByRole("textbox", { name: "Public title" })).toHaveValue(public_text.title);
    expect(
      card.queryByText(compose(public_text.body), { ...rawText, selector: "pre" }),
    ).not.toBeInTheDocument();
    expect(card.getByText("Posted on GitHub as aiko-bot.")).toBeVisible();
    const editor = card.getByRole("textbox", { name: "Public description" });
    expect(editor).toHaveValue(public_text.body);
    await user.clear(editor);
    await user.type(editor, "Explain the fix.");
    const save = card.getByRole("button", { name: "Save" });
    expect(save).toHaveAttribute("data-variant", "filled");
    expect(card.getByRole("button", { name: "Cancel" })).toHaveAttribute("data-variant", "default");
    await user.click(save);
    expect(
      await within(preview).findByText(compose("Explain the fix."), rawText),
    ).toBeInTheDocument();
    expect(fake.calls("PATCH", P).map((call) => call.body)).toEqual([
      { body: "Team notes.", revision: 1 },
      { public_text: { ...public_text, body: "Explain the fix." }, revision: 2 },
    ]);
  });

  it("keeps the saved text editable when the publication preview fails", async () => {
    const public_text = { title: "Public title", body: "Follow-up to !21." };
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}`]: json(200, pull({ public_text })),
        [`GET ${P}/publish`]: apiError(500, "internal", "Preview unavailable"),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const card = within(await screen.findByRole("region", { name: "Publish to GitHub" }));
    expect(await card.findByText("Preview unavailable")).toBeVisible();
    expect(card.getByText(public_text.title)).toBeVisible();
    expect(card.getByText(public_text.body)).toBeVisible();
    await user.click(card.getByRole("button", { name: "Edit public PR text" }));
    expect(card.getByRole("textbox", { name: "Public description" })).toHaveValue(public_text.body);
  });

  it("shows missing public text and the missing account warning without a composed draft", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo": UPSTREAM_REPO,
        [`GET ${P}`]: json(200, pull({ landing: landing({ next: "owner_publish" }) })),
        [`GET ${P}/publish`]: json(200, { ...PREVIEW, login: null }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    const card = within(await screen.findByRole("region", { name: "Publish to GitHub" }));
    expect(
      await card.findByText("aiko has no GitHub account; set it under Members."),
    ).toBeVisible();
    expect(card.getByText("Not provided")).toBeVisible();
    expect(card.queryByText(/Closes #7/)).not.toBeInTheDocument();
    expect(card.getByRole("button", { name: "Edit public PR text" })).toBeEnabled();
    expect(card.getByRole("button", { name: "Publish to GitHub" })).toBeDisabled();
  });

  it("opens a job's address as its pull request with the job's drawer, and closing it leaves the job's address", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo/pulls": json(200, { items: [pull()], next_cursor: null }),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/jobs/att_1");
    expect(await screen.findByRole("heading", { name: /Fix login/ })).toBeInTheDocument();
    const drawer = await screen.findByRole("dialog", { name: /test/ });
    expect(await within(drawer).findByText("test login ... FAILED")).toBeInTheDocument();
    await user.click(within(drawer).getByRole("button", { name: "Close" }));
    await waitFor(() =>
      expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/pulls/3"),
    );
    expect(
      within(document.querySelector(".page-crumb") as HTMLElement).getByRole("link", {
        name: "Repositories",
      }),
    ).toHaveAttribute("href", "/workspaces/acme/repos/demo");
  });

  it.each(["en", "ja"] as const)(
    "marks a rerun check and lists its job's attempts, each linked to its own page (%s)",
    async (language) => {
      const attempt = (id: string, n: number, conclusion: string, runner: string) => ({
        id,
        attempt: n,
        runner,
        status: "completed",
        conclusion,
        started_at: "2026-10-24T09:50:00Z",
        finished_at: "2026-10-24T09:53:12Z",
        url: "",
      });
      const job = (id: string, n: number, conclusion: string) => ({
        id,
        job: "test",
        attempt: n,
        sha: HEAD,
        status: "completed",
        conclusion,
        started_at: null,
        finished_at: null,
        details: null,
        artifact_names: [],
      });
      const attempts = json(200, [
        attempt("att_1", 1, "failure", "linux-runner"),
        attempt("att_2", 2, "success", "windows-runner"),
      ]);
      const fake = fakeApi(
        pullRoutes({
          "GET /api/v1/repos/acme/demo/pulls": json(200, { items: [pull()], next_cursor: null }),
          [`GET ${P}/checks`]: json(200, {
            ...CHECKS,
            checks: [
              {
                name: "test",
                status: "completed",
                conclusion: "success",
                attempt_id: "att_2",
                attempt: 2,
              },
            ],
          }),
          "GET /api/v1/repos/acme/demo/jobs/att_1": json(200, job("att_1", 1, "failure")),
          "GET /api/v1/repos/acme/demo/jobs/att_2": json(200, job("att_2", 2, "success")),
          "GET /api/v1/repos/acme/demo/jobs/att_1/attempts": attempts,
          "GET /api/v1/repos/acme/demo/jobs/att_2/attempts": attempts,
          "GET /api/v1/repos/acme/demo/jobs/att_2/log": json(200, {
            log: "second try",
            log_bytes: 10,
            truncated: false,
          }),
        }),
      );
      const words = dictionaries[language];
      const t = i18n.getFixedT(language, "repository");
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3", language);
      const row = await screen.findByRole("button", {
        name: words["ci.open"].replace("{{name}}", "test"),
      });
      expect(row).toHaveTextContent(t("ci.rerunAttempt", { attempt: 2 }));

      await user.click(row);
      const drawer = await screen.findByRole("dialog", { name: /test/ });
      expect(
        await within(drawer).findByText(t("ci.attemptOf", { attempt: 2, total: 2 })),
      ).toBeInTheDocument();
      expect(fake.calls("GET", "/api/v1/repos/acme/demo/jobs/att_2/attempts")).toHaveLength(1);
      expect(within(drawer).getByText("#2", { selector: "[aria-current]" })).toHaveAttribute(
        "aria-current",
        "true",
      );
      expect(within(drawer).queryByRole("link", { name: "#2" })).not.toBeInTheDocument();
      expect(within(drawer).getByText("windows-runner")).toBeInTheDocument();
      const previous = within(drawer).getByRole("link", { name: "#1" });
      expect(previous).toHaveAttribute("href", "/workspaces/acme/repos/demo/jobs/att_1");
      expect(previous.closest("li")).toHaveTextContent("linux-runner");

      // The previous attempt's own page shows it with its log.
      await user.click(previous);
      await waitFor(() =>
        expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/jobs/att_1"),
      );
      const first = await screen.findByRole("dialog", { name: /test/ });
      expect(
        await within(first).findByText(t("ci.attemptOf", { attempt: 1, total: 2 })),
      ).toBeInTheDocument();
      expect(await within(first).findByText("test login ... FAILED")).toBeInTheDocument();
      expect(within(first).getByRole("link", { name: "#2" })).toHaveAttribute(
        "href",
        "/workspaces/acme/repos/demo/jobs/att_2",
      );
    },
  );

  it("reads a job's attempts once more when checks change while their first answer is on its way", async () => {
    const attempt = (n: number, status: string, conclusion: string | null) => ({
      id: `att_${n}`,
      attempt: n,
      runner: null,
      status,
      conclusion,
      started_at: null,
      finished_at: null,
      url: "",
    });
    const first = [attempt(1, "completed", "failure")];
    let answer!: (value: ReturnType<typeof json>) => void;
    const job = "/api/v1/repos/acme/demo/jobs/att_1";
    const fake = fakeApi(
      pullRoutes({
        [`GET ${job}/attempts`]: [
          () =>
            new Promise<ReturnType<typeof json>>((resolve) => {
              answer = resolve;
            }),
          json(200, [...first, attempt(2, "queued", null)]),
        ],
      }),
    );
    const user = userEvent.setup();
    const { client } = renderApp("/workspaces/acme/repos/demo/pulls/3");
    await user.click(await screen.findByRole("button", { name: "Open check test" }));
    const drawer = await screen.findByRole("dialog", { name: /test/ });
    await waitFor(() => expect(answer).toBeTypeOf("function"));
    // A retry queued elsewhere, and the jobs it starts, are announced before the first answer,
    // which predates them: they make one more read once that answer has come.
    act(() => {
      for (let i = 0; i < 3; i++)
        applyChange({ kind: "check", path: "acme/demo", id: HEAD }, client);
    });
    await act(async () => answer(json(200, first)));
    expect(await within(drawer).findByRole("link", { name: "#2" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_2",
    );
    expect(within(drawer).getByText("Attempt 1 of 2")).toBeInTheDocument();
    // No further reads follow, one per change.
    await act(() => new Promise((resolve) => setTimeout(resolve, 50)));
    expect(fake.calls("GET", `${job}/attempts`)).toHaveLength(2);
    expect(fake.calls("GET", `${job}/log`)).toHaveLength(1);
  });

  it("shows a job's details when its attempts cannot be read", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo/jobs/att_1/attempts": apiError(503, "unavailable", "No list."),
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3");
    await user.click(await screen.findByRole("button", { name: "Open check test" }));
    const drawer = await screen.findByRole("dialog", { name: /test/ });
    expect(await within(drawer).findByText("No list.")).toBeInTheDocument();
    expect(within(drawer).getByText("exit code 101")).toBeInTheDocument();
    expect(await within(drawer).findByText("test login ... FAILED")).toBeInTheDocument();
  });

  it("opens a job of a commit no open pull request has on the commit's page", async () => {
    fakeApi(
      pullRoutes({
        "GET /api/v1/repos/acme/demo/pulls": json(200, { items: [], next_cursor: null }),
        [`GET /api/v1/repos/acme/demo/commits/${HEAD}`]: json(200, {
          sha: HEAD,
          message: "Try it",
          author: "aiko",
          authored_at: "2026-10-14T10:00:00.000Z",
          parents: [],
        }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/jobs/att_1");
    expect(await screen.findByRole("heading", { name: "Try it" })).toBeInTheDocument();
    expect(
      await within(await screen.findByRole("dialog", { name: /test/ })).findByText(
        "test login ... FAILED",
      ),
    ).toBeInTheDocument();
  });
});

describe.each(["en", "ja"] as const)("conflict guidance (%s)", (language) => {
  it.each([false, true])("follows landing when Checks disagrees (blocked=%s)", async (blocked) => {
    const files = ["a.py", "日本\n語.txt"];
    const conflict = { code: "conflict", message: "", jobs: [], files };
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(
          200,
          pull({
            landing: landing({
              next: blocked ? "conditions" : "owner_merge",
              blockers: blocked ? [conflict] : [],
              met: blocked ? [] : [{ ...conflict, files: [] }],
            }),
          }),
        ),
        [`GET ${P}/checks`]: json(200, { ...CHECKS, conflicts: blocked ? [] : files }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const t = i18n.getFixedT(language, "repository");
    const checks = within(await screen.findByRole("region", { name: t("pull.checks") }));
    await checks.findByText("test");
    const conditions = within(screen.getByRole("group", { name: t("landing.stop.conditions") }));
    const target = checks.queryByRole("link", { name: t("landing.viewConditions") });
    if (blocked) {
      expect(target).toBeInTheDocument();
      expect(
        conditions.getByText(
          (_, node) =>
            node?.textContent === t("landing.detail.conflict", { files: files.join(", ") }),
        ),
      ).toBeInTheDocument();
    } else {
      expect(target).not.toBeInTheDocument();
      expect(conditions.getByText(t("landing.met.conflict"))).toBeInTheDocument();
    }
  });
});

it.each([
  ["en", "No diff available. The branches have no common ancestor.", "No diff · No shared base"],
  ["ja", "共通の祖先がないため差分を表示できません。", "共通祖先なし・差分表示不可"],
] as const)(
  "explains unrelated branches and disables file actions (%s)",
  async (language, reason, summary) => {
    const message = "The head and base have no common ancestor. A diff is unavailable.";
    const files = vi.fn(() => json(422, { error: { code: "no_merge_base", message } }));
    fakeApi(
      pullRoutes({
        [`GET ${P}`]: json(
          200,
          pull({
            diff_error: "no_merge_base",
            changed_files: 0,
            landing: landing({
              next: "conditions",
              blockers: [{ code: "conflict", message, jobs: [], files: [] }],
            }),
          }),
        ),
        [`GET ${P}/files`]: files,
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    const t = i18n.getFixedT(language, "repository");
    expect(await screen.findByText(reason)).toBeVisible();
    expect(screen.queryByRole("button", { name: /file\(s\)|ファイル/ })).not.toBeInTheDocument();
    const conditions = within(screen.getByRole("group", { name: t("landing.stop.conditions") }));
    expect(conditions.getByText(summary)).toBeVisible();
    expect(conditions.queryByText(/Conflicting files|衝突したファイル/)).not.toBeInTheDocument();
    expect(
      conditions.queryByRole("button", { name: t("landing.viewFiles") }),
    ).not.toBeInTheDocument();
    const file = await screen.findByRole("button", { name: "src/login.rs:12" });
    expect(file).toBeDisabled();
    expect(file).toHaveAttribute("title", reason);
    expect(files).not.toHaveBeenCalled();
  },
);

it.each(["repository", "members", "open pulls"])(
  "recovers from unavailable %s on retry",
  async (resource) => {
    const repo = "/api/v1/repos/acme/demo";
    const job = resource === "open pulls";
    const path = job ? repo + "/pulls" : resource === "members" ? "/api/v1/members" : repo;
    const routes = pullRoutes();
    const success = job
      ? json(200, { items: [pull()], next_cursor: null })
      : resource === "members"
        ? json(200, {
            items: [
              { name: "ken", display_name: "Ken", kind: "agent", accounts: [], reviewers: [] },
            ],
            next_cursor: null,
          })
        : routes["GET /api/v1/repos/acme/demo"];
    let failed = true;
    const api = fakeApi({
      ...routes,
      [`GET ${repo}/jobs/att_1`]: json(200, {
        id: "att_1",
        job: "test",
        sha: HEAD,
        status: "completed",
        conclusion: "success",
        artifact_names: [],
      }),
      [`GET ${path}`]: () => (failed ? apiError(503, "unavailable", "Read failed") : success),
    });
    renderApp("/workspaces/acme/repos/demo/" + (job ? "jobs/att_1" : "pulls/3"));
    expect(await screen.findByText("Read failed")).toBeVisible();
    if (job) expect(api.requests.some((r) => r.path.includes("/commits/"))).toBe(false);
    failed = false;
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    if (job) {
      expect(await screen.findByRole("heading", { name: "!3 Fix login" })).toBeVisible();
    } else {
      const reviewers = await screen.findByRole("button", { name: /^Reviewers:/ });
      if (resource === "members") {
        await userEvent.click(reviewers);
        await screen.findByRole("menuitem", { name: /^ken/i });
      }
    }
    expect(screen.queryByText("Read failed")).not.toBeInTheDocument();
  },
);
