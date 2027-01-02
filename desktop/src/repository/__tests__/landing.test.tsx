import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Landing, LandingCondition, LandingNext, Repository } from "../api/types";
import { dictionaries } from "../test/words";
import { apiError, fakeApi, json, renderApp, SESSION } from "../test/fakeApi";
import { BASE, HEAD, landing, pull } from "./fixtures";

const P = "/api/v1/repos/acme/demo/pulls/3";
const REPO: Repository = {
  path: "acme/demo",
  default_branch: "main",
  clone_url: "",
  protected_branches: ["main"],
  responder: { member: "aiko", chosen: false },
  required_approvals: 1,
  auto_land: false,
  hold_while_failing: true,
  review_rounds: 3,
  ci_network: false,
  labels: [],
  archived: false,
  revision: 1,
  upstream: {
    provider: "github",
    host: "GitHub",
    repository: "example/demo",
    url: "https://github.com/example/demo",
    reader: { member: "agent", chosen: false },
    following: { tip: BASE, checked_at: null, error: null, stopped: null },
  },
};
const PREVIEW = {
  host: "GitHub",
  repository: "example/demo",
  head: "topic",
  base: "main",
  title: "Change",
  body: "",
  account: "agent",
  login: "agent-bot",
};
function routes(l: Landing | null, extra: Parameters<typeof fakeApi>[0] = {}) {
  const p = pull({ landing: l, author: "agent" });
  return {
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": json(200, {
      items: [{ name: "acme", lanes: [] }],
      next_cursor: null,
    }),
    "GET /api/v1/admin/diagnostics": json(200, {}),
    "GET /api/v1/members": json(200, { items: [], next_cursor: null }),
    "GET /api/v1/repos": json(200, { items: [REPO], next_cursor: null }),
    "GET /api/v1/repos/acme/demo": json(200, REPO),
    "GET /api/v1/repos/acme/demo/pulls": json(200, { items: [p], next_cursor: null }),
    "GET /api/v1/repos/acme/demo/landing": json(200, { items: l ? [l] : [] }),
    "GET /api/v1/repos/acme/demo/branches/main": json(200, { name: "main", sha: BASE }),
    [`GET /api/v1/repos/acme/demo/commits/${BASE}/checks`]: json(200, {
      sha: BASE,
      checks: [],
      checks_expected: false,
    }),
    [`GET ${P}`]: json(200, p),
    [`GET ${P}/checks`]: json(200, {
      head_sha: HEAD,
      base_sha: BASE,
      behind_by: 2,
      checks: [{ name: "test", status: "completed", conclusion: "success" }],
      checks_expected: true,
      base_checks: 1,
      base_failure: null,
      required_names: [],
    }),
    [`GET ${P}/activity`]: json(200, { comments: [], reviews: [], threads: [] }),
    [`GET ${P}/threads`]: json(200, { items: [], next_cursor: null }),
    [`GET ${P}/publish`]: json(200, PREVIEW),
    ...extra,
  };
}

describe("independent landing", () => {
  const words = dictionaries.ja;
  const condition = (code: string, extra: Partial<LandingCondition> = {}): LandingCondition => ({
    code,
    message: `Server ${code}`,
    jobs: [],
    files: [],
    ...extra,
  });
  const listed = (number: number, l: Landing) =>
    pull({
      number,
      label: `!${number}`,
      url: `${window.location.origin}/workspaces/acme/repos/demo/pulls/${number}`,
      landing: l,
    });
  const held = (assignee: string | null) => condition("held", { held: { number: 42, assignee } });
  it.each([
    { assignee: "pat", host_url: "https://example.test/pulls/3", responsible: "担当 pat" },
    { assignee: null, host_url: null, responsible: "担当なし" },
  ])(
    "links the repair ticket during a hold ($responsible)",
    async ({ assignee, host_url, responsible }) => {
      fakeApi(routes(landing({ next: "conditions", host_url, blockers: [held(assignee)] })));
      renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
      const journey = within(await journeyRegion());
      expect(journey.getByRole("link", { name: "修復チケット #42 を開く" })).toHaveAttribute(
        "href",
        "/workspaces/acme/repos/demo/tickets/42",
      );
      expect(
        journey.getByText(new RegExp(`保留中.*修復 #42、${responsible}.*確認が通ると`)),
      ).toBeVisible();
      expect(journey.queryByText(/GitHub ではマージできます/) !== null).toBe(!!host_url);
    },
  );

  const required = condition("head_checks", { jobs: ["build", "test", "missing", "lint", "docs"] });
  const checks = json(200, {
    head_sha: HEAD,
    base_sha: BASE,
    checks_expected: true,
    required_names: required.jobs,
    checks: [
      { name: "build", status: "completed", conclusion: "failure" },
      { name: "test", status: "in_progress" },
      { name: "lint", status: "completed", conclusion: "success" },
      {
        name: "docs",
        status: "completed",
        conclusion: "skipped",
        path_skip: { reason: "paths", paths: [], bases: [] },
      },
    ],
  });
  it("groups unmet and met conditions, summarizes required checks and puts reviewers with approvals", async () => {
    const l = landing({
      next: "conditions",
      blockers: [required, condition("unanswered")],
      met: [
        condition("draft"),
        condition("conflict"),
        condition("approvals", { count: 1, required: 1 }),
      ],
    });
    fakeApi(
      routes(l, {
        [`GET ${P}`]: json(
          200,
          pull({
            landing: l,
            unanswered: [{ kind: "comment", id: "question", author: "pat" }],
            review_states: [
              { member: "lee", requested: false, verdict: "approve", outdated: false },
            ],
          }),
        ),
        [`GET ${P}/checks`]: checks,
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const journey = within(await journeyRegion());
    expect(journey.getByText("5 件中 3 件を満たしています")).toBeInTheDocument();
    const group = journey.getByRole("group", { name: "条件" });
    const [left, met] = within(group).getAllByRole("list");
    expect(await within(left!).findByText("失敗 1 · 未実行 1 · 実行中 1 · 確認中 2")).toBeVisible();
    expect(within(left!).getByText("必須チェック")).toBeVisible();
    expect(within(left!).getAllByRole("img", { name: "まだです" })).toHaveLength(2);
    expect(within(left!).getByRole("link", { name: "pat のコメント" })).toHaveAttribute(
      "href",
      "#question",
    );
    expect(within(met!).getAllByRole("img", { name: "満たしています" })).toHaveLength(3);
    const approvals = within(met!).getByText("承認：1 / 1").closest("li")!;
    expect(within(approvals).getByRole("button", { name: /レビュアー.*lee/ })).toBeVisible();
    expect(group).not.toHaveTextContent("Server");
  });

  it("shows the hold and detailed blockers in the PR list", async () => {
    const blocked = landing({
      next: "conditions",
      blockers: [
        condition("conflict", { files: ["app.ts"] }),
        required,
        condition("approvals", { count: 0, required: 1 }),
        condition("host_failed", { jobs: ["deploy"] }),
      ],
    });
    const items = [
      listed(3, blocked),
      listed(4, landing({ next: "conditions", blockers: [held(null)] })),
    ];
    fakeApi(
      routes(blocked, {
        "GET /api/v1/repos/acme/demo/pulls": json(200, { items, next_cursor: null }),
        [`GET ${P}/checks`]: checks,
      }),
    );
    renderApp("/workspaces/acme/repos/demo", "ja");
    const row = async (number: number) =>
      within(await screen.findByRole("row", { name: `acme/demo !${number} Fix login` }));
    const blockedRow = await row(3);
    const details =
      "衝突したファイル：app.ts / build · 失敗 / test · 実行中 / missing · 未実行 / lint · 確認中 / docs · 確認中 / 承認：0 / 1 / 失敗したホストのジョブ：deploy";
    const summary = blockedRow.getByText("衝突、必須チェック、承認、ホストのチェック失敗");
    await waitFor(() => expect(summary).toHaveAttribute("title", details));
    expect(blockedRow.getByText("条件待ち").closest("[title]")).toHaveAttribute("title", details);
    expect((await row(4)).getByText("保留中（main の失敗）")).toHaveAttribute(
      "title",
      expect.stringContaining("修復 #42、担当なし"),
    );
    expect(blockedRow.getByText("条件待ち").closest("[title]")).toHaveStyle({
      "--badge-color": "var(--color-danger-text)",
    });
    expect((await row(4)).getByText("条件待ち").closest("[title]")).toHaveStyle({
      "--badge-color": "var(--color-warning-text)",
    });
  });

  it("marks a failed automatic merge on a feature base without a host step", async () => {
    const l = landing({ next: "owner_fix_auto", host_url: null });
    fakeApi(
      routes(l, {
        "GET /api/v1/repos/acme/demo": json(200, { ...REPO, auto_land: true }),
        [`GET ${P}`]: json(200, pull({ base: "ticket/parent", landing: l })),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const journey = within(await screen.findByRole("region", { name: /ticket\/parent/ }));
    const merge = journey.getByText("マージ", { selector: "li" });
    expect(merge).toHaveAttribute("aria-current", "step");
    expect(merge).toHaveAttribute("data-state", "failed");
    expect(journey.queryByText("GitHub", { selector: "li" })).not.toBeInTheDocument();
  });

  it("shows all three ready PRs as ready to merge in the list", async () => {
    const items = [1, 2, 3].map((number) => listed(number, landing({ next: "owner_merge_host" })));
    fakeApi(
      routes(items[0]!.landing, {
        "GET /api/v1/repos/acme/demo/pulls": json(200, { items, next_cursor: null }),
      }),
    );
    renderApp("/workspaces/acme/repos/demo", "ja");
    expect(
      await screen.findAllByText(
        words["landing.badge.owner_merge_host"].replace("{{host}}", "GitHub"),
      ),
    ).toHaveLength(3);
  });
  it.each([
    "publishing",
    "owner_publish",
    "host_checks",
    "owner_merge_host",
    "following",
    "owner_fix_following",
    "host_closed",
    "owner_fix_auto",
    "auto_merge",
    "owner_merge",
  ] as Exclude<LandingNext, "conditions">[])("shows the next action for %s", async (next) => {
    const local = next === "auto_merge" || next === "owner_merge";
    const repo = {
      ...REPO,
      upstream: local ? null : REPO.upstream,
      auto_land: next === "auto_merge" || next === "owner_fix_auto" || next === "publishing",
    };
    const published = !local && !["owner_fix_auto", "owner_publish", "publishing"].includes(next);
    fakeApi(
      routes(landing({ next, host_url: published ? "https://example.test/pulls/3" : null }), {
        "GET /api/v1/repos/acme/demo": json(200, repo),
      }),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const journey = await screen.findByRole("region", {
      name: words["landing.journey"].replace("{{base}}", "main"),
    });
    expect(
      within(journey).getByText("条件", { selector: "li" }).closest("ol")?.children,
    ).toHaveLength(local ? 3 : 4);
    if (next === "auto_merge") {
      const merge = within(journey).getByText("マージ", { selector: "li" });
      expect(merge).toHaveAttribute("aria-current", "step");
      expect(merge).toHaveAttribute("data-state", "now");
    }
    expect(
      within(journey).getByText(
        words[`landing.next.${next}`]
          .replaceAll("{{host}}", "GitHub")
          .replaceAll("{{base}}", "main"),
      ),
    ).toBeInTheDocument();
  });
  const journeyRegion = () =>
    screen.findByRole("region", { name: words["landing.journey"].replace("{{base}}", "main") });
  it.each([
    ["owner_merge_host", "landing.mergeOnHost", "filled"],
    ["host_checks", "landing.action", "default"],
  ] as const)("opens the host for %s with the %s button", async (next, key, variant) => {
    fakeApi(routes(landing({ next })));
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const journey = within(await journeyRegion());
    if (next === "owner_merge_host") {
      expect(journey.getByText("GitHub", { selector: "li" })).toHaveAttribute("data-state", "done");
      const merge = journey.getByText("マージ", { selector: "li" });
      expect(merge).toHaveAttribute("aria-current", "step");
      expect(merge).toHaveAttribute("data-state", "turn");
    }
    const link = journey.getByRole("link", {
      name: words[key].replace("{{host}}", "GitHub"),
    });
    expect(link).toHaveAttribute("href", "https://example.test/pulls/3");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("data-variant", variant);
  });
  it.each<{ next: LandingNext; blockers: Landing["blockers"] }>([
    { next: "host_closed", blockers: [] },
    {
      next: "conditions",
      blockers: [{ code: "already_in_base", message: "", jobs: [], files: [] }],
    },
  ])(
    "closes the pull request from the journey and shows the error there ($next)",
    async ({ next, blockers }) => {
      const fake = fakeApi(
        routes(landing({ next, blockers }), {
          [`POST ${P}/close`]: apiError(409, "conflict", "Could not close."),
        }),
      );
      const user = userEvent.setup();
      renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
      const journey = await journeyRegion();
      const close = within(journey).getByRole("button", { name: words["pull.close"] });
      await user.click(close);
      const error = await within(journey).findByRole("alert");
      expect(error).toHaveTextContent("Could not close.");
      expect(close.nextElementSibling).toBe(error);
      expect(fake.calls("POST", `${P}/close`)).toHaveLength(1);
    },
  );
  it.each(["en", "ja"] as const)("translates conflict details (%s)", async (language) => {
    const words = dictionaries[language];
    fakeApi(
      routes(
        landing({
          next: "conditions",
          blockers: [
            {
              code: "conflict",
              message: "Merge main into topic and resolve README.md",
              files: ["README.md"],
              jobs: [],
            },
          ],
        }),
      ),
    );
    renderApp("/workspaces/acme/repos/demo/pulls/3", language);
    expect(
      await screen.findByText(words["landing.detail.conflict"].replace("{{files}}", "README.md")),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("Merge main into topic and resolve README.md"),
    ).not.toBeInTheDocument();
    expect(screen.getByText(words["landing.blocker.conflict"])).toBeInTheDocument();
  });
  it.each(["public_text_missing", "public_text_hub_links"] as const)(
    "links the publication blocker %s to the card where the text is edited",
    async (code) => {
      const blocker = { code, message: "", jobs: [], files: [] };
      fakeApi(routes(landing({ next: "conditions", blockers: [blocker] })));
      renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
      const card = await screen.findByRole("region", {
        name: words["publish.title"].replace("{{host}}", "GitHub"),
      });
      expect(screen.getByText(words[`landing.detail.${code}`])).toBeInTheDocument();
      const link = screen.getByRole("link", {
        name: words["publish.title"].replace("{{host}}", "GitHub"),
      });
      expect(link).toHaveAttribute("href", `#${card.id}`);
      expect(
        within(card).getByRole("button", {
          name: words["publish.submit"].replace("{{host}}", "GitHub"),
        }),
      ).toBeDisabled();
    },
  );

  it("saves the public title and body while keeping the internal text", async () => {
    const l = landing({ next: "conditions" });
    const p = pull({ landing: l, author: SESSION.me.name, body: "Internal review notes" });
    const public_text = {
      title: "Improve search results",
      body: "Keep the result count up to date.",
    };
    const updated = { ...p, public_text, revision: p.revision + 1 };
    const fake = fakeApi(
      routes(l, {
        [`GET ${P}`]: [json(200, p), json(200, updated)],
        [`PATCH ${P}`]: json(200, updated),
        [`GET ${P}/publish`]: [json(200, PREVIEW), json(200, { ...PREVIEW, ...public_text })],
      }),
    );
    const user = userEvent.setup();
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    await user.click(await screen.findByRole("button", { name: words["publish.editPublicText"] }));
    const card = screen.getByRole("region", {
      name: words["publish.title"].replace("{{host}}", "GitHub"),
    });
    const save = within(card).getByRole("button", { name: words["common.save"] });
    expect(save).toBeDisabled();
    await user.type(
      within(card).getByRole("textbox", { name: words["publish.publicTitle"] }),
      public_text.title,
    );
    await user.type(
      within(card).getByRole("textbox", { name: words["publish.publicBody"] }),
      public_text.body,
    );
    await user.click(save);
    await waitFor(() =>
      expect(fake.calls("PATCH", P)[0]?.body).toEqual({ public_text, revision: p.revision }),
    );
    expect(await within(card).findByText(public_text.body)).toBeInTheDocument();
    expect(screen.getByText(p.body)).toBeInTheDocument();
  });

  it("offers direct publication when sending stopped", async () => {
    const l = landing({ next: "owner_publish" });
    const p = pull({
      landing: l,
      upstream: {
        provider: "github",
        repository: "example/demo",
        account: "agent",
        number: 4,
        url: "https://host.test/pull/4",
        state: "open",
        host: "GitHub",
        stopped: "host refused",
        error: null,
        auto: false,
      },
    });
    fakeApi(routes(l, { [`GET ${P}`]: json(200, p) }));
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const button = await screen.findByRole("button", {
      name: words["publish.again"].replaceAll("{{host}}", "GitHub"),
    });
    expect(button).toBeEnabled();
    for (const alert of screen.getAllByRole("alert"))
      expect(alert).not.toHaveTextContent(/検問|Resume landing/);
    expect(
      screen.queryByRole("button", { name: /Resume landing|検問の列に戻す/ }),
    ).not.toBeInTheDocument();
  });
});
