import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  getCliAgentUsage,
  loginCliAgent,
  getCliAgentLastTurns,
  ApiRequestError,
  authorizeApp,
  enterSession,
  onConnectionLost,
  resumeSession,
  type ConnectionLoss,
  applyCommandAuthoring,
  authorCommand,
  troubleshoot,
  createCommandFile,
  dismissSystemAlert,
  getActivityHistory,
  getTicketTimeline,
  getCommandFile,
  getCommandFileExecutionStatus,
  getCommandOptions,
  getRoutineCommandOptions,
  listCommandFiles,
  updateCommandFile,
  getConfigStatus,
  getIntelligenceConfig,
  evaluateGrant,
  getAgentEnvironmentStatus,
  getMemoryEvents,
  getMemberConfig,
  getMemberPullRequests,
  getProviders,
  importAvatarFromProvider,
  providerOperation,
  getRuntimeDebug,
  getServiceSettings,
  getSystemAlerts,
  getTranscriptSettings,
  memberAvatarUrl,
  runScenarioDiagnostics,
  runCommand,
  setWorkspace,
  updateRuntimeDebug,
  startScheduler,
  updateServiceSettings,
  updateTranscriptSettings,
  uploadCommandInputFile,
  uploadMemberAvatar,
  verify,
} from "./client";
import { startSlackAppRegistration, verifySlackTokens } from "../setup/providers/slack/api";

type FetchArgs = { url: string; init: RequestInit };

function jsonResponse(body: unknown, init?: { ok?: boolean; status?: number }): Response {
  return {
    ok: init?.ok ?? true,
    status: init?.status ?? 200,
    json: async () => body,
    text: async () => JSON.stringify(body),
  } as unknown as Response;
}

function captureFetch(response: Response): { calls: FetchArgs[]; mock: ReturnType<typeof vi.fn> } {
  const calls: FetchArgs[] = [];
  const mock = vi.fn(async (url: string, init: RequestInit) => {
    calls.push({ url, init });
    return response;
  });
  vi.stubGlobal("fetch", mock);
  return { calls, mock };
}

function headerValue(init: RequestInit, name: string): string | undefined {
  return (init.headers as Record<string, string>)[name];
}

/** A fetch that answers each call with the next response, recording the calls. */
function queueFetch(...responses: Response[]): FetchArgs[] {
  const calls: FetchArgs[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      const response = responses.shift();
      if (!response) {
        throw new Error(`unexpected request ${url}`);
      }
      return response;
    }),
  );
  return calls;
}

function errorResponse(status: number, code: string): Response {
  return jsonResponse({ code, message: code, context: {} }, { ok: false, status });
}

beforeEach(async () => {
  // Every test runs in a session whose CSRF value is known.
  queueFetch(jsonResponse({ csrf: "test-csrf" }));
  await resumeSession();
  vi.unstubAllGlobals();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("session", () => {
  it("enters with an entry link's code and sends the session's CSRF value with writes", async () => {
    const calls = queueFetch(
      jsonResponse({ csrf: "entered" }),
      jsonResponse({ cwd: "/ws" }),
      jsonResponse({ cwd: "/ws" }),
    );

    await enterSession("code-1");
    await setWorkspace({ workspace_dir: "/ws" });
    await getConfigStatus();

    expect(calls[0].url).toBe("/-/guildbotics/api/session");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(JSON.stringify({ code: "code-1" }));
    expect(headerValue(calls[1].init, "X-GuildBotics-CSRF")).toBe("entered");
    expect(headerValue(calls[2].init, "X-GuildBotics-CSRF")).toBeUndefined();
  });

  it("takes up the session's CSRF value, or says there is no session", async () => {
    const calls = queueFetch(
      jsonResponse({ csrf: "resumed" }),
      jsonResponse({}),
      errorResponse(401, "unauthorized"),
    );

    await expect(resumeSession()).resolves.toBe(true);
    await verify();
    await expect(resumeSession()).resolves.toBe(false);

    expect(calls[0].url).toBe("/-/guildbotics/api/session");
    expect(calls[0].init.method).toBe("GET");
    expect(headerValue(calls[1].init, "X-GuildBotics-CSRF")).toBe("resumed");
  });

  it("refreshes a refused CSRF value once and sends the same write again", async () => {
    const calls = queueFetch(
      errorResponse(403, "csrf_mismatch"),
      jsonResponse({ csrf: "fresh" }),
      jsonResponse({ cwd: "/ws" }),
    );

    await expect(setWorkspace({ workspace_dir: "/ws" })).resolves.toEqual({ cwd: "/ws" });

    expect(calls.map(({ url, init }) => `${init.method} ${url}`)).toEqual([
      "POST /-/guildbotics/api/workspace",
      "GET /-/guildbotics/api/session",
      "POST /-/guildbotics/api/workspace",
    ]);
    expect(headerValue(calls[0].init, "X-GuildBotics-CSRF")).toBe("test-csrf");
    expect(headerValue(calls[2].init, "X-GuildBotics-CSRF")).toBe("fresh");
    expect(calls[2].init.body).toBe(calls[0].init.body);
  });

  it("retries a manual command in the workspace it was launched from", async () => {
    window.history.replaceState(null, "", "/workspaces/%61cme/commands");
    try {
      const calls = queueFetch(
        errorResponse(403, "csrf_mismatch"),
        jsonResponse({ csrf: "fresh" }),
        jsonResponse({}),
      );
      const run = runCommand({ command: "status" });
      window.history.replaceState(null, "", "/workspaces/beta/commands");
      await run;

      expect(calls.map(({ url }) => url)).toEqual([
        "/-/guildbotics/api/commands/run",
        "/-/guildbotics/api/session",
        "/-/guildbotics/api/commands/run",
      ]);
      expect(calls.map(({ init }) => headerValue(init, "X-GuildBotics-Workspace"))).toEqual([
        "acme",
        undefined,
        "acme",
      ]);
      expect(calls[2].init.body).toBe(calls[0].init.body);
    } finally {
      window.history.replaceState(null, "", "/");
    }
  });

  it("refreshes an upload's refused CSRF value too, sending the same file", async () => {
    const calls = queueFetch(
      errorResponse(403, "csrf_mismatch"),
      jsonResponse({ csrf: "fresh" }),
      jsonResponse({ avatar_timestamp: 1 }),
    );
    const avatar = new File(["avatar"], "avatar.png", { type: "image/png" });

    await expect(uploadMemberAvatar("alice", avatar)).resolves.toEqual({ avatar_timestamp: 1 });

    expect(headerValue(calls[2].init, "X-GuildBotics-CSRF")).toBe("fresh");
    expect((calls[2].init.body as FormData).get("file")).toBe(avatar);
  });

  it("does not retry a second CSRF refusal", async () => {
    const calls = queueFetch(
      errorResponse(403, "csrf_mismatch"),
      jsonResponse({ csrf: "fresh" }),
      errorResponse(403, "csrf_mismatch"),
    );

    await expect(setWorkspace({ workspace_dir: "/ws" })).rejects.toMatchObject({
      code: "csrf_mismatch",
    });
    expect(calls).toHaveLength(3);
  });

  it("tells the listeners when the session is gone or the server unreachable", async () => {
    const losses: ConnectionLoss[] = [];
    const stop = onConnectionLost((loss) => losses.push(loss));
    queueFetch(errorResponse(401, "unauthorized"), errorResponse(500, "internal"));

    await expect(getConfigStatus()).rejects.toBeInstanceOf(ApiRequestError);
    await expect(getConfigStatus()).rejects.toMatchObject({ code: "internal" });
    const offline = new TypeError("Failed to fetch");
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(offline));
    await expect(getConfigStatus()).rejects.toBe(offline);
    stop();
    await expect(getConfigStatus()).rejects.toBe(offline);

    expect(losses).toEqual(["signed_out", "unreachable"]);
  });

  it("allows a local app with the consent page's request", async () => {
    const calls = queueFetch(jsonResponse({ redirect: "http://127.0.0.1:5000/cb?code=c" }));
    const body = {
      client: "GuildBotics CLI laptop",
      redirect_uri: "http://127.0.0.1:5000/cb",
      state: "s",
      code_challenge: "c".repeat(43),
    };

    await expect(authorizeApp(body)).resolves.toEqual({
      redirect: "http://127.0.0.1:5000/cb?code=c",
    });
    expect(calls[0].url).toBe("/-/guildbotics/api/apps/authorizations");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(JSON.stringify(body));
    expect(headerValue(calls[0].init, "X-GuildBotics-CSRF")).toBe("test-csrf");
  });
});

describe("memberAvatarUrl", () => {
  it("is a same-origin API path with the cache-buster", () => {
    expect(memberAvatarUrl("alice", 12345)).toBe(
      "/-/guildbotics/api/config/members/alice/avatar?t=12345",
    );
  });

  it("encodes the person id and omits the cache-buster when absent", () => {
    expect(memberAvatarUrl("a/b")).toBe("/-/guildbotics/api/config/members/a%2Fb/avatar");
  });
});

describe("request headers and body", () => {
  it("sends the language and JSON content type on GET", async () => {
    const { calls } = captureFetch(jsonResponse({ cwd: "/ws" }));
    await getConfigStatus();

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe("/-/guildbotics/api/config/status");
    expect(calls[0].init.method).toBe("GET");
    expect(headerValue(calls[0].init, "Content-Type")).toBe("application/json");
    expect(headerValue(calls[0].init, "X-GuildBotics-Language")).toBe("en");
    // A read carries no CSRF value.
    expect(headerValue(calls[0].init, "X-GuildBotics-CSRF")).toBeUndefined();
    expect(calls[0].init.body).toBeUndefined();
  });

  it("serializes the body as JSON on POST, with the CSRF value", async () => {
    const { calls } = captureFetch(jsonResponse({ cwd: "/ws" }));
    await setWorkspace({ workspace_dir: "/projects/demo" });

    expect(calls[0].url).toBe("/-/guildbotics/api/workspace");
    expect(calls[0].init.method).toBe("POST");
    expect(headerValue(calls[0].init, "X-GuildBotics-CSRF")).toBe("test-csrf");
    expect(calls[0].init.body).toBe(JSON.stringify({ workspace_dir: "/projects/demo" }));
  });

  it("uploads command input images and member avatars as multipart data", async () => {
    const { calls } = captureFetch(jsonResponse({ path: "/tmp/input.png" }));
    const commandInput = new File(["image"], "clipboard.png", { type: "image/png" });
    const avatar = new File(["avatar"], "avatar.png", { type: "image/png" });

    await uploadCommandInputFile(commandInput);
    await uploadMemberAvatar("a/b", avatar);

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/input-files");
    expect(calls[1].url).toBe("/-/guildbotics/api/config/members/a%2Fb/avatar");
    for (const [call, file] of [
      [calls[0], commandInput],
      [calls[1], avatar],
    ] as const) {
      expect(call.init.method).toBe("POST");
      expect(headerValue(call.init, "X-GuildBotics-CSRF")).toBe("test-csrf");
      expect(headerValue(call.init, "Content-Type")).toBeUndefined();
      expect(call.init.body).toBeInstanceOf(FormData);
      expect((call.init.body as FormData).get("file")).toBe(file);
    }
  });

  it("GETs the providers the setup screens offer", async () => {
    const providers = [
      {
        name: "github",
        title: "GitHub",
        kinds: ["code_hosting_service", "ticket_service"],
        avatar: true,
      },
    ];
    const { calls } = captureFetch(jsonResponse(providers));
    const result = await getProviders();

    expect(calls[0].url).toBe("/-/guildbotics/api/config/providers");
    expect(calls[0].init.method).toBe("GET");
    expect(result).toEqual(providers);
  });

  it("POSTs a provider operation to the provider's path with a JSON body", async () => {
    const { calls } = captureFetch(jsonResponse({ ok: true }));
    await providerOperation("slack", "verify-tokens", { bot_token: "xoxb-1" });

    expect(calls[0].url).toBe("/-/guildbotics/api/config/providers/slack/verify-tokens");
    expect(calls[0].init.method).toBe("POST");
    expect(headerValue(calls[0].init, "X-GuildBotics-CSRF")).toBe("test-csrf");
    expect(calls[0].init.body).toBe(JSON.stringify({ bot_token: "xoxb-1" }));
  });

  it("POSTs an avatar import from a provider with the path segments encoded", async () => {
    const { calls } = captureFetch(jsonResponse({ avatar_timestamp: 1 }));
    await importAvatarFromProvider("a/b", "git hub");

    expect(calls[0].url).toBe("/-/guildbotics/api/config/members/a%2Fb/avatar/git%20hub");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBeUndefined();
  });

  it("POSTs the Slack App name and returns the manifest deep link", async () => {
    const { calls } = captureFetch(
      jsonResponse({ app_name: "alice", registration_url: "https://api.slack.com/apps?new_app=1" }),
    );
    const result = await startSlackAppRegistration({ app_name: "alice" });

    expect(calls[0].url).toBe("/-/guildbotics/api/config/providers/slack/app-registrations");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(JSON.stringify({ app_name: "alice" }));
    expect(result.registration_url).toBe("https://api.slack.com/apps?new_app=1");
  });

  it("POSTs both Slack tokens to the verification operation", async () => {
    const { calls } = captureFetch(jsonResponse({ bot_ok: true, app_token_ok: true }));
    await verifySlackTokens({ bot_token: "xoxb-1", app_token: "xapp-1" });

    expect(calls[0].url).toBe("/-/guildbotics/api/config/providers/slack/verify-tokens");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(JSON.stringify({ bot_token: "xoxb-1", app_token: "xapp-1" }));
  });

  it("surfaces the Slack App name error code from the API", async () => {
    captureFetch(
      jsonResponse(
        { code: "invalid_slack_app_name", message: "too long" },
        { ok: false, status: 400 },
      ),
    );

    await expect(startSlackAppRegistration({ app_name: "x".repeat(36) })).rejects.toMatchObject({
      code: "invalid_slack_app_name",
    });
  });

  it("omits the body for POST without a payload", async () => {
    const { calls } = captureFetch(jsonResponse({ ok: true }));
    await verify();

    expect(calls[0].url).toBe("/-/guildbotics/api/verify");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBeUndefined();
  });
});

describe("GET query parameter encoding", () => {
  it("gets and updates transcript settings", async () => {
    const { calls } = captureFetch(jsonResponse({ detail: "standard" }));
    await getTranscriptSettings();
    await updateTranscriptSettings({ detail: "full", retention_days: 14 });

    expect(calls[0].url).toBe("/-/guildbotics/api/transcripts/settings");
    expect(calls[1].url).toBe("/-/guildbotics/api/transcripts/settings");
    expect(calls[1].init.method).toBe("PUT");
    expect(calls[1].init.body).toBe(JSON.stringify({ detail: "full", retention_days: 14 }));
  });

  it("fetches runtime debug status", async () => {
    const { calls } = captureFetch(jsonResponse({ enabled: false }));
    await getRuntimeDebug();

    expect(calls[0].url).toBe("/-/guildbotics/api/runtime/debug");
  });

  it("updates runtime debug status", async () => {
    const { calls } = captureFetch(jsonResponse({ enabled: true }));
    await updateRuntimeDebug({ enabled: true });

    expect(calls[0].url).toBe("/-/guildbotics/api/runtime/debug");
    expect(calls[0].init.method).toBe("PUT");
    expect(calls[0].init.body).toBe(JSON.stringify({ enabled: true }));
  });

  it("gets and saves the service settings every start reads", async () => {
    const settings = {
      start_with_server: false,
      keep_awake: true,
      scheduled: false,
      routine: true,
      event_queue: true,
      routine_interval_minutes: 3,
      max_consecutive_errors: 5,
      max_open_pull_requests: 2,
    };
    const { calls } = captureFetch(jsonResponse(settings));
    await getServiceSettings();
    await updateServiceSettings({ routine_interval_minutes: 3 });
    await startScheduler();

    expect(calls[0].url).toBe("/-/guildbotics/api/service/settings");
    expect(calls[1].url).toBe("/-/guildbotics/api/service/settings");
    expect(calls[1].init.method).toBe("PATCH");
    expect(calls[1].init.body).toBe(JSON.stringify({ routine_interval_minutes: 3 }));
    expect(calls[2].url).toBe("/-/guildbotics/api/scheduler/start");
    expect(calls[2].init.method).toBe("POST");
    expect(calls[2].init.body).toBeUndefined();
  });

  it("gets live PR counts for the service worker card", async () => {
    const counts = { alice: { count: 2, limit: 2, deferred: true } };
    const { calls } = captureFetch(jsonResponse(counts));

    expect(await getMemberPullRequests()).toEqual(counts);
    expect(calls[0].url).toBe("/-/guildbotics/api/service/member-pull-requests");
    expect(calls[0].init.method).toBe("GET");
    expect(calls[0].init.body).toBeUndefined();
  });

  it("preserves a non-success response when getting live PR counts", async () => {
    captureFetch(
      jsonResponse(
        { code: "forbidden", message: "Owner access required" },
        { ok: false, status: 403 },
      ),
    );

    await expect(getMemberPullRequests()).rejects.toMatchObject({
      status: 403,
      code: "forbidden",
      message: "Owner access required",
    });
  });

  it("encodes person_id for runScenarioDiagnostics", async () => {
    const { calls } = captureFetch(jsonResponse({ ok: true }));
    await runScenarioDiagnostics("alice/dev");

    expect(calls[0].url).toBe("/-/guildbotics/api/diagnostics/scenario?person_id=alice%2Fdev");
    expect(calls[0].init.method).toBe("POST");
  });

  it("reads device-local last turns", async () => {
    const turns = [
      {
        person_id: "alice",
        agent: "codex",
        model: "actual",
        model_specified: false,
        effort: "high",
        timestamp: "2026-09-29T10:00:00Z",
      },
    ];
    const { calls } = captureFetch(jsonResponse(turns));
    expect(await getCliAgentLastTurns()).toEqual(turns);
    expect(calls[0].url).toBe("/-/guildbotics/api/intelligences/cli-agents/last-turns");
    expect(calls[0].init.method).toBe("GET");
  });

  it("reads one tool's usage, and waits for a new probe on refresh", async () => {
    const { calls } = captureFetch(
      jsonResponse({ agent: "codex", usage: null, check: null, refreshing: false }),
    );
    await getCliAgentUsage("codex");
    await getCliAgentUsage("codex", true);

    expect(calls.map((call) => call.url)).toEqual([
      "/-/guildbotics/api/intelligences/cli-agents/codex/usage",
      "/-/guildbotics/api/intelligences/cli-agents/codex/usage?refresh=true",
    ]);
    expect(calls[0].init.method).toBe("GET");
  });

  it("fetches active system alerts", async () => {
    const { calls } = captureFetch(jsonResponse({ alerts: [] }));
    await getSystemAlerts();

    expect(calls[0].url).toBe("/-/guildbotics/api/system-alerts");
    expect(calls[0].init.method).toBe("GET");
  });

  it("dismisses a system alert", async () => {
    const { calls } = captureFetch(jsonResponse({ alerts: [] }));
    await dismissSystemAlert("credential:slack:alice/dev");

    expect(calls[0].url).toBe("/-/guildbotics/api/system-alerts/dismiss");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(JSON.stringify({ alert_id: "credential:slack:alice/dev" }));
  });

  it("encodes filters for getMemoryEvents", async () => {
    const { calls } = captureFetch(jsonResponse({ events: [] }));
    await getMemoryEvents({
      personId: "alice/dev",
      docId: "doc 1",
      action: "touch",
      traceId: "trace 1",
      source: "https://example.test/issues/1",
      query: "retry note",
      since: "2026-06-21T00:00:00Z",
      until: "2026-06-22T00:00:00Z",
      limit: 50,
    });

    const url = new URL(calls[0].url, window.location.href);
    expect(url.pathname).toBe("/-/guildbotics/api/diagnostics/memory-events");
    expect(url.searchParams.get("person_id")).toBe("alice/dev");
    expect(url.searchParams.get("doc_id")).toBe("doc 1");
    expect(url.searchParams.get("action")).toBe("touch");
    expect(url.searchParams.get("trace_id")).toBe("trace 1");
    expect(url.searchParams.get("source")).toBe("https://example.test/issues/1");
    expect(url.searchParams.get("q")).toBe("retry note");
    expect(url.searchParams.get("since")).toBe("2026-06-21T00:00:00Z");
    expect(url.searchParams.get("until")).toBe("2026-06-22T00:00:00Z");
    expect(url.searchParams.get("limit")).toBe("50");
  });

  it("encodes the range for getActivityHistory", async () => {
    const { calls } = captureFetch(jsonResponse({ sessions: [], events: [], members: [] }));
    await getActivityHistory({
      start: "2026-07-01T00:00:00+09:00",
      end: "2026-07-02T00:00:00+09:00",
      refresh: true,
      syncStart: "2026-06-30T00:00:00+09:00",
      syncEnd: "2026-07-07T00:00:00+09:00",
    });

    const url = new URL(calls[0].url, window.location.href);
    expect(url.pathname).toBe("/-/guildbotics/api/activity/history");
    expect(url.searchParams.get("start")).toBe("2026-07-01T00:00:00+09:00");
    expect(url.searchParams.get("end")).toBe("2026-07-02T00:00:00+09:00");
    expect(url.searchParams.has("limit")).toBe(false);
    expect(url.searchParams.get("refresh")).toBe("true");
    expect(url.searchParams.get("sync_start")).toBe("2026-06-30T00:00:00+09:00");
    expect(url.searchParams.get("sync_end")).toBe("2026-07-07T00:00:00+09:00");
  });

  it("asks the ticket timeline for the day's range", async () => {
    const { calls } = captureFetch(jsonResponse({ members: [], tickets: [] }));
    await getTicketTimeline({
      start: "2026-07-01T00:00:00+09:00",
      end: "2026-07-02T00:00:00+09:00",
    });

    const url = new URL(calls[0].url, window.location.href);
    expect(url.pathname).toBe("/-/guildbotics/api/ticket-timeline");
    expect([...url.searchParams]).toEqual([
      ["start", "2026-07-01T00:00:00+09:00"],
      ["end", "2026-07-02T00:00:00+09:00"],
    ]);
    expect(calls[0].init?.method ?? "GET").toBe("GET");
  });

  it("omits the query when runScenarioDiagnostics has no person id", async () => {
    const { calls } = captureFetch(jsonResponse({ ok: true }));
    await runScenarioDiagnostics();

    expect(calls[0].url).toBe("/-/guildbotics/api/diagnostics/scenario");
  });

  it("fetches the sandbox status of this device", async () => {
    const { calls } = captureFetch(jsonResponse({ platform: "darwin", members: [] }));
    await getAgentEnvironmentStatus();

    expect(calls[0].url).toBe("/-/guildbotics/api/intelligences/agent-environment");
  });

  it("encodes grant evaluations", async () => {
    const { calls } = captureFetch(jsonResponse({ valid: true }));
    await evaluateGrant({ scope: "deny", path: "/opt/homebrew/etc" });
    await evaluateGrant({ scope: "local", path: "/opt/home brew", access: "read_write" });

    expect(calls[0].url).toBe(
      "/-/guildbotics/api/intelligences/grant-evaluation?scope=deny&path=%2Fopt%2Fhomebrew%2Fetc",
    );
    expect(calls[1].url).toBe(
      "/-/guildbotics/api/intelligences/grant-evaluation?scope=local&path=%2Fopt%2Fhome+brew&access=read_write",
    );
  });

  it("encodes person_id for getIntelligenceConfig", async () => {
    const { calls } = captureFetch(jsonResponse({ config_dir: "/c" }));
    await getIntelligenceConfig("bob smith");

    expect(calls[0].url).toBe("/-/guildbotics/api/config/intelligences?person_id=bob%20smith");
  });

  it("encodes person for getCommandOptions", async () => {
    const { calls } = captureFetch(jsonResponse({ options: [] }));
    await getCommandOptions("a&b");

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/options?person=a%26b");
  });

  it("omits the query when getCommandOptions has no person", async () => {
    const { calls } = captureFetch(jsonResponse({ options: [] }));
    await getCommandOptions();

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/options");
  });

  it("encodes person for getRoutineCommandOptions", async () => {
    const { calls } = captureFetch(jsonResponse({ options: [] }));
    await getRoutineCommandOptions("a&b");

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/routine-options?person=a%26b");
  });

  it("omits the query when getRoutineCommandOptions has no person", async () => {
    const { calls } = captureFetch(jsonResponse({ options: [] }));
    await getRoutineCommandOptions();

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/routine-options");
  });

  it("encodes the path segment for getMemberConfig", async () => {
    const { calls } = captureFetch(jsonResponse({ person_id: "x" }));
    await getMemberConfig("team/alice");

    expect(calls[0].url).toBe("/-/guildbotics/api/config/members/team%2Falice");
    expect(calls[0].init.method).toBe("GET");
  });

  it("lists command files", async () => {
    const { calls } = captureFetch(jsonResponse({ files: [] }));
    await listCommandFiles();

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/files");
    expect(calls[0].init.method).toBe("GET");
  });

  it("URL-encodes the opaque file id for getCommandFile", async () => {
    const { calls } = captureFetch(jsonResponse({}));
    await getCommandFile("a/b+c");

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/files/a%2Fb%2Bc");
  });

  it("posts a create command file request", async () => {
    const { calls } = captureFetch(jsonResponse({}));
    await createCommandFile({ command: "reports/weekly", format: "markdown" });

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/files");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(
      JSON.stringify({ command: "reports/weekly", format: "markdown" }),
    );
  });

  it("posts a command authoring turn", async () => {
    const { calls } = captureFetch(jsonResponse({}));
    await authorCommand({
      mode: "edit",
      conversation_id: "authoring-1",
      command: "greet",
      format: "markdown",
      content: "old",
      file_id: "Z3JlZXQubWQ",
      revision: "revision-1",
      message: "Make it friendlier",
      person: "bot",
    });

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/author");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(
      JSON.stringify({
        mode: "edit",
        conversation_id: "authoring-1",
        command: "greet",
        format: "markdown",
        content: "old",
        file_id: "Z3JlZXQubWQ",
        revision: "revision-1",
        message: "Make it friendlier",
        person: "bot",
      }),
    );
  });

  it("posts only reviewed authoring changes to the apply endpoint", async () => {
    const { calls } = captureFetch(jsonResponse({ files: [] }));
    const changes = [
      {
        operation: "create" as const,
        command: "helper",
        format: "python" as const,
        relative_path: "helper.py",
        content: "def main(context):\n    return context.pipe\n",
        file_id: "",
        expected_revision: "",
      },
    ];

    await applyCommandAuthoring(changes);

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/author/apply");
    expect(calls[0].init.method).toBe("POST");
    expect(calls[0].init.body).toBe(JSON.stringify({ changes }));
  });

  it("posts an initial AI creation turn without choosing a name or format", async () => {
    const { calls } = captureFetch(jsonResponse({}));

    await authorCommand({
      mode: "create",
      conversation_id: "authoring-2",
      message: "Create a weekly report command",
      person: "bot",
    });

    expect(calls[0].init.body).toBe(
      JSON.stringify({
        mode: "create",
        conversation_id: "authoring-2",
        message: "Create a weekly report command",
        person: "bot",
      }),
    );
  });

  it("posts a troubleshooting turn with the focused view", async () => {
    const { calls } = captureFetch(jsonResponse({}));

    await troubleshoot({
      conversation_id: "conv-1",
      message: "Why did this fail?",
      person: "bot",
      focus: { view: "trace", trace_id: "abc123", source: "routine" },
    });

    expect(calls[0].url).toBe("/-/guildbotics/api/diagnostics/troubleshoot");
    expect(calls[0].init.method).toBe("POST");
    expect(headerValue(calls[0].init, "X-GuildBotics-CSRF")).toBe("test-csrf");
    expect(calls[0].init.body).toBe(
      JSON.stringify({
        conversation_id: "conv-1",
        message: "Why did this fail?",
        person: "bot",
        focus: { view: "trace", trace_id: "abc123", source: "routine" },
      }),
    );
  });

  it("surfaces a troubleshooting failure as an API request error", async () => {
    captureFetch(
      new Response(JSON.stringify({ code: "troubleshooting_failed", message: "no answer" }), {
        status: 502,
        headers: { "Content-Type": "application/json" },
      }),
    );

    await expect(
      troubleshoot({ conversation_id: "conv-1", message: "Why?" }),
    ).rejects.toMatchObject({ code: "troubleshooting_failed" });
  });

  it("puts an update command file request", async () => {
    const { calls } = captureFetch(jsonResponse({}));
    await updateCommandFile("greet-id", { content: "body", expected_revision: "rev-1" });

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/files/greet-id");
    expect(calls[0].init.method).toBe("PUT");
    expect(calls[0].init.body).toBe(
      JSON.stringify({ content: "body", expected_revision: "rev-1" }),
    );
  });

  it("builds the execution-status query with person and revision", async () => {
    const { calls } = captureFetch(jsonResponse({}));
    await getCommandFileExecutionStatus("greet-id", {
      person: "a&b",
      expected_revision: "rev-1",
    });

    expect(calls[0].url).toBe(
      "/-/guildbotics/api/commands/files/greet-id/execution-status?expected_revision=rev-1&person=a%26b",
    );
  });
});

describe("error handling", () => {
  it("throws ApiRequestError with code, message and context on non-2xx", async () => {
    const payload = {
      code: "member_not_found",
      message: "No such member",
      context: { person_id: "ghost" },
    };
    captureFetch(jsonResponse(payload, { ok: false, status: 404 }));

    const error = await getConfigStatus().catch((err) => err);
    expect(error).toBeInstanceOf(ApiRequestError);
    expect(error.name).toBe("ApiRequestError");
    expect(error.code).toBe("member_not_found");
    expect(error.message).toBe("No such member");
    expect(error.context).toEqual({ person_id: "ghost" });
  });

  it("preserves validation-error context intact", async () => {
    const context = {
      errors: [{ loc: ["body", "person_id"], msg: "field required", type: "value_error.missing" }],
      nested: { deep: [1, 2, 3] },
    };
    captureFetch(
      jsonResponse(
        { code: "validation_error", message: "Invalid request", context },
        { ok: false, status: 422 },
      ),
    );

    const error = await setWorkspace({ workspace_dir: "" }).catch((err) => err);
    expect(error).toBeInstanceOf(ApiRequestError);
    expect(error.code).toBe("validation_error");
    expect(error.context).toEqual(context);
  });

  it("defaults context to an empty object when missing from payload", async () => {
    captureFetch(jsonResponse({ code: "boom", message: "kaboom" }, { ok: false, status: 500 }));

    const error = await getConfigStatus().catch((err) => err);
    expect(error.code).toBe("boom");
    expect(error.context).toEqual({});
  });

  it("falls back to an HTTP error when the body is not JSON", async () => {
    const response = {
      ok: false,
      status: 502,
      json: async () => {
        throw new SyntaxError("Unexpected token < in JSON");
      },
      text: async () => "<html>Bad Gateway</html>",
    } as unknown as Response;
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => response),
    );

    const error = await getConfigStatus().catch((err) => err);
    expect(error).toBeInstanceOf(ApiRequestError);
    expect(error.code).toBe("http_error");
    expect(error.message).toBe("HTTP 502");
    expect(error.context).toEqual({});
  });

  it("falls back when the JSON payload lacks code or message", async () => {
    captureFetch(jsonResponse({ detail: "nope" }, { ok: false, status: 400 }));

    const error = await getConfigStatus().catch((err) => err);
    expect(error.code).toBe("http_error");
    expect(error.message).toBe("HTTP 400");
  });
});

type SocketHandlers = {
  onopen?: () => void;
  onmessage?: (event: { data: string | ArrayBuffer }) => void;
  onerror?: () => void;
  onclose?: () => void;
};

class MockWebSocket implements SocketHandlers {
  static instances: MockWebSocket[] = [];
  url: string;
  protocols: unknown;
  binaryType = "blob";
  static OPEN = 1;
  readyState = 1;
  send = vi.fn();
  close = vi.fn();
  onopen?: () => void;
  onmessage?: (event: { data: string | ArrayBuffer }) => void;
  onerror?: () => void;
  onclose?: () => void;

  constructor(url: string, protocols?: unknown) {
    this.url = url;
    this.protocols = protocols;
    MockWebSocket.instances.push(this);
  }
}

describe("websocket subscriptions", () => {
  beforeEach(() => {
    MockWebSocket.instances = [];
    vi.stubGlobal("WebSocket", MockWebSocket as unknown as typeof WebSocket);
  });

  it("authenticates private login before relaying input and streaming UTF-8 output", () => {
    const output = vi.fn(),
      done = vi.fn();
    const connection = loginCliAgent("claude", output, done);
    const socket = MockWebSocket.instances[0];
    expect(socket.url).toBe(
      `ws://${window.location.host}/-/guildbotics/api/intelligences/cli-agents/claude/login`,
    );
    expect(socket.binaryType).toBe("arraybuffer");
    socket.onopen?.();
    expect(socket.send).toHaveBeenCalledWith(JSON.stringify({ csrf: "test-csrf" }));
    const bytes = new TextEncoder().encode("URL ログイン");
    socket.onmessage?.({ data: bytes.slice(0, 5).buffer });
    socket.onmessage?.({ data: bytes.slice(5).buffer });
    expect(output.mock.calls.map(([value]) => value).join("")).toBe("URL ログイン");
    connection.send("synthetic-code");
    expect(socket.send).toHaveBeenCalledWith("synthetic-code\n");
    socket.onmessage?.({ data: '{"saved":true}' });
    socket.onclose?.();
    expect(done).toHaveBeenCalledExactlyOnceWith(true, undefined);
    connection.close();
  });

  it("preserves the server's failure reason", () => {
    const done = vi.fn();
    loginCliAgent("claude", vi.fn(), done);
    MockWebSocket.instances[0].onmessage?.({
      data: JSON.stringify({ saved: false, error: "Build the agent environment first." }),
    });
    expect(done).toHaveBeenCalledWith(false, "Build the agent environment first.");
  });

  it("reports a disconnected login as failed and suppresses completion after cancellation", () => {
    const done = vi.fn();
    loginCliAgent("codex", vi.fn(), done);
    MockWebSocket.instances[0].onclose?.();
    expect(done).toHaveBeenCalledWith(false);
    const cancelled = vi.fn();
    const connection = loginCliAgent("grok", vi.fn(), cancelled);
    connection.close();
    MockWebSocket.instances[1].onopen?.();
    MockWebSocket.instances[1].onmessage?.({ data: '{"saved":true}' });
    MockWebSocket.instances[1].onclose?.();
    expect(MockWebSocket.instances[1].send).not.toHaveBeenCalled();
    expect(cancelled).not.toHaveBeenCalled();
  });
});
