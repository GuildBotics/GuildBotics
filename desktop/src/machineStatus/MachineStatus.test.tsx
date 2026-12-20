import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { diskTone } from "../repository/components/DiskWarnings";
import type { CiRunner } from "../repository/api/types";
import { fakeApi, json } from "../test/http";
import { renderWithProviders } from "../test/render";
import { MachineStatusPage } from "./MachineStatus";
import "../i18n";

const prefix = "/-/guildbotics/api";
const LIMITS = {
  max_cpus: 4,
  max_memory_mib: 6144,
  work_quota_mib: 16384,
  max_timeout_secs: 3600,
  cache_max_mib: 65536,
  max_jobs: 3,
  memory_reserve_percent: 10,
  max_member_runs: 1,
  member_cpus: 2,
  member_memory_mib: 4096,
};
const job = (id: string, name: string) => ({
  repo: "acme/demo",
  id,
  job: name,
  sha: "dce06004abcdef",
});
const runner = (name: string, extra: Partial<CiRunner>): CiRunner => ({
  name,
  ci_state: "enabled",
  member_runs_enabled: true,
  member_run_preparation: null,
  connection: "online",
  last_seen_at: "2026-12-18T05:00:00Z",
  running: [],
  version: "hub-build",
  version_matches: true,
  max_jobs: 3,
  executor: "microsandbox",
  executor_state: "ready",
  executor_detail: null,
  architecture: "arm64",
  machine: { logical_cpus: 4, total_memory_mib: 31324, available_memory_mib: 30069 },
  resource_wait: null,
  missing_images: [],
  limits: LIMITS,
  limits_source: "runner",
  ...extra,
});
const ci = (runners: CiRunner[]) => ({
  runner: { state: "ready", absent_secs: 30, stopping_until: null, runners },
  executor: { msb: null, problem: null, home: "" },
  images: { error: null, cached: [], missing: [] },
  operation: null,
});
const capacity = (cpus: number, cpuLimit: number) => ({
  ci: { cpu_fallback: false, memory_fallback: false },
  members: { cpu_fallback: true, memory_fallback: true },
  allocated_cpus: 6,
  estimated_cpus: cpus,
  estimated_memory_mib: 4096,
  full: { max_jobs: 1, max_member_runs: 1, cpu_limit: cpuLimit, memory_limit_mib: 28191 },
  spare: { max_jobs: 1, max_member_runs: 1, cpu_limit: cpuLimit * 0.75, memory_limit_mib: 21143 },
});

describe("machine status", () => {
  it("uses available bytes before rounding at each warning boundary", () => {
    const g = 2 ** 30;
    for (const [boundary, below, above] of [
      [96, "danger", "warning"],
      [128, "warning", undefined],
    ] as const) {
      for (const delta of [-1, 0, 1]) {
        const available = boundary * g + delta;
        expect(
          diskTone({
            total: 256 * g,
            available,
            used: 256 * g - available,
            measured_at: "2026-12-18T05:00:00Z",
          }),
        ).toBe(delta < 0 ? below : above);
      }
    }
  });

  it("shows each machine's roles, spec, running work and switches the runner's member runs", async () => {
    const hub = runner("hub-runner", {
      ci_state: "disabled",
      resource_wait: {
        attempt_id: "att_waiting",
        repo: "acme/demo",
        job: "rust-test",
        cpu_shortfall: 2,
        memory_shortfall_mib: 2048,
      },
    });
    hub.machine!.disk = {
      total: 256 * 2 ** 30,
      used: 168 * 2 ** 30,
      available: 88 * 2 ** 30,
      measured_at: hub.last_seen_at!,
    };
    const remote = runner("runner-windows", {
      version: "older-build",
      version_matches: false,
      machine: { logical_cpus: 16, total_memory_mib: 65536, available_memory_mib: 38211 },
      running: [job("att_1", "test"), job("att_2", "desktop-quality"), job("att_3", "go-test")],
    });
    remote.machine!.disk = {
      total: 2048 * 2 ** 30,
      used: 1898 * 2 ** 30,
      available: 150 * 2 ** 30,
      measured_at: remote.last_seen_at!,
    };
    let current = [hub, remote];
    const { requests } = fakeApi({
      ["GET " + prefix + "/machines"]: json(200, {
        machines: [
          {
            id: "m1",
            name: "win-host",
            roles: ["member", "runner"],
            last_seen: "2026-12-18T05:00:00Z",
            runner: "runner-windows",
          },
          { id: "m2", name: "laptop", roles: ["owner"], last_seen: "2026-12-18T04:00:00Z" },
          // Restored from a backup: it keeps the role but joins as no runner until resumed.
          {
            id: "m3",
            name: "restored",
            roles: ["runner"],
            last_seen: "2026-12-18T04:00:00Z",
            paused_at: "2026-12-18T04:30:00Z",
          },
          {
            id: "m4",
            name: "new-box",
            roles: ["runner"],
            last_seen: "2026-12-18T04:00:00Z",
            runner: "runner-new",
          },
        ],
        pending: [],
        schedule: { Minutes: 15, Daily: "03:00" },
        fingerprint: "",
        host: "hub-host",
        port: "7878",
        hub: { name: "hub-host", runner: "hub-runner" },
      }),
      "GET /api/v1/admin/ci": () => json(200, ci(current)),
      "GET /api/v1/members": json(200, {
        items: [
          { name: "hub-runner", display_name: "Linux 2", kind: "runner" },
          { name: "runner-windows", display_name: "Windows 2", kind: "runner" },
        ],
        next_cursor: null,
      }),
      "POST /api/v1/admin/ci/runners/hub-runner/capacity": json(200, capacity(2, 4)),
      "POST /api/v1/admin/ci/runners/runner-windows/capacity": json(200, capacity(18, 16)),
      "PUT /api/v1/admin/ci/runners/hub-runner/member-runs": () => {
        current = [
          { ...hub, member_runs_enabled: false },
          {
            ...remote,
            disk_paused: true,
            member_runs_enabled: false,
            machine: {
              ...remote.machine!,
              disk: { ...remote.machine!.disk!, used: 1996 * 2 ** 30, available: 52 * 2 ** 30 },
            },
          },
        ];
        return json(200, ci(current));
      },
      ["GET " + prefix + "/team"]: json(200, {
        project: { language_code: "en" },
        members: [{ person_id: "aiko", name: "Aiko", is_active: true, person_type: "agent" }],
      }),
      ["GET " + prefix + "/members/status"]: json(200, {
        active_works: [
          {
            id: "run-1",
            source: "routine",
            person_id: "aiko",
            command: "workflows/ticket",
            started_at: "2026-12-18T05:00:00Z",
            target: {
              kind: "ticket",
              url: "/workspaces/acme/repos/demo/tickets/772",
              label: "#772",
              title: "Count OFF kinds as zero",
            },
            runner: "hub-runner",
          },
          {
            id: "run-2",
            source: "routine",
            person_id: "aiko",
            command: "workflows/ticket",
            started_at: "2026-12-18T05:00:00Z",
            waiting_for_capacity: true,
          },
        ],
        member_routines: [],
        rate_limits: {},
      }),
    });
    renderWithProviders(<MachineStatusPage workspace="acme" />, { router: "memory" });

    const table = await screen.findByRole("table", { name: "Machine status" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(6));
    const [, linux, windows, laptop, restored, newBox] = within(table).getAllByRole("row");

    // The Hub's machine goes by its runner's display name.
    await within(linux).findByText("Linux 2");
    within(linux).getByText("Hub");
    expect(
      within(linux)
        .getByRole("meter", { name: "Disk 66%" })
        .parentElement!.classList.contains("member-status-usage-warning"),
    ).toBe(true);
    within(linux).getByText("88 GiB free");
    within(linux).getByText("Warning");
    expect(
      within(windows)
        .getByRole("meter", { name: "Disk 93%" })
        .parentElement!.classList.contains("member-status-usage-warning"),
    ).toBe(false);
    within(windows).getByText("150 GiB free");
    expect(within(windows).queryByText(/Warning|Caution/)).toBeNull();
    await within(linux).findByText("CPU 2 / 4");
    within(linux).getByText("Off · up to 3");
    within(linux).getByRole("img", { name: /Aiko/ });
    expect(
      within(linux).getByRole("link", { name: "acme/demo#772 Count OFF kinds as zero" }),
    ).toBeTruthy();
    expect(within(linux).getByRole("link", { name: "Linux 2 settings" }).getAttribute("href")).toBe(
      "/workspaces/acme/settings/repositories/machines?machine=hub-runner",
    );

    within(windows).getByText("Windows 2");
    within(windows).getByText("Runner");
    within(windows).getByText(/older-build/);
    await within(windows).findByText("Over");
    within(windows).getByText("3 / 3 running");
    within(windows).getByRole("link", { name: "acme/demo test dce0600" });
    within(windows).getByText("1 more");

    const waiting = within(linux).getByRole("link", { name: "acme/demo rust-test" });
    expect(waiting.getAttribute("href")).toBe("/workspaces/acme/repos/demo/jobs/att_waiting");
    const wait = waiting.parentElement!;
    within(wait).getByText("Waiting for capacity");
    expect(wait.title).toBe("Linux 2 is short by 2 vCPUs and 2048 MiB of memory");

    within(laptop).getByText("laptop");
    expect(within(laptop).getByRole("link", { name: "laptop settings" }).getAttribute("href")).toBe(
      "/workspaces/acme/settings/repositories/machines?machine=m2",
    );
    within(laptop).getByText("Owner");
    within(laptop).getByText(/Without the runner role/);
    within(restored).getByText(/Waiting to be resumed/);
    within(newBox).getByText("The runner has not connected yet");

    await userEvent.click(within(linux).getByRole("switch", { name: "Member runs on Linux 2" }));
    // Aiko's run placed there still finishes.
    await within(linux).findByText("Draining · 1 / 1");
    const cells = within(windows).getAllByRole("cell");
    const ciCell = within(cells[2]);
    ciCell.getByText("Low disk space, new runs paused");
    ciCell.getByText("3 / 3 running");
    ciCell.getByRole("link", { name: "acme/demo test dce0600" });
    ciCell.getByText("2 more");
    within(cells[3]).getByText("Off · up to 1");
    expect(within(cells[3]).queryByText("Low disk space, new runs paused")).toBeNull();
    expect(requests.find((r) => r.method === "PUT")?.body).toEqual({ enabled: false });
  });
});
