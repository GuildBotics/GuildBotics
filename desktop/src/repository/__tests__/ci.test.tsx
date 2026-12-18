import { unavailable } from "./retry";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { CiRunner, CiSettings } from "../api/types";
import { apiError, fakeApi, json, ME, renderApp, SESSION } from "../test/fakeApi";

const page = (items: unknown[]) => json(200, { items, next_cursor: null });

const SHELL = {
  "GET /api/v1/session": json(200, SESSION),
  "GET /api/v1/workspaces": page([{ name: "acme", lanes: [] }]),
  "GET /api/v1/admin/diagnostics": json(200, {}),
  "GET /api/v1/members": page([]),
};

const DIGEST = `sha256:${"4".repeat(64)}`;
const DEBIAN_DIGEST = `sha256:${"d".repeat(64)}`;

const CACHED = {
  reference: "guildbotics/agent-environment:dev",
  digest: DIGEST,
  size_bytes: 3701474304,
  created_at: "2026-10-18T12:00:00Z",
  used_by: [
    { repository: "sandbox/ci-check", jobs: ["tools", "long"] },
    { repository: "acme/demo", jobs: ["test"] },
  ],
};

const LIMITS = {
  max_cpus: 4,
  max_memory_mib: 4096,
  work_quota_mib: 16384,
  max_timeout_secs: 3600,
  cache_max_mib: 16384,
  max_jobs: 1,
  memory_reserve_percent: 10,
  max_member_runs: 1,
  member_cpus: 2,
  member_memory_mib: 4096,
};
const HUB_RUNNER: CiRunner = {
  name: "hub-runner",
  ci_state: "enabled",
  member_runs_enabled: true,
  member_run_preparation: null,
  connection: "online",
  last_seen_at: "2026-10-18T05:00:00.000Z",
  executor: "microsandbox",
  executor_state: "ready",
  executor_detail: null,
  architecture: "arm64",
  machine: null,
  resource_wait: null,
  version: "hub-build",
  version_matches: true,
  max_jobs: 1,
  running: [{ repo: "acme/demo", id: "att_1", job: "test", sha: "abcdef0123456789" }],
  missing_images: [],
  limits: LIMITS,
  limits_source: "default",
};
const REMOTE_RUNNER: CiRunner = {
  ...HUB_RUNNER,
  name: "desktop-runner",
  member_runs_enabled: false,
  connection: "offline",
  architecture: "amd64",
  version: "older-build",
  version_matches: false,
  running: [],
  missing_images: ["debian:bookworm"],
  limits: { ...LIMITS, max_cpus: 6, max_jobs: 2 },
  limits_source: "runner",
};
const NEW_RUNNER: CiRunner = {
  name: "new-runner",
  ci_state: "enabled",
  member_runs_enabled: false,
  member_run_preparation: null,
  connection: "never_seen",
  last_seen_at: null,
  executor: null,
  executor_state: null,
  executor_detail: null,
  architecture: null,
  version: null,
  version_matches: null,
  max_jobs: null,
  running: [],
  machine: null,
  resource_wait: null,
  missing_images: null,
  limits: LIMITS,
  limits_source: "default",
};

const CI = {
  runner: {
    state: "ready",
    detail: "1 runner(s) connected.",
    absent_secs: 30,
    stopping_until: null,
    runners: [HUB_RUNNER],
  },
  executor: {
    msb: "/Users/u/.guildbotics/data/msb/bin/msb",
    problem: null,
    home: "/Users/u/.guildbotics/runner/msb-home",
  },
  limits: LIMITS,
  images: { error: null, cached: [CACHED], missing: [] },
  operation: null,
  repositories: [
    { path: "acme/demo", ci_network: false },
    { path: "acme/web", ci_network: true },
    { path: "sandbox/ci-check", ci_network: true },
  ],
};

const withImages = (images: Partial<CiSettings["images"]>, operation: unknown = null) => ({
  ...CI,
  images: { ...CI.images, ...images },
  operation,
});

const RUNNING = {
  kind: "load",
  target: "/Users/u/image.tar",
  state: "running",
  detail: null,
  started_at: "2026-10-18T06:00:00Z",
  finished_at: null,
  loaded: [],
};

describe("CI settings", () => {
  it("links to machine approval instead of issuing runner credentials", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    renderApp("/settings/repositories/ci");
    expect((await screen.findAllByRole("link", { name: "Connected machines" }))[0]).toHaveAttribute(
      "href",
      expect.stringContaining("/machines"),
    );
  });
  it("shows backup failures with the receiver retention", async () => {
    fakeApi({
      ...SHELL,
      "GET /-/guildbotics/api/machines": json(200, {
        schedule: { Minutes: 60, Daily: "21:00" },
        host: "studio",
        port: "7878",
        fingerprint: "SHA256:example",
        pending: [],
        machines: [
          {
            id: "test",
            name: "Workshop",
            roles: ["runner", "backup"],
            last_seen: "2026-11-27T12:00:00Z",
            backup_state: {
              Since: "2026-11-25T12:00:00Z",
              Light: "2026-11-27T11:00:00Z",
              Full: "2026-11-26T21:00:00Z",
              Reason: "write",
              Failed: "2026-11-27T12:00:00Z",
              Destination: { Path: "/archive", Light: 24, Full: 7 },
            },
          },
        ],
      }),
    });
    renderApp("/settings/repositories/machines");
    expect(await screen.findByText(/Write failed/)).toHaveAttribute("role", "alert");
    expect(screen.getByText(/keep 24/)).toBeInTheDocument();
  });
  it("shows the blocked job, runner and resource shortfall, and reports unknown capacity", async () => {
    const resource_wait = {
      attempt_id: "att_waiting",
      repo: "acme/demo",
      job: "rust-test",
      cpu_shortfall: 2,
      memory_shortfall_mib: 2048,
    };
    const machine = { logical_cpus: 8, total_memory_mib: 16384, available_memory_mib: 1024 };
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, {
        ...CI,
        runner: {
          ...CI.runner,
          runners: [{ ...HUB_RUNNER, machine, resource_wait }, REMOTE_RUNNER],
        },
      }),
    });
    renderApp("/settings/repositories/ci");
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: `Edit ${HUB_RUNNER.name}` }));
    expect(
      await screen.findByText("8 logical CPUs, 16384 MiB memory, 1024 MiB available"),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: `Edit ${REMOTE_RUNNER.name}` }));
    expect(screen.getByText("Machine capacity is unknown")).toBeInTheDocument();
    const queue = screen.getByRole("region", { name: "CI jobs waiting for capacity" });
    expect(within(queue).getByRole("link", { name: "acme/demo · rust-test" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/jobs/att_waiting",
    );
    expect(queue).toHaveTextContent("hub-runner is short by 2 vCPUs and 2048 MiB of memory");
  });
  it.each([
    ["en", 1, 0, "hub-runner has a vCPU shortfall of 1"],
    ["en", 2, 0, "hub-runner has a vCPU shortfall of 2"],
    ["en", 0, 2048, "hub-runner is short by 2048 MiB of memory"],
    ["ja", 2, 0, "hub-runner で vCPU 2 不足"],
    ["ja", 0, 2048, "hub-runner でメモリ 2048 MiB 不足"],
  ] as const)(
    "shows only missing resources in %s when short by %i vCPUs and %i MiB",
    async (language, cpu_shortfall, memory_shortfall_mib, label) => {
      const resource_wait = {
        attempt_id: "att_waiting",
        repo: "acme/demo",
        job: "rust-test",
        cpu_shortfall,
        memory_shortfall_mib,
      };
      fakeApi({
        ...SHELL,
        "GET /api/v1/admin/ci": json(200, {
          ...CI,
          runner: { ...CI.runner, runners: [{ ...HUB_RUNNER, resource_wait }] },
        }),
      });
      renderApp("/settings/repositories/ci", language);
      const link = await screen.findByRole("link", { name: "acme/demo · rust-test" });
      expect(link.parentElement?.textContent).toBe(`acme/demo · rust-test — ${label}`);
    },
  );
  it("shows a commit headroom shortfall on its own", async () => {
    const resource_wait = {
      attempt_id: "att_waiting",
      repo: "acme/demo",
      job: "rust-test",
      cpu_shortfall: 0,
      memory_shortfall_mib: 0,
      commit_shortfall_mib: 4096,
    };
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, {
        ...CI,
        runner: { ...CI.runner, runners: [{ ...HUB_RUNNER, resource_wait }] },
      }),
    });
    renderApp("/settings/repositories/ci");
    const link = await screen.findByRole("link", { name: "acme/demo · rust-test" });
    expect(link.parentElement?.textContent).toBe(
      "acme/demo · rust-test — hub-runner is short by 4096 MiB of commit headroom",
    );
  });
  it("opens the runner the machine status page links to", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    renderApp("/settings/repositories/ci?runner=hub-runner");
    const runner = await screen.findByRole("region", { name: "Runner" });
    expect(
      await within(runner).findByRole("region", { name: "hub-runner settings" }),
    ).toBeInTheDocument();
  });
  it("places one editor under the selected runner and keeps shared settings outside the list", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    renderApp("/settings/repositories/ci");
    const sections = await screen.findByRole("navigation", { name: "Settings sections" });
    expect(await within(sections).findByRole("link", { name: "CI" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    expect(await screen.findByRole("heading", { name: "CI" })).toBeInTheDocument();
    expect(
      screen.getByText("Manage runners, resource limits, and network access for CI jobs."),
    ).toBeInTheDocument();

    const runner = await screen.findByRole("region", { name: "Runner" });
    expect(within(runner).getByText("Ready")).toBeInTheDocument();
    expect(within(runner).getByText("Connected runners: 1")).toBeInTheDocument();
    expect(
      within(runner).queryByRole("region", { name: "hub-runner settings" }),
    ).not.toBeInTheDocument();
    await userEvent.setup().click(within(runner).getByRole("button", { name: "Edit hub-runner" }));
    const configuration = within(runner).getByRole("region", { name: "hub-runner settings" });
    expect(within(configuration).getByRole("switch", { name: "CI" })).toBeChecked();
    expect(
      within(within(runner).getByRole("list", { name: "Runners" })).getByText("hub-runner"),
    ).toBeInTheDocument();

    const executor = screen.getByRole("region", { name: "Executor" });
    expect(
      within(executor).getByText("/Users/u/.guildbotics/data/msb/bin/msb"),
    ).toBeInTheDocument();
    expect(
      within(executor).getByRole("link", { name: "Manage images in Agent execution environment" }),
    ).toHaveAttribute("href", "/workspaces/acme/setup?section=environment#agent-environment-image");
    expect(screen.queryByRole("region", { name: "Images" })).not.toBeInTheDocument();

    const row = within(runner).getByRole("listitem");
    expect(row.firstElementChild?.nextElementSibling).toBe(configuration);
    const editor = within(configuration);
    for (const section of ["Display name", "CI and member runs"]) {
      expect(editor.getByRole("region", { name: section })).toBeInTheDocument();
    }
    expect(
      editor.queryByRole("button", { name: "Delete runner hub-runner" }),
    ).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Save" })).toEqual([
      editor.getByRole("button", { name: "Save" }),
    ]);
    expect(screen.getByRole("region", { name: "Shared CI settings" })).toContainElement(executor);
    expect(runner).not.toContainElement(executor);

    // Each repository links to its editor on the CI tab.
    const network = within(screen.getByRole("region", { name: "Network" })).getByRole("list", {
      name: "Network",
    });
    const [demo, web] = within(network).getAllByRole("listitem") as [HTMLElement, HTMLElement];
    expect(within(demo).getByRole("link", { name: "CI settings for acme/demo" })).toHaveAttribute(
      "href",
      "/workspaces/acme/repos/demo/settings",
    );
    expect(within(demo).getByText("Not allowed")).toBeInTheDocument();
    expect(within(web).getByText("Allowed")).toBeInTheDocument();
    expect(within(network).queryByText("sandbox/ci-check")).not.toBeInTheDocument();
  });

  it("lists the cached images with their size, date, users, and digest, and copies the tag as the reference", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/setup?section=environment");
    const images = await screen.findByRole("region", { name: "Images" });
    expect(within(images).queryByRole("alert")).not.toBeInTheDocument();
    const [row] = within(within(images).getByRole("list", { name: "In the cache" })).getAllByRole(
      "listitem",
    ) as [HTMLElement];
    expect(within(row).getByText("guildbotics/agent-environment:dev")).toBeInTheDocument();
    expect(row).toHaveTextContent("3.4 GiB · 10/18/2026 · Used by: acme/demo (test)");
    expect(within(row).queryByText("Added")).not.toBeInTheDocument();
    // The digest of the version the cache holds on one line, cut in the middle; the full value in its title.
    expect(within(row).getByText(`sha256:44444444…${"4".repeat(9)}`)).toHaveAttribute(
      "title",
      DIGEST,
    );
    // A pipeline names the image by its tag.
    await user.click(within(row).getByRole("button", { name: "Copy reference" }));
    expect(await navigator.clipboard.readText()).toBe("guildbotics/agent-environment:dev");
    expect(await within(row).findByRole("button", { name: "Copied" })).toBeInTheDocument();
  });

  it("leaves out who uses an image no pipeline names", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, withImages({ cached: [{ ...CACHED, used_by: [] }] })),
    });
    renderApp("/workspaces/acme/setup?section=environment");
    const [row] = within(await screen.findByRole("list", { name: "In the cache" })).getAllByRole(
      "listitem",
    ) as [HTMLElement];
    expect(row).toHaveTextContent("3.4 GiB · 10/18/2026");
    expect(row).not.toHaveTextContent("Used by");
  });

  it("invites to add an image when the cache holds none", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, withImages({ cached: [] })) });
    renderApp("/workspaces/acme/setup?section=environment");
    const images = await screen.findByRole("region", { name: "Images" });
    expect(within(images).getByText("Add an image for jobs to run in")).toBeInTheDocument();
    expect(
      within(images).getByText(
        "Write the added image's reference as image in .guildbotics-ci.toml.",
      ),
    ).toBeInTheDocument();
    expect(within(images).queryByRole("list")).not.toBeInTheDocument();
    expect(within(images).getByRole("button", { name: "Add image" })).toBeInTheDocument();
  });

  it("warns of each image pipelines name that the cache does not hold", async () => {
    const missing = [
      {
        image: "guildbotics/agent-environment:next",
        repositories: [
          { repository: "acme/demo", jobs: ["test", "desktop-quality"] },
          { repository: "sandbox/ci-check", jobs: ["foreign-check"] },
        ],
      },
      {
        image: "alpine:3.20",
        repositories: [
          { repository: "acme/web", jobs: ["lint"] },
          { repository: "acme/demo", jobs: ["docs"] },
        ],
      },
    ];
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, withImages({ missing })) });
    renderApp("/workspaces/acme/setup?section=environment");
    const images = await screen.findByRole("region", { name: "Images" });
    const [agent, absent] = within(images).getAllByRole("alert") as [HTMLElement, HTMLElement];
    expect(agent).toHaveTextContent(
      "The image that test, desktop-quality of acme/demo use is not in the cache",
    );
    expect(within(agent).getByText("guildbotics/agent-environment:next")).toBeInTheDocument();
    expect(
      within(agent).getByText("Jobs fail to start until it is added. Add it with Add image."),
    ).toBeInTheDocument();
    expect(absent).toHaveTextContent(
      "The image that lint of acme/web · docs of acme/demo use is not in the cache",
    );
    expect(within(absent).getByText("alpine:3.20")).toBeInTheDocument();
    expect(
      within(absent).getByText("Jobs fail to start until it is added. Add it with Add image."),
    ).toBeInTheDocument();
    // The cached image is still listed under the warnings.
    expect(within(images).getByRole("list", { name: "In the cache" })).toBeInTheDocument();
  });

  it("adds an image from a file: the source switches the field, and the dialog opens fresh again", async () => {
    const failed = {
      ...RUNNING,
      state: "failed",
      detail: "Not an image archive.",
      finished_at: "2026-10-18T06:00:01Z",
    };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, CI),
      "POST /api/v1/admin/ci/images/load": json(202, { ...CI, operation: failed }),
    });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/setup?section=environment");
    await user.click(
      within(await screen.findByRole("region", { name: "Images" })).getByRole("button", {
        name: "Add image",
      }),
    );
    let dialog = await screen.findByRole("dialog", { name: "Add image" });
    expect(within(dialog).getByRole("radio", { name: "Pull from a registry" })).toBeChecked();
    expect(within(dialog).getByRole("textbox", { name: "Image reference" })).toHaveAttribute(
      "placeholder",
      "debian:bookworm",
    );
    expect(within(dialog).getByRole("button", { name: "Add" })).toBeDisabled();

    await user.click(within(dialog).getByRole("radio", { name: "Load from a file on the Hub" }));
    expect(
      within(dialog).queryByRole("textbox", { name: "Image reference" }),
    ).not.toBeInTheDocument();
    const path = within(dialog).getByRole("textbox", { name: "Absolute path of the archive" });
    expect(path).toHaveAttribute("placeholder", "/path/to/image.tar");
    expect(path).toHaveAccessibleDescription("A docker save or OCI archive (.tar) on the Hub.");
    await user.type(path, " /Users/u/image.tar ");
    await user.click(within(dialog).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(fake.calls("POST", "/api/v1/admin/ci/images/load")).toHaveLength(1));
    expect(fake.calls("POST", "/api/v1/admin/ci/images/load")[0]?.body).toEqual({
      path: "/Users/u/image.tar",
    });
    expect(await within(dialog).findByText("Not an image archive.")).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: "Add image" }));
    dialog = await screen.findByRole("dialog", { name: "Add image" });
    expect(within(dialog).getByRole("radio", { name: "Pull from a registry" })).toBeChecked();
    expect(within(dialog).getByRole("textbox", { name: "Image reference" })).toHaveValue("");
    expect(within(dialog).queryByText("Not an image archive.")).not.toBeInTheDocument();
  });

  it("pulls an image, follows the running operation to what it added, and marks it in the list", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const pulling = { ...RUNNING, kind: "pull", target: "debian:bookworm" };
    const pulled = {
      ...pulling,
      state: "succeeded",
      finished_at: "2026-10-18T06:01:00Z",
      loaded: [{ reference: "debian:bookworm" }],
    };
    const debian = {
      ...CACHED,
      reference: "debian:bookworm",
      digest: DEBIAN_DIGEST,
      size_bytes: 123 * 2 ** 20,
      used_by: [],
    };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": [
        json(200, CI),
        json(200, withImages({ cached: [CACHED, debian] }, pulled)),
      ],
      "POST /api/v1/admin/ci/images/pull": [
        apiError(409, "conflict", "An image operation is running."),
        json(202, { ...CI, operation: pulling }),
      ],
    });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/setup?section=environment");
    await user.click(await screen.findByRole("button", { name: "Add image" }));
    const dialog = await screen.findByRole("dialog", { name: "Add image" });
    await user.type(
      within(dialog).getByRole("textbox", { name: "Image reference" }),
      " debian:bookworm ",
    );

    // Another operation started elsewhere: the service refuses, and the dialog says so.
    await user.click(within(dialog).getByRole("button", { name: "Add" }));
    expect(
      await within(dialog).findByText(
        "Another image operation is running. Try again when it has finished.",
      ),
    ).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(fake.calls("POST", "/api/v1/admin/ci/images/pull")).toHaveLength(2));
    expect(fake.calls("POST", "/api/v1/admin/ci/images/pull")[1]?.body).toEqual({
      reference: "debian:bookworm",
    });
    // While it runs, no other operation can start, and the page polls until it ends.
    expect(
      await within(dialog).findByText("An image is being added: debian:bookworm"),
    ).toBeInTheDocument();
    await user.type(
      within(dialog).getByRole("textbox", { name: "Image reference" }),
      "alpine:3.20",
    );
    expect(within(dialog).getByRole("button", { name: "Add" })).toBeDisabled();
    expect(fake.calls("GET", "/api/v1/admin/ci")).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    const added = await within(dialog).findByRole("list", { name: "Added images" });
    expect(fake.calls("GET", "/api/v1/admin/ci")).toHaveLength(2);
    expect(within(added).getByText("Added debian:bookworm")).toBeInTheDocument();
    await user.click(within(added).getByRole("button", { name: "Copy reference" }));
    expect(await navigator.clipboard.readText()).toBe("debian:bookworm");
    expect(within(dialog).getByRole("button", { name: "Add" })).toBeEnabled();

    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    const [agent, pulledRow] = within(
      screen.getByRole("list", { name: "In the cache" }),
    ).getAllByRole("listitem") as [HTMLElement, HTMLElement];
    expect(within(pulledRow).getByText("Added")).toBeInTheDocument();
    expect(within(agent).queryByText("Added")).not.toBeInTheDocument();
  });

  it("says why Add is busy when an operation started elsewhere is running", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, { ...CI, operation: RUNNING }) });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/setup?section=environment");
    const images = await screen.findByRole("region", { name: "Images" });
    expect(
      within(images).getByText("An image is being added: /Users/u/image.tar"),
    ).toBeInTheDocument();
    await user.click(within(images).getByRole("button", { name: "Add image" }));
    const dialog = await screen.findByRole("dialog", { name: "Add image" });
    expect(
      within(dialog).getByText("An image is being added: /Users/u/image.tar"),
    ).toBeInTheDocument();
    await user.type(
      within(dialog).getByRole("textbox", { name: "Image reference" }),
      "debian:bookworm",
    );
    expect(within(dialog).getByRole("button", { name: "Add" })).toBeDisabled();
  });

  it("opens a repository's editor on its CI tab from the network list", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, CI),
      "GET /api/v1/repos": page([
        {
          path: "acme/demo",
          default_branch: "main",
          clone_url: "",
          url: "",
          protected_branches: [],
          responder: { member: "aiko", chosen: false, automatic: "aiko" },
          ci_network: false,
          labels: [],
          upstream: null,
          revision: 1,
        },
      ]),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    await user.click(await screen.findByRole("link", { name: "CI settings for acme/demo" }));
    expect(window.location.pathname).toBe("/workspaces/acme/repos/demo/settings");
    expect(await screen.findByRole("tab", { name: "CI", selected: true })).toBeInTheDocument();
    expect(screen.getByRole("switch", { name: /^Network for jobs/ })).not.toBeChecked();
  });

  it("switches member work independently from CI", async () => {
    const path = "/api/v1/admin/ci/runners/desktop-runner/member-runs";
    const settings = (member_runs_enabled: boolean) => ({
      ...CI,
      runner: {
        ...CI.runner,
        runners: [HUB_RUNNER, { ...REMOTE_RUNNER, member_runs_enabled }],
      },
    });
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": [json(200, settings(false)), json(200, settings(true))],
      [`PUT ${path}`]: json(200, settings(true)),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    const list = await screen.findByRole("list", { name: "Runners" });
    await user.click(within(list).getByRole("button", { name: `Edit ${HUB_RUNNER.name}` }));
    expect(screen.getByRole("switch", { name: "Member runs" })).toBeChecked();
    await user.click(within(list).getByRole("button", { name: `Edit ${REMOTE_RUNNER.name}` }));
    const toggle = screen.getByRole("switch", { name: "Member runs" });
    expect(toggle).not.toBeChecked();
    await user.click(toggle);
    expect(fake.calls("PUT", path)).toHaveLength(0);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText("Saved.");
    expect(toggle).toBeChecked();
    expect(fake.calls("PUT", path)[0]?.body).toEqual({ enabled: true });
    expect(screen.getByRole("switch", { name: "CI" })).toBeChecked();
  });

  it("retries only edits still pending after a partial save", async () => {
    const base = "/api/v1/admin/ci/runners/hub-runner";
    const afterLimits = { ...HUB_RUNNER, limits: { ...LIMITS, max_cpus: 3 } };
    const afterCi = { ...afterLimits, ci_state: "disabled" };
    const afterRuns = { ...afterCi, member_runs_enabled: false };
    const settings = (runner: unknown) =>
      json(200, { ...CI, runner: { ...CI.runner, runners: [runner] } });
    const member = (display_name: string) => ({
      name: HUB_RUNNER.name,
      display_name,
      kind: "runner",
      accounts: [],
      reviewers: [],
    });
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, CI),
      "GET /api/v1/members": [page([member("Studio")]), page([member("Build Studio")])],
      "PATCH /api/v1/members/hub-runner": json(200, member("Build Studio")),
      "GET /api/v1/members/hub-runner/tokens": page([]),
      [`PUT ${base}/limits`]: settings(afterLimits),
      [`PUT ${base}/ci`]: settings(afterCi),
      [`PUT ${base}/member-runs`]: [apiError(500, "internal", "Save failed"), settings(afterRuns)],
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    await user.click(await screen.findByRole("button", { name: "Edit Studio (hub-runner)" }));
    const name = await screen.findByRole("textbox", { name: "Display name" });
    await user.clear(name);
    await user.type(name, "Build Studio");
    const cpus = screen.getByRole("textbox", { name: "CPUs per job" });
    await user.clear(cpus);
    await user.type(cpus, "3");
    await user.click(screen.getByRole("switch", { name: "CI" }));
    await user.click(screen.getByRole("switch", { name: "Member runs" }));
    const save = screen.getByRole("button", { name: "Save" });
    await user.click(save);
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(name).toHaveValue("Build Studio");
    expect(cpus).toHaveValue("3");
    expect(screen.getByText("CI stopped")).toBeInTheDocument();
    expect(screen.getByRole("switch", { name: "Member runs" })).not.toBeChecked();
    await user.click(save);
    await screen.findByText("Saved.");
    expect(fake.calls("PATCH", "/api/v1/members/hub-runner")).toHaveLength(1);
    expect(fake.calls("PUT", `${base}/limits`)).toHaveLength(1);
    expect(fake.calls("PUT", `${base}/ci`)).toHaveLength(1);
    expect(fake.calls("PUT", `${base}/member-runs`)).toHaveLength(2);
  });

  it("localizes server status on a Japanese screen", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    renderApp("/settings/repositories/ci", "ja");
    expect(await screen.findByText("接続中のランナー 1 台")).toBeInTheDocument();
    expect(screen.queryByText(CI.runner.detail)).not.toBeInTheDocument();
  });

  it.each([
    {
      language: "en" as const,
      preparing: "Preparing the snapshot.",
      failed:
        "A declared custom image is missing from the runner’s local image store. The runner will retry automatically.",
      mismatch:
        "A local custom image does not match the declared CPU or digest. Check the workspace’s image declaration.",
      architecture:
        "A custom image has no declared digest for this runner’s CPU. Add the digest for this CPU to the workspace’s image declaration.",
    },
    {
      language: "ja" as const,
      preparing: "スナップショットを準備しています。",
      failed:
        "宣言された独自イメージがランナーのローカルストアにありません。ランナーが自動でやり直します。",
      mismatch:
        "ローカルの独自イメージの CPU またはダイジェストが宣言と一致しません。ワークスペースのイメージの宣言を確認してください。",
      architecture:
        "このランナーの CPU 用のダイジェストが宣言されていない独自イメージがあります。ワークスペースのイメージの宣言に、この CPU のダイジェストを追加してください。",
    },
  ])(
    "shows member snapshot preparation in $language",
    async ({ language, preparing, failed, mismatch, architecture }) => {
      fakeApi({
        ...SHELL,
        "GET /api/v1/admin/ci": json(200, {
          ...CI,
          runner: {
            ...CI.runner,
            runners: [
              {
                ...REMOTE_RUNNER,
                connection: "online",
                version_matches: true,
                member_runs_enabled: true,
                member_run_preparation: { state: "preparing" },
              },
              {
                ...HUB_RUNNER,
                name: "failed-runner",
                member_run_preparation: { state: "failed", reason: "image_missing" },
              },
              {
                ...HUB_RUNNER,
                name: "mismatched-runner",
                member_run_preparation: { state: "failed", reason: "image_mismatch" },
              },
              {
                ...HUB_RUNNER,
                name: "undeclared-runner",
                member_run_preparation: { state: "failed", reason: "image_architecture" },
              },
            ],
          },
        }),
      });
      const user = userEvent.setup();
      renderApp("/settings/repositories/ci", language);
      const editRunner =
        language === "ja" ? (name: string) => `${name} を編集` : (name: string) => `Edit ${name}`;
      await user.click(await screen.findByRole("button", { name: editRunner(REMOTE_RUNNER.name) }));
      expect(await screen.findByText((value) => value.startsWith(preparing))).toHaveAttribute(
        "role",
        "status",
      );
      await user.click(screen.getByRole("button", { name: editRunner("failed-runner") }));
      expect(screen.getByText(failed)).toHaveAttribute("role", "status");
      expect(screen.queryByText((value) => value.startsWith(preparing))).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: editRunner("mismatched-runner") }));
      expect(screen.getByText(mismatch)).toHaveAttribute("role", "status");
      await user.click(screen.getByRole("button", { name: editRunner("undeclared-runner") }));
      expect(screen.getByText(architecture)).toHaveAttribute("role", "status");
    },
  );

  it.each([
    { member_run_preparation: { state: "ready" } },
    { member_runs_enabled: false },
    { connection: "offline" },
    { version_matches: false },
  ])("hides member snapshot preparation for %j", async (change) => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, {
        ...CI,
        runner: {
          ...CI.runner,
          runners: [
            {
              ...HUB_RUNNER,
              member_run_preparation: { state: "failed", reason: "snapshot" },
              ...change,
            },
          ],
        },
      }),
    });
    renderApp("/settings/repositories/ci");
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: `Edit ${HUB_RUNNER.name}` }));
    await screen.findByRole("switch", { name: "Member runs" });
    expect(screen.queryByText(/snapshot|retry automatically/i)).not.toBeInTheDocument();
  });

  it("switches CI for the selected runner and shows draining separately from contact", async () => {
    const path = "/api/v1/admin/ci/runners/desktop-runner/ci";
    const remote = {
      ...REMOTE_RUNNER,
      connection: "online",
      running: [{ repo: "acme/demo", id: "att_1", job: "test", sha: "abcdef0123456789" }],
    };
    const draining = { ...remote, ci_state: "draining" };
    const stopped = { ...draining, connection: "offline", ci_state: "disabled", running: [] };
    const settings = (runner: typeof remote | typeof draining | typeof stopped) => ({
      ...CI,
      runner: { ...CI.runner, runners: [HUB_RUNNER, runner] },
    });
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": [json(200, settings(remote)), json(200, settings(stopped))],
      [`PUT ${path}`]: [json(200, settings(draining)), json(200, settings(remote))],
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    const list = await screen.findByRole("list", { name: "Runners" });
    const panel = (name: string) =>
      within(screen.getByRole("region", { name: `${name} settings` }));
    await user.click(within(list).getByRole("button", { name: `Edit ${HUB_RUNNER.name}` }));
    expect(panel(HUB_RUNNER.name).getByRole("switch", { name: "CI" })).toBeChecked();
    await user.click(within(list).getByRole("button", { name: `Edit ${remote.name}` }));
    const toggle = panel(remote.name).getByRole("switch", { name: "CI" });
    expect(toggle).toBeChecked();
    await user.click(toggle);
    expect(fake.calls("PUT", path)).toHaveLength(0);
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.calls("PUT", path)[0]?.body).toEqual({ enabled: false });
    expect(await within(list).findByText("Waiting for CI to stop")).toBeInTheDocument();
    expect(toggle).not.toBeChecked();
    expect(await within(list).findByText("CI stopped")).toBeInTheDocument();
    expect(within(list).getByText("Contact lost")).toBeInTheDocument();
    await user.click(toggle);
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.calls("PUT", path)[1]?.body).toEqual({ enabled: true });
    await waitFor(() => expect(toggle).toBeChecked());
  });

  it("shows a version mismatch warning for the only online runner when the automatic runner is off", async () => {
    const runner = {
      ...CI.runner,
      state: "executor_unavailable",
      detail: "runner build differs",
      version_mismatch: { name: REMOTE_RUNNER.name, version: REMOTE_RUNNER.version },
      runners: [{ ...REMOTE_RUNNER, connection: "online" }],
    };
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, { ...CI, runner }),
      "GET /api/v1/admin/diagnostics": json(200, { runner }),
    });
    renderApp("/settings/repositories/ci");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "desktop-runner reported version older-build, which differs from the Hub.",
    );
  });

  it("names runners by their display names and renames the selected one on this page", async () => {
    const resource_wait = {
      attempt_id: "att_waiting",
      repo: "acme/demo",
      job: "rust-test",
      cpu_shortfall: 2,
      memory_shortfall_mib: 0,
    };
    const runner = {
      ...CI.runner,
      state: "executor_unavailable",
      detail: "runner build differs",
      version_mismatch: { name: REMOTE_RUNNER.name, version: REMOTE_RUNNER.version },
      runners: [{ ...HUB_RUNNER, resource_wait }, REMOTE_RUNNER, NEW_RUNNER],
    };
    const member = (name: string, display_name: string) => ({
      name,
      display_name,
      kind: "runner",
      accounts: [],
      reviewers: [],
    });
    const others = [
      member(REMOTE_RUNNER.name, "Gaming PC"),
      member(NEW_RUNNER.name, NEW_RUNNER.name),
    ];
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, { ...CI, runner }),
      "GET /api/v1/admin/diagnostics": json(200, { runner }),
      // NEW_RUNNER has no display name of its own: its name is its display name.
      "GET /api/v1/members": [
        page([member(HUB_RUNNER.name, "Mac mini"), ...others]),
        page([member(HUB_RUNNER.name, "Studio"), ...others]),
      ],
      [`PATCH /api/v1/members/${HUB_RUNNER.name}`]: json(200, member(HUB_RUNNER.name, "Studio")),
      [`GET /api/v1/members/${HUB_RUNNER.name}/tokens`]: page([
        {
          id: "tok_1",
          label: "runner-join",
          created_at: "2026-11-20T00:00:00Z",
          last_used_at: null,
        },
      ]),
      [`GET /api/v1/members/${REMOTE_RUNNER.name}/tokens`]: page([]),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    const list = await screen.findByRole("list", { name: "Runners" });
    const edit = await within(list).findByRole("button", { name: "Edit Mac mini (hub-runner)" });
    expect(edit).toHaveAttribute("aria-expanded", "false");
    expect(
      screen.queryByRole("region", { name: "Mac mini (hub-runner) settings" }),
    ).not.toBeInTheDocument();
    await user.click(edit);
    expect(edit).toHaveAttribute("aria-expanded", "true");
    expect(edit.closest("[role=listitem]")).toContainElement(
      screen.getByRole("region", { name: "Mac mini (hub-runner) settings" }),
    );
    expect(
      within(list).getByRole("button", { name: "Edit Gaming PC (desktop-runner)" }),
    ).toBeInTheDocument();
    expect(within(list).getByRole("button", { name: "Edit new-runner" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "CI jobs waiting for capacity" })).toHaveTextContent(
      "Mac mini has a vCPU shortfall of 2",
    );
    expect(
      screen.getByRole("region", { name: "Mac mini (hub-runner) settings" }),
    ).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Gaming PC reported version older-build, which differs from the Hub.",
    );

    // The selected runner is renamed here, by its name; every place shows the new display name.
    const naming = screen.getByRole("region", { name: "Display name" });
    expect(naming).toHaveTextContent("Leave it empty to show hub-runner.");
    const field = within(naming).getByRole("textbox", { name: "Display name" });
    expect(field).toHaveValue("Mac mini");
    await user.clear(field);
    await user.type(field, "  Studio ");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.calls("PATCH", `/api/v1/members/${HUB_RUNNER.name}`)[0]?.body).toEqual({
      display_name: "Studio",
    });
    expect(
      await within(list).findByRole("button", { name: "Edit Studio (hub-runner)" }),
    ).toHaveAttribute("aria-expanded", "true");
    expect(within(naming).getByRole("textbox", { name: "Display name" })).toHaveValue("Studio");

    expect(screen.queryByRole("button", { name: "Issue token" })).not.toBeInTheDocument();
    await user.click(within(list).getByRole("button", { name: "Edit Gaming PC (desktop-runner)" }));
    expect(edit).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps the open runner editor when another joins at the top of the polled list", async () => {
    // Without a runner reporting, the page polls the settings every 3 seconds.
    const waiting = { ...CI.runner, state: "no_runner", detail: "No runner." };
    const before = { ...CI, runner: { ...waiting, runners: [REMOTE_RUNNER] } };
    const after = { ...CI, runner: { ...waiting, runners: [HUB_RUNNER, REMOTE_RUNNER] } };
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": [json(200, before), json(200, after)],
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    const edit = await screen.findByRole("button", { name: `Edit ${REMOTE_RUNNER.name}` });
    await user.click(edit);
    const editor = screen.getByRole("region", { name: `${REMOTE_RUNNER.name} settings` });
    const list = screen.getByRole("list", { name: "Runners" });
    await waitFor(
      () =>
        expect(
          within(list).getByRole("button", { name: `Edit ${HUB_RUNNER.name}` }),
        ).toBeInTheDocument(),
      { timeout: 10_000 },
    );
    expect(
      within(list).getByRole("button", { name: `Edit ${REMOTE_RUNNER.name}` }),
    ).toHaveAttribute("aria-expanded", "true");
    expect(editor).toBeInTheDocument();
    expect(within(editor).getByRole("textbox", { name: "Display name" })).toHaveValue(
      REMOTE_RUNNER.name,
    );
  });

  it("shows runner reports and saves the selected offline runner's resources without a global warning", async () => {
    const offlineMatch = { ...HUB_RUNNER, name: "stopped-runner", connection: "offline" };
    const measured = {
      ...REMOTE_RUNNER,
      member_runs_enabled: true,
      machine: { logical_cpus: 16, total_memory_mib: 32768, available_memory_mib: 16000 },
    };
    const source = { cpu_fallback: false, memory_fallback: true };
    let release!: () => void;
    const refresh = new Promise<void>((resolve) => {
      release = resolve;
    });
    const runner = { ...CI.runner, runners: [HUB_RUNNER, measured, NEW_RUNNER, offlineMatch] };
    const saved = {
      ...REMOTE_RUNNER,
      limits: { ...REMOTE_RUNNER.limits, max_cpus: 8, max_member_runs: 3 },
    };
    const path = "/api/v1/admin/ci/runners/desktop-runner/limits";
    const fake = fakeApi({
      ...SHELL,
      "POST /api/v1/admin/ci/runners/desktop-runner/capacity": async ({ body }) => {
        const { limits, ci_enabled } = body as { limits: typeof LIMITS; ci_enabled: boolean };
        const updated = limits.max_member_runs === 3;
        if (updated) await refresh;
        return json(200, {
          full: {
            max_jobs: updated ? 1 : 4,
            max_member_runs: 3,
            cpu_limit: 16,
            memory_limit_mib: 29491,
          },
          spare: {
            job_shortfalls: [{ resource: "cpu", estimate: 13, limit: 12, other_count: 1 }],
            max_jobs: 0,
            max_member_runs: ci_enabled ? 2 : 5,
            cpu_limit: 12,
            memory_limit_mib: 22118,
          },
          ci: source,
          members: source,
          allocated_cpus: updated ? 18 : 14,
          estimated_cpus: 8,
          estimated_memory_mib: 12288,
        });
      },
      [`GET /api/v1/members/${offlineMatch.name}/tokens`]: page([]),
      [`GET /api/v1/members/${NEW_RUNNER.name}/tokens`]: page([]),
      "GET /api/v1/admin/ci": json(200, { ...CI, runner }),
      "GET /api/v1/admin/diagnostics": json(200, { runner }),
      "GET /api/v1/members/hub-runner/tokens": page([]),
      "GET /api/v1/members/desktop-runner/tokens": page([]),
      [`PUT ${path}`]: json(200, {
        ...CI,
        runner: { ...runner, runners: [HUB_RUNNER, saved, NEW_RUNNER, offlineMatch] },
      }),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/ci");
    const list = await screen.findByRole("list", { name: "Runners" });
    const row = (name: string) =>
      within(
        within(list)
          .getAllByRole("listitem")
          .find((item) => within(item).queryByRole("button", { name: `Edit ${name}` }))!,
      );
    const tone = (label: HTMLElement) =>
      label.closest<HTMLElement>(".mantine-Badge-root")?.style.getPropertyValue("--badge-bg");
    await user.click(within(list).getByRole("button", { name: `Edit ${HUB_RUNNER.name}` }));
    for (const label of ["Connected", "microsandbox · Ready", "Hub version (hub-build)"]) {
      expect(tone(row(HUB_RUNNER.name).getByText(label))).toBe("var(--color-bg-hover)");
    }
    expect(row(HUB_RUNNER.name).getByText("1 / 1 running attempts")).toBeInTheDocument();
    for (const offline of [REMOTE_RUNNER, offlineMatch]) {
      await user.click(within(list).getByRole("button", { name: `Edit ${offline.name}` }));
      expect(tone(row(offline.name).getByText("Contact lost"))).toContain("warning");
      expect(tone(row(offline.name).getByText("microsandbox · Ready"))).toBe(
        "var(--color-bg-hover)",
      );
      expect(row(offline.name).getByText("Last report")).toBeInTheDocument();
    }
    expect(tone(row(offlineMatch.name).getByText("Hub version (hub-build)"))).toBe(
      "var(--color-bg-hover)",
    );
    expect(within(list).getByText("No contact since the Hub started")).toBeInTheDocument();
    await waitFor(() => expect(fake.calls("GET", "/api/v1/admin/diagnostics")).toHaveLength(1));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    const limits = () => screen.getByRole("region", { name: "CI and member runs" });
    expect(within(limits()).getByRole("textbox", { name: "CPUs per job" })).toHaveValue("4");
    expect(screen.getByText("Hub defaults")).toBeInTheDocument();
    await user.click(within(list).getByRole("button", { name: "Edit desktop-runner" }));
    expect(
      within(list).getByText("Version differs from the Hub (older-build)"),
    ).toBeInTheDocument();
    expect(within(list).getByText("Missing images for amd64: debian:bookworm")).toBeInTheDocument();
    const config = within(screen.getByRole("region", { name: "desktop-runner settings" }));
    const machine = within(config.getByRole("region", { name: "Whole machine" }));
    const job = within(config.getByRole("region", { name: "CI" }));
    expect(machine.getAllByRole("textbox")).toHaveLength(1);
    expect(job.getAllByRole("textbox")).toHaveLength(6);
    expect(
      job.getByRole("textbox", { name: "Work directory space (MiB)" }),
    ).toHaveAccessibleDescription(
      "Additional space a job can write after checkout and cache restoration.",
    );
    expect(job.getByRole("textbox", { name: "Time limit (seconds)" })).toHaveAccessibleDescription(
      "Caps the pipeline’s timeout_secs and sets the limit for jobs that omit it.",
    );
    const runs = within(config.getByRole("region", { name: "Member runs" }));
    const parallel = runs.getByRole("textbox", { name: "Parallel runs" });
    expect(
      await job.findByText(
        "With member runs (1), one job exceeds the CPU limit (estimated 13, limit 12)",
      ),
    ).toBeVisible();
    expect(runs.getByRole("button", { name: "Use recommended 2" })).toBeEnabled();
    const toggle = job.getByRole("switch", { name: "CI" });
    await user.click(toggle);
    expect(await runs.findByRole("button", { name: "Use recommended 5" })).toBeEnabled();
    expect(
      fake.calls("POST", "/api/v1/admin/ci/runners/desktop-runner/capacity").at(-1)?.body,
    ).toEqual({ limits: measured.limits, ci_enabled: false, member_runs_enabled: true });
    expect(job.queryByText(/exceeds/)).toBeNull();
    expect(job.queryByRole("button", { name: /Use recommended/ })).toBeNull();
    await user.click(toggle);
    await user.click(config.getByText("Use full capacity"));
    await user.click(runs.getByRole("button", { name: "Use recommended 3" }));
    expect(parallel).toHaveValue("3");
    const total = config.getByText(/14 allocated/);
    const recommendation = job.getByRole("button", { name: "Use recommended 4" });
    expect(recommendation).toBeDisabled();
    await waitFor(() =>
      expect(
        fake.calls("POST", "/api/v1/admin/ci/runners/desktop-runner/capacity").at(-1)?.body,
      ).toMatchObject({ limits: { max_member_runs: 3 } }),
    );
    expect(total).toBeVisible();
    expect(recommendation).toBeDisabled();
    release();
    expect(await job.findByRole("button", { name: "Use recommended 1" })).toBeEnabled();
    expect(config.getByText(/18 allocated/)).toBeVisible();
    expect(job.getByRole("textbox", { name: "Parallel jobs" })).toHaveValue("2");
    expect(job.getByRole("textbox", { name: "Memory per job (MiB)" })).toHaveValue("4096");
    const cpus = job.getByRole("textbox", { name: "CPUs per job" });
    expect(cpus).toHaveValue("6");
    expect(screen.getByText("Saved for this runner")).toBeInTheDocument();
    await user.clear(cpus);
    await user.type(cpus, "8");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(fake.calls("PUT", path)[0]?.body).toEqual(saved.limits);
    await user.click(within(list).getByRole("button", { name: "Edit new-runner" }));
    expect(within(limits()).getByRole("textbox", { name: "CPUs per job" })).toHaveValue("4");
  });

  it("follows a runner switched on until it reports", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const starting = {
      ...CI,
      runner: {
        ...CI.runner,
        state: "no_runner",
        detail: "No runner has contacted Branvil.",
        runners: [],
      },
    };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": [json(200, starting), json(200, CI)],
    });
    renderApp("/settings/repositories/ci");
    const runner = await screen.findByRole("region", { name: "Runner" });
    expect(within(runner).getByText("No runner")).toBeInTheDocument();
    expect(fake.calls("GET", "/api/v1/admin/ci")).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(3_000));
    expect(await within(runner).findByText("Ready")).toBeInTheDocument();
    expect(fake.calls("GET", "/api/v1/admin/ci")).toHaveLength(2);
  });

  it("shows that the service waits for the running jobs before it stops", async () => {
    const stopping = {
      ...CI,
      runner: {
        ...CI.runner,
        state: "stopping",
        detail: "Branvil is stopping (an update or a restart).",
      },
    };
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, stopping) });
    renderApp("/settings/repositories/ci");
    const runner = await screen.findByRole("region", { name: "Runner" });
    expect(within(runner).getByText("Stopping")).toBeInTheDocument();
    expect(
      within(runner).getByText(
        "The Hub is stopping for an update or restart. New jobs stay queued and running jobs can finish.",
      ),
    ).toBeInTheDocument();
  });

  it("is not offered to members other than the owner", async () => {
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/session": json(200, { ...SESSION, me: { ...ME, name: "aiko", kind: "agent" } }),
      "GET /api/v1/members": page([]),
      "GET /api/v1/admin/ci": json(200, CI),
    });
    renderApp("/settings/repositories/ci");
    const sections = await screen.findByRole("navigation", { name: "Settings sections" });
    await within(sections).findByRole("link", {
      name: "Repositories",
      current: "page",
    });
    expect(within(sections).queryByRole("link", { name: "CI" })).not.toBeInTheDocument();
    expect(fake.calls("GET", "/api/v1/admin/ci")).toHaveLength(0);
  });
});

it("reviews machine roles, warns about combined access and confirms disconnect", async () => {
  const machine = {
    id: "one",
    name: "Laptop",
    roles: ["member"],
    last_seen: "2026-12-10T12:00:00Z",
  };
  const view = {
    machines: [machine],
    pending: [{ ...machine, code: "ABCD-1234" }],
    host: "hub",
    port: "7878",
    fingerprint: "SHA256:test",
    schedule: { Minutes: 60, Daily: "21:00" },
  };
  const path = "/-/guildbotics/api/machines";
  const fake = fakeApi({
    ...SHELL,
    [`GET ${path}`]: json(200, view),
    [`POST ${path}`]: json(200, view),
  });
  renderApp("/settings/repositories/machines");
  const user = userEvent.setup();
  expect(await screen.findByText("ABCD-1234")).toBeInTheDocument();
  expect(screen.getByRole("checkbox", { name: "Member" })).toBeChecked();
  await user.click(screen.getByRole("checkbox", { name: "Owner" }));
  expect(screen.getByText("Agents on this machine can act as the owner.")).toBeInTheDocument();
  for (const label of ["Approve", "Reject", "Disconnect"]) {
    await user.click(screen.getByRole("button", { name: label }));
  }
  expect(fake.calls("POST", path)).toHaveLength(2);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Disconnect" }));
  expect(fake.calls("POST", path)).toHaveLength(3);
});

it("reviews role changes and confirms disconnection after restore", async () => {
  const user = userEvent.setup();
  const path = "/-/guildbotics/api/machines";
  const data = {
    host: "studio",
    port: "7878",
    fingerprint: "SHA256:example",
    schedule: { Minutes: 60, Daily: "21:00" },
    pending: [{ code: "ABCD-EFGH", name: "Laptop", roles: ["member"] }],
    machines: [
      {
        id: "test",
        name: "Workshop",
        roles: ["runner"],
        last_seen: "2026-11-26T12:00:00Z",
        paused_at: "2026-11-27T12:00:00Z",
      },
    ],
  };
  const api = fakeApi({
    ...SHELL,
    ["GET " + path]: json(200, data),
    ["POST " + path]: json(200, data),
  });
  renderApp("/settings/repositories/machines");
  expect(await screen.findByRole("checkbox", { name: "Member" })).toBeChecked();
  for (const value of [data.machines[0].paused_at, data.machines[0].last_seen]) {
    expect(screen.getByTitle(value)).toHaveTextContent(new Date(value).toLocaleString("en"));
  }
  await user.click(screen.getByRole("checkbox", { name: "Owner" }));
  expect(screen.getByText(/Agents on this machine/)).toBeVisible();
  const click = async (name: string) => user.click(screen.getByRole("button", { name }));
  await click("Approve");
  await click("Reject");
  await click("Resume");
  await click("Disconnect");
  expect(api.calls("POST", path)).toHaveLength(3);
  await user.click(
    within(await screen.findByRole("dialog")).getByRole("button", { name: "Disconnect" }),
  );
  expect(api.calls("POST", path).map((r) => r.body)).toEqual([
    { action: "approve", id: "ABCD-EFGH", roles: ["member", "owner"] },
    { action: "reject", id: "ABCD-EFGH" },
    { action: "resume", id: "test" },
    { action: "disconnect", id: "test" },
  ]);
});

it("retries unavailable runner display names", async () => {
  const read = unavailable({
    items: [{ ...ME, name: HUB_RUNNER.name, kind: "runner", display_name: "Studio" }],
    next_cursor: null,
  });
  fakeApi({
    ...SHELL,
    "GET /api/v1/admin/ci": json(200, CI),
    "GET /api/v1/members": read.reply,
    "GET /api/v1/members/hub-runner/tokens": page([]),
  });
  renderApp("/settings/repositories/ci?runner=hub-runner");
  await read.retry();
  expect(await screen.findByRole("textbox", { name: "Display name" })).toHaveValue("Studio");
});
