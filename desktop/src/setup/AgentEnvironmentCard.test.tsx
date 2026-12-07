import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  buildAgentEnvironment,
  getAgentEnvironmentStatus,
  getCliAgentUsage,
  type CliAgentUsageResponse,
  type AgentEnvironmentStatusResponse,
} from "../api/client";
import i18n from "../i18n";
import "../i18n";
import { fakeApi, json } from "../repository/test/fakeApi";
import { AgentEnvironmentCard } from "./AgentEnvironmentCard";
import { theme } from "../ui/theme";
import { TestMantineProvider } from "../test/TestMantineProvider";

vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  getAgentEnvironmentStatus: vi.fn(),
  buildAgentEnvironment: vi.fn(),
  getCliAgentUsage: vi.fn(),
  getServerMachineName: vi.fn(async () => "studio"),
}));

const t = i18n.getFixedT("en");

function status(
  overrides: Partial<AgentEnvironmentStatusResponse> = {},
): AgentEnvironmentStatusResponse {
  return {
    runtime: {
      available: true,
      reason: "",
      version: "0.6.17",
      home: "/Users/me/.guildbotics/data/msb",
    },
    resources: { memory_mib: 4096, cpus: 2 },
    snapshot: { state: "ready", name: "guildbotics-abc", detail: "", output: [] },
    image: {
      default: "node:24.22.1-bookworm",
      architecture: "arm64",
      reference: "",
      digest: "",
      digests: {},
      present: true,
      held: "",
      problem: "",
      warning: "",
      load_command: "/Users/me/.guildbotics/bin/guildbotics environment image load <archive.tar>",
    },
    network: {
      mode: "allowlist",
      allowed_domains: ["github.com", "pypi.org"],
      allow_local_network: false,
    },
    dns: { declared: "host", nameservers: ["192.168.3.1"], problem: "" },
    tools: [
      {
        name: "codex",
        label: "Codex",
        members: [],
        config_reference: "cli_agents/codex/default.yml",
        provisioned: true,
        credentials_saved: true,
        authentication_failed: false,
        usage_supported: false,
        usage_check: null,
        login_command: "/Users/me/.guildbotics/bin/guildbotics environment login codex",
        problem: "",
      },
      {
        name: "claude",
        label: "Claude Code",
        members: [],
        config_reference: "cli_agents/claude/default.yml",
        provisioned: true,
        credentials_saved: false,
        authentication_failed: false,
        usage_supported: false,
        usage_check: null,
        login_command: "/Users/me/.guildbotics/bin/guildbotics environment login claude",
        problem: "No credentials are saved for Claude Code on this device.",
      },
      {
        name: "grok",
        label: "Grok Build",
        members: [],
        config_reference: "cli_agents/grok/default.yml",
        provisioned: false,
        credentials_saved: false,
        authentication_failed: false,
        usage_supported: false,
        usage_check: null,
        login_command: "/Users/me/.guildbotics/bin/guildbotics environment login grok",
        problem: "Grok Build is not provisioned in the agent environment yet.",
      },
    ],
    access: { documents: [], paths: [], denied: [] },
    members: [],
    ...overrides,
  };
}

function renderCard(focusElement?: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rendered = render(
    <TestMantineProvider theme={theme}>
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <AgentEnvironmentCard focusElement={focusElement} />
        </MemoryRouter>
      </QueryClientProvider>
    </TestMantineProvider>,
  );
  return { ...rendered, client };
}

describe("AgentEnvironmentCard", () => {
  it("shows when a failed snapshot will automatically rebuild", async () => {
    const at = Date.parse("2026-11-17T12:00:00Z");
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(
      status({
        snapshot: {
          state: "failed",
          name: "recipe",
          detail: "temporary failure",
          output: [],
          next_retry_at: at,
        },
      }),
    );
    renderCard();
    await screen.findByText("Next automatic build:");
    expect(document.querySelector("time")).toHaveAttribute("datetime", new Date(at).toISOString());
  });
  beforeEach(async () => {
    await i18n.changeLanguage("en");
    vi.mocked(getAgentEnvironmentStatus).mockReset();
    vi.mocked(buildAgentEnvironment).mockReset();
    vi.mocked(getCliAgentUsage).mockReset();
  });

  it.each(["en", "ja"])(
    "shows the resources assigned to each environment in %s",
    async (language) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(status());

      renderCard();

      expect(await screen.findByText(tr("setup.intelligence.environment.resources"))).toBeVisible();
      expect(
        screen.getByText(
          tr("setup.intelligence.environment.resourceValues", {
            memory: 4096,
            cpus: 2,
          }),
        ),
      ).toBeVisible();
      expect(screen.getAllByRole("rowheader").map((header) => header.textContent)).toEqual([
        tr("setup.intelligence.environment.runtime"),
        tr("setup.intelligence.environment.image"),
        tr("setup.intelligence.environment.snapshot"),
        tr("setup.intelligence.environment.resources"),
        tr("setup.intelligence.environment.network"),
        tr("setup.intelligence.environment.dns"),
      ]);
    },
  );

  it.each(["en", "ja"])(
    "says when the resource declaration cannot be read in %s",
    async (language) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(status({ resources: null }));

      renderCard();

      const label = await screen.findByText(tr("setup.intelligence.environment.resources"));
      expect(
        within(label.closest("tr")!).getByText(
          tr("setup.intelligence.environment.resourcesUnavailable"),
        ),
      ).toBeVisible();
    },
  );

  it.each([
    { language: "en", used: false },
    { language: "ja", used: true },
  ])(
    "shows a failed usage check and verifies recovery in $language (used: $used)",
    async ({ language, used }) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const user = userEvent.setup();
      const data = status();
      const check = {
        status: "failed" as const,
        checked_at: "2026-09-12T12:00:00Z",
        trace_id: "system:usage-test",
      };
      data.tools[0] = {
        ...data.tools[0],
        members: used ? [{ person_id: "aiko", name: "Aiko", slot: "default" }] : [],
        usage_supported: true,
        usage_check: check,
        problem: "Usage retrieval failed.",
      };
      vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
      let finish!: (value: CliAgentUsageResponse) => void;
      vi.mocked(getCliAgentUsage).mockImplementation(
        () =>
          new Promise((resolve) => {
            finish = resolve;
          }),
      );
      const { client } = renderCard("agent-environment-tool-codex");
      const failed = await screen.findByText(tr("setup.intelligence.environment.usageFailed"));
      expect(failed.closest(".mantine-Badge-root")).toHaveStyle({
        "--badge-bg": used ? "var(--color-danger-bg)" : "var(--color-bg-hover)",
      });
      const row = within(document.getElementById("agent-environment-tool-codex")!);
      expect(
        await row.findByText(
          tr("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" }),
        ),
      ).toBeVisible();
      expect(row.queryByText("Usage retrieval failed.")).not.toBeInTheDocument();
      expect(
        row.getByRole("link", { name: tr("setup.intelligence.environment.errorDetails") }),
      ).toHaveAttribute("href", "/diagnostics?tab=executions&trace_id=system%3Ausage-test");
      expect(document.querySelector("#agent-environment-tool-codex time")).toHaveAttribute(
        "datetime",
        check.checked_at,
      );
      const login = row.getByRole("button", { name: tr("setup.intelligence.environment.login") });
      const recheck = row.getByRole("button", {
        name: tr("setup.intelligence.environment.recheck"),
      });
      expect(
        login.compareDocumentPosition(recheck) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
      expect(
        within(recheck.parentElement!).getByText(
          tr("setup.intelligence.environment.loginRecheckHint"),
        ),
      ).toBeVisible();
      // Rereading saved state must not be presented as a new provider check.
      await user.click(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.refresh") }),
      );
      expect(getCliAgentUsage).not.toHaveBeenCalled();
      await user.click(
        row.getByRole("button", { name: tr("setup.intelligence.environment.recheck") }),
      );
      expect(getCliAgentUsage).toHaveBeenCalledWith("codex", true);
      expect(
        row
          .getByText(tr("setup.intelligence.environment.usageChecking"))
          .closest(".mantine-Badge-root"),
      ).toHaveStyle({ "--badge-bg": used ? "var(--color-warning-bg)" : "var(--color-bg-hover)" });
      expect(
        row.getByRole("button", { name: tr("setup.intelligence.environment.recheck") }),
      ).toBeDisabled();
      const recovered = status({
        tools: [
          {
            ...data.tools[0],
            problem: "",
            usage_check: { ...check, status: "succeeded", checked_at: "2026-09-12T12:01:00Z" },
          },
        ],
      });
      vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(recovered);
      const invalidate = vi.spyOn(client, "invalidateQueries");
      const reading: CliAgentUsageResponse = {
        usage: null,
        check: recovered.tools[0].usage_check,
        refreshing: false,
      };
      await act(async () => finish(reading));
      await screen.findByText(tr("setup.intelligence.environment.usageSucceeded"));
      // The activity view's query for the same tool shows the new reading.
      expect(client.getQueryData(["cli-agent-usage", "codex"])).toEqual(reading);
      expect(screen.queryByText("Usage retrieval failed.")).not.toBeInTheDocument();
      expect(
        screen.queryByRole("link", { name: tr("setup.intelligence.environment.errorDetails") }),
      ).not.toBeInTheDocument();
      expect(invalidate).toHaveBeenCalledWith({ queryKey: ["system-alerts"] });
      await i18n.changeLanguage("en");
    },
  );

  it("keeps the previous result visible when a recheck request fails", async () => {
    const data = status();
    data.tools[0] = {
      ...data.tools[0],
      usage_supported: true,
      usage_check: {
        status: "failed",
        checked_at: "2026-09-12T12:00:00Z",
        trace_id: "system:failed",
      },
      problem: "Previous failure",
    };
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
    vi.mocked(getCliAgentUsage).mockRejectedValue(new Error("offline"));
    renderCard();
    await userEvent.click(
      await screen.findByRole("button", { name: t("setup.intelligence.environment.recheck") }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      t("setup.intelligence.environment.recheckError"),
    );
    expect(screen.getByText(t("setup.intelligence.environment.usageFailed"))).toBeVisible();
    expect(screen.queryByText("Previous failure")).not.toBeInTheDocument();
  });

  it("marks an authentication failure on an in-use tool as danger", async () => {
    const data = status();
    data.tools[0] = {
      ...data.tools[0],
      members: [{ person_id: "aiko", name: "Aiko", slot: "default" }],
      authentication_failed: true,
    };
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
    renderCard();

    const failed = await screen.findByText(
      t("setup.intelligence.environment.toolAuthenticationFailed"),
    );
    expect(failed.closest(".mantine-Badge-root")).toHaveStyle({
      "--badge-bg": "var(--color-danger-bg)",
    });
  });

  it("shows the runtime, the snapshot, the resolvers, and each tool's login on this device", async () => {
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(status());
    renderCard();

    expect(
      await screen.findByText(
        t("setup.intelligence.environment.runtimeAvailable", { version: "0.6.17" }),
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(t("setup.intelligence.environment.snapshotStates.ready")),
    ).toBeInTheDocument();
    expect(screen.getByText("guildbotics-abc")).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.imageDefault"))).toBeInTheDocument();
    expect(screen.getByText("node:24.22.1-bookworm")).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.network.modes.allowlist"))).toBeInTheDocument();
    expect(screen.getByText("github.com, pypi.org")).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.dnsHost"))).toBeInTheDocument();
    expect(screen.getByText(/192\.168\.3\.1/)).toBeInTheDocument();
    // The catalog's three answers, on the device's layer: logged in here, not
    // logged in here (with the command that does it), not provisioned at all.
    expect(
      await screen.findByText(
        t("setup.intelligence.environment.toolCredentialsSaved", { machine: "studio" }),
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        t("setup.intelligence.environment.toolCredentialsMissing", { machine: "studio" }),
      ),
    ).toBeInTheDocument();
    expect(
      within(document.getElementById("agent-environment-tool-claude")!).getByRole("button", {
        name: t("setup.intelligence.environment.login"),
      }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(t("setup.intelligence.environment.toolNotProvisioned")),
    ).toBeInTheDocument();
    // Nothing to build when the snapshot is ready.
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();
  });

  it.each(["en", "ja"])("shows tool users, slots and unused tools in %s", async (language) => {
    await i18n.changeLanguage(language);
    const tr = i18n.getFixedT(language);
    const data = status();
    data.tools[0].members = [
      { person_id: "aiko", name: "Aiko", slot: "default" },
      { person_id: "aiko", name: "Aiko", slot: "review" },
    ];
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
    renderCard();
    expect(
      await screen.findByRole("button", {
        name: tr("setup.intelligence.environment.toolMembers", {
          members:
            "Aiko, " +
            tr("setup.intelligence.environment.toolMemberSlot", {
              name: "Aiko",
              slot: "review",
            }),
        }),
      }),
    ).toBeVisible();
    const unused = within(document.getElementById("agent-environment-tool-claude")!);
    expect(unused.getByText(tr("setup.intelligence.environment.toolNoMembers"))).toBeVisible();
    const badgeText = await unused.findByText(
      tr("setup.intelligence.environment.toolCredentialsMissing", { machine: "studio" }),
    );
    const badge = badgeText.closest(".mantine-Badge-root");
    expect(badge).toHaveStyle({ "--badge-bg": "var(--color-bg-hover)" });
    await i18n.changeLanguage("en");
  });

  it("keeps an unrestricted network visible on the status card", async () => {
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(
      status({
        network: {
          mode: "unrestricted",
          allowed_domains: [],
          allow_local_network: false,
        },
      }),
    );
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.network.modes.unrestricted")),
    ).toBeInTheDocument();
    expect(
      screen.getByText(t("setup.intelligence.environment.networkUnrestricted")),
    ).toBeInTheDocument();
  });

  it("does not report deny when the declaration could not be read", async () => {
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(status({ network: null }));
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.environment.networkUnavailable")),
    ).toBeInTheDocument();
    expect(screen.queryByText(t("setup.intelligence.network.modes.deny"))).not.toBeInTheDocument();
  });

  it.each(["en", "ja"])(
    "offers browser login for supported tools and a terminal command for unknown tools in %s",
    async (language) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const user = userEvent.setup();
      const data = status();
      data.tools = [
        data.tools[0],
        data.tools[1],
        {
          ...data.tools[0],
          name: "gemini",
          label: "Gemini",
          authentication_failed: true,
          usage_supported: false,
          usage_check: null,
          login_command: "/Users/me/.guildbotics/bin/guildbotics environment login gemini",
        },
      ];
      vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
      renderCard();
      const failed = await screen.findByText(
        tr("setup.intelligence.environment.toolAuthenticationFailed"),
      );
      expect(failed.closest(".mantine-Badge-root")).toHaveStyle({
        "--badge-bg": "var(--color-bg-hover)",
      });
      for (const tool of data.tools) {
        const row = within(document.getElementById(`agent-environment-tool-${tool.name}`)!);
        if (["codex", "claude", "grok"].includes(tool.name)) {
          expect(
            row.getByRole("button", { name: tr("setup.intelligence.environment.login") }),
          ).toBeInTheDocument();
          expect(row.queryByText(tool.login_command)).not.toBeInTheDocument();
          continue;
        }
        expect(row.getByText(tool.login_command)).toBeInTheDocument();
        await user.click(
          row.getByRole("button", { name: tr("setup.intelligence.environment.copy") }),
        );
        expect(await navigator.clipboard.readText()).toBe(tool.login_command);
      }
      const recovered = {
        ...data,
        tools: data.tools.map((tool) => ({ ...tool, authentication_failed: false })),
      };
      vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(recovered);
      await user.click(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.refresh") }),
      );
      await waitFor(() =>
        expect(
          screen.queryByText(tr("setup.intelligence.environment.toolAuthenticationFailed")),
        ).not.toBeInTheDocument(),
      );
      await i18n.changeLanguage("en");
    },
  );

  it("shows the declared image with the command that loads it here, and no build until then", async () => {
    const digest = "sha256:" + "c".repeat(64);
    const problem = "The base image local/agent:1 is not loaded on this device.";
    const data = status({
      snapshot: { state: "missing", name: "guildbotics-def", detail: "", output: [] },
    });
    data.image = {
      ...data.image,
      reference: "local/agent:1",
      digest,
      digests: { arm64: digest, amd64: "sha256:" + "d".repeat(64) },
      present: false,
      problem,
    };
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
    renderCard("agent-environment-image-status");

    expect(
      await screen.findByText(t("setup.intelligence.environment.imageMissing")),
    ).toBeInTheDocument();
    const row = within(document.getElementById("agent-environment-image-status")!);
    expect(row.getByText("local/agent:1 arm64")).toBeInTheDocument();
    expect(
      row.getByText(
        t("setup.intelligence.environment.imageDeclaredFor", { architectures: "amd64, arm64" }),
      ),
    ).toBeInTheDocument();
    expect(row.getByText(problem)).toBeInTheDocument();
    expect(row.getByText(data.image.load_command)).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();

    const loaded = { ...data, problem: "", problem_setting: "" as const };
    loaded.image = { ...data.image, present: true, held: digest, problem: "" };
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(loaded);
    await userEvent.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.refresh") }),
    );
    expect(
      await screen.findByText(t("setup.intelligence.environment.imagePresent")),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).toBeInTheDocument();
  });

  it("says when turns run on a loaded image the declaration did not name", async () => {
    const held = "sha256:" + "e".repeat(64);
    const data = status();
    data.image = {
      ...data.image,
      reference: "local/agent:1",
      digest: "",
      digests: { amd64: "sha256:" + "d".repeat(64) },
      present: false,
      held,
      warning: "runs on e...",
    };
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(data);
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.environment.imageUndeclared")),
    ).toBeInTheDocument();
    const row = within(document.getElementById("agent-environment-image-status")!);
    expect(row.getByText(`local/agent:1 arm64 ${held.slice(0, 19)}`)).toBeInTheDocument();
    expect(row.getByText("runs on e...")).toBeInTheDocument();
    // The snapshot can be built from what is held.
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();

    const differs = { ...data, snapshot: { ...data.snapshot, state: "stale" as const } };
    differs.image = {
      ...data.image,
      digest: "sha256:" + "c".repeat(64),
      digests: { arm64: "sha256:" + "c".repeat(64) },
    };
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(differs);
    await userEvent.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.refresh") }),
    );
    expect(
      await screen.findByText(t("setup.intelligence.environment.imageDiffers")),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).toBeInTheDocument();
  });

  it("offers a build for a missing snapshot and shows the build's output while it runs", async () => {
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(
      status({ snapshot: { state: "missing", name: "guildbotics-abc", detail: "", output: [] } }),
    );
    vi.mocked(buildAgentEnvironment).mockResolvedValue(
      status({
        snapshot: {
          state: "building",
          name: "guildbotics-abc",
          detail: "",
          output: ["[home]", "[npm]"],
        },
      }),
    );
    renderCard();

    await userEvent.click(
      await screen.findByRole("button", { name: t("setup.intelligence.environment.build") }),
    );

    expect(buildAgentEnvironment).toHaveBeenCalledTimes(1);
    expect(
      await screen.findByText(t("setup.intelligence.environment.snapshotStates.building")),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByText(t("setup.intelligence.environment.buildOutput")));
    expect(screen.getByText(/\[home\].*\[npm\]/)).toBeVisible();
    // While building there is nothing to press.
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();
  });

  it.each([
    { language: "en", output: ["[apt]", "", "E: Unable to locate package nope"] },
    { language: "ja", output: [] },
  ])(
    "opens the persisted build failure in $language with output $output",
    async ({ language, output }) => {
      await i18n.changeLanguage(language);
      const tr = i18n.getFixedT(language);
      const detail = "Build step 'apt' failed with exit code 100.";
      const api = await vi.importActual<typeof import("../api/client")>("../api/client");
      vi.mocked(getAgentEnvironmentStatus).mockImplementation(api.getAgentEnvironmentStatus);
      fakeApi({
        "GET /-/guildbotics/api/intelligences/agent-environment": json(
          200,
          status({
            snapshot: { state: "failed", name: "guildbotics-abc", detail, output },
          }),
        ),
      });
      renderCard();

      expect(
        await screen.findByText(tr("setup.intelligence.environment.snapshotStates.failed")),
      ).toBeVisible();
      const diagnostics = screen.getByText((value) => value.startsWith(detail));
      const disclosure = screen.getByText(tr("setup.intelligence.environment.buildFailureDetails"));
      expect(diagnostics).not.toBeVisible();

      const user = userEvent.setup();
      await user.click(disclosure);
      expect(diagnostics).toBeVisible();
      expect(diagnostics.textContent).toBe([detail, ...output].join("\n"));
      await user.click(disclosure);
      expect(diagnostics).not.toBeVisible();
      expect(
        screen.getByRole("button", { name: tr("setup.intelligence.environment.build") }),
      ).toBeEnabled();
    },
  );

  it("keeps failure details closed when an open build log becomes a failure", async () => {
    const detail = "Environment build exceeded 30 minutes.";
    const snapshot = {
      name: "guildbotics-abc",
      detail: "",
      output: ["Starting build"],
    };
    const api = await vi.importActual<typeof import("../api/client")>("../api/client");
    vi.mocked(getAgentEnvironmentStatus).mockImplementation(api.getAgentEnvironmentStatus);
    fakeApi({
      "GET /-/guildbotics/api/intelligences/agent-environment": [
        json(200, status({ snapshot: { ...snapshot, state: "building" } })),
        json(200, status({ snapshot: { ...snapshot, state: "failed", detail } })),
      ],
    });
    renderCard();

    const user = userEvent.setup();
    await user.click(await screen.findByText(t("setup.intelligence.environment.buildOutput")));
    expect(screen.getByText("Starting build")).toBeVisible();
    await user.click(
      screen.getByRole("button", { name: t("setup.intelligence.environment.refresh") }),
    );

    const disclosure = await screen.findByText(
      t("setup.intelligence.environment.buildFailureDetails"),
    );
    const diagnostics = screen.getByText((value) => value.startsWith(detail));
    expect(diagnostics).not.toBeVisible();
    await user.click(disclosure);
    expect(diagnostics).toBeVisible();
  });

  it("explains an unavailable runtime instead of offering a build", async () => {
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(
      status({
        runtime: {
          available: false,
          reason: "The microsandbox runtime is not installed.",
          version: "",
          home: "",
        },
        snapshot: { state: "missing", name: "guildbotics-abc", detail: "", output: [] },
      }),
    );
    renderCard();

    expect(
      await screen.findByText(t("setup.intelligence.environment.runtimeUnavailable")),
    ).toBeInTheDocument();
    expect(screen.getByText(t("setup.intelligence.environment.runtimeHelp"))).toBeVisible();
    expect(
      screen.queryByText("The microsandbox runtime is not installed."),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: t("setup.intelligence.environment.build") }),
    ).not.toBeInTheDocument();
  });

  it.each(["en", "ja"])("opens internal values and localizes failures in %s", async (language) => {
    await i18n.changeLanguage(language);
    const tr = i18n.getFixedT(language);
    const user = userEvent.setup();
    const data = status();
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue({
      ...data,
      dns: { ...data.dns, problem: "Raw DNS issue" },
      tools: [
        {
          ...data.tools[0],
          credentials: "locked",
          credentials_saved: false,
          problem: "Raw login issue",
        },
      ],
      snapshot: { ...data.snapshot, state: "missing" },
    });
    vi.mocked(buildAgentEnvironment).mockRejectedValueOnce(new Error("Raw build issue"));
    renderCard();

    for (const [label, value] of [
      ["runtimeHome", data.runtime.home],
      ["snapshotName", data.snapshot.name],
    ]) {
      const valueText = await screen.findByText(value);
      expect(valueText).not.toBeVisible();
      const disclosure = screen.getByText(tr(`setup.intelligence.environment.${label}`));
      await user.click(disclosure);
      expect(valueText).toBeVisible();
      await user.click(disclosure);
      expect(valueText).not.toBeVisible();
    }
    expect(screen.getByText(tr("setup.intelligence.environment.dnsError"))).toBeVisible();
    expect(screen.queryByText("Raw DNS issue")).not.toBeInTheDocument();
    expect(
      await screen.findByText(
        tr("setup.intelligence.environment.toolCredentialsLocked", { machine: "studio" }),
      ),
    ).toBeVisible();
    expect(screen.queryByText("Raw login issue")).not.toBeInTheDocument();
    await user.click(
      screen.getByRole("button", { name: tr("setup.intelligence.environment.build") }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      tr("setup.intelligence.environment.buildError"),
    );
    expect(screen.queryByText("Raw build issue")).not.toBeInTheDocument();
  });

  it("brings the row an alert asked for into view once the status is loaded", async () => {
    vi.mocked(getAgentEnvironmentStatus).mockResolvedValue(status());
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    renderCard("agent-environment-tool-claude");

    await screen.findByText("Claude Code");
    await waitFor(() => expect(scrollIntoView).toHaveBeenCalled());
    expect(document.getElementById("agent-environment-tool-claude")).not.toBeNull();
  });
});
