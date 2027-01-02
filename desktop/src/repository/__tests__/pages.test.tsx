import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json, renderApp, renderAppWithEvents, SESSION } from "../test/fakeApi";
import { choose } from "../test/mantine";
import { applyChange, LOST_AFTER_MS } from "../query/events";
import { landing, pull } from "./fixtures";

const page = (items: unknown[]) => json(200, { items, next_cursor: null });
const repo = (path: string) => ({
  path,
  default_branch: "main",
  clone_url: "",
  url: "",
  protected_branches: [],
  required_approvals: 0,
  labels: [],
  upstream: null,
  revision: 1,
});

const SHELL = {
  "GET /api/v1/session": json(200, SESSION),
  "GET /api/v1/workspaces": page([
    { name: "acme", lanes: ["new"] },
    { name: "beta", lanes: ["new"] },
  ]),
  "GET /api/v1/admin/diagnostics": json(200, {}),
  "GET /api/v1/members": page([]),
  "GET /api/v1/workspaces/acme/owner-pulls": json(200, { items: [] }),
};

it("finds test failures by exact name and links to each recorded attempt", async () => {
  const path = "/api/v1/repos/acme/demo/test-failures";
  const name = "suite::case[1] & more";
  const sha = "d".repeat(40);
  const attempt = "/workspaces/acme/repos/demo/jobs/att_failed";
  const api = fakeApi({
    ...SHELL,
    [`GET ${path}`]: ({ search }) =>
      json(
        200,
        new URLSearchParams(search).get("name") === name
          ? [
              {
                attempt_id: "att_failed",
                job: "rust-test",
                runner: "runner-linux",
                sha,
                finished_at: "2026-11-27T13:00:00Z",
                url: attempt,
              },
            ]
          : [],
      ),
  });
  const user = userEvent.setup();
  renderApp("/workspaces/acme/repos/demo/test-failures");
  const input = await screen.findByRole("textbox", { name: "Exact test name" });
  expect(input).toHaveAccessibleDescription(/In nextest logs, use the part after the binary name/);
  expect(api.calls("GET", path)).toHaveLength(0);
  await user.click(input);
  await user.paste(name);
  await user.click(screen.getByRole("button", { name: "Search" }));
  const results = await screen.findByRole("table", { name });
  expect(new URLSearchParams(window.location.search).get("name")).toBe(name);
  const row = within(results).getByRole("row", { name: /rust-test/ });
  const attemptLink = within(row).getByRole("link", { name: "rust-test" });
  expect(attemptLink).toHaveAttribute("href", attempt);
  expect(within(row).getByRole("cell", { name: "runner-linux" })).toBeVisible();
  expect(within(row).getByRole("cell", { name: sha.slice(0, 10) })).toBeVisible();
  expect(within(row).getAllByRole("link")).toEqual([attemptLink]);
  expect(within(results).getByText((_, element) => element?.tagName === "TIME")).toHaveAttribute(
    "datetime",
    "2026-11-27T13:00:00Z",
  );
  await user.clear(input);
  await user.type(input, "Suite::case");
  await user.click(screen.getByRole("button", { name: "Search" }));
  expect(await screen.findByText("No recorded failures for this test.")).toBeVisible();
  expect(
    api.calls("GET", path).map(({ search }) => new URLSearchParams(search).get("name")),
  ).toEqual([name, "Suite::case"]);
  expect(new URLSearchParams(window.location.search).get("name")).toBe("Suite::case");
  act(() => window.history.back());
  expect(await screen.findByRole("table", { name })).toBeVisible();
  expect(input).toHaveValue(name);
  within(screen.getByRole("table", { name })).getByRole("link", { name: "rust-test" }).focus();
  await user.keyboard("{Enter}");
  expect(window.location.pathname).toBe(attempt);
});

it("opens a shared test failure search and displays the Japanese input hint", async () => {
  const path = "/api/v1/repos/acme/demo/test-failures";
  const name = "suite::日本語 + &";
  const params = new URLSearchParams({ name });
  const api = fakeApi({ ...SHELL, [`GET ${path}`]: json(200, []) });

  renderApp(`/workspaces/acme/repos/demo/test-failures?${params}`, "ja");
  const input = await screen.findByRole("textbox", { name: "テスト名（完全一致）" });
  expect(input).toHaveValue(name);
  expect(input).toHaveAccessibleDescription(
    /nextest のログでは、バイナリ名に続くテスト名を使います/,
  );
  expect(await screen.findByText("このテストの失敗は記録されていません。")).toBeVisible();
  expect(
    api.calls("GET", path).map(({ search }) => new URLSearchParams(search).get("name")),
  ).toEqual([name]);
});

it.each([
  ["en", "paths"],
  ["ja", "paths"],
  ["en", "post_merge"],
  ["ja", "post_merge"],
] as const)("explains service skips in the check and attempt (%s, %s)", async (lang, reason) => {
  const sha = "d".repeat(40),
    base = "b".repeat(40),
    mergeBase = "c".repeat(40);
  const path_skip = {
    reason,
    paths: ["src/**", "tests/*.rs"],
    bases: [{ pull: 3, base: "main", base_sha: base, merge_base: mergeBase }],
  };
  fakeApi({
    ...SHELL,
    [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
      sha,
      message: "Documentation",
      author: "Test",
      authored_at: "2026-10-27T00:00:00Z",
      parents: [base],
    }),
    [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
      sha,
      checks_expected: true,
      checks: [
        {
          name: "test",
          status: "completed",
          conclusion: "skipped",
          runner: null,
          path_skip,
          attempt_id: "att_skip",
          attempt: 1,
        },
      ],
    }),
    "GET /api/v1/repos/acme/demo/jobs/att_skip": json(200, {
      id: "att_skip",
      job: "test",
      attempt: 1,
      sha,
      status: "completed",
      conclusion: "skipped",
      runner: null,
      path_skip,
      artifact_names: [],
      details: null,
    }),
    "GET /api/v1/repos/acme/demo/jobs/att_skip/log": json(200, {
      log: "[guildbotics] skipped: no file matching paths changed since merge-base",
      log_bytes: 70,
      truncated: false,
    }),
  });
  const user = userEvent.setup();
  renderApp(`/workspaces/acme/repos/demo/commits/${sha}`, lang);
  const label =
    reason === "post_merge"
      ? lang === "ja"
        ? "マージ後だけ"
        : "Post-merge only"
      : lang === "ja"
        ? "省略（変更なし）"
        : "Skipped (no changes)";
  expect(await screen.findByText(label)).toBeInTheDocument();
  const postMergeExplanation =
    lang === "ja"
      ? "マージ後だけ流すジョブなので、PR では流していません。マージのあとの main の確認で流れます。今すぐ確かめたいときは再実行で流せます。"
      : "This job runs only after merging, so it doesn't run on pull requests. It runs in the main verification after the merge. You can retry it to check it now.";
  await user.click(
    screen.getByRole("button", {
      name: lang === "ja" ? "チェック test を開く" : "Open check test",
    }),
  );
  const drawer = await screen.findByRole("dialog");
  if (reason === "post_merge")
    expect(await within(drawer).findByText(postMergeExplanation)).toBeInTheDocument();
  if (reason === "paths") {
    expect(await within(drawer).findByText(/src\/\*\*, tests\/\*\.rs/)).toBeInTheDocument();
    expect(within(drawer).getByTitle(mergeBase).closest("a")).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${mergeBase}`,
    );
  }
  expect(within(drawer).getByText(label)).toBeInTheDocument();
  expect(within(drawer).queryByText(lang === "ja" ? "ランナー" : "Runner")).not.toBeInTheDocument();
  expect(
    within(drawer).getByRole("button", { name: lang === "ja" ? "再実行" : "Retry" }),
  ).toBeEnabled();
});

/** The page's change stream, opened and dropped by the test. */
class FakeEventSource {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;
  static last: FakeEventSource | null = null;
  readyState = FakeEventSource.CONNECTING;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  constructor() {
    FakeEventSource.last = this;
  }
  addEventListener() {}
  close() {
    this.readyState = FakeEventSource.CLOSED;
  }
  open() {
    this.readyState = FakeEventSource.OPEN;
    act(() => this.onopen?.());
  }
  /** Dropped, the browser retrying it as EventSource does. */
  drop() {
    this.readyState = FakeEventSource.CONNECTING;
    act(() => this.onerror?.());
  }
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("pages", () => {
  it("opens the first workspace's task flow, then the one shown last", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/workspaces/acme": json(200, { name: "acme", lanes: ["new"] }),
      "GET /api/v1/workspaces/acme/board/cards": page([]),
      "GET /api/v1/workspaces/beta": json(200, { name: "beta", lanes: ["new"] }),
      "GET /api/v1/workspaces/beta/board/cards": page([]),
      "GET /api/v1/repos": page([]),
    });
    const first = renderApp("/workspaces");
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/acme/task-flow"));
    first.unmount();
    const second = renderApp("/workspaces/beta/task-flow");
    expect(await screen.findByText("beta · 0 open")).toBeInTheDocument();
    second.unmount();
    renderApp("/workspaces");
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/beta/task-flow"));
  });

  it("offers to create a workspace when there is none", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/workspaces": page([]) });
    renderApp("/workspaces");
    expect(await screen.findByRole("heading", { name: "No workspace yet" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "New workspace" })).toBeInTheDocument();
  });

  it("distinguishes pending, unrequested and absent checks on open pull requests", async () => {
    const base = "/api/v1/repos/acme/demo/pulls";
    const pulls = Array.from({ length: 31 }, (_, i) =>
      pull({
        number: i + 1,
        label: `!${i + 1}`,
        url: `/workspaces/acme/repos/demo/pulls/${i + 1}`,
        updated_at: new Date(Date.UTC(2026, 9, 31 - i)).toISOString(),
      }),
    );
    const response = json(200, { head_sha: pulls[0].head_sha, checks: [], checks_expected: false });
    let resolveChecks!: (result: typeof response) => void;
    const pending = new Promise<typeof response>((resolve) => {
      resolveChecks = resolve;
    });
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo")]),
      [`GET ${base}`]: (req) =>
        req.search.includes("cursor=")
          ? page(pulls.slice(30))
          : json(200, { items: pulls.slice(0, 30), next_cursor: "older" }),
      ...Object.fromEntries(
        pulls.map(({ number }) => [
          `GET ${base}/${number}/checks`,
          number === 1 ? () => pending : response,
        ]),
      ),
    });
    renderApp("/workspaces/acme/pulls");
    const table = await screen.findByRole("table", { name: "Pull requests" });
    const headers = within(table).getAllByRole("columnheader");
    expect(headers.map((header) => header.textContent)).not.toContain("Repository");
    const ciIndex = headers.indexOf(within(table).getByRole("columnheader", { name: "CI" }));
    const ciCell = (number: number) =>
      within(
        within(table).getByRole("row", { name: `acme/demo !${number} Fix login` }).children[
          ciIndex
        ] as HTMLElement,
      );
    expect(ciCell(1).getByText("Loading…")).toBeInTheDocument();
    expect(await ciCell(2).findByText("no checks")).toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("button", { name: "Load more pull requests" }));
    await within(table).findByRole("row", { name: "acme/demo !31 Fix login" });
    expect(ciCell(31).getByText("Not loaded")).toBeInTheDocument();
    expect(fake.calls("GET", `${base}/31/checks`)).toHaveLength(0);
    resolveChecks(response);
    expect(await ciCell(1).findByText("no checks")).toBeInTheDocument();
  });

  it("only requests the selected repository and switches via its URL", async () => {
    const older = pull({ updated_at: "2026-10-13T10:00:00.000Z" });
    const newer = pull({
      url: `${window.location.origin}/workspaces/acme/repos/web/pulls/1`,
      repository: "acme/web",
      number: 1,
      label: "!1",
      title: "Draft work",
      draft: true,
      landing: landing({
        next: "conditions",
        blockers: [{ code: "draft", message: "The pull request is a draft.", jobs: [], files: [] }],
      }),
      updated_at: "2026-10-15T10:00:00.000Z",
    });
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([
        repo("acme/demo"),
        { ...repo("acme/old"), archived: true },
        repo("acme/web"),
        repo("beta/x"),
      ]),
      "GET /api/v1/repos/acme/demo/pulls": page([older]),
      "GET /api/v1/repos/acme/web/pulls": page([newer]),
      "GET /api/v1/repos/acme/demo/pulls/3/checks": json(200, {
        head_sha: "a",
        base_sha: "b",
        behind_by: 0,
        checks: [],
        checks_expected: false,
        base_checks: 0,
        base_failure: null,
        required_names: [],
      }),
      "GET /api/v1/repos/acme/web/pulls/1/checks": json(200, {
        head_sha: "a",
        base_sha: "b",
        behind_by: 0,
        checks: [],
        checks_expected: false,
        base_checks: 0,
        base_failure: null,
        required_names: [],
      }),
    });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/pulls");
    expect(await screen.findByRole("row", { name: "acme/demo !3 Fix login" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/pulls/3",
    );
    expect(fake.calls("GET", "/api/v1/repos/acme/web/pulls")).toHaveLength(0);
    await choose(user, "Repository", "acme/web");
    const draft = await screen.findByRole("row", { name: "acme/web !1 Draft work" });
    expect(window.location.pathname).toBe("/workspaces/acme/repos/web");
    const table = screen.getByRole("table", { name: "Pull requests" });
    expect(within(table).getAllByRole("row")).toHaveLength(2);
    expect(
      (await within(draft).findByText("Draft")).closest(".unmet-requirements"),
    ).toHaveAttribute("title", "The pull request is a draft.");
    expect(
      within(draft).getByText("Requirements unmet").closest(".mantine-Badge-root"),
    ).toHaveAttribute("title", "The pull request is a draft.");
    expect(within(table).getByRole("columnheader", { name: "Reviewers" })).toBeInTheDocument();
    expect(within(draft).getByRole("img", { name: "owner · Requested" })).toBeInTheDocument();
    expect(within(draft).queryByRole("button")).not.toBeInTheDocument();
    // Another workspace's repository is not read, nor an archived one.
    expect(fake.calls("GET", "/api/v1/repos/beta/x/pulls")).toHaveLength(0);
    expect(fake.calls("GET", "/api/v1/repos/acme/old/pulls")).toHaveLength(0);

    // A repository's page is this list for that repository.
    await choose(user, "Repository", "acme/demo");
    await waitFor(() => expect(window.location.pathname).toBe("/workspaces/acme/repos/demo"));
    await waitFor(() =>
      expect(
        within(screen.getByRole("table", { name: "Pull requests" })).getAllByRole("row"),
      ).toHaveLength(2),
    );

    await choose(user, "State", "State: Closed");
    await waitFor(() =>
      expect(
        fake
          .calls("GET", "/api/v1/repos/acme/demo/pulls")
          .some((c) => c.search.includes("state=closed")),
      ).toBe(true),
    );
  });

  it("marks the repositories whose pull requests wait on the owner in the filter", async () => {
    const waiting = (web: number) =>
      json(200, {
        items: [
          { repository: "acme/demo", count: 1 },
          { repository: "acme/web", count: web },
        ],
      });
    let answer = waiting(2);
    fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo"), repo("acme/web")]),
      "GET /api/v1/repos/acme/demo/pulls": page([]),
      "GET /api/v1/repos/acme/web/pulls": page([]),
      "GET /api/v1/workspaces/acme/owner-pulls": () => answer,
    });
    const user = userEvent.setup();
    const { client } = renderApp("/workspaces/acme/repos/demo");
    const filter = await screen.findByRole("combobox", { name: "Repository" });
    await waitFor(() =>
      expect(filter).toHaveAccessibleDescription(
        "Pull requests waiting for you in other repositories: 2",
      ),
    );
    // The dot on the corner says it too.
    expect(filter.closest(".mantine-Indicator-root")).toHaveAttribute(
      "title",
      "Pull requests waiting for you in other repositories: 2",
    );
    await user.click(filter);
    const option = (name: RegExp) => screen.findByRole("option", { name });
    const dot = within(await option(/acme\/web/)).getByRole("img", {
      name: "Pull requests waiting for you: 2",
    });
    expect(dot).toBeVisible();
    expect(dot).toHaveAttribute("title", "Pull requests waiting for you: 2");
    // Only the shown repository's wait: the filter itself has nothing more to point at.
    answer = waiting(0);
    act(() => applyChange({ kind: "pull", path: "acme/web", id: "1" }, client));
    await waitFor(() => expect(filter).toHaveAccessibleDescription(""));
    expect(within(await option(/acme\/web/)).queryByRole("img")).not.toBeInTheDocument();
    expect(within(await option(/acme\/demo/)).getByRole("img")).toBeVisible();

    answer = apiError(500, "internal", "The pull requests could not be read.");
    act(() => applyChange({ kind: "pull", path: "acme/web", id: "1" }, client));
    expect(await screen.findByText("The pull requests could not be read.")).toBeVisible();
  });

  it("names an archived repository in the filter of its own page", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo"), { ...repo("acme/old"), archived: true }]),
      "GET /api/v1/repos/acme/old/pulls": page([]),
    });
    renderApp("/workspaces/acme/repos/old");
    expect(await screen.findByRole("combobox", { name: "Repository" })).toHaveValue("acme/old");
  });

  it("says when no pull request is open", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo")]),
      "GET /api/v1/repos/acme/demo/pulls": page([]),
    });
    localStorage.setItem("branvil.repository.acme", "acme/removed");
    renderApp("/workspaces/acme/pulls");
    expect(await screen.findByText("No open pull requests.")).toBeInTheDocument();
    expect(window.location.pathname).toBe("/workspaces/acme/repos/demo");
    expect(screen.queryByRole("combobox", { name: "Repository" })).not.toBeInTheDocument();
  });

  it("shows a commit's message, author, and parents", async () => {
    const sha = "d".repeat(40);
    const parent = "e".repeat(40);
    fakeApi({
      ...SHELL,
      [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
        sha,
        message: "Fix login\n\nHandle an empty token.",
        author: "Aiko <aiko@example.com>",
        authored_at: "2026-10-14T10:00:00.000Z",
        parents: [parent],
      }),
      [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
        sha,
        checks: [],
        checks_expected: false,
      }),
    });
    renderApp(`/workspaces/acme/repos/demo/commits/${sha}`);
    expect(await screen.findByRole("heading", { name: "Fix login" })).toBeInTheDocument();
    expect(screen.getByText("Handle an empty token.")).toBeInTheDocument();
    expect(
      within(document.querySelector(".page-crumb") as HTMLElement).getByRole("link", {
        name: "Repositories",
      }),
    ).toHaveAttribute("href", "/workspaces/acme/repos/demo");
    expect(screen.getByText("Aiko <aiko@example.com>")).toBeInTheDocument();
    expect(screen.getByTitle(parent).closest("a")).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${parent}`,
    );
    const checks = await screen.findByRole("region", { name: "Checks" });
    expect(
      await within(checks).findByText("This repository runs no checks for this commit."),
    ).toBeInTheDocument();
  });

  it("shows a commit's checks on its page and opens a job from them", async () => {
    const sha = "d".repeat(40);
    const fake = fakeApi({
      ...SHELL,
      [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
        sha,
        message: "Fix login",
        author: "Aiko",
        authored_at: "2026-10-14T10:00:00.000Z",
        parents: [],
      }),
      [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
        sha,
        checks: [
          {
            name: "test",
            status: "completed",
            conclusion: "failure",
            runner: "linux-runner",
            attempt_id: "att_1",
            attempt: 1,
            artifact_names: [],
          },
          { name: "lint", status: "queued", conclusion: null, runner: null },
        ],
        checks_expected: true,
      }),
      "GET /api/v1/repos/acme/demo/jobs/att_1": json(200, {
        id: "att_1",
        job: "test",
        attempt: 1,
        sha,
        status: "completed",
        conclusion: "failure",
        runner: "linux-runner",
        details: "exit code 101",
        artifact_names: ["report"],
      }),
      "GET /api/v1/repos/acme/demo/jobs/att_1/log": json(200, {
        log: "test login ... FAILED",
        log_bytes: 20,
        truncated: false,
      }),
    });
    const user = userEvent.setup();
    renderApp(`/workspaces/acme/repos/demo/commits/${sha}`);
    const checks = await screen.findByRole("region", { name: "Checks" });
    expect(await within(checks).findByText("failing")).toBeInTheDocument();
    expect(within(checks).getByText("queued")).toBeInTheDocument();
    expect(await within(checks).findByText("Reason: exit code 101")).toBeInTheDocument();
    const row = within(checks).getByRole("button", { name: "Open check test" });
    expect(row).toHaveTextContent("Runner: linux-runner");
    expect(row).toHaveAccessibleDescription(/Runner: linux-runner.*Reason: exit code 101.*failure/);
    expect(screen.getByRole("link", { name: sha })).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${sha}`,
    );
    expect(within(checks).getByTitle(sha).closest("a")).toHaveAttribute(
      "href",
      `/workspaces/acme/repos/demo/commits/${sha}`,
    );

    await user.click(row);
    const job = await screen.findByRole("dialog", { name: /test/ });
    expect(await within(job).findByText("test login ... FAILED")).toBeInTheDocument();
    expect(within(job).getByText("Runner").nextElementSibling).toHaveTextContent("linux-runner");
    expect(within(job).getByRole("link", { name: "report" })).toHaveAttribute(
      "href",
      `/api/v1/repos/acme%2Fdemo/commits/${sha}/artifacts/report`,
    );
    expect(fake.calls("GET", `/api/v1/repos/acme/demo/commits/${sha}/checks`)).toHaveLength(1);
  });

  const REUSED_LABELS = {
    en: { tree: "Reused from", paths: "Reused from (same contents of paths)" },
    ja: { tree: "再利用元", paths: "再利用元（paths が同じ）" },
  } as const;

  it.each([
    ["en", "tree"],
    ["en", "paths"],
    ["ja", "tree"],
    ["ja", "paths"],
  ] as const)(
    "links a reused check and attempt to its source execution (%s, basis %s)",
    async (language, basis) => {
      const sha = "d".repeat(40);
      const source = {
        attempt_id: "att_original",
        url: `${window.location.origin}/workspaces/acme/repos/demo/jobs/att_original`,
        sha: "e".repeat(40),
        basis,
      };
      fakeApi({
        ...SHELL,
        [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
          sha,
          message: "Same tree",
          author: "Test",
          authored_at: "2026-10-14T10:00:00.000Z",
          parents: [],
        }),
        [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
          sha,
          checks_expected: true,
          checks: [
            {
              name: "test",
              status: "completed",
              conclusion: "success",
              attempt_id: "att_reused",
              attempt: 1,
              details: null,
              artifact_names: ["report"],
              reused_from: source,
            },
          ],
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_reused": json(200, {
          id: "att_reused",
          job: "test",
          attempt: 1,
          sha,
          status: "completed",
          conclusion: "success",
          details: null,
          artifact_names: ["report"],
          reused_from: source,
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_reused/log": json(200, {
          log: "reused result of att_original",
          log_bytes: 28,
          truncated: false,
        }),
      });
      const user = userEvent.setup();
      renderApp(`/workspaces/acme/repos/demo/commits/${sha}`, language);
      const label = REUSED_LABELS[language][basis];
      const otherLabel = REUSED_LABELS[language][basis === "paths" ? "tree" : "paths"];
      const reason = language === "ja" ? "理由" : "Reason";
      const row = await screen.findByRole("button", {
        name: language === "ja" ? "チェック test を開く" : "Open check test",
      });
      expect(within(row).queryByText(new RegExp(reason))).not.toBeInTheDocument();
      await user.click(row);
      const drawer = await screen.findByRole("dialog", { name: /test/ });
      expect(await within(drawer).findByText(label)).toBeInTheDocument();
      expect(within(drawer).queryByText(otherLabel)).not.toBeInTheDocument();
      expect(within(drawer).queryByText(reason)).not.toBeInTheDocument();
      expect(within(drawer).getByRole("link", { name: /att_original/ })).toHaveAttribute(
        "href",
        "/workspaces/acme/repos/demo/jobs/att_original",
      );
      expect(within(drawer).getByRole("link", { name: source.sha.slice(0, 10) })).toHaveAttribute(
        "href",
        `/workspaces/acme/repos/demo/commits/${source.sha}`,
      );
      expect(
        within(drawer)
          .getByRole("link", { name: /att_original/ })
          .querySelector("a"),
      ).toBeNull();
      expect(within(drawer).getByRole("link", { name: "report" })).toHaveAttribute(
        "href",
        `/api/v1/repos/acme%2Fdemo/commits/${sha}/artifacts/report`,
      );
      expect(await within(drawer).findByText("reused result of att_original")).toBeInTheDocument();
    },
  );

  it("sends the selected runner and multiple exclusions by name while showing their display names", async () => {
    const user = userEvent.setup();
    const sha = "f".repeat(40);
    const path = "/api/v1/repos/acme/demo/jobs/att_failed";
    const job = {
      id: "att_failed",
      job: "test",
      retry_supported: true,
      attempt: 1,
      sha,
      status: "completed",
      conclusion: "failure",
      runner: "linux",
      artifact_names: [],
      reused_from: null,
    };
    const runner = (name: string, display_name: string) => ({
      name,
      display_name,
      kind: "runner",
      accounts: [],
      reviewers: [],
    });
    const fake = fakeApi({
      ...SHELL,
      // A runner without a display name of its own has its name as one.
      "GET /api/v1/members": page([
        runner("linux", "Linux box"),
        runner("windows", "windows"),
        runner("hub", "Mac mini"),
      ]),
      "GET /api/v1/repos/acme/demo/pulls": page([]),
      [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
        sha,
        message: "PR commit",
        author: "Test",
        parents: [],
      }),
      [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
        sha,
        checks_expected: true,
        checks: [],
      }),
      [`GET ${path}`]: json(200, { ...job, retry_runners: ["linux", "windows", "hub"] }),
      [`GET ${path}/log`]: json(200, { log: "failed", log_bytes: 6, truncated: false }),
      [`POST ${path}/retry`]: json(200, { id: "att_retry" }),
      "GET /api/v1/repos/acme/demo/jobs/att_retry": json(200, {
        ...job,
        id: "att_retry",
        attempt: 2,
        status: "queued",
        conclusion: null,
        runner: null,
        retry_decision: {
          source_attempt: job.id,
          requested_by: "aiko",
          selection: { runner: "windows", exclude_runners: ["linux", "hub"] },
        },
        retry_wait: { reason: "offline" },
        runner_recovery: {
          failed_attempt: job.id,
          failed_runner: "linux",
          successful_runner: "hub",
        },
      }),
      "GET /api/v1/repos/acme/demo/jobs/att_retry/log": json(200, {
        log: "",
        log_bytes: 0,
        truncated: false,
      }),
    });
    renderApp("/workspaces/acme/repos/demo/jobs/att_failed");
    const panel = within(await screen.findByRole("dialog", { name: /test/ }));
    expect(
      await panel.findByText((text, el) => el?.tagName === "DD" && text === "Linux box (linux)"),
    ).toBeInTheDocument();
    await user.click(panel.getByRole("combobox", { name: "Select runner" }));
    await user.click(screen.getByRole("option", { name: "windows" }));
    const exclude = panel.getByRole("combobox", { name: "Exclude runners" });
    await user.click(exclude);
    await user.click(screen.getByRole("option", { name: "Linux box (linux)" }));
    if (!screen.queryByRole("option", { name: "Mac mini (hub)" })) await user.click(exclude);
    await user.click(screen.getByRole("option", { name: "Mac mini (hub)" }));
    await user.click(panel.getByRole("button", { name: "Retry" }));
    expect(fake.calls("POST", `${path}/retry`)[0]?.body).toEqual({
      runner: "windows",
      exclude_runners: ["linux", "hub"],
    });
    expect(await panel.findByText("windows is offline")).toBeInTheDocument();
    expect(panel.getByText("Linux box (linux), Mac mini (hub)")).toBeInTheDocument();
    expect(
      panel.getByRole("link", { name: "Failed on Linux box, passed on Mac mini" }),
    ).toBeInTheDocument();
    expect(panel.getByRole("link", { name: "Previous attempt" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_failed",
    );
  });

  it.each([
    [
      "en",
      "windows is short by 4096 MiB of commit headroom",
      "windows has a vCPU shortfall of 2",
      "Runner change",
      "Failed on windows, passed on linux",
    ],
    [
      "ja",
      "windows でコミット残量が 4096 MiB 不足",
      "windows で vCPU 2 不足",
      "ランナーの切り替え",
      "windows で失敗し、linux で成功",
    ],
  ] as const)(
    "shows assignment evidence, runner shortfalls, and runner changes (%s)",
    async (language, commit, cpu, change, recovery) => {
      const sha = "f".repeat(40);
      const job = {
        job: "test",
        retry_supported: true,
        sha,
        artifact_names: [],
        reused_from: null,
      };
      fakeApi({
        ...SHELL,
        "GET /api/v1/repos/acme/demo/pulls": page([]),
        [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
          sha,
          message: "PR commit",
          author: "Test",
          parents: [],
        }),
        [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
          sha,
          checks_expected: true,
          checks: [],
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_waiting": json(200, {
          ...job,
          id: "att_waiting",
          attempt: 3,
          status: "queued",
          conclusion: null,
          runner: null,
          retry_decision: {
            source_attempt: "att_passed",
            requested_by: "aiko",
            selection: { runner: "windows" },
          },
          retry_wait: {
            reason: "resources",
            cpu_shortfall: 0,
            memory_shortfall_mib: 0,
            commit_shortfall_mib: 4096,
          },
          runner_deferrals: {
            windows: {
              at: "2026-11-21T07:00:00Z",
              cpu_shortfall: 2,
              memory_shortfall_mib: 0,
              machine: { logical_cpus: 4, total_memory_mib: 9000, available_memory_mib: 7000 },
            },
          },
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_waiting/log": json(200, {
          log: "",
          log_bytes: 0,
          truncated: false,
        }),
        "GET /api/v1/repos/acme/demo/ci-spaces": ({ search }) => {
          const latest = {
            id: "att_passed",
            runner: "linux",
            at: "2026-12-01T00:00:00Z",
            peak: 90,
            limit: 100,
            percent: 90,
            level: "warning",
          };
          return json(
            200,
            search === "?attempt=att_passed"
              ? [
                  {
                    area: "RAM",
                    latest,
                    previous: { ...latest, id: "older", percent: 83, peak: 83 },
                  },
                ]
              : [],
          );
        },
        "GET /api/v1/repos/acme/demo/jobs/att_passed": json(200, {
          ...job,
          id: "att_passed",
          finished_at: "2026-12-01T00:00:00Z",
          attempt: 2,
          status: "completed",
          conclusion: "success",
          runner: "linux",
          allocation: { cpus: 4, vm_memory_mib: 6144, reserved_memory_mib: 5000 },
          peak_memory_mib: 6100,
          resources: {
            restore: {
              disk_write_bytes: 0,
              cpu_time_ms: null,
              host_cpu_average_bps: null,
              host_cpu_peak_bps: null,
            },
            commands: {
              disk_write_bytes: 4_294_967_296,
              cpu_time_ms: 1_234_567,
              host_cpu_average_bps: 1525,
              host_cpu_peak_bps: 3210,
            },
            save: {
              disk_write_bytes: 789,
              cpu_time_ms: 456,
              host_cpu_average_bps: null,
              host_cpu_peak_bps: null,
            },
            guest_peak_memory_mib: 3000,
          },
          runner_claim: {
            machine: { logical_cpus: 8, total_memory_mib: 10000, available_memory_mib: 8000 },
            memory_samples: 3,
            budget: { memory_reserve_mib: 1000, remaining_cpus: 4, remaining_memory_mib: 2000 },
          },
          runner_recovery: {
            failed_attempt: "att_failed",
            failed_runner: "windows",
            successful_runner: "linux",
          },
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_passed/log": json(200, {
          log: "",
          log_bytes: 0,
          truncated: false,
        }),
      });
      renderApp("/workspaces/acme/repos/demo/jobs/att_waiting", language);
      const drawer = within(await screen.findByRole("dialog", { name: /test/ }));
      expect(await drawer.findByText(commit)).toBeInTheDocument();
      expect(
        drawer.getByText((text, element) => element?.tagName === "DD" && text.endsWith(cpu)),
      ).toBeInTheDocument();
      expect(
        drawer.getByText(
          language === "ja"
            ? "論理 CPU 4、空きメモリ 7000 MiB / 全体 9000 MiB"
            : "4 logical CPUs, 7000 of 9000 MiB memory available",
        ),
      ).toBeInTheDocument();
      await userEvent
        .setup()
        .click(
          drawer.getByRole("link", { name: language === "ja" ? "前の試行" : "Previous attempt" }),
        );
      const passed = within(await screen.findByRole("dialog", { name: /test/ }));
      const label = await passed.findByText(change);
      expect(passed.getByText(/3000 MiB/)).toBeInTheDocument();
      await userEvent.setup().click(await passed.findByText(/\+7 /));
      expect(passed.getByRole("link", { name: /83 B/ })).toHaveAttribute(
        "href",
        "/workspaces/acme/repos/demo/jobs/older",
      );
      expect(passed.getByText(/6100 MiB/)).toBeInTheDocument();
      const command = within(passed.getByRole("row", { name: /Commands|コマンド/ }));
      expect(command.getByText("4.0 GiB")).toHaveAttribute(
        "title",
        language === "ja" ? "4,294,967,296 バイト" : "4,294,967,296 bytes",
      );
      expect(command.getByTitle("1,234,567 ms")).toHaveTextContent(
        language === "ja" ? "20分34秒" : "20m 34s",
      );
      const save = within(passed.getByRole("row", { name: /Save|保存/ }));
      expect(save.getByText("789 B")).toBeInTheDocument();
      expect(save.getByText("456 ms")).toBeInTheDocument();
      expect(command.getByText("15.25% / 32.1%")).toBeInTheDocument();
      const restore = within(passed.getByRole("row", { name: /Restore|復元/ }));
      expect(restore.getByText("0 B")).toBeInTheDocument();
      expect(restore.getAllByText("—")).toHaveLength(2);
      expect(
        passed.getByText(
          language === "ja"
            ? "メモリ見積もり 5000 MiB（サンプル 3 件）"
            : "Memory estimate 5000 MiB from 3 samples",
        ),
      ).toBeInTheDocument();
      expect(
        passed.getByText(
          language === "ja"
            ? "ホストの予備 1000 MiB。残り予算 vCPU 4、メモリ 2000 MiB"
            : "Host reserve 1000 MiB. Remaining budget 4 vCPUs and 2000 MiB",
        ),
      ).toBeInTheDocument();
      expect(
        within(label.nextElementSibling as HTMLElement).getByRole("link", { name: recovery }),
      ).toHaveAttribute("href", "/workspaces/acme/repos/demo/jobs/att_failed");
    },
  );

  it.each(["en", "ja"] as const)(
    "disables manual retry on a historical attempt (%s)",
    async (language) => {
      const sha = "f".repeat(40);
      fakeApi({
        ...SHELL,
        "GET /api/v1/repos/acme/demo/pulls": page([]),
        [`GET /api/v1/repos/acme/demo/commits/${sha}`]: json(200, {
          sha,
          message: "Same tree",
          author: "Test",
          parents: [],
        }),
        [`GET /api/v1/repos/acme/demo/commits/${sha}/checks`]: json(200, {
          sha,
          checks_expected: true,
          checks: [],
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_historical": json(200, {
          id: "att_historical",
          job: "test",
          retry_supported: false,
          attempt: 2,
          sha,
          status: "completed",
          conclusion: "failure",
          runner: "cache-runner",
          allocation: { cpus: 4, vm_memory_mib: 4096, reserved_memory_mib: 4096 },
          runner_claim: { machine: null, memory_samples: 0, budget: null },
          details: "exit 1",
          artifact_names: [],
          reused_from: null,
        }),
        "GET /api/v1/repos/acme/demo/jobs/att_historical/log": json(200, {
          log: "historical attempt log",
          log_bytes: 20,
          truncated: false,
        }),
      });
      renderApp("/workspaces/acme/repos/demo/jobs/att_historical", language);
      const drawer = await screen.findByRole("dialog", { name: /test/ });
      expect(
        (await within(drawer).findByText(language === "ja" ? "ランナー" : "Runner"))
          .nextElementSibling,
      ).toHaveTextContent("cache-runner");
      expect(
        within(drawer).getByText(
          language === "ja"
            ? "メモリ見積もり 4096 MiB（サンプル 0 件のため VM サイズを使用）"
            : "Memory estimate 4096 MiB from VM size (0 samples)",
        ),
      ).toBeInTheDocument();
      expect(
        within(drawer).getByRole("button", { name: language === "ja" ? "再実行" : "Retry" }),
      ).toBeDisabled();
      expect(
        within(drawer).getByRole("link", {
          name: language === "ja" ? "テストの失敗履歴" : "Test failure history",
        }),
      ).toHaveAttribute("href", "/workspaces/acme/repos/demo/test-failures");
    },
  );

  it("leaves the default branch CI and test failure history out of the list header", async () => {
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo")]),
      "GET /api/v1/repos/acme/demo": json(200, repo("acme/demo")),
      "GET /api/v1/repos/acme/demo/pulls": page([]),
    });
    renderApp("/workspaces/acme/repos/demo");
    expect(await screen.findByText("No open pull requests.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Default branch CI|Checks of/ })).toBeNull();
    expect(screen.queryByRole("link", { name: "Test failure history" })).toBeNull();
    expect(fake.calls("GET", "/api/v1/repos/acme/demo/verification")).toHaveLength(0);
  });

  it("refreshes review status in the list after a pull event, preserving row navigation", async () => {
    const pr = pull({ review_states: [] });
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo")]),
      "GET /api/v1/repos/acme/demo/pulls": [
        page([pr]),
        page([
          {
            ...pr,
            review_states: [
              { member: "review-bot", requested: false, verdict: "approve", outdated: false },
            ],
          },
        ]),
      ],
    });
    const { client } = renderApp("/workspaces/acme/pulls");
    const row = await screen.findByRole("row", { name: "acme/demo !3 Fix login" });
    expect(await within(row).findByRole("img", { name: "Reviewers: no one" })).toBeInTheDocument();
    act(() => applyChange({ kind: "pull", path: "acme/demo", id: "3" }, client));
    const status = await within(row).findByRole("img", {
      name: "review-bot · Approved",
    });
    expect(fake.calls("GET", "/api/v1/repos/acme/demo/pulls")).toHaveLength(2);
    expect(fake.calls("GET", "/api/v1/repos/acme/demo/pulls/3/activity")).toHaveLength(0);
    const user = userEvent.setup();
    await user.click(status);
    expect(await screen.findByRole("tooltip")).toHaveTextContent("review-bot · Approved");
    expect(window.location.pathname).toBe("/workspaces/acme/repos/demo");
    await user.click(within(row).getByText("Fix login"));
    expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/pulls/3");
  });

  it("summarizes reviewers on a closed PR and follows the server's outdated flag", async () => {
    const pr = pull({
      state: "closed",
      landing: null,
      review_states: [
        { member: "pat", requested: false, verdict: "approve", outdated: false },
        { member: "lee", requested: false, verdict: "request_changes", outdated: false },
        { member: "tay", requested: false, verdict: "comment", outdated: true },
        { member: "kim", requested: true, verdict: "approve", outdated: true },
        { member: "sam", requested: true, verdict: null, outdated: false },
      ],
    });
    const updated = { ...pr, head_sha: "d".repeat(40), title: "New revision" };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([repo("acme/demo")]),
      "GET /api/v1/repos/acme/demo/pulls": [
        page([]),
        page([pr]),
        page([updated]),
        page([
          {
            ...updated,
            review_states: [
              { ...pr.review_states[0]!, outdated: true },
              ...pr.review_states.slice(1),
            ],
          },
        ]),
      ],
    });
    const notify = renderAppWithEvents("/workspaces/acme/repos/demo");
    await screen.findByText("No open pull requests.");
    await choose(userEvent.setup(), "State", "State: Closed");
    const row = within(await screen.findByRole("row", { name: "acme/demo !3 Fix login" }));
    expect(row.getByRole("img", { name: "pat · Approved" })).toHaveAttribute("tabindex", "0");
    expect(row.getByRole("img", { name: "lee · Changes requested" })).toBeVisible();
    expect(row.getByRole("img", { name: "tay · Commented (older revision)" })).toBeVisible();
    expect(
      row.getByRole("img", { name: "kim · Requested again, sam · Requested" }),
    ).toHaveTextContent("+2");
    expect(row.queryByRole("button")).not.toBeInTheDocument();
    expect(row.queryByRole("link")).not.toBeInTheDocument();
    notify({ kind: "upstream", path: "acme/demo" });
    await row.findByText("New revision");
    expect(row.getByRole("img", { name: "pat · Approved" })).toBeVisible();
    notify({ kind: "pull", path: "acme/demo", id: "3" });
    expect(await row.findByRole("img", { name: "pat · Approved (older revision)" })).toBeVisible();
    expect(fake.calls("GET", "/api/v1/repos/acme/demo/pulls/3/activity")).toHaveLength(0);
  });

  it("warns only when CI cannot run or an upstream cannot be followed, and a dismissed warning stays away", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/repos": page([]),
      "GET /api/v1/admin/diagnostics": json(200, {
        runner: { state: "no_runner", detail: "No runner has contacted Branvil." },
        upstream: {
          state: "problems",
          problems: [{ repository: "acme/demo", problem: "The reader's token was refused." }],
        },
      }),
    });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/settings/repositories");
    const warnings = await screen.findByRole("region", { name: "Warnings" });
    const runner = within(warnings).getByRole("alert", { name: "No CI runner is connected." });
    const upstream = within(warnings).getByRole("alert", {
      name: "The upstream of acme/demo cannot be followed.",
    });
    expect(runner).toBeVisible();
    expect(
      within(upstream).getByRole("link", { name: "Open the repository settings" }),
    ).toHaveAttribute("href", "/workspaces/acme/settings/repositories");
    await user.click(within(runner).getByRole("button", { name: "Close" }));
    expect(runner).not.toBeInTheDocument();
    expect(upstream).toBeInTheDocument();
  });

  it("warns while Branvil waits for the running CI jobs to stop, also when CI runs on another machine", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/members": page([]),
      "GET /api/v1/admin/diagnostics": json(200, {
        runner: { state: "stopping", detail: "Branvil is stopping." },
        upstream: { state: "following", problems: [] },
      }),
    });
    renderApp("/settings/repositories");
    const warnings = await screen.findByRole("region", { name: "Warnings" });
    expect(
      await within(warnings).findByText(/GuildBotics is waiting for CI jobs before stopping/),
    ).toBeInTheDocument();
  });

  it("waits for service warnings beyond the former one-second query deadline", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const diagnostics = vi.fn(async () => {
      // Native AbortSignal.timeout uses a clock that fake timers do not advance.
      await new Promise((resolve) => setTimeout(resolve, 1_100));
      return json(200, {
        runner: { state: "stopping", detail: "Branvil is stopping." },
      });
    });
    fakeApi({ ...SHELL, "GET /api/v1/admin/diagnostics": diagnostics });
    renderApp("/settings/repositories");
    await waitFor(() => expect(diagnostics).toHaveBeenCalled());
    await act(() => vi.advanceTimersByTimeAsync(1_100));
    const warnings = await screen.findByRole("region", { name: "Warnings" });
    expect(
      within(warnings).getByText(/GuildBotics is waiting for CI jobs before stopping/),
    ).toBeInTheDocument();
  });

  it("does not warn about the runner when CI is turned off", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/members": page([]),
      "GET /api/v1/admin/diagnostics": json(200, {
        runner: { state: "disabled", detail: "" },
        upstream: { state: "following", problems: [] },
      }),
    });
    renderApp("/settings/repositories");
    await screen.findByRole("heading", { name: "Repositories", level: 2 });
    expect(screen.queryByRole("region", { name: "Warnings" })).not.toBeInTheDocument();
  });
  it("says nothing while the page is connected, and warns once the connection has been lost for a while", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.stubGlobal("EventSource", FakeEventSource);
    // This page test has one document; cross-tab exclusivity and delivery are
    // covered by changeStream.test.tsx. jsdom does not implement Web Locks.
    vi.stubGlobal("navigator", {
      locks: {
        request: async (_name: string, _options: LockOptions, callback: () => Promise<void>) =>
          callback(),
      },
    });
    fakeApi({
      ...SHELL,
      "GET /-/guildbotics/api/session": json(200, SESSION),
      "GET /api/v1/admin/diagnostics": json(200, {
        upstream: { state: "following", problems: [] },
      }),
    });
    renderApp("/settings/repositories");
    await screen.findByRole("heading", { name: "Repositories", level: 2 });
    const stream = FakeEventSource.last as FakeEventSource;
    stream.open();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();

    const offlineWarning = { name: "The connection to the server is lost." };
    // A moment's drop, back before the warning is due, is not worth one.
    stream.drop();
    act(() => vi.advanceTimersByTime(LOST_AFTER_MS - 1));
    stream.open();
    act(() => vi.advanceTimersByTime(LOST_AFTER_MS));
    expect(screen.queryByRole("alert", offlineWarning)).not.toBeInTheDocument();

    // A longer one is, counted from its own start, and cannot be dismissed.
    stream.drop();
    act(() => vi.advanceTimersByTime(LOST_AFTER_MS - 1));
    expect(screen.queryByRole("alert", offlineWarning)).not.toBeInTheDocument();
    act(() => vi.advanceTimersByTime(1));
    const warning = screen.getByRole("alert", offlineWarning);
    expect(warning).toBeVisible();
    expect(within(warning).queryByRole("button", { name: "Close" })).not.toBeInTheDocument();

    stream.open();
    expect(screen.queryByRole("alert", offlineWarning)).not.toBeInTheDocument();
  });
});
