import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect } from "@playwright/test";

import type { TicketTimelineResponse } from "../src/api/client";
import { test } from "./stack-context";

test.use({ timezoneId: "UTC" });

test("shows a GitHub rerun and lets the owner inspect the merge wait", async ({ page }) => {
  const at = (time: string) => `2026-10-16T${time}:00Z`;
  const repo = `${new URL(page.url()).origin}/workspaces/acme/repos/demo`;
  const ticket = `${repo}/tickets/1`;
  const pull = `${repo}/pulls/1`;
  const start = at("07:50");
  const end = at("08:25");
  const timeline: TicketTimelineResponse = {
    start,
    end,
    summary: null,
    members: [],
    tickets: [
      {
        url: ticket,
        label: "#1",
        title: "Show the upstream CI timeline",
        state: "closed",
        created_at: start,
        started_at: at("07:53"),
        closed_at: at("08:22"),
        work: [],
        events: [],
        pulls: [
          {
            url: pull,
            label: "!1",
            title: "Show GitHub checks",
            state: "closed",
            merged: true,
            person_id: "alice",
            created_at: at("07:55"),
            merged_at: at("08:22"),
            closed_at: at("08:22"),
            work: [],
            reviews: [],
            jobs: [],
            upstream: {
              host: "GitHub",
              checks: [
                {
                  id: "41",
                  name: "clippy-macos",
                  status: "completed",
                  conclusion: "cancelled",
                  started_at: at("07:58"),
                  completed_at: at("08:08"),
                },
                {
                  id: "42",
                  name: "clippy-macos",
                  status: "completed",
                  conclusion: "success",
                  started_at: at("08:11"),
                  completed_at: at("08:15"),
                },
                {
                  id: "43",
                  name: "test-windows",
                  status: "completed",
                  conclusion: "success",
                  started_at: at("07:57"),
                  completed_at: at("08:03"),
                },
              ],
              merge_wait: { started_at: at("08:15"), ended_at: at("08:19") },
            },
          },
        ],
      },
    ],
  };
  // Feed a fixed wire response to the real browser. The Rust integration test
  // covers the same response with a pull stored in Branvil.
  await page.route("**/ticket-timeline?*", (route) => route.fulfill({ json: timeline }));
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`/workspaces/acme/timeline?${new URLSearchParams({ ticket, start, end })}`);

  const host = page.getByTestId(`track-${pull}:upstream`);
  await expect(host.getByRole("img", { name: /clippy-macos.*cancelled/ })).toBeVisible();
  await expect(host.getByRole("img", { name: /clippy-macos.*success/ })).toBeVisible();
  await expect(host.getByRole("img", { name: /test-windows.*success/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /^Waited 3 min \(08:08-08:11\)/ })).toBeVisible();
  await page.getByRole("button", { name: /^Waiting for a merge on GitHub/ }).click();
  await expect(page.getByRole("status", { name: "Selected wait" })).toContainText("08:15-08:19");
  await expect(page.getByRole("button", { name: /^Waited 3 min \(08:19-08:22\)/ })).toBeVisible();

  const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
  if (directory) {
    mkdirSync(directory, { recursive: true });
    await page.screenshot({ path: join(directory, "github-timeline.png"), animations: "disabled" });
  }
});
