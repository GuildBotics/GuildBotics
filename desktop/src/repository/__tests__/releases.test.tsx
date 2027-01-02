import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Releases, VerificationCommit } from "../api/types";
import { apiError, fakeApi, json, renderApp, SESSION } from "../test/fakeApi";
import { applyChange } from "../query/events";
import { choose } from "../test/mantine";

const NEWEST = "d".repeat(40);
const POINT = "c".repeat(40);
const OLDEST_POINT = "b".repeat(40);
const RELEASED = "a".repeat(40);
const page = (items: unknown[]) => json(200, { items, next_cursor: null });
const repository = (path: string) => ({
  path,
  default_branch: "main",
  upstream: null,
  required_approvals: 0,
});
const commit = (sha: string, title: string): VerificationCommit => ({
  sha,
  title,
  author: "Test",
  authored_at: "2026-11-26T03:00:00Z",
  mark: "verified",
});
const note = (message: string) => ({ job: "schema", attempt_id: "att_1", message });
const releases = (extra: Partial<Releases> = {}): Releases => ({
  tag_prefix: "release/",
  schedule: ["12:00", "*:30"],
  time_zone: "Asia/Tokyo",
  next_at: "2026-11-26T03:00:00.000Z",
  problem: null,
  next_name: "release/2026-11-26-1",
  points: [
    { sha: POINT, notes: [note("format 48 → 49")] },
    { sha: OLDEST_POINT, notes: [note("format 47 → 48")] },
  ],
  reserved: [],
  releases: [
    {
      name: "release/2026-11-25-1",
      sha: RELEASED,
      title: "Old",
      author: "Test",
      authored_at: "2026-11-25",
    },
  ],
  ...extra,
});
const shell = {
  "GET /api/v1/session": json(200, SESSION),
  "GET /api/v1/workspaces": page([{ name: "acme", lanes: ["new"] }]),
  "GET /api/v1/admin/diagnostics": json(200, {}),
  "GET /api/v1/members": page([]),
  "GET /api/v1/repos": page([repository("acme/demo"), repository("acme/web")]),
  "GET /api/v1/repos/acme/demo/verification/commits": page([
    commit(NEWEST, "Newest"),
    commit(POINT, "Point"),
    commit(OLDEST_POINT, "Oldest point"),
  ]),
};
/** The release button of the verified commit titled `title`, if it has one. */
const releaseButton = (title: string) => {
  const list = screen.getByRole("table", { name: /Unreleased commits|未リリースのコミット/ });
  const row = within(list).getByText(title).closest('[role="row"]')! as HTMLElement;
  return within(row).queryByRole("button", { name: /^(Release|リリースする)$/ });
};

it("moves a commit out of the candidates when another screen releases it", async () => {
  const fake = fakeApi({
    ...shell,
    "GET /api/v1/repos/acme/demo/releases": [
      json(200, releases()),
      json(
        200,
        releases({
          points: [],
          releases: [
            {
              name: "release/2026-11-26-1",
              sha: NEWEST,
              title: "Released",
              author: "Test",
              authored_at: "2026-11-26",
            },
          ],
        }),
      ),
    ],
    "GET /api/v1/repos/acme/demo/verification/commits": [
      page([commit(NEWEST, "Newest")]),
      page([]),
    ],
  });
  const { client } = renderApp("/workspaces/acme/repos/demo/releases");
  await screen.findByText("Newest");
  act(() => applyChange({ kind: "release", path: "acme/demo" }, client));
  await screen.findByText("Released");
  await waitFor(() => expect(screen.queryByText("Newest")).not.toBeInTheDocument());
  expect(fake.calls("GET", "/api/v1/repos/acme/demo/releases")).toHaveLength(2);
});

it("refreshes commit checks without reloading the commit, even during the first read", async () => {
  const path = `/api/v1/repos/acme/demo/commits/${POINT}`;
  let answer!: (value: ReturnType<typeof json>) => void;
  const checks = (mark: string) =>
    json(200, {
      sha: POINT,
      checks: [],
      checks_expected: true,
      run_registered: false,
      verification: { mark: null, covered_by: { sha: NEWEST, mark } },
    });
  const fake = fakeApi({
    ...shell,
    [`GET ${path}`]: json(200, { ...commit(POINT, "Covered"), message: "Covered", parents: [] }),
    [`GET ${path}/checks`]: [
      () =>
        new Promise<ReturnType<typeof json>>((resolve) => {
          answer = resolve;
        }),
      checks("verifying"),
      checks("verified"),
      checks("failed"),
    ],
  });
  const { client } = renderApp(`/workspaces/acme/repos/demo/commits/${POINT}`, "ja");
  await waitFor(() => expect(fake.calls("GET", `${path}/checks`)).toHaveLength(1));
  act(() => applyChange({ kind: "check", path: "acme/demo", id: NEWEST }, client));
  await act(async () =>
    answer(json(200, { sha: POINT, checks: [], verification: { mark: "waiting" } })),
  );
  const region = within(await screen.findByRole("region", { name: "チェック" }));
  await region.findByText("確認中");
  act(() => applyChange({ kind: "verification", path: "acme/demo" }, client));
  await region.findByText("確認済み");
  act(() => applyChange({ kind: "repo", path: "acme/demo" }, client));
  await region.findByText("失敗");
  expect(fake.calls("GET", path)).toHaveLength(1);
});

describe("releases page", () => {
  it.each([
    ["verifying", "確認中", "リリースを予約"],
    ["verified", "確認済み", null],
    ["failed", "失敗", "確認が通るまでリリースできません"],
  ] as const)(
    "shows %s verification for the commits covered by it",
    async (mark, label, timing) => {
      fakeApi({
        ...shell,
        "GET /api/v1/repos/acme/demo/releases": json(200, releases({ points: [] })),
        "GET /api/v1/repos/acme/demo/verification/commits": page([
          { ...commit("f".repeat(40), "Waiting"), mark: "waiting" },
          { ...commit(NEWEST, "Direct"), mark },
          {
            ...commit(POINT, "Covered"),
            mark: null,
            covered_by: { sha: NEWEST, mark },
          },
        ]),
      });
      renderApp("/workspaces/acme/repos/demo/releases", "ja");
      const table = within(await screen.findByRole("table", { name: "未リリースのコミット" }));
      const row = (title: string) =>
        within(table.getByText(title).closest<HTMLElement>('[role="row"]')!);
      await table.findByText("Covered");
      const direct = row("Direct").getByText(label);
      const included = row("Covered").getByText(`${NEWEST.slice(0, 8)} で${label}`);
      expect(direct.closest(".mantine-Badge-root")).toHaveAttribute(
        "style",
        included.closest(".mantine-Badge-root")?.getAttribute("style"),
      );
      expect(
        row("Covered").getByText(`${NEWEST.slice(0, 8)} 以降のリリースに含まれます`),
      ).toHaveClass("list-line");
      expect(releaseButton("Covered")).toBeNull();
      expect(row("Waiting").getByText("確認待ち")).toBeVisible();
      expect(row("Waiting").getByRole("button", { name: "リリースを予約" })).toBeVisible();
      expect(releaseButton("Waiting")).toBeNull();
      if (timing) {
        expect(row("Direct").getByText(timing)).toBeVisible();
        expect(releaseButton("Direct")).toBeNull();
      } else {
        expect(releaseButton("Direct")).toBeEnabled();
      }
    },
  );

  it.each([
    ["verifying", "確認中", "でまとめて確認します"],
    ["verified", "確認済み", "でまとめて確認しました"],
    ["failed", "失敗", "でまとめて確認しました"],
  ] as const)(
    "links to the %s verification from the commit's checks",
    async (mark, label, suffix) => {
      fakeApi({
        ...shell,
        [`GET /api/v1/repos/acme/demo/commits/${POINT}`]: json(200, {
          ...commit(POINT, "Covered"),
          message: "Covered",
          parents: [],
        }),
        [`GET /api/v1/repos/acme/demo/commits/${POINT}/checks`]: json(200, {
          sha: POINT,
          checks: [],
          checks_expected: true,
          run_registered: false,
          verification: { mark: null, covered_by: { sha: NEWEST, mark } },
        }),
      });
      renderApp(`/workspaces/acme/repos/demo/commits/${POINT}`, "ja");
      const checks = within(await screen.findByRole("region", { name: "チェック" }));
      const link = await checks.findByRole("link", { name: NEWEST.slice(0, 8) });
      expect(link).toHaveAttribute("href", `/workspaces/acme/repos/demo/commits/${NEWEST}`);
      expect(link.closest("p")).toHaveTextContent(`このコミットは ${NEWEST.slice(0, 8)} ${suffix}`);
      expect(checks.getByText(label).closest(".mantine-Badge-root")).toBeInTheDocument();
      expect(checks.queryByText("未登録")).not.toBeInTheDocument();
      expect(checks.getByText(`${NEWEST.slice(0, 8)} 以降のリリースに含まれます`)).toBeVisible();
    },
  );

  it("reserves a waiting commit, follows the next attempt after failure and withdraws by original SHA", async () => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/releases";
    const waiting = { ...commit(POINT, "Waiting"), mark: "waiting" };
    const reservation = { sha: POINT, include_later: true };
    let current = releases({ points: [] });
    let items = [waiting];
    const api = fakeApi({
      ...shell,
      [`GET ${path}`]: () => json(200, current),
      [`POST ${path}`]: () => json(200, current),
      "GET /api/v1/repos/acme/demo/verification/commits": () => page(items),
    });
    const open = () => renderApp("/workspaces/acme/repos/demo/releases", "ja");
    const first = open();
    const reserve = await screen.findByRole("button", { name: "リリースを予約" });
    expect(reserve).toHaveAccessibleDescription(/予約後にマージされた変更/);
    current = releases({ points: [], reserved: [{ ...reservation, mark: "waiting" }] });
    await user.click(reserve);
    expect(await screen.findByText("予約済み")).toBeVisible();
    first.unmount();

    items = [{ ...waiting, mark: "failed" }];
    current.reserved = [{ ...reservation, mark: "failed", target_sha: POINT }];
    const failed = open();
    expect(await screen.findByText(/cccccccc の確認に失敗/)).toBeVisible();
    expect(await screen.findByText("予約済み")).toBeVisible();
    failed.unmount();

    current.reserved = [{ ...reservation, mark: "verifying", target_sha: NEWEST }];
    open();
    expect(await screen.findByText("dddddddd で確認中")).toBeVisible();
    expect(
      within(screen.getByRole("region", { name: "未リリースのコミット" })).queryByRole("alert"),
    ).toBeNull();
    current = releases({ points: [] });
    await user.click(screen.getByRole("button", { name: "予約を取り消す" }));
    await waitFor(() => expect(screen.queryByText("予約済み")).toBeNull());
    expect(api.calls("POST", path).map((call) => call.body)).toEqual([
      { ...reservation, reserve: true },
      { sha: POINT, reserve: false },
    ]);
  });

  it("refreshes a stale waiting row without silently reserving the new target", async () => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/releases";
    let mark = "waiting";
    const api = fakeApi({
      ...shell,
      [`GET ${path}`]: json(200, releases({ points: [] })),
      [`POST ${path}`]: apiError(409, "release_verification_changed", "changed"),
      "GET /api/v1/repos/acme/demo/verification/commits": () =>
        page([{ ...commit(POINT, "Batch"), mark }]),
    });
    renderApp("/workspaces/acme/repos/demo/releases", "ja");
    const reserve = await screen.findByRole("button", { name: "リリースを予約" });
    mark = "verified";
    await user.click(reserve);
    expect(await screen.findByText(/確認の状態が変わった/)).toBeVisible();
    await screen.findByText("確認済み");
    expect(releaseButton("Batch")).toBeEnabled();
    expect(api.calls("POST", path)).toHaveLength(1);
  });

  it("reserves the release of a commit under verification and explains why it was not made", async () => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/releases";
    const view = (reserved: Releases["reserved"] = [], extra: Partial<Releases> = { points: [] }) =>
      json(200, releases({ ...extra, reserved }));
    let current = view();
    const api = fakeApi({
      ...shell,
      [`GET ${path}`]: () => current,
      [`POST ${path}`]: () => current,
      "GET /api/v1/repos/acme/demo/verification/commits": page([
        { ...commit(NEWEST, "Direct"), mark: "verifying" },
        commit(POINT, "Verified"),
      ]),
    });
    const { unmount } = renderApp("/workspaces/acme/repos/demo/releases", "ja");
    const table = await screen.findByRole("table", { name: "未リリースのコミット" });
    const reserve = await within(table).findByRole("button", { name: "リリースを予約" });
    expect(within(table).queryByText("予約済み")).toBeNull();
    current = view([{ sha: NEWEST, mark: "verifying" }]);
    await user.click(reserve);
    const withdraw = await within(table).findByRole("button", { name: "予約を取り消す" });
    expect(within(table).getByText("予約済み")).toBeVisible();
    expect(releaseButton("Verified")).toBeEnabled();
    current = view();
    await user.click(withdraw);
    await within(table).findByRole("button", { name: "リリースを予約" });
    expect(api.calls("POST", path).map((call) => call.body)).toEqual([
      { sha: NEWEST, reserve: true },
      { sha: NEWEST, reserve: false },
    ]);
    unmount();

    current = view(
      [
        { sha: NEWEST, mark: "failed" },
        { sha: POINT, mark: "verified" },
      ],
      {},
    );
    renderApp("/workspaces/acme/repos/demo/releases", "ja");
    const reason = `${NEWEST.slice(0, 8)} は確認に失敗したため、予約したリリースを行っていません`;
    expect(await screen.findByText(new RegExp(reason))).toBeVisible();
    const waiting = (await screen.findByText("Verified")).closest<HTMLElement>('[role="row"]')!;
    expect(within(waiting).getByText("予約済み")).toBeVisible();
    expect(within(waiting).getByText("単独リリース")).toBeVisible();
    expect(within(waiting).getByText("確認済み")).toBeVisible();
  });

  it("keeps the repository across tabs and remembers it on sidebar entry", async () => {
    const user = userEvent.setup();
    fakeApi({
      ...shell,
      "GET /api/v1/repos/acme/demo/pulls": page([]),
      "GET /api/v1/repos/acme/web/pulls": page([]),
      "GET /api/v1/repos/acme/demo/releases": json(200, releases()),
      "GET /api/v1/repos/acme/web/releases": json(
        200,
        releases({ schedule: [], points: [], releases: [] }),
      ),
      "GET /api/v1/repos/acme/web/verification/commits": page([]),
    });
    window.localStorage.setItem("branvil.repository.acme", "acme/web");
    renderApp("/workspaces/acme/repos/demo");
    await user.click(await screen.findByRole("link", { name: "Releases" }));
    expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/releases");
    expect(
      await screen.findByText(
        /Released every day at 12:00, every hour at minute 30 \(Asia\/Tokyo\)/,
      ),
    ).toBeInTheDocument();
    const picker = screen.getByRole("combobox", { name: "Repository" });

    expect(picker).toHaveValue("acme/demo");
    await choose(user, "Repository", "acme/web");
    expect(window.location.pathname).toBe("/workspaces/acme/repos/web/releases");
    expect(await screen.findByText(/Manual releases only/)).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Repository" })).toHaveValue("acme/web");
    expect(screen.getByText("No commits on the default branch.")).toHaveClass("empty-row");
    expect(screen.getByText("Nothing has been released yet.")).toHaveClass("empty-row");
    expect(screen.getByRole("link", { name: "Pull requests" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/web",
    );
    await user.click(screen.getByRole("link", { name: "Repositories" }));
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/acme/repos/web"));
  });

  it("marks release points and lets only the oldest one be released first", async () => {
    const user = userEvent.setup();
    fakeApi({ ...shell, "GET /api/v1/repos/acme/demo/releases": json(200, releases()) });
    renderApp("/workspaces/acme/repos/demo/releases", "ja");
    await screen.findByText("Oldest point");
    expect(screen.getByText(/それより新しいコミットはリリースできません/)).toBeInTheDocument();
    const list = screen.getByRole("table", { name: "未リリースのコミット" });
    const marks = within(list).getAllByText("単独リリース");
    expect(marks).toHaveLength(2);
    expect(marks[0]).not.toHaveAttribute("href");
    expect(marks[0]?.closest(".mantine-Badge-root")).toHaveAttribute("data-variant", "light");
    const details = within(list).getAllByRole("button", { name: "単独リリースの理由" });
    details[0]?.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByText(/format 48 → 49/)).toBeVisible();
    expect(screen.getByRole("link", { name: "schema" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_1",
    );
    expect(releaseButton("Oldest point")).toBeEnabled();
    expect(releaseButton("Point")).toBeDisabled();
    expect(releaseButton("Newest")).toBeDisabled();
    expect(within(list).queryByText("Old")).not.toBeInTheDocument();
  });

  it("shows tags only in history and keeps full tags and author avatars available", async () => {
    const user = userEvent.setup();
    const data = releases({ points: [] });
    const tag = data.releases[0]!;
    const member = { name: "release-agent", display_name: "Release Agent", kind: "agent" };
    tag.author_member = member.name;
    const secondTag = "release/a-long-secondary-tag-name";
    const unresolvedCommit = commit(NEWEST, "Newest");
    data.releases.push(
      { ...tag, name: secondTag },
      { ...unresolvedCommit, name: "release/2026-11-26-1" },
    );
    fakeApi({
      ...shell,
      "GET /api/v1/members": page([member]),
      "GET /api/v1/repos/acme/demo/releases": json(200, data),
      "GET /api/v1/repos/acme/demo/verification/commits": page([
        unresolvedCommit,
        { ...commit(RELEASED, "Old"), author_member: member.name },
      ]),
    });
    renderApp("/workspaces/acme/repos/demo/releases");
    const candidates = within(await screen.findByRole("table", { name: "Unreleased commits" }));
    const history = within(screen.getByRole("table", { name: "Releases so far" }));
    expect(history.getAllByRole("columnheader").map((column) => column.textContent)).toEqual([
      "",
      "SHA",
      "Title",
      "Tags",
      "Author",
      "Authored",
    ]);
    const historyRows = history.getAllByRole("row").slice(1);
    expect(historyRows).toHaveLength(3);
    for (const row of historyRows) {
      expect(within(row).getAllByRole("cell")).toHaveLength(6);
      expect(within(row).queryByRole("button", { name: "Tags" })).not.toBeInTheDocument();
    }
    expect(candidates.queryByRole("columnheader", { name: "Tags" })).not.toBeInTheDocument();
    expect(history.getByText(tag.name)).toBeVisible();
    const authorLabel = "Release Agent (release-agent)";
    const rowOf = (title: HTMLElement) => title.closest<HTMLElement>('[role="row"]')!;
    const mappedCandidate = within(rowOf(candidates.getByText("Old")));
    expect(await mappedCandidate.findByRole("img", { name: authorLabel })).toBeVisible();
    for (const list of [candidates, history]) {
      const unresolved = within(rowOf(list.getByText("Newest")));
      expect(unresolved.getByRole("img", { name: "Test" })).toBeVisible();
    }
    expect(
      within(rowOf(candidates.getByText("Newest"))).queryByRole("button", { name: "Tags" }),
    ).not.toBeInTheDocument();
    const mappedHistoryRows = history.getAllByText("Old").map(rowOf);
    expect(mappedHistoryRows).toHaveLength(2);
    for (const row of mappedHistoryRows) {
      expect(within(row).getByRole("img", { name: authorLabel })).toBeVisible();
    }
    expect(screen.queryByText("Release Agent")).not.toBeInTheDocument();
    expect(screen.queryByText("Test")).not.toBeInTheDocument();
    await user.click(within(mappedHistoryRows[0]!).getByRole("img", { name: authorLabel }));
    expect(await screen.findByRole("tooltip")).toHaveTextContent(authorLabel);
    within(mappedHistoryRows[1]!).getByRole("link").focus();
    await user.tab();
    expect(await screen.findByText(secondTag, { selector: '[role="tooltip"]' })).toBeVisible();
    expect(candidates.getByRole("link", { name: `${RELEASED.slice(0, 10)} Old` })).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${RELEASED}`,
    );
  });

  it("keeps important releases visible and pages their other commits separately", async () => {
    const user = userEvent.setup();
    const rows = Array.from({ length: 44 }, (_, i) => ({
      ...releases().releases[0],
      sha: i.toString(16).padStart(40, "a"),
      name: "release/" + i,
      running: i === 11,
      has_other_commits: i === 0,
    }));
    fakeApi({
      ...shell,
      "GET /api/v1/repos/acme/demo/releases": json(200, releases({ points: [], releases: rows })),
      "GET /api/v1/repos/acme/demo/verification/commits": ({ search }) => {
        const params = new URLSearchParams(search);
        if (params.get("range") === "unreleased") return page([]);
        if (params.get("range") !== rows[0].sha) throw Error(search);
        return params.get("cursor") === "more"
          ? page([commit(POINT, "Earlier")])
          : json(200, { items: [commit(NEWEST, "Included")], next_cursor: "more" });
      },
    });
    renderApp("/workspaces/acme/repos/demo/releases");
    expect(await screen.findByText("All commits have been released.")).toBeVisible();
    expect(screen.getByText("release/11")).toBeVisible();
    expect(screen.queryByText("release/12")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Load more releases" }));
    expect(screen.getByText("release/41")).toBeVisible();
    expect(screen.queryByText("release/42")).toBeNull();
    const toggle = screen.getByRole("button", { name: /Other commits/ });
    await user.click(toggle);
    expect(await screen.findByText("Included")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Load more commits" }));
    expect(await screen.findByText("Earlier")).toBeVisible();
    await user.click(toggle);
    expect(screen.queryByText("Included")).toBeNull();
  });

  it.each([
    ["stopped", "Retry"],
    ["waiting", "Retry now"],
  ] as const)("keeps the %s row visible after retry", async (status, action) => {
    const user = userEvent.setup();
    const path = "/api/v1/repos/acme/demo/releases";
    const view = (state: typeof status | "running") =>
      releases({
        publish_previews: true,
        releases: Array.from({ length: 16 }, (_, i) => ({
          ...releases().releases[0],
          sha: i.toString(16).padStart(40, "0"),
          name: "preview/" + i,
          publication: { status: i === 14 ? state : "published", stage: "assets" },
        })),
      });
    const result = view("running");
    if (status === "waiting") {
      result.releases.unshift({ ...result.releases[0], name: "preview/new", sha: NEWEST });
    }
    fakeApi({
      ...shell,
      [`GET ${path}`]: json(200, view(status)),
      [`POST ${path}`]: json(200, result),
    });
    renderApp("/workspaces/acme/repos/demo/releases");
    await user.click(await screen.findByRole("button", { name: action }));
    await waitFor(() => expect(screen.queryByRole("button", { name: action })).toBeNull());
    expect(screen.getByText("preview/14").closest('[role="row"]')).toHaveTextContent("In progress");
    expect(screen.queryByText("preview/15")).toBeNull();
  });

  it("loads more commits into the same list", async () => {
    const user = userEvent.setup();
    fakeApi({
      ...shell,
      "GET /api/v1/repos/acme/demo/releases": json(200, releases({ points: [] })),
      "GET /api/v1/repos/acme/demo/verification/commits": ({ search }) =>
        new URLSearchParams(search).get("cursor") === "next"
          ? page([commit(RELEASED, "Old")])
          : json(200, { items: [commit(NEWEST, "Newest")], next_cursor: "next" }),
    });
    renderApp("/workspaces/acme/repos/demo/releases");
    const list = within(await screen.findByRole("table", { name: "Unreleased commits" }));
    await user.click(await screen.findByRole("button", { name: "Load more commits" }));
    expect(await list.findByText("Old")).toBeInTheDocument();
    expect(list.getByText("Newest")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load more commits" })).not.toBeInTheDocument();
  });

  it("sends the default name unchanged, a changed one, and explains a refusal", async () => {
    const user = userEvent.setup();
    let reply = json(200, releases({ points: [] }));
    const api = fakeApi({
      ...shell,
      "GET /api/v1/repos/acme/demo/releases": json(200, releases({ points: [] })),
      "POST /api/v1/repos/acme/demo/releases": () => reply,
    });
    renderApp("/workspaces/acme/repos/demo/releases");
    await screen.findByText("Newest");
    const send = async (name?: string) => {
      await user.click(releaseButton("Newest")!);
      const dialog = await screen.findByRole("dialog");
      const input = within(dialog).getByRole("textbox", { name: /Tag name/ });
      expect(input).toHaveValue("2026-11-26-1");
      if (name !== undefined) {
        await user.clear(input);
        await user.type(input, name);
      }
      await user.click(within(dialog).getByRole("button", { name: "Release" }));
      return dialog;
    };
    await send();
    await waitFor(() =>
      expect(api.calls("POST", "/api/v1/repos/acme/demo/releases")).toHaveLength(1),
    );
    expect(api.calls("POST", "/api/v1/repos/acme/demo/releases")[0]!.body).toEqual({
      sha: NEWEST,
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    reply = apiError(409, "release_point_first", "release the point first");
    const dialog = await send("v2");
    expect(api.calls("POST", "/api/v1/repos/acme/demo/releases")[1]!.body).toEqual({
      sha: NEWEST,
      name: "v2",
    });
    expect(
      await within(dialog).findByText("Release the older commit marked Release separately first."),
    ).toBeInTheDocument();
  });
});

it("opens the warned repository and links the active warning and latest measurement separately", async () => {
  const user = userEvent.setup();
  const alert = {
    id: "att_high",
    runner: "linux",
    at: "2026-12-01T00:00:00Z",
    peak: 90,
    limit: 100,
    percent: 90,
    level: "warning",
  };
  const latest = {
    ...alert,
    id: "att_low",
    percent: 75,
    peak: 150,
    limit: 200,
    runner: "mac",
    level: "normal",
  };
  fakeApi({
    ...Object.fromEntries(
      ["att_low", "att_high", "att_day"].flatMap((id, i) => {
        const path = `GET /api/v1/repos/acme/demo/jobs/${id}`;
        const job = {
          id,
          job: "build",
          attempt: i + 1,
          sha: POINT,
          status: "completed",
          conclusion: "success",
          artifact_names: [],
        };
        return [
          [path, json(200, job)],
          [path + "/attempts", json(200, [job])],
          [path + "/log", json(200, { log: id, log_bytes: id.length, truncated: false })],
        ];
      }),
    ),
    ...shell,
    "GET /api/v1/repos/acme/web/pulls": page([]),
    "GET /api/v1/repos/acme/web/ci-spaces": json(200, []),
    "GET /api/v1/repos/acme/demo/ci-spaces": json(200, [
      {
        job: "build",
        areas: [
          { area: "/tmp", latest, alert, state: "warning" },
          { area: "RAM", latest, alert, state: "caution" },
        ],
        since: "2026-12-01",
        runs: 7,
        failed: 2,
        startup: 1,
        timeout: 0,
        median: 13,
        longest: { id: "att_day", value: 23 },
        memory: null,
        space: null,
        recent: [{ id: "att_high", kind: "startup_failure", at: alert.at }],
        times: [13],
        failure_rates: [...Array(25).fill(null), 50, 0, null, null, 25],
        previous_rate: 0,
        recent_rate: 25,
        memories: [null],
        spaces: [90],
      },
      {
        job: "beta",
        previous_rate: null,
        recent_rate: 20,
        areas: [],
        runs: 5,
        failed: 1,
        median: null,
        memory: null,
      },
      {
        job: "alpha",
        previous_rate: 25,
        recent_rate: 0,
        areas: [],
        runs: 10,
        failed: 1,
        median: null,
        memory: { peak: 50, limit: 100, value: 50, id: "att_mem" },
      },
    ]),
  });
  renderApp("/workspaces/acme/repos/web");
  await user.click(
    within(await screen.findByRole("region", { name: "Warnings" })).getByRole("link", {
      name: "CI status",
    }),
  );
  expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/ci");
  const table = within(await screen.findByRole("table", { name: "CI workspaces" }));
  expect(screen.queryByRole("region", { name: "Warnings" })).toBeNull();
  const names = () =>
    table
      .getAllByRole("button")
      .slice(5)
      .map((b) => b.getAttribute("aria-label"));
  expect(screen.queryByRole("img", { name: /Jobs with workspace cautions/ })).toBeNull();
  expect(table.getByRole("columnheader", { name: "Workspace" })).toHaveAttribute(
    "aria-sort",
    "descending",
  );
  expect(table.getAllByText("Not measured")).toHaveLength(6);
  expect(names()).toEqual(["build", "beta", "alpha"]);
  expect(table.getAllByRole("img", { name: /Failure rate/ })).toHaveLength(2);
  for (const [label, first, last] of [
    ["Job", "alpha", "build"],
    ["Duration", "build", "build"],
    ["Failure rate", "build", "alpha"],
    ["Memory", "alpha", "alpha"],
    ["Workspace", "build", "build"],
  ] as const) {
    const button = table.getByRole("button", { name: label });
    await user.click(button);
    expect(names()[0]).toBe(first);
    await user.click(button);
    expect(names()[0]).toBe(last);
  }
  expect(
    table.getByRole("img", { name: /Failure rate up.*preceding 2 days 0%.*last 2 days 25%/ }),
  ).toBeVisible();
  expect(
    table.getByRole("img", { name: /Failure rate down.*preceding 2 days 25%.*last 2 days 0%/ }),
  ).toBeVisible();
  const expand = table.getByRole("button", { name: "build" });
  await user.click(table.getByText("build"));
  expect(expand).toHaveAttribute("aria-expanded", "true");
  expect(table.getByRole("img", { name: "2026-12-30 · 25%" })).toBeVisible();
  expect(table.getByText("Max 50%")).toBeVisible();
  expect(table.getByText(/Startup failures 1/)).toBeVisible();
  await user.click(expand);
  expect(table.queryByText("Daily trends")).toBeNull();
  await user.click(expand);
  for (const [name, id] of [
    [/150 B/, "att_low"],
    [/90 B/, "att_high"],
    [/Longest/, "att_day"],
  ] as const) {
    const link = table.getAllByRole("link", { name })[0]!;
    expect(link).toHaveAttribute("href", `/workspaces/acme/repos/demo/jobs/${id}`);
    await user.click(link);
    expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/ci");
    const dialog = within(await screen.findByRole("dialog"));
    expect(await dialog.findByText(id)).toBeVisible();
    await user.click(dialog.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  }
  expect(table.getAllByText(/linux/)[0]).toBeVisible();
  expect(screen.getByRole("link", { name: /Jobs with workspace warnings: 1/ })).toHaveAttribute(
    "aria-current",
    "page",
  );
});

it("keeps a dismissed CI warning hidden until a new warning starts", async () => {
  const user = userEvent.setup();
  const high = {
    id: "first",
    runner: "linux",
    at: "2026-12-01T00:00:00Z",
    peak: 90,
    limit: 100,
    percent: 90,
    level: "warning",
  };
  const next = { ...high, id: "next", peak: 95, percent: 95 };
  const cleared = { ...high, id: "low", peak: 70, percent: 70, level: "normal" };
  const again = { ...high, id: "again", peak: 96, percent: 96 };
  const row = (latest: typeof high, alert: typeof high | null) =>
    json(200, [
      {
        job: "build",
        areas: [{ area: "/work", latest, alert, state: alert ? "warning" : "normal" }],
      },
    ]);
  fakeApi({
    ...shell,
    "GET /api/v1/repos/acme/web/ci-spaces": json(200, []),
    "GET /api/v1/repos/acme/demo/ci-spaces": [
      row(high, high),
      row(next, high),
      row(cleared, null),
      row(again, again),
    ],
  });
  const { client } = renderApp("/workspaces/acme/repos/web");
  const warning = () => screen.queryByRole("region", { name: "Warnings" });
  const banner = await screen.findByRole("region", { name: "Warnings" });
  await user.click(within(banner).getByRole("button", { name: "Close" }));
  expect(warning()).toBeNull();
  for (const point of [next, cleared, again]) {
    await client.invalidateQueries({ queryKey: ["repo", "acme/demo", "spaces"] });

    if (point === again)
      expect(await screen.findByRole("region", { name: "Warnings" })).toBeVisible();
    else expect(warning()).toBeNull();
  }
});

it("clears disk warnings on recovery and links both notices to the affected machine", async () => {
  const status = (available: number, paused = false) =>
    json(200, {
      runner: {
        state: "ready",
        runners: [
          {
            name: "bench",
            disk_paused: paused,
            disk_wait: paused ? ["acme/demo"] : [],
            machine: { disk: { available } },
          },
        ],
      },
    });
  const g = 2 ** 30;
  let current = status(64 * g - 1, true);
  fakeApi({
    ...shell,
    "GET /api/v1/repos/acme/web/ci-spaces": json(200, []),
    "GET /api/v1/repos/acme/demo/ci-spaces": json(200, []),
    "GET /-/guildbotics/api/machines": json(200, {
      hub: { runner: "bench", name: "bench" },
      machines: [],
    }),
    "GET /api/v1/admin/diagnostics": () => current,
  });
  const { client } = renderApp("/workspaces/acme/repos/demo/ci");
  const refresh = (free: number) => {
    current = status(free);
    return client.invalidateQueries({ queryKey: ["diagnostics"] });
  };
  const warnings = () => screen.queryByRole("region", { name: "Warnings" });
  await screen.findByText("CI waiting for disk space");
  const links = await screen.findAllByRole("link", { name: "bench" });
  expect(links).toHaveLength(2);
  for (const link of links)
    expect(link).toHaveAttribute("href", "/workspaces/acme/machines#runner-bench");
  within(warnings()!).getByText(/resume at 80 GiB/);
  await refresh(80 * g);
  await screen.findByText(/80 GiB free .*warning below 96 GiB/);
  expect(screen.queryByText("CI waiting for disk space")).toBeNull();
  await refresh(96 * g);
  await waitFor(() => expect(warnings()).toBeNull());
  await refresh(96 * g - 1);
  await screen.findByText(/95.9 GiB free/);
  await userEvent.setup().click(screen.getByRole("link", { name: "bench" }));
  expect(window.location.hash).toBe("#runner-bench");
});

it("shows preview progress and retries only failed publications", async () => {
  const user = userEvent.setup();
  const path = "/api/v1/repos/acme/demo/releases";
  const base = releases().releases[0];
  const view = releases({
    publish_previews: true,
    tag_prefix: "preview/",
    releases: [
      base,
      {
        ...base,
        name: "preview/1",
        publication: {
          status: "published",
          stage: "publish",
          url: "https://github.com/org/project/releases/tag/preview/1",
        },
      },
      { ...base, name: "preview/2", publication: { status: "running", stage: "assets" } },
      {
        ...base,
        name: "preview/3",
        publication: {
          status: "waiting",
          stage: "tag",
          reason: "network",
          next_at: "2026-12-22T01:00:00Z",
        },
      },
      {
        ...base,
        name: "preview/4",
        publication: { status: "stopped", stage: "assets", reason: "conflict" },
      },
    ],
  });
  const fake = fakeApi({
    ...shell,
    [`GET ${path}`]: json(200, view),
    [`POST ${path}`]: json(200, { ...view, releases: view.releases.slice(0, -1) }),
  });
  renderApp("/workspaces/acme/repos/demo/releases");
  expect(await screen.findByRole("link", { name: /GitHub publication stopped/ })).toBeVisible();
  expect(screen.getByRole("link", { name: "Published" })).toHaveAttribute(
    "href",
    view.releases[1].publication?.url,
  );
  expect(screen.getByText("In progress")).toBeVisible();
  expect(screen.getByText(/Next retry/)).toBeVisible();
  expect(screen.getByRole("button", { name: "Retry now" })).toBeEnabled();
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(screen.queryByText(/GitHub publication stopped/)).toBeNull());
  expect(fake.calls("POST", path)[0].body).toEqual({ retry: "preview/4" });
});

const promotionView = () => {
  const preview = {
    ...releases().releases[0],
    name: "preview/1",
    publication: {
      status: "published" as const,
      stage: "publish" as const,
      url: "https://github.com/example/demo/releases",
    },
    promotable: true,
  };
  return releases({
    publish_previews: true,
    tag_prefix: "preview/",
    releases: [
      { ...preview, name: "preview/3", sha: NEWEST, running: true },
      { ...preview, name: "preview/2", sha: POINT },
      { ...preview, name: "stable/1", promotable: false },
      { ...preview, promotable: false },
      { ...preview, name: "preview/0", sha: OLDEST_POINT, promotable: false },
    ],
  });
};
it("groups the two editions and opens the required preview before publishing", async () => {
  const path = "/api/v1/repos/acme/demo/releases";
  const user = userEvent.setup();
  const view = promotionView();
  const plan = {
    name: "stable/2",
    previous: "stable/1",
    changes: ["Add export", "Fix import"],
    manual: [
      {
        manual_update_version: 23,
        instructions: "https://github.com/example/demo/blob/main/23.md",
      },
    ],
  };
  let reply = json(200, { promotion: { ...plan, reason: "required", required: "preview/2" } });
  const fake = fakeApi({
    ...shell,
    [`GET ${path}`]: json(200, view),
    [`POST ${path}`]: () => reply,
  });
  renderApp("/workspaces/acme/repos/demo/releases");
  const buttons = await screen.findAllByRole("button", { name: "Promote to stable" });
  expect(buttons).toHaveLength(2);
  expect(buttons[0].closest('[role="row"]')).toHaveTextContent("Running");
  const row = screen
    .getAllByText("stable/1")
    .find((el) => el.closest("#release-history"))!
    .closest('[role="row"]');
  expect(row).toHaveTextContent("preview/1");
  expect(row).toHaveTextContent("Stable");
  expect(row).toHaveTextContent("Preview");
  await user.click(buttons[0]);
  const dialog = within(await screen.findByRole("dialog"));
  expect(await dialog.findByText("Promote preview/2 first.")).toBeVisible();
  expect(dialog.getByRole("button", { name: "Publish stable release" })).toBeDisabled();
  expect(dialog.getByText("Running")).toBeVisible();
  reply = json(200, { promotion: plan });
  await user.click(dialog.getByRole("button", { name: "preview/2" }));
  expect(await screen.findByText("Changes since stable/1 (2)")).toBeVisible();
  expect(screen.getByText("Add export")).toBeVisible();
  expect(screen.getByRole("link", { name: "Step 23" })).toHaveAttribute(
    "href",
    plan.manual[0].instructions,
  );
  reply = json(200, view);
  await user.click(screen.getByRole("button", { name: "Publish stable release" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(fake.calls("POST", path).map((c) => c.body)).toEqual([
    { promote: "preview/3" },
    { promote: "preview/2" },
    { promote: "preview/2", confirm: "stable/2" },
  ]);
});
it("hides release, reservation and promotion actions from agents", async () => {
  fakeApi({
    ...shell,
    "GET /api/v1/session": json(200, { ...SESSION, me: { ...SESSION.me, kind: "agent" } }),
    "GET /api/v1/repos/acme/demo/releases": json(200, promotionView()),
    "GET /api/v1/repos/acme/demo/verification/commits": page([
      { ...commit("f".repeat(40), "Waiting"), mark: "waiting" },
      commit(NEWEST, "Newest"),
    ]),
  });
  renderApp("/workspaces/acme/repos/demo/releases");
  expect(await screen.findByText("Running")).toBeVisible();
  await screen.findByText("Newest");
  expect(releaseButton("Newest")).toBeNull();
  expect(screen.queryByRole("button", { name: "Promote to stable" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Reserve release" })).toBeNull();
});

it.each([
  ["files", "GitHub assets"],
  ["conversion", "upgrade path"],
  ["manifest", "update instructions"],
])("prevents the first publication when validation fails for %s", async (reason, warning) => {
  const user = userEvent.setup();
  const path = "/api/v1/repos/acme/demo/releases";
  const view = promotionView();
  const fake = fakeApi({
    ...shell,
    [`GET ${path}`]: json(200, { ...view, releases: view.releases.slice(0, 1) }),
    [`POST ${path}`]: json(200, {
      promotion: { name: "stable/1", previous: "", changes: [], manual: [], reason },
    }),
  });
  renderApp("/workspaces/acme/repos/demo/releases");
  await user.click(await screen.findByRole("button", { name: "Promote to stable" }));
  const modal = within(await screen.findByRole("dialog"));
  expect(await modal.findByText("First stable release")).toBeVisible();
  expect(modal.getByText("None")).toBeVisible();
  expect(modal.getByText(new RegExp(warning))).toBeVisible();
  expect(modal.getByRole("button", { name: "Publish stable release" })).toBeDisabled();
  expect(fake.calls("POST", path)).toHaveLength(1);
});

it("marks a running local release and explains a pending stable publication", async () => {
  const view = promotionView();
  view.releases = [{ ...releases().releases[0], name: "release/9", running: true }];
  fakeApi({
    ...shell,
    "GET /api/v1/repos/acme/demo/releases": json(200, { ...view, pending_stable: "stable/2" }),
  });
  renderApp("/workspaces/acme/repos/demo/releases");
  const mark = await screen.findByText("Running");
  expect(mark.closest('[role="row"]')).toHaveTextContent("release/9");
  expect(screen.getByText(/Finish publishing stable\/2/)).toBeVisible();
  expect(screen.queryByText("Preview")).toBeNull();
});
