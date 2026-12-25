import i18n from "../../i18n";
import { QueryClientProvider } from "@tanstack/react-query";
import { createQueryClient } from "../query/hooks";
import { keys } from "../query/keys";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { theme } from "../../ui/theme";
import { TestMantineProvider } from "../../test/TestMantineProvider";
import { describe, expect, it } from "vitest";
import type { Check, Landing, LandingNext, Repository } from "../api/types";
import { dictionaries } from "../test/words";
import { JourneyBadge, LandingJourney, whereabouts } from "../views/pull/LandingStatus";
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
  hold_while_failing: false,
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
  /** A count of required checks in one state, as the journey summarizes them. */
  const checkCount = (count: number, state: string) =>
    words["landing.checkCount"]
      .replace("{{count}}", String(count))
      .replace("{{state}}", words[`landing.check.${state}` as keyof typeof words]);
  const conditionsBadge = () =>
    screen.getByText(words["landing.badge.conditions"]).closest(".mantine-Badge-root");
  /** The badge of unmet requirements, after checking that every one is named under it. */
  const unmet = (...codes: string[]) => {
    const names = codes.map((code) => words[`landing.blocker.${code}` as keyof typeof words]);
    const summary = screen.getByText(names.join(words["landing.badge.and"]));
    expect(summary).toHaveAttribute("data-truncate", "end");
    return conditionsBadge();
  };
  function component(
    next: LandingNext,
    blockers: Landing["blockers"] = [],
    journey = false,
    repo = REPO,
    checks: Partial<Check>[] = [
      { name: "test", status: "in_progress" },
      { name: "rust-test", status: "completed", conclusion: "failure" },
      { name: "passed", status: "completed", conclusion: "success" },
    ],
  ) {
    const p = pull({
      landing: landing({ next, blockers }),
      unanswered: blockers.some((b) => b.code === "unanswered")
        ? [{ kind: "comment", id: "question", author: "reviewer" }]
        : [],
    });
    const client = createQueryClient();
    client.setQueryData(keys.pullPart(p.repository, p.number, "checks"), {
      head_sha: HEAD,
      checks,
    });
    void i18n.changeLanguage("ja");
    return render(
      <QueryClientProvider client={client}>
        <TestMantineProvider theme={theme}>
          {journey ? (
            <LandingJourney pull={p} repo={repo} />
          ) : (
            <JourneyBadge pull={p} repo={repo} load={false} />
          )}
        </TestMantineProvider>
      </QueryClientProvider>,
    );
  }
  it.each(
    [false, true].flatMap((published) =>
      ["aiko", null].map((assignee) => ({ published, assignee })),
    ),
  )(
    "shows the repair link and hold (published=$published, assignee=$assignee)",
    ({ published, assignee }) => {
      const blockers = [
        {
          code: "held",
          message: "Repair #42; assignee: aiko.",
          held: { number: 42, assignee },
          files: [],
          jobs: [],
        },
      ];
      const p = pull({
        landing: landing({
          next: "conditions",
          blockers,
          host_url: published ? "https://host.test/pr/1" : null,
        }),
      });
      void i18n.changeLanguage("ja");
      render(
        <QueryClientProvider client={createQueryClient()}>
          <TestMantineProvider theme={theme}>
            <LandingJourney pull={p} repo={REPO} />
            <JourneyBadge pull={p} repo={REPO} load={false} />
          </TestMantineProvider>
        </QueryClientProvider>,
      );
      expect(
        screen.getByRole("link", {
          name: "修復チケット #42 を開く",
        }),
      ).toHaveAttribute("href", "/workspaces/acme/repos/demo/tickets/42");
      const detail = words[assignee ? "landing.held" : "landing.heldUnassigned"]
        .replace("{{number}}", "42")
        .replace("{{name}}", assignee ?? "");
      const notice = assignee
        ? detail
        : "保留中：main の確認が失敗しています（修復 #42、担当なし）。main の確認が通ると、保留が解けます。";
      expect(screen.getByText(notice)).toBeInTheDocument();
      expect(conditionsBadge()).toHaveAttribute("title", detail);
      expect(screen.queryByText(blockers[0]!.message)).not.toBeInTheDocument();
      const caution = words["landing.heldPublished"].replace("{{host}}", "GitHub");
      expect(screen.queryByText(caution) !== null).toBe(published);
      expect(conditionsBadge()).toHaveStyle({
        "--badge-color": "var(--color-warning-text)",
      });
    },
  );
  it("marks a failed local automatic merge at the merge step", () => {
    const { container } = component("owner_fix_auto", [], true, { ...REPO, upstream: null });
    expect(container.querySelector('[data-stop="merge"]')).toHaveAttribute("data-state", "failed");
    expect(container.querySelector('[data-stop="merge"] .lucide-x')).not.toBeNull();
    expect(container.querySelector('[data-stop="host"]')).toBeNull();
  });
  it("names each unmet condition above its detail", () => {
    component(
      "conditions",
      [
        {
          code: "approvals",
          count: 0,
          required: 1,
          message: "Two approvals required",
          jobs: [],
          files: [],
        },
        { code: "head_checks", message: "test is running", jobs: ["test"], files: [] },
      ],
      true,
    );
    // Approvals are named with their count.
    expect(screen.getByText("承認：0 / 1")).toBeInTheDocument();
    expect(screen.queryByText("Two approvals required")).not.toBeInTheDocument();
    expect(screen.getByText(words["landing.blocker.head_checks"])).toBeInTheDocument();
    // Required checks are counted by state, however many there are.
    expect(screen.getByText(checkCount(1, "running"))).toBeInTheDocument();
    expect(screen.queryByText(/^test · /)).not.toBeInTheDocument();
    expect(screen.queryByText("test is running")).not.toBeInTheDocument();
  });
  it("lists unmet conditions on one row and met ones on the next, and puts reviewers in approvals", () => {
    const condition = (code: string, extra = {}) => ({
      code,
      message: `Server ${code}`,
      jobs: [],
      files: [],
      ...extra,
    });
    const p = pull({
      landing: landing({
        next: "conditions",
        blockers: [condition("head_checks"), condition("conflict")],
        met: [
          condition("approvals", { count: 1, required: 1 }),
          ...["draft", "unanswered"].map((code) => condition(code)),
        ],
      }),
    });
    void i18n.changeLanguage("ja");
    render(
      <QueryClientProvider client={createQueryClient()}>
        <TestMantineProvider theme={theme}>
          <LandingJourney pull={p} repo={REPO} reviewers={<button>reviewers</button>} />
        </TestMantineProvider>
      </QueryClientProvider>,
    );
    // The conditions stop counts what is met.
    const stop = document.querySelector<HTMLElement>('[data-stop="conditions"]')!;
    expect(
      within(stop).getByText(
        words["landing.conditionsMet"].replace("{{count}}", "3").replace("{{total}}", "5"),
      ),
    ).toBeInTheDocument();
    const rows = within(
      screen.getByRole("group", { name: words["landing.stop.conditions"] }),
    ).getAllByRole("list");
    expect(rows.map((row) => within(row).getAllByRole("listitem").length)).toEqual([2, 3]);
    const items = rows.flatMap((row) => within(row).getAllByRole("listitem"));
    const marks = items.map((li) => within(li).getByRole("img").getAttribute("aria-label"));
    const unmetMark = words["landing.condition.unmet"];
    const metMark = words["landing.condition.met"];
    expect(marks).toEqual([unmetMark, unmetMark, metMark, metMark, metMark]);
    expect(items.map((li) => li.querySelector("p")?.textContent)).toEqual([
      words["landing.blocker.head_checks"],
      words["landing.blocker.conflict"],
      "承認：1 / 1",
      words["landing.met.draft"],
      words["landing.met.unanswered"],
    ]);
    expect(within(items[2]!).getByRole("button", { name: "reviewers" })).toBeInTheDocument();
    for (const li of items) expect(li.textContent).not.toContain("Server");
  });
  it("uses structured values for every blocker in the journey and badge", () => {
    const blockers = [
      {
        code: "head_checks",
        message: "Server checks",
        jobs: ["rust-test", "test", "missing"],
        files: [],
      },
      {
        code: "approvals",
        message: `Approvals of ${HEAD}`,
        count: 0,
        required: 1,
        jobs: [],
        files: [],
      },
      { code: "unanswered", message: "Server unanswered", jobs: [], files: [] },
      { code: "conflict", message: "Server conflict", jobs: [], files: ["README.md"] },
      { code: "host_failed", message: "Server host", jobs: ["build"], files: [] },
      { code: "code_scanning", message: "Server scan", jobs: ["#7 go/x a.go:3"], files: [] },
      ...["draft", "already_in_base", "publish_requirements", "checking"].map((code) => ({
        code,
        message: `Server ${code}`,
        jobs: [],
        files: [],
      })),
    ];
    const checkDetails = [
      `rust-test · ${words["landing.check.failure"]}`,
      `test · ${words["landing.check.running"]}`,
      `missing · ${words["landing.check.missing"]}`,
    ];
    const expected = [
      "承認：0 / 1",
      words["landing.unanswered"],
      words["landing.detail.conflict"].replace("{{files}}", "README.md"),
      words["landing.detail.host_failed"].replace("{{jobs}}", "build"),
      words["landing.detail.code_scanning"].replace("{{jobs}}", "#7 go/x a.go:3"),
      ...["draft", "already_in_base", "publish_requirements", "checking"].map(
        (code) => words[`landing.detail.${code}` as keyof typeof words],
      ),
    ];
    const journey = component("conditions", blockers, true);
    // The journey counts the checks by state, failures first; the badge's title names each.
    const summary = [
      checkCount(1, "failure"),
      checkCount(1, "missing"),
      checkCount(1, "running"),
    ].join(" · ");
    for (const text of [summary, ...expected]) expect(screen.getByText(text)).toBeInTheDocument();
    expect(
      screen.getByRole("link", {
        name: words["landing.statement.comment"].replace("{{author}}", "reviewer"),
      }),
    ).toHaveAttribute("href", "#question");
    expect(journey.container.textContent).not.toContain(HEAD);
    expect(journey.container.textContent).not.toContain("passed");
    for (const b of blockers) expect(journey.container.textContent).not.toContain(b.message);
    journey.unmount();
    component("conditions", blockers);
    expect(unmet(...blockers.map((b) => b.code))).toHaveAttribute(
      "title",
      [...checkDetails, ...expected].join(" / "),
    );
  });
  it.each([true, false])(
    "shows server-unmet successes and skips as checking (journey=%s)",
    (journey) => {
      const checks: Check[] = [
        { name: "success", status: "completed", conclusion: "success", runner: null },
        {
          name: "reused",
          status: "completed",
          conclusion: "success",
          runner: null,
          reused_from: { attempt_id: "previous", sha: BASE, basis: "paths" },
        },
        ...(["paths", "post_merge"] as const).map((reason) => ({
          name: reason,
          status: "completed" as const,
          conclusion: "skipped" as const,
          runner: null,
          path_skip: { reason, paths: [], bases: [] },
        })),
      ];
      const blockers = [
        {
          code: "head_checks",
          message: "Server detail",
          jobs: checks.map((c) => c.name),
          files: [],
        },
      ];
      component("conditions", blockers, journey, REPO, checks);
      const expected = checks.map((c) => `${c.name} · ${words["landing.check.checking"]}`);
      if (journey) {
        expect(screen.getByText(checkCount(checks.length, "checking"))).toBeInTheDocument();
        for (const key of ["success", "pathsSkipped", "postMergeSkipped"] as const) {
          expect(
            screen.queryByText(new RegExp(`· ${words[`landing.check.${key}`]}$`)),
          ).not.toBeInTheDocument();
        }
      } else {
        expect(unmet("head_checks")).toHaveAttribute("title", expected.join(" / "));
      }
    },
  );
  it.each([
    ["owner_merge_host", "warning"],
    ["owner_merge", "warning"],
    ["owner_publish", "warning"],
    ["owner_fix_auto", "danger"],
    ["owner_fix_following", "danger"],
    ["publishing", "neutral"],
    ["host_checks", "neutral"],
    ["auto_merge", "neutral"],
    ["following", "neutral"],
    ["host_closed", "neutral"],
  ] as const)("gives %s its badge and %s color", (next, color) => {
    component(next);
    const text = words[`landing.badge.${next}`]
      .replaceAll("{{host}}", "GitHub")
      .replaceAll("{{base}}", "main");
    expect(screen.getByText(text).closest(".mantine-Badge-root")).toHaveStyle({
      "--badge-color":
        color === "neutral" ? "var(--color-text-subtle)" : `var(--color-${color}-text)`,
    });
  });
  it.each([
    "draft",
    "already_in_base",
    "conflict",
    "publish_requirements",
    "head_checks",
    "approvals",
    "unanswered",
    "host_failed",
    "code_scanning",
    "checking",
  ] as const)("names the %s blocker", (code) => {
    component("conditions", [
      { code, message: "Server detail", count: 0, required: 1, jobs: [], files: [] },
    ]);
    const badge = unmet(code);
    expect(badge?.getAttribute("title")).not.toContain("Server detail");
    expect(badge?.getAttribute("title")).not.toContain("landing.");
    expect(badge).toHaveStyle({
      "--badge-color": ["conflict", "host_failed", "code_scanning"].includes(code)
        ? "var(--color-danger-text)"
        : "var(--color-text-subtle)",
    });
  });
  it("names every unmet condition under the badge and keeps every detail in both titles", () => {
    component("conditions", [
      { code: "approvals", count: 0, required: 1, message: "Needs approval", jobs: [], files: [] },
      { code: "conflict", message: "Resolve conflict", jobs: [], files: [] },
    ]);
    const badge = unmet("approvals", "conflict");
    const title = `承認：0 / 1 / ${words["landing.detail.conflict"].replace("{{files}}", "")}`;
    expect(badge).toHaveAttribute("title", title);
    const summary = document.querySelector(".unmet-requirements");
    expect(summary).toHaveAttribute("data-size", "xs");
    expect(summary).toHaveAttribute("title", title);
    expect(badge).toHaveStyle({ "--badge-color": "var(--color-danger-text)" });
  });
  it("shows the same short state while requirements are not known yet", () => {
    component("conditions");
    expect(conditionsBadge()).toBeInTheDocument();
    expect(document.querySelector(".unmet-requirements")).toBeNull();
  });
  it.each(["owner_merge_host", "conditions", "owner_fix_auto"] as const)(
    "restores journey icons for %s",
    (next) => {
      const { container } = component(next, [], true);
      const states =
        next === "owner_merge_host"
          ? ["done", "done", "turn", "todo"]
          : next === "conditions"
            ? ["now", "todo", "todo", "todo"]
            : ["done", "failed", "todo", "todo"];
      const stops = [...container.querySelectorAll(".journey-stop")];
      expect(stops.map((s) => s.getAttribute("data-state"))).toEqual(states);
      for (const [i, stop] of stops.entries()) {
        expect(stop.querySelector(".journey-dot svg")).not.toBeNull();
        if (states[i] === "done") expect(stop.querySelector(".lucide-check")).not.toBeNull();
      }
      const heading = container.querySelector("section > div > div");
      expect(
        heading?.querySelector(
          next === "owner_fix_auto"
            ? ".lucide-x"
            : next === "conditions"
              ? ".lucide-list-checks"
              : ".lucide-git-merge",
        ),
      ).not.toBeNull();
      if (next === "owner_fix_auto") {
        expect(heading?.querySelector("svg")).toHaveAttribute("stroke", "var(--color-danger-text)");
        expect(screen.getByText(words["landing.next.owner_fix_auto"])).toHaveStyle({
          color: "var(--color-danger-text)",
        });
      }
      expect(container.textContent).not.toMatch(/queue|gate|検問|列/i);
    },
  );
  it("uses a hand for the owner's turn and the stage icon for an automatic merge", () => {
    const owner = component("owner_merge_host", [], true);
    const ownerStop = owner.container.querySelector('[aria-current="step"]');
    expect(ownerStop?.querySelector(".lucide-hand")).not.toBeNull();
    owner.unmount();

    const automatic = component("auto_merge", [], true);
    const currentStop = automatic.container.querySelector('[aria-current="step"]');
    expect(currentStop?.querySelector(".lucide-git-merge")).not.toBeNull();
  });

  it("shows all three ready PRs as ready to merge in the list", async () => {
    const items = [1, 2, 3].map((number) =>
      pull({ number, landing: landing({ next: "owner_merge_host" }) }),
    );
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
  ] as Exclude<LandingNext, "conditions">[])(
    "shows %s without a queue or checkpoint",
    async (next) => {
      fakeApi(routes(landing({ next })));
      renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
      const journey = await screen.findByRole("region", {
        name: words["landing.journey"].replace("{{base}}", "main"),
      });
      expect(journey.querySelector('[data-stop="queue"]')).toBeNull();
      expect(journey.querySelector('[data-stop="gate"]')).toBeNull();
      expect(
        within(journey).getByText(
          words[`landing.next.${next}`]
            .replaceAll("{{host}}", "GitHub")
            .replaceAll("{{base}}", "main"),
        ),
      ).toBeInTheDocument();
    },
  );
  const journeyRegion = () =>
    screen.findByRole("region", { name: words["landing.journey"].replace("{{base}}", "main") });
  it.each([
    ["owner_merge_host", "landing.mergeOnHost", "filled"],
    ["host_checks", "landing.action", "default"],
  ] as const)("opens the host for %s with the %s button", async (next, key, variant) => {
    fakeApi(routes(landing({ next })));
    renderApp("/workspaces/acme/repos/demo/pulls/3", "ja");
    const link = within(await journeyRegion()).getByRole("link", {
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

it("omits the host step for a feature-base pull", () => {
  expect(
    whereabouts(
      pull({ base: "ticket/parent", landing: landing({ next: "owner_merge" }) }),
      REPO,
      false,
    ),
  ).toEqual({ stops: ["conditions", "merge", "base"], at: "merge", mark: "turn" });
});
