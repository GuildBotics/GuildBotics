import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  ApiRequestError,
  authorizeApp,
  enterSession,
  onConnectionLost,
  resumeSession,
  type ConnectionLoss,
  troubleshoot,
  getCommandFile,
  getCommandFileExecutionStatus,
  getCommandOptions,
  getRoutineCommandOptions,
  getConfigStatus,
  getIntelligenceConfig,
  getMemberConfig,
  getMemberTicketLoad,
  getProviders,
  importAvatarFromProvider,
  providerOperation,
  memberAvatarUrl,
  runScenarioDiagnostics,
  runCommand,
  setWorkspace,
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
  it("preserves a non-success response when getting live ticket counts", async () => {
    captureFetch(
      jsonResponse(
        { code: "forbidden", message: "Owner access required" },
        { ok: false, status: 403 },
      ),
    );

    await expect(getMemberTicketLoad()).rejects.toMatchObject({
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

  it("omits the query when runScenarioDiagnostics has no person id", async () => {
    const { calls } = captureFetch(jsonResponse({ ok: true }));
    await runScenarioDiagnostics();

    expect(calls[0].url).toBe("/-/guildbotics/api/diagnostics/scenario");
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

  it("URL-encodes the opaque file id for getCommandFile", async () => {
    const { calls } = captureFetch(jsonResponse({}));
    await getCommandFile("a/b+c");

    expect(calls[0].url).toBe("/-/guildbotics/api/commands/files/a%2Fb%2Bc");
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
