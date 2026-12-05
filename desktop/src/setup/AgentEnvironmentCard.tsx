import { WorkspaceLink } from "../ui/workspaceLinks";
import {
  Anchor,
  Button,
  Code,
  Group,
  Popover,
  ScrollArea,
  Stack,
  Table,
  Text,
} from "@mantine/core";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Hammer, RefreshCw } from "lucide-react";
import { useEffect } from "react";

import { Trans, useTranslation } from "react-i18next";

import { EnvironmentCommand } from "./EnvironmentCommand";
import { BaseImageStatus } from "./EnvironmentImages";
import {
  ErrorMessage,
  Loading,
  MemberAvatar,
  shownName,
  StateBadge,
  Time,
  type Tone,
} from "../repository/components/common";
import { ActivityIndicator } from "../ui/ActivityIndicator";
import { Header } from "../ui/Header";
import { BrowserToolLogin } from "./BrowserToolLogin";
import { cliToolStatusKey, cliToolStatusTone } from "../cliAgent";

import {
  buildAgentEnvironment,
  getAgentEnvironmentStatus,
  getCliAgentUsage,
  memberAvatarUrl,
  type AgentEnvironmentStatusResponse,
  type EnvironmentToolStatus,
  type SnapshotState,
} from "../api/client";
import { useServerMachineLabel } from "../serverMachine";

/** Anchor for a system alert to scroll to. */
export const AGENT_ENVIRONMENT_CARD_ID = "agent-environment";
/** Read local state so external login and completed turns update the card. */
const STATUS_REFRESH_MS = 10000;
const BUILDING_REFRESH_MS = 2000;
/** The snapshot states in which pressing "build" does something. */
const BUILDABLE: SnapshotState[] = ["missing", "stale", "failed"];
const SNAPSHOT_TONES: Record<Exclude<SnapshotState, "building">, Tone> = {
  ready: "neutral",
  stale: "warning",
  missing: "warning",
  failed: "danger",
};

export function agentToolLoginId(tool: string) {
  return `${AGENT_ENVIRONMENT_CARD_ID}-tool-${tool}`;
}

export function cliToolSettingId(tool: string) {
  return `intelligence-tool-${tool}`;
}

/** What this device holds of the workspace's agent environment. */
export function AgentEnvironmentCard({ focusElement }: { focusElement?: string }) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const status = useQuery({
    queryKey: ["agent-environment-status"],
    queryFn: getAgentEnvironmentStatus,
    refetchInterval: (query) =>
      query.state.data?.snapshot.state === "building" ? BUILDING_REFRESH_MS : STATUS_REFRESH_MS,
  });
  const build = useMutation({
    mutationFn: buildAgentEnvironment,
    onSuccess: (started) => {
      queryClient.setQueryData<AgentEnvironmentStatusResponse>(
        ["agent-environment-status"],
        started,
      );
      queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
    },
  });
  const focused = Boolean(focusElement?.startsWith(AGENT_ENVIRONMENT_CARD_ID));
  const loaded = Boolean(status.data);
  useEffect(() => {
    if (focused && loaded && focusElement) {
      window.requestAnimationFrame(() => {
        document.getElementById(focusElement)?.scrollIntoView?.({ block: "start" });
      });
    }
  }, [focused, loaded, focusElement]);

  const data = status.data;
  const narrow = { whiteSpace: "nowrap" as const, width: 1, verticalAlign: "top" as const };
  return (
    <>
      <Stack gap="sm" id={AGENT_ENVIRONMENT_CARD_ID} data-testid="agent-environment">
        <Header
          order={4}
          grow
          title={t("setup.agentEnvironment.currentDevice.title")}
          description={t("setup.agentEnvironment.currentDevice.description")}
          action={
            <Button
              size="compact-xs"
              variant="default"
              leftSection={<RefreshCw size={12} />}
              onClick={() => {
                void status.refetch();
                void queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
              }}
            >
              {t("setup.intelligence.environment.refresh")}
            </Button>
          }
        />
        {status.isPending && <Loading />}
        {status.isError && <ErrorMessage message={t("setup.intelligence.environment.loadError")} />}
        {data && (
          <Table verticalSpacing="xs">
            <Table.Tbody>
              <Table.Tr id={`${AGENT_ENVIRONMENT_CARD_ID}-runtime`}>
                <Table.Th scope="row" style={narrow}>
                  {t("setup.intelligence.environment.runtime")}
                </Table.Th>
                <Table.Td>
                  <Group gap="xs">
                    {data.runtime.available ? (
                      <StateBadge>
                        {t("setup.intelligence.environment.runtimeAvailable", {
                          version: data.runtime.version,
                        })}
                      </StateBadge>
                    ) : (
                      <>
                        <StateBadge tone="danger">
                          {t("setup.intelligence.environment.runtimeUnavailable")}
                        </StateBadge>
                        <Text size="sm">{data.runtime.reason}</Text>
                      </>
                    )}
                    {data.runtime.home ? (
                      <Text size="xs" c="dimmed" ff="monospace">
                        {data.runtime.home}
                      </Text>
                    ) : null}
                  </Group>
                </Table.Td>
              </Table.Tr>
              <Table.Tr
                id={`${AGENT_ENVIRONMENT_CARD_ID}-image-status`}
                data-focused={
                  focusElement === `${AGENT_ENVIRONMENT_CARD_ID}-image-status` || undefined
                }
              >
                <Table.Th scope="row" style={narrow}>
                  {t("setup.intelligence.environment.image")}
                </Table.Th>
                <Table.Td>
                  <BaseImageStatus image={data.image} />
                </Table.Td>
              </Table.Tr>
              <Table.Tr id={`${AGENT_ENVIRONMENT_CARD_ID}-snapshot`}>
                <Table.Th scope="row" style={narrow}>
                  {t("setup.intelligence.environment.snapshot")}
                </Table.Th>
                <Table.Td>
                  <Stack gap="xs">
                    <Group gap="xs">
                      {data.snapshot.state === "building" ? (
                        <ActivityIndicator
                          state="running"
                          label={t("setup.intelligence.environment.snapshotStates.building")}
                        />
                      ) : (
                        <StateBadge tone={SNAPSHOT_TONES[data.snapshot.state]}>
                          {t(
                            `setup.intelligence.environment.snapshotStates.${data.snapshot.state}`,
                          )}
                        </StateBadge>
                      )}
                      {data.snapshot.name ? (
                        <Text size="xs" c="dimmed" ff="monospace">
                          {data.snapshot.name}
                        </Text>
                      ) : null}
                      {data.runtime.available &&
                      !data.image.problem &&
                      BUILDABLE.includes(data.snapshot.state) ? (
                        <Button
                          size="xs"
                          variant="default"
                          leftSection={<Hammer size={14} />}
                          loading={build.isPending}
                          onClick={() => build.mutate()}
                        >
                          {t("setup.intelligence.environment.build")}
                        </Button>
                      ) : null}
                    </Group>
                    {data.snapshot.detail ? (
                      <Text
                        size="sm"
                        c={
                          data.snapshot.state === "failed" ? "var(--color-danger-text)" : undefined
                        }
                      >
                        {data.snapshot.detail}
                      </Text>
                    ) : null}
                    {data.snapshot.next_retry_at != null ? (
                      <Text size="sm">
                        <Trans
                          i18nKey="setup.intelligence.environment.nextRetry"
                          components={{
                            timestamp: (
                              <Time value={new Date(data.snapshot.next_retry_at).toISOString()} />
                            ),
                          }}
                        />
                      </Text>
                    ) : null}
                    {build.isError ? (
                      <ErrorMessage
                        message={
                          build.error instanceof Error
                            ? build.error.message
                            : t("setup.intelligence.environment.buildError")
                        }
                      />
                    ) : null}
                    {data.snapshot.output.length > 0 &&
                    ["building", "failed"].includes(data.snapshot.state) ? (
                      <ScrollArea.Autosize mah={160} type="auto">
                        <Code block aria-label={t("setup.intelligence.environment.buildOutput")}>
                          {data.snapshot.output.join("\n")}
                        </Code>
                      </ScrollArea.Autosize>
                    ) : null}
                  </Stack>
                </Table.Td>
              </Table.Tr>
              <Table.Tr>
                <Table.Th scope="row" style={narrow}>
                  {t("setup.intelligence.environment.resources")}
                </Table.Th>
                <Table.Td>
                  <Text size="sm">
                    {data.resources
                      ? t("setup.intelligence.environment.resourceValues", {
                          memory: data.resources.memory_mib,
                          cpus: data.resources.cpus,
                        })
                      : t("setup.intelligence.environment.resourcesUnavailable")}
                  </Text>
                </Table.Td>
              </Table.Tr>
              <Table.Tr>
                <Table.Th scope="row" style={narrow}>
                  {t("setup.intelligence.environment.network")}
                </Table.Th>
                <Table.Td>
                  <Stack gap={2}>
                    <Text size="sm">
                      {data.network
                        ? t(`setup.intelligence.network.modes.${data.network.mode}`)
                        : t("setup.intelligence.environment.networkUnavailable")}
                    </Text>
                    {data.network?.allowed_domains.length ? (
                      <Text size="xs" c="dimmed" ff="monospace">
                        {data.network.allowed_domains.join(", ")}
                      </Text>
                    ) : null}
                    {data.network?.allow_local_network ? (
                      <Text size="xs" c="dimmed">
                        {t("setup.intelligence.environment.networkLocal")}
                      </Text>
                    ) : null}
                    {data.network?.mode === "unrestricted" ? (
                      <Text size="xs" c="var(--color-danger-text)">
                        {t("setup.intelligence.environment.networkUnrestricted")}
                      </Text>
                    ) : null}
                  </Stack>
                </Table.Td>
              </Table.Tr>
              <Table.Tr>
                <Table.Th scope="row" style={narrow}>
                  {t("setup.intelligence.environment.dns")}
                </Table.Th>
                <Table.Td>
                  <Text size="sm">
                    {data.dns.declared === "host"
                      ? t("setup.intelligence.environment.dnsHost")
                      : data.dns.declared}
                    {data.dns.nameservers.length > 0 ? (
                      <Text span size="sm" c="dimmed" ff="monospace">
                        {" → "}
                        {data.dns.nameservers.join(", ")}
                      </Text>
                    ) : null}
                  </Text>
                  {data.dns.problem ? (
                    <Text size="sm" c="var(--color-danger-text)">
                      {data.dns.problem}
                    </Text>
                  ) : null}
                </Table.Td>
              </Table.Tr>
            </Table.Tbody>
          </Table>
        )}
      </Stack>
      {data && (
        <Stack gap="sm">
          <Header order={4} grow title={t("setup.intelligence.environment.toolLoginTitle")} />
          {data.tools.length === 0 ? (
            <div className="empty-row">{t("setup.intelligence.environment.noTools")}</div>
          ) : (
            <div className="list">
              {data.tools.map((tool) => (
                <div
                  className="setting-row environment-tool-row"
                  key={tool.name}
                  id={agentToolLoginId(tool.name)}
                  data-focused={focusElement === agentToolLoginId(tool.name) || undefined}
                  data-warning={(tool.members.length > 0 && Boolean(tool.problem)) || undefined}
                >
                  <Group align="start" justify="space-between" gap="xs">
                    <Text size="sm" fw={600}>
                      {tool.label}
                    </Text>
                    <Anchor
                      component={WorkspaceLink}
                      to={`/setup?section=intelligence&focus=${encodeURIComponent(cliToolSettingId(tool.name))}`}
                      size="sm"
                      aria-label={t("setup.intelligence.environment.toolSettingsLink", {
                        tool: tool.label,
                      })}
                    >
                      {t("setup.intelligence.environment.toolSettings")}
                    </Anchor>
                  </Group>
                  <ToolMembers members={tool.members} />
                  <ToolLogin tool={tool} />
                </div>
              ))}
            </div>
          )}
        </Stack>
      )}
    </>
  );
}

function ToolMembers({ members }: { members: EnvironmentToolStatus["members"] }) {
  const { t } = useTranslation();
  if (members.length === 0) {
    return (
      <Text size="xs" c="dimmed">
        {t("setup.intelligence.environment.toolNoMembers")}
      </Text>
    );
  }
  const names = members.map((member) => {
    const name = member.name ? shownName(member.name) : member.person_id;
    const identity = name === member.person_id ? name : `${name} (${member.person_id})`;
    return member.slot === "default"
      ? identity
      : t("setup.intelligence.environment.toolMemberSlot", { name: identity, slot: member.slot });
  });
  const label = t("setup.intelligence.environment.toolMembers", { members: names.join(", ") });

  return (
    <Group gap="xs">
      <Text size="xs" c="dimmed">
        {t("setup.intelligence.environment.toolMembersLabel")}
      </Text>
      <Popover position="bottom-start" width={260}>
        <Popover.Target>
          <Button variant="default" size="compact-xs" h="auto" py={2} aria-label={label}>
            <Group gap={4}>
              {[...new Map(members.map((member) => [member.person_id, member])).values()].map(
                (member) => (
                  <MemberAvatar
                    key={member.person_id}
                    name={shownName(member.name || member.person_id)}
                    kind="agent"
                    avatarUrl={memberAvatarUrl(member.person_id)}
                    decorative
                  />
                ),
              )}
            </Group>
          </Button>
        </Popover.Target>
        <Popover.Dropdown>
          <Text size="sm" style={{ overflowWrap: "anywhere" }}>
            {label}
          </Text>
        </Popover.Dropdown>
      </Popover>
    </Group>
  );
}

/** One tool's login on this device, with the command that performs it. */
function ToolLogin({ tool }: { tool: EnvironmentToolStatus }) {
  const { t } = useTranslation();
  const machine = useServerMachineLabel();
  const queryClient = useQueryClient();
  const recheck = useMutation({
    mutationFn: () => getCliAgentUsage(tool.name, true),
    onSuccess: async (usage) => {
      queryClient.setQueryData(["cli-agent-usage", tool.name], usage);
      const updated = await getAgentEnvironmentStatus();
      queryClient.setQueryData(["agent-environment-status"], updated);
      await queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
    },
  });
  if (!tool.provisioned) {
    return <StateBadge>{t("setup.intelligence.environment.toolNotProvisioned")}</StateBadge>;
  }
  const command = tool.login_command;
  const check = tool.usage_check;
  const resultKey = tool.authentication_failed
    ? "toolAuthenticationFailed"
    : check?.status === "failed"
      ? "usageFailed"
      : check?.status === "succeeded"
        ? "usageSucceeded"
        : null;
  const browserLogin = ["codex", "claude", "grok"].includes(tool.name);
  const tone =
    tool.members.length === 0
      ? "neutral"
      : recheck.isPending
        ? "warning"
        : tool.authentication_failed || check?.status === "failed"
          ? "danger"
          : resultKey
            ? tool.problem
              ? "warning"
              : "neutral"
            : cliToolStatusTone(tool);

  return (
    <Stack gap="xs">
      <Group gap="xs">
        <StateBadge tone={tone}>
          {t(
            `setup.intelligence.environment.${recheck.isPending ? "usageChecking" : (resultKey ?? cliToolStatusKey(tool))}`,
            { machine },
          )}
        </StateBadge>
        {check && (
          <Text span c="dimmed" className="state-badge-description">
            <Trans
              i18nKey="setup.intelligence.environment.lastChecked"
              components={{ timestamp: <Time value={check.checked_at} /> }}
            />
          </Text>
        )}
      </Group>
      {resultKey && (
        <Text size="xs" c="dimmed">
          {t(
            `setup.intelligence.environment.${tool.credentials_saved ? "toolCredentialsSaved" : "toolCredentialsMissing"}`,
            { machine },
          )}
        </Text>
      )}
      {tool.problem && <Text size="sm">{tool.problem}</Text>}
      {!browserLogin && (
        <>
          <Text size="xs" c="dimmed">
            {t("setup.intelligence.environment.loginHint")}
          </Text>
          <EnvironmentCommand command={command} />
        </>
      )}
      <Group gap="xs">
        {browserLogin && <BrowserToolLogin tool={tool.name} />}
        {tool.usage_supported && (
          <Button
            size="compact-xs"
            variant="default"
            loading={recheck.isPending}
            disabled={!tool.credentials_saved}
            leftSection={<RefreshCw size={12} />}
            onClick={() => recheck.mutate()}
          >
            {t("setup.intelligence.environment.recheck")}
          </Button>
        )}
        {check?.status === "failed" && (
          <Button
            component={WorkspaceLink}
            to={`/diagnostics?tab=executions${check.trace_id ? `&trace_id=${encodeURIComponent(check.trace_id)}` : ""}`}
            size="compact-xs"
            variant="default"
          >
            {t("setup.intelligence.environment.errorDetails")}
          </Button>
        )}
        {tool.usage_supported && (
          <Text size="xs" c="dimmed">
            {t("setup.intelligence.environment.loginRecheckHint")}
          </Text>
        )}
      </Group>
      {recheck.isError && (
        <ErrorMessage message={t("setup.intelligence.environment.recheckError")} />
      )}
    </Stack>
  );
}
