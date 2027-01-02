// Server-Sent Events (`GET /api/v1/events`) → query invalidation.
//
// Events only say what changed; the GUI refetches the affected queries.
// `invalidateQueries` refetches only queries that are shown (active) and marks
// the others stale, so an event never fans out into fetching hidden data.

import {
  isCancelledError,
  type InvalidateQueryFilters,
  type Query,
  type QueryClient,
} from "@tanstack/react-query";
import { createContext, useEffect, useState } from "react";
import type { Card, ChangeEvent, Checks, PullRequest } from "../api/types";
import { routeOfUrl } from "../router/routes";
import { subscribeChangeStream } from "./changeStream";

type Predicate = (query: Query) => boolean;

const keyOf = (q: Query) => q.queryKey as readonly unknown[];

const isCards = (q: Query) => keyOf(q)[0] === "board" && keyOf(q)[2] === "cards";
/** Paths name the same item whatever their case (the service compares them case-insensitively). */
const samePath = (key: unknown, path: string) =>
  typeof key === "string" && key.toLowerCase() === path.toLowerCase();

/** A query whose first answer is on its way: what it will show is not known yet. */
const unanswered = (q: Query) => q.state.data === undefined && q.state.fetchStatus !== "idle";

function boardCardsWhere(test: (cards: Card[]) => boolean): Predicate {
  return (q) =>
    isCards(q) &&
    (unanswered(q) || test((q.state.data as { items: Card[] } | undefined)?.items ?? []));
}

const isRepo = (q: Query, repo: string) => keyOf(q)[0] === "repo" && samePath(keyOf(q)[1], repo);
/** A list of the repository's pull requests, or the counts of its workspace. */
const isPullList = (q: Query, repo: string) =>
  keyOf(q)[0] === "pull-lists" &&
  (samePath(keyOf(q)[1], repo) || samePath(keyOf(q)[1], repo.split("/")[0]!));

/** A changed priority or reusable result can reorder another commit's queued checks. */
const isCheckList = (q: Query) =>
  keyOf(q)[0] === "repo" &&
  keyOf(q)[4] === "checks" &&
  ["pull", "commit"].includes(String(keyOf(q)[2]));

/** The pull request number of a repository query (`["repo", repo, "pull", n, ...]`). */
const pullNumberOf = (q: Query) => (keyOf(q)[2] === "pull" ? String(keyOf(q)[3]) : null);

/**
 * The queries a change event makes stale:
 * `ticket` repository/number, `pull` repository/number, `board` workspace, `check`
 * repository/commit sha, `upstream` repository (what following its upstream
 * found), `repo` repository.
 * `null` means "everything".
 */
export function predicatesFor(event: ChangeEvent, client: QueryClient): Predicate[] | null {
  const path = event.path;
  const id = event.id ?? "";
  // Without a path it is a notice of the Hub, which every workspace shows.
  if (event.kind === "notice")
    return [(q) => keyOf(q)[0] === "notices" && (!path || samePath(keyOf(q)[1], path))];
  if (!path) return null;
  switch (event.kind) {
    case "workspace.changed":
      return null;
    case "command":
      return [(q) => ["command-runs", "command-run-detail"].includes(String(keyOf(q)[0]))];
    case "hub_status_changed":
      return [(q) => keyOf(q)[0] === "hub-status"];
    case "ticket":
      return [
        isCheckList,
        // Linked tickets can clear author actions, and a collection repair
        // ticket can appear after the checks on that branch have failed.
        (q) => {
          if (keyOf(q)[2] !== "pull" || keyOf(q).length !== 4) return false;
          const pull = q.state.data as PullRequest | undefined;
          return (
            unanswered(q) ||
            (pull?.tickets?.length ?? 0) > 0 ||
            (isRepo(q, path) &&
              pull?.landing?.blockers.some((b) => b.code === "base_checks_failed") === true)
          );
        },
        (q) => keyOf(q)[0] === "pull-lists",
        (q) => isRepo(q, path) && keyOf(q)[2] === "ticket" && (id === "" || keyOf(q)[3] === id),
        // The board of the repository's workspace may show the ticket (or show
        // it again once it is reopened): only the shown cards are refetched.
        (q) => isCards(q) && samePath(keyOf(q)[1], path.split("/")[0] ?? ""),
      ];
    case "board":
      return [(q) => keyOf(q)[0] === "board" && samePath(keyOf(q)[1], path)];
    case "pull":
      return [
        isCheckList,
        (q) => isPullList(q, path),
        // That pull request only (its diff is keyed by the head sha), and the repository's PR list.
        (q) => isRepo(q, path) && (id === "" || pullNumberOf(q) === id) && keyOf(q)[4] !== "files",
        (q) => isRepo(q, path) && keyOf(q)[2] === "pull-list",
        (q) => keyOf(q)[2] === "ticket" && keyOf(q)[4] === "pulls",
        boardCardsWhere((cards) =>
          cards.some((c) =>
            c.pull_requests.some((p) => {
              const r = routeOfUrl(p.url);
              return (
                r?.name === "pull" && r.repo === path && (id === "" || String(r.number) === id)
              );
            }),
          ),
        ),
      ];
    case "verification":
    case "release":
      // Verification changes candidate rows and the checks of commits they cover.
      return [
        (q) => {
          const k = keyOf(q);
          if (event.kind === "verification" && isPullList(q, path)) return true;
          if (!isRepo(q, path)) return false;
          if (k[2] === "verification" || k[2] === "releases") return true;
          if (event.kind !== "verification") return false;
          if (k[2] === "pull-list") return true;
          if (k[4] !== "checks") return false;
          return (
            k[2] === "commit" ||
            (k[2] === "pull" &&
              (unanswered(q) || (q.state.data as Checks | undefined)?.post_merge_checks != null))
          );
        },
      ];
    case "check":
      return [
        isCheckList,
        (q) => isPullList(q, path),
        // Head and base checks can change a pull request's landing decision.
        (q) => {
          const pull = q.state.data as PullRequest | undefined;
          return (
            isRepo(q, path) &&
            keyOf(q)[2] === "pull" &&
            keyOf(q).length === 4 &&
            (id === "" || unanswered(q) || pull?.head_sha === id || pull?.base_sha === id)
          );
        },
        (q) => {
          if (!isRepo(q, path)) return false;
          const k = keyOf(q);
          const sha = (q.state.data as { sha?: string } | undefined)?.sha;
          if (k[2] === "spaces" || k[2] === "test-failures") return true;
          // A job's attempts are known by the sha of the job they were read for.
          if (k[2] === "job" && k[4] === "attempts")
            return (
              id === "" ||
              client.getQueryData<{ sha: string }>(["repo", k[1], "job", k[3]])?.sha === id
            );
          // Before its first answer, a job's commit is not known.
          if (k[2] === "job") return id === "" || (k.length === 4 && unanswered(q)) || sha === id;
          // Before its first answer, a commit's checks are known by the sha in the key.
          if (k[2] === "commit" && k[4] === "checks") return id === "" || (sha ?? k[3]) === id;
          if (k[2] !== "pull" || k[4] !== "checks") return false;
          if (id === "") return true;
          const checks = q.state.data as Checks | undefined;
          const pull = client.getQueryData<PullRequest>(["repo", k[1], "pull", k[3]]);
          return (!pull && unanswered(q)) || checks?.head_sha === id || pull?.head_sha === id;
        },
      ];
    case "repo":
      // A push moves branch tips, so the pull requests of the repository are re-read too,
      // and new required checks change every commit's checks; its tickets and commits do not change.
      return [
        isCheckList,
        (q) => isPullList(q, path),
        (q) => keyOf(q)[0] === "repos",
        (q) => {
          const k = keyOf(q);
          return (
            isRepo(q, path) &&
            k[4] !== "files" &&
            k[2] !== "ticket" &&
            (k[2] !== "commit" || k[4] === "checks")
          );
        },
      ];
    case "upstream":
      return [
        (q) => isPullList(q, path),
        (q) => keyOf(q)[0] === "repos",
        (q) =>
          isRepo(q, path) &&
          (keyOf(q).length === 2 ||
            keyOf(q)[2] === "landing" ||
            keyOf(q)[2] === "pull-list" ||
            (keyOf(q)[2] === "pull" && keyOf(q)[4] !== "files")),
        (q) => keyOf(q)[0] === "diagnostics",
      ];
    default:
      return null;
  }
}

/**
 * Refetches the shown queries `filters` match and marks the others stale.
 *
 * A fetch already running when the change arrives may answer with what was
 * there before, so the query is refreshed once more after it has settled.
 * Running fetches are never replaced, as queries do not abort their requests:
 * the re-reads of the changes that arrived during one fetch join one fetch.
 * (A hidden query's fetch also clears the stale mark when it succeeds.) A
 * cancelled fetch only leaves the stale mark: whoever cancelled it reads next.
 */
export function refresh(client: QueryClient, filters: InvalidateQueryFilters = {}): void {
  const running = client
    .getQueryCache()
    .findAll(filters)
    .filter((q) => q.state.fetchStatus !== "idle")
    .map((q) => [q.queryKey, q.promise] as const);
  void client.invalidateQueries(filters, { cancelRefetch: false });
  for (const [queryKey, promise] of running) {
    void promise
      ?.then(
        () => true,
        (error: unknown) => !isCancelledError(error),
      )
      .then((read) =>
        client.invalidateQueries(
          { queryKey, exact: true, refetchType: read ? "active" : "none" },
          { cancelRefetch: false },
        ),
      );
  }
}

export function applyChange(event: ChangeEvent, client: QueryClient): void {
  const predicates = predicatesFor(event, client);
  if (predicates === null) {
    refresh(client);
    return;
  }
  // References may point across repositories, or to an item created since
  // the last render. Refresh active Markdown when targets can have changed.
  if (["ticket", "pull", "repo", "upstream"].includes(event.kind)) {
    refresh(client, { queryKey: ["markdown"] });
  }
  refresh(client, { predicate: (q) => predicates.some((p) => p(q)) });
}

/** How long the stream may be down before the GUI warns: a moment's drop (waking from sleep, a restart of the service) is not worth one. */
export const LOST_AFTER_MS = 5_000;
export const ChangeStreamLost = createContext(false);

/**
 * Shares one EventSource across tabs while `enabled`. On joining, reconnect,
 * takeover, and `reset`, refetches shown queries to cover missed events.
 * Returns whether the shared stream has been down for `LOST_AFTER_MS`.
 */
export function useChangeStream(
  client: QueryClient,
  enabled: boolean,
  onConnect?: () => void,
): boolean {
  const [lost, setLost] = useState(false);

  useEffect(() => {
    if (!enabled || typeof EventSource === "undefined") return;
    let lostTimer: ReturnType<typeof setTimeout> | undefined;
    let connected = false;
    let unsubscribe: (() => void) | undefined;

    // Not `refresh`: first loads of the page are still running when the stream joins.
    const refetchShown = () => void client.invalidateQueries();

    const start = () => {
      if (unsubscribe) return;
      unsubscribe = subscribeChangeStream((message) => {
        if (message.type === "status") {
          clearTimeout(lostTimer);
          if (message.downSince === null) {
            setLost(false);
            if (!connected) {
              onConnect?.();
              refetchShown();
            }
            connected = true;
          } else {
            connected = false;
            lostTimer = setTimeout(
              () => setLost(true),
              Math.max(0, LOST_AFTER_MS - (Date.now() - message.downSince)),
            );
          }
        } else if (message.type === "reset") {
          refetchShown();
        } else {
          try {
            applyChange(JSON.parse(message.data) as ChangeEvent, client);
          } catch {
            refetchShown();
          }
        }
      });
    };
    const stop = () => {
      clearTimeout(lostTimer);
      unsubscribe?.();
      unsubscribe = undefined;
      connected = false;
    };
    // Release before navigating, including entry into the back/forward cache;
    // a restored page must join again and catch up on missed changes.
    window.addEventListener("pagehide", stop);
    window.addEventListener("pageshow", start);
    start();
    return () => {
      window.removeEventListener("pagehide", stop);
      window.removeEventListener("pageshow", start);
      stop();
    };
  }, [client, enabled, onConnect]);

  return enabled && lost;
}
