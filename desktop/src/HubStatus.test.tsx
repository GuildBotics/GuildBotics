import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { TestMantineProvider } from "./test/TestMantineProvider";
import i18n from "./i18n";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  HubStatusBand,
  HubUpdateNotice,
  HubUpdates,
  JoinAvailability,
  type HubStatus,
} from "./HubStatus";
import { fakeApi, json } from "./test/http";
import { MemoryRouter } from "react-router";
const status: HubStatus = {
  current: {
    sha: "1234567890",
    tag: null,
    subject: "Current title",
    url: "https://example.com/commit/1234567890",
  },
  target: { sha: "abcdef0123", subject: "Next title", url: null },
  operation: { kind: "update", phase: "preparing", since: "one", waiting: { runs: 3, ci_jobs: 2 } },
};
describe("Hub maintenance banner", () => {
  it("shows versions and links, and returns when the phase changes", () => {
    const t = i18n.getFixedT("en");
    const view = (value: HubStatus) => (
      <TestMantineProvider>
        <HubStatusBand status={value} t={t} />
      </TestMantineProvider>
    );
    const { rerender } = render(view(status));
    expect(screen.getByText(/Preparing an automatic/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "1234567890" }).getAttribute("href")).toBe(
      status.current?.url,
    );
    expect(screen.queryByRole("link", { name: "abcdef0123" })).toBeNull();
    expect(screen.getByText(/Next title/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button"));
    expect(screen.queryByText(/Preparing an automatic/)).toBeNull();
    rerender(
      view({ ...status, operation: { ...status.operation!, phase: "draining", since: "two" } }),
    );
    expect(screen.getByText(/3 running tasks and 2 CI jobs/)).toBeTruthy();
  });
  for (const language of ["ja", "en"]) {
    for (const kind of ["update", "restart", "stop"] as const) {
      it(`translates ${kind} in ${language}`, () => {
        const t = i18n.getFixedT(language);
        render(
          <TestMantineProvider>
            <HubStatusBand
              status={{
                ...status,
                current: null,
                target: null,
                operation: { ...status.operation!, kind, phase: "draining" },
              }}
              t={t}
            />
          </TestMantineProvider>,
        );
        expect(screen.getByText(t(`hub.${kind}`, { runs: 3, ci_jobs: 2 }))).toBeTruthy();
      });
    }
  }
});

it.each(["en", "ja"])("delimits version subjects inside the banner in %s", (language) => {
  render(
    <TestMantineProvider>
      <HubStatusBand status={status} t={i18n.getFixedT(language)} />
    </TestMantineProvider>,
  );
  const banner = screen.getByText(/Current title/);
  expect(banner.textContent).toContain(
    language === "ja" ? "1234567890（Current title）" : '1234567890 ("Current title")',
  );
  expect(banner.textContent).toContain(
    language === "ja" ? "abcdef0123（Next title）" : 'abcdef0123 ("Next title")',
  );
});

it("links every manual step and records completion for the displayed release", async () => {
  await i18n.changeLanguage("en");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const update = {
    kind: "manual",
    sha: "b".repeat(40),
    release: "release/2",
    steps: [1, 2].map((version) => ({
      version,
      ticket: `/workspaces/demo/repos/hub/tickets/${version}`,
    })),
    confirmed: false,
  } as const;
  const confirmation = "/-/guildbotics/api/hub-status/confirm";
  const api = fakeApi({
    "GET /api/v1/repos/demo/hub/tickets/1": json(200, { title: "Update step 1" }),
    "GET /api/v1/repos/demo/hub/tickets/2": json(200, { title: "Update step 2" }),
    "POST /-/guildbotics/api/hub-status/confirm": json(200, {}),
  });
  render(
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <MemoryRouter>
          <HubUpdateNotice update={update} />
        </MemoryRouter>
      </TestMantineProvider>
    </QueryClientProvider>,
  );
  expect(await screen.findByText("Manual work is required for release/2")).toBeTruthy();
  for (const { ticket, version } of update.steps) {
    expect(
      await screen.findByRole("link", { name: `#${version} Update step ${version}` }),
    ).toHaveAttribute("href", ticket);
  }
  fireEvent.click(screen.getByRole("button", { name: "Manual work is complete. Update the Hub" }));
  expect(await screen.findByRole("status")).toHaveTextContent("Completion recorded");
  expect(api.calls("POST", confirmation).map(({ body }) => body)).toEqual([{ sha: update.sha }]);
  client.clear();
});

it.each([
  ["en", "update", "Automatic Hub update failed", "Stage: Applying the update"],
  ["ja", "update", "Hub の自動更新に失敗しました", "止まった段階：更新の適用"],
  ["ja", "requirements", "Hub の自動更新に失敗しました", "止まった段階：保存形式と手作業の確認"],
] as const)(
  "shows the translated stage and log guidance for a failed update in %s",
  async (language, stageCode, title, stage) => {
    await i18n.changeLanguage(language);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const update = {
      kind: "failed",
      sha: "c".repeat(40),
      stage: stageCode,
      reason: stageCode === "requirements" ? "shared 7 → 8" : "The new build did not start.",
      next: "Run recover.",
    } as const;
    render(
      <QueryClientProvider client={client}>
        <TestMantineProvider>
          <HubUpdateNotice update={update} />
        </TestMantineProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByText(title)).toBeTruthy();
    expect(screen.getByText(stage)).toBeTruthy();
    expect(
      screen.getByText(
        i18n.t(`hub.recovery.${stageCode}`, { defaultValue: i18n.t("hub.recovery.default") }),
      ),
    ).toBeVisible();
    if (stageCode === "requirements") expect(screen.getByText(/共有記録.*7 → 8/)).toBeVisible();
    expect(screen.queryByText(update.reason)).not.toBeInTheDocument();
    expect(screen.queryByText(update.next, { exact: false })).not.toBeInTheDocument();
    expect(screen.getByText(update.sha.slice(0, 10))).toHaveClass("sha");
    client.clear();
  },
);

it("changes channel, pauses indefinitely, then requests only the displayed release", async () => {
  await i18n.changeLanguage("en");
  const client = new QueryClient();
  const path = "/-/guildbotics/api/hub-status";
  let preferences = { channel: "preview", paused: false, until: "" };
  const sha = "d".repeat(40);
  const api = fakeApi({
    ["GET " + path]: () =>
      json(200, {
        current: { tag: "preview/start" },
        preferences,
        clients_ready: false,
        check: { state: "available", tag: "stable/new", sha, checked: "2026-01-01T00:00:00Z" },
      }),
    ["POST " + path + "/preferences"]: ({ body }) => {
      preferences = body as typeof preferences;
      return json(200, {});
    },
  });
  render(
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <HubUpdates />
        <JoinAvailability />
      </TestMantineProvider>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/preparing the clients/)).toBeVisible();
  expect(screen.getByRole("link")).toHaveAttribute(
    "href",
    "https://github.com/GuildBotics/GuildBotics/releases/tag/preview/start",
  );
  fireEvent.change(screen.getByRole("combobox"), { target: { value: "stable" } });
  expect(await screen.findByText(/until stable catches up/)).toBeVisible();
  fireEvent.click(screen.getByLabelText("Update automatically"));
  expect(await screen.findByText(/security fixes/)).toBeVisible();
  expect(screen.getByText(/Ask the owner/)).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Update now" }));
  await screen.findByText(/Update available/);
  expect(api.calls("POST", path + "/preferences").map((r) => r.body)).toEqual([
    { channel: "stable", paused: false, until: "" },
    { channel: "stable", paused: true, until: "" },
    { channel: "stable", paused: true, until: sha },
  ]);
  client.clear();
});

it.each([
  ["current", "Up to date"],
  ["empty", "No stable release yet"],
  ["invalid", "The release does not match its manifest. The Hub will keep this version."],
  ["offline", "Cannot reach GitHub. You can keep using this version."],
  ["manual", "Waiting for manual work"],
])("displays the %s check", async (state, label) => {
  await i18n.changeLanguage("en");
  const client = new QueryClient();
  fakeApi({
    "GET /-/guildbotics/api/hub-status": json(200, {
      preferences: { channel: "stable", paused: false, until: "" },
      check: { state, checked: "2026-01-01T00:00:00Z" },
      update: state === "manual" ? { kind: state } : null,
    }),
  });
  render(
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <HubUpdates />
      </TestMantineProvider>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(label)).toBeVisible();
  client.clear();
});

it("reads all cached steps offline in release order", async () => {
  await i18n.changeLanguage("en");
  const client = new QueryClient();
  const api = fakeApi({});
  render(
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <HubUpdateNotice
          update={{
            kind: "manual",
            sha: "b".repeat(40),
            release: "stable/new",
            confirmed: false,
            steps: [1, 2].map((version) => ({ version, ticket: "", document: "Step " + version })),
          }}
        />
      </TestMantineProvider>
    </QueryClientProvider>,
  );
  for (const item of screen.getAllByText(/View instructions/)) fireEvent.click(item);
  expect(screen.getAllByText(/^Step /).map((n) => n.textContent)).toEqual(["Step 1", "Step 2"]);
  expect(api.requests).toHaveLength(0);
  client.clear();
});
