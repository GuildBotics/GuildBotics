import { Disclosure } from "../ui/Disclosure";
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
import { Fragment, useEffect } from "react";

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
import { useConfirmation } from "../repository/components/Confirmation";
import { ActivityIndicator } from "../ui/ActivityIndicator";
import { Header } from "../ui/Header";
import { BrowserToolLogin } from "./BrowserToolLogin";
import { CliTerms } from "./CliTerms";
import {
  cliToolOffers,
  cliToolSelected,
  cliToolStatusKey,
  cliToolStatusTone,
  environmentBuildable,
  HUB_MACHINE,
  startEnvironmentBuild,
} from "../cliAgent";

import {
  deleteCliAgentLogin,
  getAgentEnvironmentStatus,
  getCliAgentUsage,
  memberAvatarUrl,
  type EnvironmentToolStatus,
  type MachineLoginState,
  type SnapshotState,
} from "../api/client";
import { useRunnerLabel } from "../repository/query/hooks";
import { useServerMachineLabel } from "../serverMachine";

/** Anchor for a system alert to scroll to. */
export const AGENT_ENVIRONMENT_CARD_ID = "agent-environment";
/** Read local state so external login and completed turns update the card. */
const STATUS_REFRESH_MS = 10000;
const BUILDING_REFRESH_MS = 2000;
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
    mutationFn: () => startEnvironmentBuild(queryClient),
    onSuccess: () => {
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
  // What a login waits for while its tool is not in the environment. Where no
  // build can start, the login itself tells the reason.
  const buildHint =
    data?.snapshot.state === "building"
      ? "loginAfterBuild"
      : data && environmentBuildable(data)
        ? "loginNeedsBuild"
        : undefined;
  const snapshot = data?.snapshot;
  const failureDetail = snapshot?.state === "failed" ? snapshot.detail : "";
  const buildOutput =
    snapshot && (snapshot.state === "building" || snapshot.state === "failed")
      ? snapshot.output
      : [];
  const buildDiagnostics = failureDetail ? [failureDetail, ...buildOutput] : buildOutput;
  const selected = (data?.tools ?? [])
    .filter(({ selection }) => selection.downloads && selection.machines.includes(HUB_MACHINE))
    .map((tool) => tool.label);
  const narrow = { whiteSpace: "nowrap" as const, width: 1, verticalAlign: "top" as const };
  return (
    <>
      <Stack gap="sm" id={AGENT_ENVIRONMENT_CARD_ID} data-testid="agent-environment">
        <Header
          order={5}
          grow
          title={t("setup.agentEnvironment.readiness.title")}
          description={t("setup.agentEnvironment.readiness.description")}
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
                  <Stack gap="xs" align="flex-start">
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
                        <Text size="sm">{t("setup.intelligence.environment.runtimeHelp")}</Text>
                      </>
                    )}
                    {data.runtime.home && (
                      <Disclosure
                        className="disclosure-muted"
                        heading={t("setup.intelligence.environment.runtimeHome")}
                      >
                        <Code>{data.runtime.home}</Code>
                      </Disclosure>
                    )}
                  </Stack>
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
                      {environmentBuildable(data) ? (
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
                    <Text size="xs" c="dimmed">
                      {selected.length > 0
                        ? t("setup.intelligence.environment.buildDownloads", {
                            tools: selected.join(", "),
                          })
                        : t("setup.intelligence.environment.buildDownloadsNone")}
                    </Text>
                    {data.snapshot.partial ? <Text size="sm">{data.snapshot.partial}</Text> : null}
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
                    {build.isError && (
                      <ErrorMessage message={t("setup.intelligence.environment.buildError")} />
                    )}
                    {data.snapshot.name && (
                      <Disclosure
                        className="disclosure-muted"
                        heading={t("setup.intelligence.environment.snapshotName")}
                      >
                        <Code>{data.snapshot.name}</Code>
                      </Disclosure>
                    )}
                    {buildDiagnostics.length > 0 && (
                      <Disclosure
                        key={data.snapshot.state}
                        className="disclosure-muted"
                        heading={t(
                          failureDetail
                            ? "setup.intelligence.environment.buildFailureDetails"
                            : "setup.intelligence.environment.buildOutput",
                        )}
                      >
                        <ScrollArea.Autosize mah={160} type="auto">
                          <Code block>{buildDiagnostics.join("\n")}</Code>
                        </ScrollArea.Autosize>
                      </Disclosure>
                    )}
                  </Stack>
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
                      {t("setup.intelligence.environment.dnsError")}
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
          <Header order={5} grow title={t("setup.intelligence.environment.toolLoginTitle")} />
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
                >
                  <Group align="start" justify="space-between" gap="xs">
                    <Text size="sm">{tool.label}</Text>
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
                  <CliTerms tool={tool} />
                  <ToolLogin
                    tool={tool}
                    waitHint={
                      data.snapshot.waiting_tools?.includes(tool.name) ? buildHint : undefined
                    }
                  />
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
    return member.slot === "default"
      ? name
      : t("setup.intelligence.environment.toolMemberSlot", { name, slot: member.slot });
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

const MACHINE_LOGIN_TONES: Record<MachineLoginState, Tone> = {
  "": "neutral",
  ready: "neutral",
  preparing: "neutral",
  not_set_up: "warning",
  signed_out: "warning",
  other_contract: "danger",
  check_failed: "danger",
  refused: "danger",
};

/** How a tool that signs in by itself stands on each machine, and how to sign in there. */
function MachineLogins({ tool }: { tool: EnvironmentToolStatus }) {
  const { t } = useTranslation();
  const hub = useServerMachineLabel();
  const label = useRunnerLabel();
  return (
    <Stack gap="xs">
      <Table
        w="fit-content"
        horizontalSpacing={0}
        verticalSpacing={4}
        withRowBorders={false}
        aria-label={t("setup.intelligence.environment.machineLogins", { tool: tool.label })}
      >
        <Table.Tbody>
          {tool.machines?.map(({ machine, state }) => (
            <Table.Tr key={machine}>
              <Table.Th scope="row" fw="normal">
                {machine === HUB_MACHINE ? hub : label(machine)}
              </Table.Th>
              <Table.Td pl="md">
                <StateBadge
                  tone={tool.members.length === 0 ? "neutral" : MACHINE_LOGIN_TONES[state]}
                >
                  {t(`setup.intelligence.environment.machineLogin.${state || "unknown"}`)}
                </StateBadge>
              </Table.Td>
            </Table.Tr>
          ))}
        </Table.Tbody>
      </Table>
      <Text size="xs" c="dimmed">
        {t("setup.intelligence.environment.machineLoginHint", { tool: tool.label })}
      </Text>
      <EnvironmentCommand command={tool.login_command} />
      <MachineLogout tool={tool} />
    </Stack>
  );
}

/** How to end a login that a machine keeps itself, which outlasts the choice of the tool. */
function MachineLogout({ tool }: { tool: EnvironmentToolStatus }) {
  const { t } = useTranslation();
  return (
    <Disclosure
      className="disclosure-muted"
      heading={t("setup.intelligence.environment.machineLogoutTitle")}
    >
      <Stack gap="xs" pt="xs">
        {(["logout", "delete"] as const).map((action) => (
          <Fragment key={action}>
            <Text size="xs" c="dimmed">
              {t(`setup.intelligence.environment.${action}Hint`)}
            </Text>
            <EnvironmentCommand command={`${tool.login_command} --action ${action}`} />
          </Fragment>
        ))}
      </Stack>
    </Disclosure>
  );
}

/** Deletes what the Hub keeps of the tool's login, readable or not, once confirmed. */
function DeleteToolLogin({ tool }: { tool: EnvironmentToolStatus }) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const { ask, dialog } = useConfirmation();
  const remove = useMutation({
    mutationFn: () => deleteCliAgentLogin(tool.name),
    onSuccess: async () => {
      void queryClient.invalidateQueries({ queryKey: ["cli-agent-usage", tool.name] });
      void queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
      await queryClient.invalidateQueries({ queryKey: ["agent-environment-status"] });
    },
  });
  const unreadable = ["locked", "unavailable", "corrupt"].includes(tool.credentials ?? "");
  if (!tool.credentials_saved && !unreadable) return null;
  const label = t("setup.intelligence.environment.deleteLogin", { tool: tool.label });
  return (
    <Stack gap="xs" align="flex-start">
      <Button
        size="compact-xs"
        variant="default"
        color="danger"
        loading={remove.isPending}
        onClick={() =>
          ask({
            label,
            message: t("setup.intelligence.environment.deleteLoginConfirm", { tool: tool.label }),
            danger: true,
            onConfirm: () => remove.mutate(),
          })
        }
      >
        {label}
      </Button>
      {remove.isError && <ErrorMessage error={remove.error} />}
      {dialog}
    </Stack>
  );
}

/** One tool's login on this device, with the command that performs it. */
function ToolLogin({
  tool,
  waitHint,
}: {
  tool: EnvironmentToolStatus;
  waitHint?: "loginAfterBuild" | "loginNeedsBuild";
}) {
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
  // Not told by the state: that of the machines' own logins can be unreadable, too.
  const own = tool.name === "claude";
  const credentialKey = cliToolStatusKey(tool);
  const saved = (
    <Text size="xs" c="dimmed">
      {t(
        `setup.intelligence.environment.${tool.credentials_saved ? "toolCredentialsSaved" : credentialKey}`,
        { machine },
      )}
    </Text>
  );
  if (!cliToolSelected(tool)) {
    const { terms, selection } = tool;
    const undecided = selection.machines.length === 0;
    // "Not selected" says why it does not run while the person has yet to decide.
    const problem =
      undecided &&
      terms &&
      cliToolOffers(terms, "install") &&
      (own ? tool.credentials === "own" : cliToolOffers(terms, "login")) ? null : (
        <Text size="xs">{tool.problem}</Text>
      );
    // A login outlasts the choice, so what is kept is shown, and can be deleted, without one.
    return own ? (
      <Stack gap="xs">
        {problem}
        <MachineLogout tool={tool} />
      </Stack>
    ) : (
      <Stack gap="xs">
        {problem}
        {saved}
        <DeleteToolLogin tool={tool} />
      </Stack>
    );
  }
  if (own) return <MachineLogins tool={tool} />;
  const check = tool.usage_check;
  const resultKey = tool.authentication_failed
    ? "toolAuthenticationFailed"
    : check?.status === "failed"
      ? "usageFailed"
      : check?.status === "succeeded"
        ? "usageSucceeded"
        : null;
  const tone =
    tool.members.length === 0
      ? "neutral"
      : recheck.isPending
        ? "warning"
        : tool.authentication_failed || check?.status === "failed"
          ? "danger"
          : cliToolStatusTone(tool);

  return (
    <Stack gap="xs">
      <Group gap="xs">
        <StateBadge tone={tone}>
          {t(
            `setup.intelligence.environment.${recheck.isPending ? "usageChecking" : (resultKey ?? credentialKey)}`,
            { machine },
          )}
        </StateBadge>
        {check && (
          <Text span size="xs" c="dimmed">
            <Trans
              i18nKey="setup.intelligence.environment.lastChecked"
              components={{ timestamp: <Time value={check.checked_at} /> }}
            />
          </Text>
        )}
      </Group>
      {resultKey && saved}
      <Group gap="xs">
        <BrowserToolLogin tool={tool.name} disabled={Boolean(waitHint)} />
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
        {(waitHint || tool.usage_supported) && (
          <Text size="xs" c="dimmed">
            {t(`setup.intelligence.environment.${waitHint ?? "loginRecheckHint"}`)}
          </Text>
        )}
      </Group>
      {recheck.isError && (
        <ErrorMessage message={t("setup.intelligence.environment.recheckError")} />
      )}
      <DeleteToolLogin tool={tool} />
    </Stack>
  );
}
