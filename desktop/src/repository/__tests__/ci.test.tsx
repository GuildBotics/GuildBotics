import { unavailable } from "./retry";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { CiRunner, CiSettings } from "../api/types";
import { apiError, fakeApi, json, ME, renderApp, SESSION } from "../test/fakeApi";

const page = (items: unknown[]) => json(200, { items, next_cursor: null });

const MACHINES_PATH = "/-/guildbotics/api/machines";
const MACHINES = {
  schedule: { Minutes: 60, Daily: "21:00" },
  host: "studio",
  port: "7878",
  fingerprint: "SHA256:example",
  pending: [],
  machines: [],
  hub: { name: "hub-runner", runner: "hub-runner" },
};

const SHELL = {
  "GET /-/guildbotics/api/intelligences/agent-environment": json(200, { tools: [] }),
  "GET /api/v1/session": json(200, SESSION),
  "GET /api/v1/workspaces": page([{ name: "acme", lanes: [] }]),
  "GET /api/v1/admin/diagnostics": json(200, {}),
  "GET /api/v1/members": page([]),
  [`GET ${MACHINES_PATH}`]: json(200, MACHINES),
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
  it("builds the client for the system the owner turns on, then shows how to join", async () => {
    const hub = "/-/guildbotics/api/hub-status";
    let windows: Record<string, unknown> = { system: "windows", state: "none" };
    const asked: unknown[] = [];
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, CI),
      [`GET ${hub}`]: () => json(200, { clients: [windows, { system: "macos", state: "ready" }] }),
      [`POST ${hub}/clients`]: ({ body }) => {
        asked.push(body);
        windows =
          asked.length === 1
            ? { system: "windows", state: "failed", reason: "no network" }
            : { system: "windows", state: "ready" };
        return json(200, {});
      },
    });
    renderApp("/settings/repositories/machines");
    const user = userEvent.setup();
    const add = await screen.findByRole("button", { name: "Add machine" });
    expect(add).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText(/hub-forward/)).not.toBeInTheDocument();
    await user.click(add);
    const guide = within(screen.getByRole("region", { name: "Add machine" }));
    expect(guide.getByText("SHA256:example")).toBeInTheDocument();
    await guide.findByText("sh scripts/hub-forward.sh join --hub studio --port 7878");
    expect(guide.getByRole("switch", { name: "macOS" })).toBeChecked();
    expect(guide.queryByText(/hub-forward.ps1/)).not.toBeInTheDocument();
    await user.click(guide.getByRole("switch", { name: "Windows" }));
    expect(await guide.findByText("Could not build the client.")).toBeVisible();
    guide.getByText("no network");
    await user.click(guide.getByRole("button", { name: "Build again" }));
    await guide.findByText(
      "powershell -File scripts/hub-forward.ps1 -Action join -Hub studio -Port 7878",
    );
    expect(asked).toEqual([
      { system: "windows", wanted: true },
      { system: "windows", wanted: true },
    ]);
    await user.click(add);
    expect(screen.queryByText(/hub-forward/)).not.toBeInTheDocument();
  });

  it("lists the Hub first, then each machine, and only a runner of neither asks to join again", async () => {
    const schedule = { Minutes: 60, Daily: "21:00" };
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, {
        ...CI,
        runner: {
          ...CI.runner,
          runners: [
            { ...NEW_RUNNER, name: "old-runner" },
            { ...REMOTE_RUNNER, ci_state: "disabled", connection: "online" },
            HUB_RUNNER,
          ],
        },
      }),
      [`GET ${MACHINES_PATH}`]: json(200, {
        ...MACHINES,
        machines: [
          {
            id: "one",
            name: "Gaming PC",
            roles: ["member", "runner"],
            last_seen: "2026-12-10T12:00:00Z",
            runner: REMOTE_RUNNER.name,
          },
          { id: "two", name: "Laptop", roles: ["owner"], last_seen: "2026-12-10T12:00:00Z" },
        ],
      }),
      [`POST ${MACHINES_PATH}`]: json(200, {
        ...MACHINES,
        schedule: { ...schedule, Minutes: 30 },
      }),
    });
    renderApp("/settings/repositories/machines");
    const user = userEvent.setup();
    const list = await screen.findByRole("list", { name: "Machines" });
    const [hub, gaming, laptop, old] = within(list).getAllByRole("listitem") as HTMLElement[];
    expect(hub).toHaveTextContent(/hub-runner.*Connected.*Hub.*CI on.*Member runs on/);
    expect(gaming).toHaveTextContent(
      /Gaming PC.*Version differs.*Connected.*Member \/ Runner.*CI stopped.*Member runs off/,
    );
    expect(laptop).toHaveTextContent(/Laptop.*Last connection.*Owner/);
    expect(laptop).not.toHaveTextContent("CI");
    expect(old).toHaveTextContent(/old-runner.*Needs to join again/);
    expect(within(list).getAllByText("Needs to join again")).toHaveLength(1);
    expect(old).not.toHaveTextContent("No contact");

    // Only a registered machine can be disconnected, and only the Hub has the schedule.
    await user.click(within(laptop!).getByRole("button", { name: "Edit Laptop" }));
    expect(within(laptop!).getByRole("button", { name: "Disconnect" })).toBeEnabled();
    expect(within(laptop!).queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    await user.click(within(hub!).getByRole("button", { name: "Edit hub-runner" }));
    expect(screen.queryByRole("button", { name: "Disconnect" })).not.toBeInTheDocument();
    const minutes = screen.getByRole("textbox", { name: "Light backup interval (minutes)" });
    const save = screen.getByRole("button", { name: "Save" });
    await user.clear(minutes);
    expect(save).toBeDisabled();
    await user.type(minutes, "30");
    await user.click(save);
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(fake.calls("POST", MACHINES_PATH).map((call) => call.body)).toEqual([
      { action: "schedule", id: "", schedule: { ...schedule, Minutes: 30 } },
    ]);
  });

  it("shows backup failures with the receiver retention", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, CI),
      [`GET ${MACHINES_PATH}`]: json(200, {
        ...MACHINES,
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
    expect(await screen.findByText("Backup failed")).toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("button", { name: "Edit Workshop" }));
    expect(screen.getByText(/Write failed/)).toHaveAttribute("role", "alert");
    expect(screen.getByText(/keep 24/)).toBeInTheDocument();
  });
  it("reports a runner's capacity, or that it is unknown", async () => {
    const machine = { logical_cpus: 8, total_memory_mib: 16384, available_memory_mib: 1024 };
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, {
        ...CI,
        runner: { ...CI.runner, runners: [{ ...HUB_RUNNER, machine }, REMOTE_RUNNER] },
      }),
    });
    renderApp("/settings/repositories/machines");
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: `Edit ${HUB_RUNNER.name}` }));
    expect(
      await screen.findByText("8 logical CPUs, 16384 MiB memory, 1024 MiB available"),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: `Edit ${REMOTE_RUNNER.name}` }));
    expect(screen.getByText("Machine capacity is unknown")).toBeInTheDocument();
  });
  it("opens the machine the machine status page links to, with one Save under its row", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    renderApp("/settings/repositories/machines?machine=hub-runner");
    const editor = await screen.findByRole("region", { name: "hub-runner settings" });
    const row = screen.getByRole("listitem");
    expect(row.lastElementChild).toBe(editor);
    expect(within(row).getByRole("button", { name: "Edit hub-runner" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    for (const section of ["Display name", "CI and member runs", "Scheduled backups"]) {
      expect(within(editor).getByRole("region", { name: section })).toBeInTheDocument();
    }
    expect(screen.getAllByRole("button", { name: "Save" })).toHaveLength(1);
    const sections = screen.getByRole("navigation", { name: "Settings sections" });
    expect(within(sections).getByRole("link", { name: "Machines" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    for (const removed of ["CI", "This machine"]) {
      expect(within(sections).queryByRole("link", { name: removed })).not.toBeInTheDocument();
    }
  });

  it("shows why the Hub cannot use msb, with the images", async () => {
    fakeApi({
      ...SHELL,
      "GET /api/v1/admin/ci": json(200, {
        ...CI,
        executor: { msb: null, problem: "msb exited with 1", home: CI.executor.home },
      }),
    });
    renderApp("/workspaces/acme/setup?section=environment");
    const alert = await screen.findByText("The Hub cannot use msb.");
    expect(alert.closest("[role=alert]")).toHaveTextContent("msb exited with 1");
  });

  it("lists the cached images with their size, date, users, and digest, and copies the tag as the reference", async () => {
    fakeApi({ ...SHELL, "GET /api/v1/admin/ci": json(200, CI) });
    const user = userEvent.setup();
    renderApp("/workspaces/acme/setup?section=environment");
    const images = await screen.findByRole("region", { name: "Images" });
    const cache = await within(images).findByRole("list", { name: "In the cache" });
    expect(within(images).queryByRole("alert")).not.toBeInTheDocument();
    const [row] = within(cache).getAllByRole("listitem") as [HTMLElement];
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
    expect(await within(images).findByText("Add an image for jobs to run in")).toBeInTheDocument();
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
    const [agent, absent] = (await within(images).findAllByRole("alert")) as [
      HTMLElement,
      HTMLElement,
    ];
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
    const images = await screen.findByRole("region", { name: "Images" });
    await user.click(await within(images).findByRole("button", { name: "Add image" }));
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
    expect(path).toHaveAccessibleDescription(
      /^A docker save or OCI archive \(\.tar\) on the Hub\./,
    );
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
      await within(images).findByText("An image is being added: /Users/u/image.tar"),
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
      "GET /-/guildbotics/api/intelligences/agent-environment": json(200, {
        tools: [
          {
            name: "codex",
            label: "Codex",
            selection: { machines: [HUB_RUNNER.name], login: true },
          },
          {
            name: "grok",
            label: "Grok Build",
            selection: { machines: [HUB_RUNNER.name], login: false },
          },
        ],
      }),
      "GET /api/v1/admin/ci": [json(200, settings(false)), json(200, settings(true))],
      [`PUT ${path}`]: json(200, settings(true)),
    });
    const user = userEvent.setup();
    renderApp("/settings/repositories/machines");
    const list = await screen.findByRole("list", { name: "Machines" });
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
    expect(await within(list).findByText(/AI CLI tools .*Codex/)).toBeVisible();
    expect(within(list).getByRole("link", { name: /Grok Build.*save/i })).toHaveAttribute(
      "href",
      "/setup?section=environment&focus=agent-environment-tool-grok",
    );
    expect(within(list).getByRole("link", { name: /Select AI CLI tools/ })).toHaveAttribute(
      "href",
      "/setup?section=environment",
    );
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
    renderApp("/settings/repositories/machines");
    await user.click(await screen.findByRole("button", { name: "Edit Studio" }));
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
      renderApp("/settings/repositories/machines", language);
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
    renderApp("/settings/repositories/machines");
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
    renderApp("/settings/repositories/machines");
    const list = await screen.findByRole("list", { name: "Machines" });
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
    renderApp("/settings/repositories/machines");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "desktop-runner reported version older-build, which differs from the Hub.",
    );
  });

  it("names runners by their display names and renames the selected one on this page", async () => {
    const runner = {
      ...CI.runner,
      state: "executor_unavailable",
      detail: "runner build differs",
      version_mismatch: { name: REMOTE_RUNNER.name, version: REMOTE_RUNNER.version },
      runners: [HUB_RUNNER, REMOTE_RUNNER, NEW_RUNNER],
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
    renderApp("/settings/repositories/machines");
    const list = await screen.findByRole("list", { name: "Machines" });
    const edit = await within(list).findByRole("button", { name: "Edit Mac mini" });
    expect(edit).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("region", { name: "Mac mini settings" })).not.toBeInTheDocument();
    await user.click(edit);
    expect(edit).toHaveAttribute("aria-expanded", "true");
    expect(edit.closest("[role=listitem]")).toContainElement(
      screen.getByRole("region", { name: "Mac mini settings" }),
    );
    expect(within(list).getByRole("button", { name: "Edit Gaming PC" })).toBeInTheDocument();
    expect(within(list).getByRole("button", { name: "Edit new-runner" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Mac mini settings" })).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Gaming PC reported version older-build, which differs from the Hub.",
    );

    // The selected runner is renamed here, by its name; every place shows the new display name.
    const naming = screen.getByRole("region", { name: "Display name" });
    expect(naming).toHaveTextContent("When it is empty, checks and jobs show hub-runner.");
    const field = within(naming).getByRole("textbox", { name: "Display name" });
    expect(field).toHaveValue("Mac mini");
    await user.clear(field);
    await user.type(field, "  Studio ");
    await user.click(within(list).getByRole("button", { name: "Edit Gaming PC" }));
    const discard = await screen.findByRole("dialog", { name: "Discard changes" });
    await user.click(within(discard).getByRole("button", { name: "Cancel" }));
    expect(field).toHaveValue("  Studio ");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.calls("PATCH", `/api/v1/members/${HUB_RUNNER.name}`)[0]?.body).toEqual({
      display_name: "Studio",
    });
    expect(await within(list).findByRole("button", { name: "Edit Studio" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    expect(within(naming).getByRole("textbox", { name: "Display name" })).toHaveValue("Studio");

    expect(screen.queryByRole("button", { name: "Issue token" })).not.toBeInTheDocument();
    await user.click(within(list).getByRole("button", { name: "Edit Gaming PC" }));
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
    renderApp("/settings/repositories/machines");
    const edit = await screen.findByRole("button", { name: `Edit ${REMOTE_RUNNER.name}` });
    await user.click(edit);
    const editor = screen.getByRole("region", { name: `${REMOTE_RUNNER.name} settings` });
    const list = screen.getByRole("list", { name: "Machines" });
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
    // It has no display name of its own.
    expect(within(editor).getByRole("textbox", { name: "Display name" })).toHaveValue("");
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
    renderApp("/settings/repositories/machines");
    const list = await screen.findByRole("list", { name: "Machines" });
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
    expect(parallel).toHaveAccessibleDescription(/Claude Code.*plan allowance/);
    expect(
      await job.findByText(
        "With member runs (1), one job exceeds the CPU limit (estimated 13, limit 12)",
      ),
    ).toBeVisible();
    expect(runs.getByRole("button", { name: "Use recommended 2" })).toBeEnabled();
    expect(runs.getByText("Using allocated memory")).toBeVisible();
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

  it("is not offered to members other than the owner", async () => {
    const fake = fakeApi({
      ...SHELL,
      "GET /api/v1/session": json(200, { ...SESSION, me: { ...ME, name: "aiko", kind: "agent" } }),
      "GET /api/v1/members": page([]),
      "GET /api/v1/admin/ci": json(200, CI),
    });
    renderApp("/settings/repositories/machines");
    const sections = await screen.findByRole("navigation", { name: "Settings sections" });
    await within(sections).findByRole("link", {
      name: "Repositories",
      current: "page",
    });
    expect(within(sections).queryByRole("link", { name: "Machines" })).not.toBeInTheDocument();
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
    ...MACHINES,
    machines: [machine],
    pending: [{ ...machine, code: "ABCD-1234" }],
  };
  const path = MACHINES_PATH;
  const fake = fakeApi({
    ...SHELL,
    "GET /api/v1/admin/ci": json(200, CI),
    [`GET ${path}`]: json(200, view),
    [`POST ${path}`]: json(200, view),
  });
  renderApp("/settings/repositories/machines");
  const user = userEvent.setup();
  expect(await screen.findByText("ABCD-1234")).toBeInTheDocument();
  expect(screen.getByRole("checkbox", { name: "Member" })).toBeChecked();
  expect(screen.getByText(/only to machines that you alone use/)).toBeInTheDocument();
  await user.click(screen.getByRole("checkbox", { name: "Owner" }));
  expect(screen.getByText("Agents on this machine can act as the owner.")).toBeInTheDocument();
  await user.click(await screen.findByRole("button", { name: "Edit Laptop" }));
  for (const label of ["Approve", "Reject", "Disconnect"]) {
    await user.click(screen.getByRole("button", { name: label }));
  }
  expect(fake.calls("POST", path)).toHaveLength(2);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Disconnect" }));
  expect(fake.calls("POST", path)).toHaveLength(3);
});

it("reviews role changes and confirms disconnection after restore", async () => {
  const user = userEvent.setup();
  const path = MACHINES_PATH;
  const data = {
    ...MACHINES,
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
    "GET /api/v1/admin/ci": json(200, CI),
    ["GET " + path]: json(200, data),
    ["POST " + path]: json(200, data),
  });
  renderApp("/settings/repositories/machines");
  expect(await screen.findByRole("checkbox", { name: "Member" })).toBeChecked();
  expect(await screen.findByText("Waiting to be resumed")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "Edit Workshop" }));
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
  renderApp("/settings/repositories/machines?machine=hub-runner");
  await read.retry();
  expect(await screen.findByRole("textbox", { name: "Display name" })).toHaveValue("Studio");
});
