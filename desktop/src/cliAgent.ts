import { type QueryClient, useQuery } from "@tanstack/react-query";
import type { Tone } from "./repository/components/common";

import {
  type AgentEnvironmentStatusResponse,
  type CliAgentUsage,
  type CliAgentUsageResponse,
  type CliTerms,
  type EnvironmentToolStatus,
  type IntelligenceConfig,
  buildAgentEnvironment,
  getAgentEnvironmentStatus,
  getCliAgentUsage,
  getCliAgentLastTurns,
  getIntelligenceConfig,
} from "./api/client";

const CLI_PATH_PARTS = 3;
const CLI_AGENT_ROOT = "cli_agents";

// Resolve the catalog name of a member's AI CLI tool from an effective
// intelligence config (member override already falls back to the team default
// server-side).
export function cliAgentNameFromConfig(config: IntelligenceConfig | undefined): string | null {
  const mapping = config?.cli_agent_mapping ?? {};
  const file = mapping["default"] ?? Object.values(mapping)[0];
  if (!file) {
    return null;
  }
  // A definition path is `cli_agents/<tool>/<slot>.yml`, so the tool is the
  // directory -- the same rule the backend applies, including the root check,
  // so a path outside `cli_agents/` never reads as a tool name.
  const parts = file.split("/");
  return parts.length >= CLI_PATH_PARTS && parts[0] === CLI_AGENT_ROOT ? parts[1] : null;
}

// Resolve the human-friendly AI CLI tool label. Labels come from the backend
// AI CLI tool catalog, as the agent environment status lists it.
export function cliAgentLabelFromConfig(
  config: IntelligenceConfig | undefined,
  tools: Pick<EnvironmentToolStatus, "name" | "label">[],
): string | null {
  const value = cliAgentNameFromConfig(config);
  if (!value) {
    return null;
  }
  return tools.find((tool) => tool.name === value)?.label ?? value;
}

/** The member's effective config, or the team's while the member has none yet. */
export function useMemberIntelligenceConfig(personId: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: ["intelligence-config", personId ?? "team"],
    queryFn: () => getIntelligenceConfig(personId),
    enabled,
  });
}

export function useAgentEnvironmentStatus(enabled = true) {
  return useQuery({
    enabled,
    queryKey: ["agent-environment-status"],
    queryFn: getAgentEnvironmentStatus,
  });
}

function useEnvironmentTools(): EnvironmentToolStatus[] {
  return useAgentEnvironmentStatus().data?.tools ?? [];
}

// Shared by the setup members list and the member status table so
// both resolve a member's AI CLI tool label the same way. Callers pass
// `enabled: false` for human members, whose config carries no AI CLI tool.
export function useMemberCliAgentLabel(personId: string, enabled: boolean): string | null {
  const config = useMemberIntelligenceConfig(personId, enabled);
  return cliAgentLabelFromConfig(config.data, useEnvironmentTools());
}

const LAST_TURN_REFRESH_MS = 15 * 1000;

// Both screens share one device-local reading, for the latest turn.
export function useCliAgentLastTurns(enabled: boolean) {
  return useQuery({
    queryKey: ["cli-agent-last-turns"],
    queryFn: getCliAgentLastTurns,
    enabled,
    staleTime: LAST_TURN_REFRESH_MS,
    refetchInterval: LAST_TURN_REFRESH_MS,
  });
}

export function useMemberCliAgentLastTurn(personId: string, enabled: boolean) {
  const config = useMemberIntelligenceConfig(personId, enabled);
  const agent = cliAgentNameFromConfig(config.data);
  const turns = useCliAgentLastTurns(enabled);
  if (!enabled) return undefined;
  return turns.data?.find((turn) => turn.person_id === personId && turn.agent === agent);
}

const USAGE_REFRESH_MS = 5 * 60 * 1000;
// The backend retries a failed probe after 30 seconds, as its cause is often
// passing (the host was asleep); asking at the same pace lets the reading
// recover without waiting out the full refresh period.
const USAGE_RETRY_MS = 30 * 1000;
// While the backend refreshes behind the reading it returned, ask again soon
// so the new reading replaces it once the probe completes.
const USAGE_REFRESHING_POLL_MS = 3 * 1000;

/** How long until member status asks for a tool's usage again. */
export function usageRefetchMs(usage: CliAgentUsageResponse | undefined): number {
  if (usage?.refreshing) return USAGE_REFRESHING_POLL_MS;
  if (usage?.machines) return USAGE_RETRY_MS;
  return usage?.check?.status === "failed" ? USAGE_RETRY_MS : USAGE_REFRESH_MS;
}

// A shared weekly reset identifies a subscription even when the readings
// differ. Without one, keep the machine separate.
function claudeReadings(machines: NonNullable<CliAgentUsageResponse["machines"]>, now: number) {
  const readings = new Map<string, { machine: string; usage: CliAgentUsage }>();
  for (const { machine, usage } of machines) {
    if (!usage) continue;
    const reset = usage.windows.find((w) => w.window === "week")?.resets_at;
    if (reset && Date.parse(reset) <= now) continue;
    const key = reset || machine;
    const previous = readings.get(key);
    if (!previous || Date.parse(usage.checked_at) > Date.parse(previous.usage.checked_at)) {
      readings.set(key, { machine, usage });
    }
  }
  return [...readings.values()];
}

// Account usage of the member's AI CLI tool, or null while the first reading
// loads and for tools without a structured usage interface. Members on the same
// tool share one query, including all selected machines for Claude Code.
export function useMemberCliAgentUsage(personId: string, enabled: boolean) {
  const config = useMemberIntelligenceConfig(personId, enabled);
  const agentName = cliAgentNameFromConfig(config.data);
  const supported = useEnvironmentTools().some(
    (tool) => tool.name === agentName && tool.usage_supported,
  );
  const usage = useQuery({
    queryKey: ["cli-agent-usage", agentName],
    queryFn: () => getCliAgentUsage(agentName ?? ""),
    enabled: enabled && supported,
    staleTime: agentName === "claude" ? 0 : USAGE_REFRESH_MS,
    refetchInterval: (query) => usageRefetchMs(query.state.data),
  });
  if (!supported) return null;
  const data =
    usage.data ??
    (agentName === "claude"
      ? { machines: [], usage: null, check: null, refreshing: usage.isPending }
      : null);
  if (!data) return null;
  // A poll can cross the weekly reset even when the API returns the same samples.
  const lastPoll = Math.max(usage.dataUpdatedAt, usage.errorUpdatedAt);
  const machines = data.machines && claudeReadings(data.machines, lastPoll);
  return { ...data, machines, refreshing: !usage.isError && data.refreshing };
}

/** The Hub's own machine among those a tool is chosen for. */
export const HUB_MACHINE = "hub-runner";

/** Whether the person chose, under its present terms, the tool and where it signs in. */
export function cliToolSelected({ credentials, selection }: EnvironmentToolStatus): boolean {
  const { login, machines, outdated } = selection;
  const signsIn =
    credentials === "own" ? machines.length > 0 : login && machines.includes(HUB_MACHINE);
  return signsIn && !outdated;
}

/** Whether the tool's terms leave the use to the person. */
export const cliToolOffers = (terms: CliTerms, use: string) =>
  terms.routes.some((route) => route.use === use && route.offer !== "withheld");

export async function startEnvironmentBuild(client: QueryClient) {
  const started = await buildAgentEnvironment();
  const queryKey = ["agent-environment-status"];
  await client.cancelQueries({ queryKey });
  client.setQueryData<AgentEnvironmentStatusResponse>(
    queryKey,
    (status) =>
      status && { ...status, snapshot: { name: status.snapshot.name, detail: "", ...started } },
  );
}

/** Whether building the environment does something, and can start. */
export function environmentBuildable(data: AgentEnvironmentStatusResponse): boolean {
  return (
    data.runtime.available &&
    !data.image.problem &&
    ["missing", "stale", "failed"].includes(data.snapshot.state)
  );
}

/** Display the device's core facts without claiming credentials are valid. */
export function cliToolStatusKey(tool: EnvironmentToolStatus): string {
  if (!tool.provisioned) return "toolNotProvisioned";
  if (tool.credentials === "locked") return "toolCredentialsLocked";
  if (tool.credentials === "unavailable") return "toolCredentialsUnavailable";
  if (tool.credentials === "corrupt") return "toolCredentialsCorrupt";
  if (tool.credentials === "own") {
    const ready = tool.machines?.some(({ state }) => state === "ready");
    return ready ? "toolOwnLoginReady" : "toolOwnLoginMissing";
  }
  if (!tool.credentials_saved) return "toolCredentialsMissing";
  return tool.authentication_failed ? "toolAuthenticationFailed" : "toolCredentialsSaved";
}

/** Saved credentials are neutral; only observed problems need warning colors. */
export function cliToolStatusTone(tool: EnvironmentToolStatus): Tone {
  const colors: Record<string, Tone> = {
    toolNotProvisioned: "neutral",
    toolCredentialsMissing: "warning",
    toolCredentialsLocked: "warning",
    toolCredentialsUnavailable: "danger",
    toolCredentialsCorrupt: "danger",
    toolAuthenticationFailed: "danger",
    toolOwnLoginReady: "neutral",
    toolOwnLoginMissing: "warning",
    toolCredentialsSaved: "neutral",
  };
  return colors[cliToolStatusKey(tool)];
}
