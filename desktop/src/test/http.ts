import { vi } from "vitest";

export interface Recorded {
  method: string;
  path: string;
  search: string;
  headers: Record<string, string>;
  body: unknown;
  credentials: RequestCredentials | undefined;
}

type Answer = { status?: number; body?: unknown };
type Reply = Answer | ((req: Recorded) => Answer | Promise<Answer>);

export function json(status: number, body: unknown) {
  return { status, body };
}

export function apiError(status: number, code: string, message: string) {
  return { status, body: { error: { code, message } } };
}

/**
 * Installs `fetch` answering "<METHOD> <decoded path>" routes. A route value
 * that is an array answers successive calls in turn (the last one repeats); a
 * function may answer later (a promise).
 */
export function fakeApi(
  routes: Record<string, Reply | Reply[]>,
  matchRoute?: (request: Recorded) => string | undefined,
) {
  const requests: Recorded[] = [];
  const counters = new Map<string, number>();
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    const headers = Object.fromEntries(
      Object.entries((init?.headers ?? {}) as Record<string, string>),
    );
    const rec: Recorded = {
      method: init?.method ?? "GET",
      path: decodeURIComponent(url.pathname),
      search: url.search,
      headers,
      // Preserve binary files and multipart uploads.
      body:
        init?.body instanceof Blob || init?.body instanceof FormData
          ? init.body
          : init?.body
            ? JSON.parse(String(init.body))
            : undefined,
      credentials: init?.credentials,
    };
    requests.push(rec);
    const key = `${rec.method} ${rec.path}`;
    const routeKey = Object.hasOwn(routes, key) ? key : (matchRoute?.(rec) ?? key);
    const route =
      routes[routeKey] ??
      {
        "GET /-/guildbotics/api/session": json(200, { csrf: "csrf-123" }),
        "GET /-/guildbotics/api/config/status": json(200, { branvil_available: true }),
        "GET /-/guildbotics/api/hub-status": json(200, {}),
      }[key];
    if (route === undefined) {
      return new Response(
        JSON.stringify({ error: { code: "not_found", message: `no route ${key}` } }),
        { status: 404 },
      );
    }
    const n = counters.get(routeKey) ?? 0;
    counters.set(routeKey, n + 1);
    const pick = Array.isArray(route) ? (route[Math.min(n, route.length - 1)] as Reply) : route;
    const reply = typeof pick === "function" ? await pick(rec) : pick;
    if (reply instanceof Response) return reply;
    const status = reply.status ?? 200;
    return new Response(status === 204 ? null : JSON.stringify(reply.body ?? {}), {
      status,
      headers: { "Content-Type": "application/json" },
    });
  });
  vi.stubGlobal("fetch", fetchMock);
  return {
    requests,
    calls: (method: string, path: string) =>
      requests.filter((r) => r.method === method && r.path === path),
  };
}
