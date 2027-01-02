// Query hooks: one per resource the views show. Views never call the API
// client for reads directly.

import {
  QueryClient,
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useMemo } from "react";
import { ApiError } from "../../api/client";
import * as api from "../api/endpoints";
import type { CiSettings, MemberKind } from "../api/types";
import { keys } from "./keys";

const QUERY_STALE_MS = 60_000;

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        // Freshness comes from the event stream, not from polling.
        staleTime: QUERY_STALE_MS,
        refetchOnWindowFocus: false,
        retry: (count, err) =>
          !(err instanceof ApiError && err.status >= 400 && err.status < 500) && count < 2,
      },
      mutations: { retry: false },
    },
  });
}

export function useSession(enabled = true) {
  return useQuery({
    queryKey: keys.session(),
    queryFn: api.session.get,
    enabled,
    staleTime: Infinity,
  });
}

export const useRepos = () => useQuery({ queryKey: keys.repos(), queryFn: () => api.repos.list() });

/** The workspace's repositories to choose among and roll up: those not archived. */
export function useWorkspaceRepos(workspace: string) {
  const query = useRepos();
  const repos = useMemo(
    () =>
      (query.data?.items ?? []).filter((r) => !r.archived && r.path.startsWith(`${workspace}/`)),
    [query.data, workspace],
  );
  return { query, repos };
}

export const useMarkdown = (repo: string, source: string) =>
  useQuery({
    queryKey: keys.markdown(repo, source),
    queryFn: ({ signal }) => api.markdown(repo, source, signal),
    enabled: source.length > 0,
  });

export const useWorkspaces = (enabled = true) =>
  useQuery({ queryKey: keys.workspaces(), queryFn: api.workspaces.list, enabled });

/** A commit never changes: cached for the session. */
export const useCommit = (repo: string, sha: string) =>
  useQuery({
    queryKey: keys.commit(repo, sha),
    queryFn: () => api.repos.commit(repo, sha),
    staleTime: Infinity,
  });

export const useCommitChecks = (repo: string, sha: string) =>
  useQuery({
    queryKey: keys.commitChecks(repo, sha),
    queryFn: () => api.repos.commitChecks(repo, sha),
  });

export const useRepo = (repo: string) =>
  useQuery({ queryKey: keys.repo(repo), queryFn: () => api.repos.get(repo) });

export const useRepoPulls = (repo: string, state: "open" | "closed" | "all") =>
  useQuery({ queryKey: keys.repoPulls(repo, state), queryFn: () => api.repos.pulls(repo, state) });

export const useMembers = (enabled = true) =>
  useQuery({
    queryKey: keys.members(),
    queryFn: () => api.members.list(),
    staleTime: QUERY_STALE_MS,
    enabled,
  });

/** Assignee and reviewer pickers offer everyone except runners. */
export function usePeople() {
  const members = useMembers();
  const data = members.data;
  const people = useMemo(
    () =>
      (data?.items ?? [])
        .filter((m) => m.kind !== "runner")
        .map((m) => ({ name: m.name, kind: m.kind })),
    [data],
  );
  return { members, people };
}

export function useMemberLookup(enabled = true) {
  const { data } = useMembers(enabled);
  return useMemo(() => {
    const entries = new Map(
      (data?.items ?? []).map((member) => [member.name.toLowerCase(), member]),
    );
    return (name: string) => (enabled ? entries.get(name.toLowerCase()) : undefined);
  }, [data, enabled]);
}

/** A member's kind by name (avatars color agents); undefined while loading or for a stranger. */
export function useMemberKinds(): (name: string) => MemberKind | undefined {
  const { data } = useMembers();
  return useMemo(() => {
    const kinds = new Map((data?.items ?? []).map((m) => [m.name.toLowerCase(), m.kind]));
    return (name: string) => kinds.get(name.toLowerCase());
  }, [data]);
}

/**
 * How the screens name a runner: the display name the owner gave it (Settings →
 * CI, or its member settings), else its name (also while loading, on failure, or for a
 * stranger). `withName` adds the name the CLI and the logs use when they differ.
 */
export function useRunnerLabel(): (name: string, withName?: boolean) => string {
  const { data } = useMembers();
  return useMemo(() => {
    const labels = new Map(
      (data?.items ?? [])
        .filter((m) => m.kind === "runner" && m.display_name.trim())
        .map((m) => [m.name.toLowerCase(), m.display_name]),
    );
    return (name: string, withName = false) => {
      const label = labels.get(name.toLowerCase()) ?? name;
      return withName && label !== name ? `${label} (${name})` : label;
    };
  }, [data]);
}

/** A member's picture by name; undefined while loading, for none, or for a stranger. */
export function useMemberAvatar(name: string): string | undefined {
  const { data } = useMembers();
  return (
    data?.items.find((m) => m.name.toLowerCase() === name.toLowerCase())?.avatar_url ?? undefined
  );
}

export const useMemberTokens = (name: string) =>
  useQuery({ queryKey: keys.memberTokens(name), queryFn: () => api.members.tokens(name) });

/** The service's state: what the warnings at the top of every page are made of. The runner has no events, so it is polled. */
export const useDiagnostics = () =>
  useQuery({
    queryKey: keys.diagnostics(),
    queryFn: () => api.admin.diagnostics(),
    refetchInterval: 30_000,
  });

/** The notification webhook; polled, since how its last send went has no events. */
export const useWebhook = () =>
  useQuery({
    queryKey: keys.webhook(),
    queryFn: () => api.admin.webhook(),
    refetchInterval: 30_000,
  });

/** The CI settings; polled to refresh runner reports and image operations. */
export const useCiSettings = (enabled = true) =>
  useQuery({
    queryKey: keys.ci(),
    queryFn: () => api.admin.ci(),
    enabled,
    // Follow image operations and runners draining confirmed attempts.
    refetchInterval: (query) => {
      const s = query.state.data;
      if (s?.operation?.state === "running") return 2_000;
      if (s?.runner.runners.some((runner) => runner.ci_state === "draining")) return 2_000;
      return s?.runner.state === "no_runner" ? 3_000 : 30_000;
    },
  });

/** Changes return the updated settings, including any image operation to poll. */
export function useCiChange<Value>(change: (value: Value) => Promise<CiSettings>) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: change,
    onSuccess: (settings) => client.setQueryData(keys.ci(), settings),
  });
}

export const useTicket = (repo: string, key: string, enabled = true) =>
  useQuery({
    queryKey: keys.ticket(repo, key),
    queryFn: () => api.tickets.get(repo, key),
    enabled,
  });

export const useTicketComments = (repo: string, key: string) =>
  useQuery({
    queryKey: keys.ticketPart(repo, key, "comments"),
    queryFn: () => api.tickets.comments(repo, key),
  });

export const useTicketPulls = (repo: string, key: string) =>
  useQuery({
    queryKey: keys.ticketPart(repo, key, "pulls"),
    queryFn: () => api.tickets.pulls(repo, key),
  });

export const useBoard = (workspace: string) =>
  useQuery({ queryKey: keys.board(workspace), queryFn: () => api.workspaces.get(workspace) });

export const useCards = (workspace: string, state: "open" | "all", enabled = true) =>
  useQuery({
    queryKey: keys.cards(workspace, state),
    queryFn: () => api.workspaces.cards(workspace, state),
    enabled,
  });

/** How many pull requests of each repository of the workspace wait on the owner. */
export const useOwnerPulls = (workspace: string) =>
  useQuery({
    queryKey: keys.ownerPulls(workspace),
    queryFn: () => api.workspaces.ownerPulls(workspace),
  });

/** How many notices of the workspace and of the Hub the owner has yet to see, and up to where they have. */
export const useUnseenNotices = (workspace: string) =>
  useQuery({
    queryKey: keys.unseenNotices(workspace),
    queryFn: () => api.workspaces.unseenNotices(workspace),
  });

export const usePull = (repo: string, number: number) =>
  useQuery({ queryKey: keys.pull(repo, number), queryFn: () => api.pulls.get(repo, number) });

export const usePullActivity = (repo: string, number: number) =>
  useQuery({
    queryKey: keys.pullPart(repo, number, "activity"),
    queryFn: () => api.pulls.activity(repo, number),
  });

export const usePullThreads = (repo: string, number: number) =>
  useQuery({
    queryKey: keys.pullPart(repo, number, "threads"),
    queryFn: () => api.pulls.threads(repo, number),
  });

export const usePullCommits = (repo: string, number: number) =>
  useQuery({
    queryKey: keys.pullPart(repo, number, "commits"),
    queryFn: () => api.pulls.commits(repo, number),
  });

/** Keyed by the head sha: the diff changes only when the head does. */
export const usePullFiles = (repo: string, number: number, headSha: string | undefined) =>
  useQuery({
    queryKey: [...keys.pullPart(repo, number, "files"), headSha ?? ""],
    queryFn: () => api.pulls.files(repo, number),
    enabled: headSha !== undefined,
    staleTime: Infinity,
  });

export const usePublishPreview = (repo: string, number: number, enabled = true) =>
  useQuery({
    queryKey: keys.pullPart(repo, number, "publish"),
    queryFn: () => api.pulls.publishPreview(repo, number),
    enabled,
  });

export const checkOptions = (repo: string, number: number) =>
  queryOptions({
    queryKey: keys.pullPart(repo, number, "checks"),
    queryFn: () => api.pulls.checks(repo, number),
  });

export const useChecks = (repo: string, number: number, enabled = true) =>
  useQuery({ ...checkOptions(repo, number), enabled });

export const useJob = (repo: string, id: string, enabled = true) =>
  useQuery({
    queryKey: keys.job(repo, id),
    queryFn: () => api.jobs.get(repo, id),
    enabled,
    refetchInterval: (query) =>
      query.state.data?.retry_wait || query.state.data?.awaited_runners ? 5000 : false,
  });

export const useJobAttempts = (repo: string, id: string) =>
  useQuery({
    queryKey: keys.jobAttempts(repo, id),
    queryFn: () => api.jobs.attempts(repo, id),
  });

export const useJobLog = (repo: string, id: string, tail: number, enabled = true) =>
  useQuery({
    queryKey: keys.jobLog(repo, id, tail),
    queryFn: () => api.jobs.log(repo, id, tail),
    enabled,
  });

export const spaceQuery = (repo: string) =>
  queryOptions({
    queryKey: ["repo", repo, "spaces"],
    queryFn: () => api.jobs.spaces(repo),
  });
