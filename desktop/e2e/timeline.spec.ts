import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect } from "@playwright/test";

import type { TicketTimelineResponse } from "../src/api/client";
import type { Card } from "../src/repository/api/types";
import { test } from "./stack-context";

test.use({ timezoneId: "UTC", colorScheme: "light" });

for (const width of [1440, 1024]) {
  test(`shows a GitHub rerun with the selected wait under its row at ${width}px`, async ({
    page,
  }) => {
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
      members: [
        { person_id: "demo-agent", name: "Demo Agent", person_type: "agent" },
        { person_id: "demo-owner", name: "Demo Owner", person_type: "human" },
      ],
      tickets: [
        {
          url: ticket,
          label: "#1",
          title: "Follow GitHub checks",
          state: "closed",
          created_at: start,
          started_at: at("07:53"),
          closed_at: at("08:22"),
          work: [
            {
              trace_id: "talk",
              person_id: "demo-owner",
              mode: "interactive",
              title: "Discuss the checks",
              started_at: at("07:53"),
              ended_at: at("08:00"),
              outcome: null,
            },
          ],
          events: [],
          pulls: [
            {
              url: pull,
              label: "!1",
              title: "Show GitHub checks",
              state: "closed",
              merged: true,
              person_id: "demo-agent",
              created_at: at("07:55"),
              merged_at: at("08:22"),
              closed_at: at("08:22"),
              work: [
                {
                  trace_id: "work",
                  person_id: "demo-agent",
                  mode: "workflow",
                  title: "Run the tests",
                  started_at: at("07:55"),
                  ended_at: at("08:03"),
                  outcome: "done",
                },
              ],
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
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`/workspaces/acme/timeline?${new URLSearchParams({ ticket, start, end })}`);

    const host = page.getByTestId(`track-${pull}:upstream`);
    await expect(host.getByRole("img", { name: /clippy-macos.*cancelled/ })).toBeVisible();
    const success = host.getByRole("img", { name: /clippy-macos.*success/ });
    await expect(success).toBeVisible();
    await expect(host.getByRole("img", { name: /test-windows.*success/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /^Waited 3 min \(08:08-08:11\)/ })).toBeVisible();
    const wait = page.getByRole("button", { name: /^Waiting for a merge on GitHub/ });
    await wait.click();
    await expect(page.getByRole("button", { name: /^Waited 3 min \(08:19-08:22\)/ })).toBeVisible();
    const ticketRow = page.getByTestId(`track-${ticket}`).locator("..");
    await expect(ticketRow.getByText("Interactive", { exact: true })).toHaveClass(
      /mantine-Badge-label/,
    );
    const detail = ticketRow.locator("+ .timeline-gap-detail");
    await expect(detail).toHaveAccessibleName("Selected wait");
    await expect(detail).toContainText("08:15-08:19");
    const rowBox = (await ticketRow.boundingBox())!;
    expect((await detail.boundingBox())?.y).toBeCloseTo(rowBox.y + rowBox.height, 0);
    await expect(page).toHaveTitle("Timeline");
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width);
    const chart = page.locator(".timeline-chart");
    expect(await chart.evaluate((element) => element.scrollWidth)).toBe(
      await chart.evaluate((element) => element.clientWidth),
    );

    const memberBar = page
      .getByTestId(`track-${pull}:work`)
      .getByRole("img", { name: /Demo Agent/ });
    const runningSwatch = page.locator('.timeline-legend-swatch[data-outcome="in_progress"]');
    const ink = (element: Element) => getComputedStyle(element).backgroundColor;
    for (const colorScheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      const workColor = await memberBar.evaluate(ink);
      expect(workColor).not.toBe(await success.evaluate(ink));
      expect(workColor).not.toBe(await runningSwatch.evaluate(ink));
    }
    await page.mouse.move(0, 0);
    await memberBar.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(memberBar).toBeFocused();
    await expect(page.getByRole("tooltip")).toContainText("Demo Agent");
    await wait.focus();

    const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
    if (directory) {
      mkdirSync(directory, { recursive: true });
      const screenshotOptions = {
        animations: "disabled" as const,
        style:
          '[aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
        mask: [page.locator(".secret, .mantine-PasswordInput-input")],
      };
      await page.screenshot({
        ...screenshotOptions,
        path: join(directory, `timeline-${width}.png`),
      });
      const card: Card = {
        url: ticket,
        key: "1",
        title: timeline.tickets[0].title,
        body: "",
        repository: "acme/demo",
        state: "open",
        state_reason: null,
        author: "owner",
        repair: false,
        upstream_issue: null,
        lane: "in_progress",
        rank: "0|a",
        labels: [],
        interactive: true,
        interactive_ancestor: null,
        parent: null,
        children: [],
        blocked_by: [],
        blocks: [],
        comments: [],
        pull_requests: [],
        assignee: null,
        created_at: start,
        updated_at: end,
        closed_at: null,
        revision: 1,
      };
      await page.route("**/board/cards?*", (route) =>
        route.fulfill({
          json: { items: [card], next_cursor: null },
        }),
      );
      await page.goto("/workspaces/acme/task-flow");
      await expect(page.getByRole("article", { name: /Follow GitHub checks/ })).toBeVisible();
      await page.screenshot({
        ...screenshotOptions,
        path: join(directory, `task-flow-${width}.png`),
      });
    }

    // A normal work session is only a few pixels wide at the scale of a day.
    // A check can also finish instantaneously at the edge of the selected span.
    const dayEnd = at("08:15");
    const dayStart = "2026-10-15T08:15:00Z";
    timeline.tickets[0].pulls[0].upstream!.checks.push(
      {
        id: "44",
        name: "cached",
        status: "completed",
        conclusion: "skipped",
        started_at: at("08:10"),
        completed_at: at("08:10"),
      },
      {
        id: "45",
        name: "docs-only",
        status: "completed",
        conclusion: "skipped",
        started_at: dayEnd,
        completed_at: dayEnd,
      },
    );
    await page.goto(
      `/workspaces/acme/timeline?${new URLSearchParams({ ticket, start: dayStart, end: dayEnd })}`,
    );
    const shortChecks = [
      success,
      ...["cached", "docs-only"].map((name) =>
        host.getByRole("img", { name: new RegExp(`${name}.*skipped`) }),
      ),
    ];
    for (const bar of [memberBar, ...shortChecks]) {
      await expect(bar).toBeVisible();
      const bounds = (await bar.boundingBox())!;
      const trackRight = await bar.evaluate(
        (mark) => mark.closest(".timeline-track")!.getBoundingClientRect().right,
      );
      expect.soft(bounds.width).toBeGreaterThanOrEqual(8);
      expect.soft(bounds.x + bounds.width).toBeLessThanOrEqual(trackRight);
    }
    for (const check of shortChecks) {
      await check.click({ trial: true, timeout: 5000 });
    }
    expect(await chart.evaluate((element) => element.scrollWidth)).toBe(
      await chart.evaluate((element) => element.clientWidth),
    );
  });
}
