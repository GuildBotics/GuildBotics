import { expectStableExpansion } from "./layout";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect } from "@playwright/test";

import type { TicketTimelineResponse } from "../src/api/client";
import type { Card } from "../src/repository/api/types";
import { test } from "./stack-context";

test.use({
  launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] },
  timezoneId: "UTC",
  colorScheme: "light",
});

for (const width of [1440, 1024]) {
  test(`shows a GitHub rerun with the selected wait below the ticket at ${width}px`, async ({
    page,
  }) => {
    const at = (time: string) => `2026-10-16T${time}:00Z`;
    const repo = `${new URL(page.url()).origin}/workspaces/acme/repos/demo`;
    const ticket = `${repo}/tickets/1`;
    const pull = `${repo}/pulls/1`;
    const start = at("07:50");
    const end = at("08:25");
    const timeline: TicketTimelineResponse = {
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
          assignee_person_id: "demo-agent",
          started_at: start,
          closed_at: at("08:22"),
          work: [
            {
              trace_id: "talk",
              person_id: "demo-owner",
              mode: "interactive",
              started_at: start,
              ended_at: at("07:53"),
              outcome: null,
            },
          ],
          events: [],
          pulls: [
            {
              url: pull,
              label: "!1",
              title: "Show GitHub checks",
              merged_at: at("08:22"),
              work: [
                {
                  trace_id: "work",
                  person_id: "demo-agent",
                  mode: "workflow",
                  started_at: at("07:53"),
                  ended_at: at("07:55"),
                  outcome: "done",
                },
              ],
              reviews: [
                {
                  trace_id: "review",
                  person_id: "demo-owner",
                  mode: "workflow",
                  started_at: at("07:59"),
                  ended_at: at("08:03"),
                  outcome: "done",
                },
              ],
              jobs: [
                {
                  name: "test",
                  attempts: [
                    {
                      job: "test",
                      sha: "abc",
                      runner: "demo-runner",
                      status: "completed",
                      conclusion: "success",
                      created_at: at("07:55"),
                      started_at: at("07:55"),
                      finished_at: at("07:57"),
                    },
                  ],
                },
              ],
              upstream: {
                host: "GitHub",
                checks: [
                  {
                    id: "41",
                    name: "clippy-macos",
                    status: "completed",
                    conclusion: "cancelled",
                    started_at: at("08:03"),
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
                    completed_at: at("07:59"),
                  },
                ],
                merge_wait: { started_at: at("08:15"), ended_at: at("08:19") },
              },
            },
          ],
        },
      ],
    };
    // Feed a fixed wire response to the real browser. The Go integration test
    // covers the same response with a pull stored in Branvil.
    await page.route("**/ticket-timeline?*", (route) => route.fulfill({ json: timeline }));
    await page.route("**/config/members/demo-*/avatar", (route) => {
      const color = route.request().url().includes("demo-agent") ? "#165a74" : "#684090";
      return route.fulfill({
        contentType: "image/svg+xml",
        body: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="24" height="24" fill="${color}"/><circle cx="12" cy="8" r="4" fill="white"/><circle cx="12" cy="23" r="8" fill="white"/></svg>`,
      });
    });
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
    await expect(page.locator(".timeline-header")).toContainText(
      "10/16 07:50-10/16 08:22 (32 min)",
    );
    const lastRow = host.locator("..");
    const detail = lastRow.locator("+ .timeline-gap-detail");
    await expect(detail).toHaveAccessibleName("Selected wait");
    await expect(detail).toContainText("08:15-08:19");
    const rowBox = (await lastRow.boundingBox())!;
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
    const legend = page.getByRole("group", { name: "Work types" });
    await expect(legend.locator(":scope > span")).toHaveText([
      "Workflow / interactive",
      "Review",
      "CI",
      "GitHub checks",
    ]);
    // The kind is told by the fill and the bar's name: an icon would be clipped on a short bar.
    await expect(memberBar).toHaveAttribute("data-kind", "work");
    await expect(memberBar.locator("svg")).toHaveCount(0);
    for (const [track, name] of [
      [ticket, "Demo Agent (demo-agent)"],
      [`${pull}:work`, "Demo Agent (demo-agent)"],
      [`${pull}:reviews`, "Demo Owner (demo-owner)"],
    ]) {
      const image = page
        .getByTestId(`track-${track}`)
        .locator("..")
        .getByRole("img", { name })
        .locator("img");
      await expect(image).toBeVisible();
      await expect
        .poll(() => image.evaluate((element) => (element as HTMLImageElement).naturalWidth))
        .toBeGreaterThan(0);
    }
    const headLabel = page.getByText("Ticket", { exact: true });
    const rowLabel = ticketRow.locator(".timeline-label-text");
    const headTick = page.locator(".timeline-time-tick").first();
    const middle = (box: { y: number; height: number }) => box.y + box.height / 2;
    const headText = await headLabel.evaluate((label) => {
      const range = document.createRange();
      range.selectNode(label.lastChild!);
      const { x, y, height } = range.getBoundingClientRect();
      return { x, y, height };
    });
    expect(headText.x).toBeCloseTo((await rowLabel.boundingBox())!.x, 0);
    expect(Math.abs(middle(headText) - middle((await headTick.boundingBox())!))).toBeLessThan(1);

    const ink = (element: Element) => getComputedStyle(element).backgroundColor;
    for (const colorScheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme });
      await expect(page.locator("html")).toHaveAttribute("data-mantine-color-scheme", colorScheme);
      const colors = [];
      for (const kind of ["work", "review", "job", "upstreamCheck"]) {
        const swatch = legend.locator(`[data-kind="${kind}"]`);
        const color = await swatch.evaluate(ink);
        colors.push(color);
        for (const track of [ticket, pull]) {
          const bar = page.getByTestId(`track-${track}`).locator(`[data-kind="${kind}"]`).first();
          expect(await bar.evaluate(ink)).toBe(color);
        }
      }
      expect(new Set(colors).size).toBe(4);
      expect(await host.getByRole("img", { name: /clippy-macos.*cancelled/ }).evaluate(ink)).toBe(
        await success.evaluate(ink),
      );
    }
    await page.mouse.move(0, 0);
    await memberBar.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(memberBar).toBeFocused();
    const description = page.getByRole("tooltip", { name: /^Demo Agent's workflow/ });
    await expect(description).toBeVisible();
    await wait.focus();
    await expect(description).not.toBeVisible();

    const directory = process.env.GUILDBOTICS_SCREENSHOT_DIR;
    if (directory) {
      mkdirSync(directory, { recursive: true });
      const screenshotOptions = {
        animations: "disabled" as const,
        style:
          '[aria-label="Warnings"], [aria-label="System health alerts"] { display: none !important; }',
        mask: [page.locator(".secret, .mantine-PasswordInput-input")],
      };
      for (const colorScheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme });
        await expect(page.locator("html")).toHaveAttribute(
          "data-mantine-color-scheme",
          colorScheme,
        );
        await page.screenshot({
          ...screenshotOptions,
          path: join(directory, `timeline-${width}-${colorScheme}.png`),
        });
      }
      await page.emulateMedia({ colorScheme: "light" });
      if (width === 1440) {
        const cdp = await page.context().newCDPSession(page);
        try {
          for (const type of ["protanopia", "deuteranopia", "tritanopia"] as const) {
            await cdp.send("Emulation.setEmulatedVisionDeficiency", { type });
            await page.screenshot({
              ...screenshotOptions,
              path: join(directory, `timeline-${type}.png`),
            });
          }
        } finally {
          await cdp.send("Emulation.setEmulatedVisionDeficiency", { type: "none" });
          await cdp.detach();
        }
      }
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
        labels: [],
        interactive: true,
        interactive_ancestor: null,
        parent: null,
        children: [],
        blocked_by: [],
        blocks: [],
        pull_requests: [],
        assignee: null,
        created_at: start,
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
    // Leave the first ticket's stacked checks open while toggling another ticket.
    await page.clock.install({ time: new Date(at("12:00")) });
    const second = structuredClone(timeline.tickets[0]);
    second.url = repo + "/tickets/2";
    second.label = "#2";
    second.pulls[0].url = repo + "/pulls/2";
    timeline.tickets.push(second);
    await page.goto("/workspaces/acme/timeline");
    await ticketRow.getByText("Interactive", { exact: true }).click();
    const toggle = ticketRow.getByRole("button", { expanded: true });
    await expect(toggle).toBeVisible();
    await page
      .getByTestId(`track-${pull}`)
      .locator("..")
      .locator(".timeline-label button[aria-expanded]")
      .click();
    await expect(success).toBeVisible();
    await expectStableExpansion(
      page.locator(".timeline-row-ticket .timeline-label button[aria-expanded]").last(),
      page
        .locator(".timeline-time-tick")
        .or(ticketRow.locator(".timeline-bar"))
        .or(host.locator(".timeline-bar")),
    );
    await ticketRow.getByRole("link").click();
    await expect(page).toHaveURL(/\?ticket=/);
  });
}
