import { act, fireEvent, screen, within } from "@testing-library/react";
import { it, expect, vi } from "vitest";
import { fakeApi, json, renderApp, SESSION } from "../test/fakeApi";

it.each([true, false])(
  "shows Hub maintenance instead of the standalone stop message: %s",
  async (embedded) => {
    fakeApi({
      "GET /api/v1/session": json(200, SESSION),
      "GET /api/v1/workspaces": json(200, { items: [], next_cursor: null }),
      "GET /api/v1/members": json(200, { items: [], next_cursor: null }),
      "GET /api/v1/admin/diagnostics": json(200, {
        runner: { state: "stopping", detail: "" },
      }),
      "GET /-/guildbotics/api/hub-status": json(200, {
        current: {
          sha: "abcdef012345",
          subject: "Build title",
          url: "https://example.com/commit/abcdef012345",
        },
        target: null,
        operation: embedded
          ? {
              kind: "update",
              phase: "draining",
              since: "one",
              waiting: { runs: 3, ci_jobs: 2 },
            }
          : null,
      }),
    });
    renderApp("/", "en");
    if (embedded) {
      expect(await screen.findByText(/3 running tasks and 2 CI jobs/)).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "abcdef0123" })).toHaveAttribute(
        "href",
        "https://example.com/commit/abcdef012345",
      );
      expect(
        screen.queryByText(/GuildBotics is waiting for CI jobs before stopping/),
      ).not.toBeInTheDocument();
      const banner = screen.getByRole("alert", { name: /The Hub is updating automatically/i });
      fireEvent.click(within(banner).getByRole("button", { name: "Close" }));
      expect(banner).not.toBeInTheDocument();
    } else {
      expect(
        await screen.findByText(/GuildBotics is waiting for CI jobs before stopping/),
      ).toBeInTheDocument();
    }
  },
);

it("switches to two-second polling while the maintenance banner is shown", async () => {
  vi.useFakeTimers();
  const path = "/-/guildbotics/api/hub-status";
  const idle = json(200, { operation: null });
  const fake = fakeApi({
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": json(200, { items: [], next_cursor: null }),
    "GET /api/v1/members": json(200, { items: [], next_cursor: null }),
    [`GET ${path}`]: [
      idle,
      json(200, {
        operation: {
          kind: "update",
          phase: "draining",
          since: "one",
          waiting: { runs: 3, ci_jobs: 2 },
        },
      }),
      idle,
    ],
  });
  renderApp("/");
  const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
  const reads = () => fake.calls("GET", path).length;
  await advance(29000);
  expect(reads()).toBe(1);
  await advance(1500);
  expect(reads()).toBe(2);
  expect(screen.getByText(/3 running tasks and 2 CI jobs/)).toBeVisible();
  await advance(2000);
  expect(reads()).toBe(3);
  expect(screen.queryByText(/3 running tasks/)).not.toBeInTheDocument();
  await advance(2000);
  expect(reads()).toBe(3);
});

it("reports a release check without showing the installed build as a failed update", async () => {
  fakeApi({
    "GET /api/v1/session": json(200, SESSION),
    "GET /api/v1/workspaces": json(200, { items: [], next_cursor: null }),
    "GET /api/v1/members": json(200, { items: [], next_cursor: null }),
    "GET /-/guildbotics/api/hub-status": json(200, {
      current: { sha: "abcdef012345", subject: "Current build", url: null },
      operation: null,
      target: null,
      update: { kind: "failed", stage: "releases", sha: "" },
    }),
  });
  renderApp("/", "en");
  const alert = await screen.findByRole("alert", { name: "Could not check for Hub updates" });
  expect(alert).toHaveTextContent(/next scheduled check/);
  expect(alert.querySelector(".sha")).toBeNull();
});
