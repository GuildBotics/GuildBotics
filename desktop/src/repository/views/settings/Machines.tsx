import { useHubStatus, type HubClient } from "../../../HubStatus";
import { useTranslation } from "react-i18next";
import { agentToolLoginId } from "../../../setup/AgentEnvironmentCard";
import { cliToolSelected, useAgentEnvironmentStatus } from "../../../cliAgent";
import { type EnvironmentToolStatus, request } from "../../../api/client";
import { ActivityIndicator } from "../../../ui/ActivityIndicator";
import { SettingsList, SettingsRow } from "./SettingsList";
import {
  Anchor,
  Box,
  Button,
  Card,
  Checkbox,
  Code,
  Group,
  Stack,
  Switch,
  Text,
} from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { Header } from "../../../ui/Header";
import type { CiRunner } from "../../api/types";
import {
  CopyButton,
  DiagnosticOutput,
  ErrorMessage,
  Loading,
  StateBadge,
  Time,
  type Tone,
} from "../../components/common";
import { useT } from "../../i18n";
import {
  machineRows,
  ROLES,
  useMachineChange,
  useMachines,
  type MachineRow,
  type MachinesView,
  type Pending,
  type Role,
  type Schedule,
} from "../../machines";
import { useCiSettings, useRunnerLabel } from "../../query/hooks";
import { MachineEditor } from "./MachineEditor";

const CONNECTION_TONE: Record<CiRunner["connection"], Tone> = {
  online: "neutral",
  offline: "warning",
  never_seen: "neutral",
};

/** The Hub and the machines connected to it, each with all its settings under its row. */
export function Machines() {
  const t = useT();
  const view = useMachines(3000);
  const [adding, setAdding] = useState(false);
  return (
    <Card p="lg" style={{ overflow: "visible" }}>
      <Stack gap="md">
        <Header
          order={3}
          grow
          title={t("machines.title")}
          description={t("machines.help")}
          action={
            view.isSuccess && (
              <Button
                size="xs"
                variant="default"
                leftSection={<Plus size={14} />}
                aria-expanded={adding}
                onClick={() => setAdding(!adding)}
              >
                {t("machines.add")}
              </Button>
            )
          }
        />
        {view.isPending ? (
          <Loading />
        ) : view.isError ? (
          <ErrorMessage error={view.error} retry={view.refetch} />
        ) : (
          <>
            {adding && <JoinGuide view={view.data} />}
            {view.data.pending.length > 0 && (
              <Card p="md" withBorder component="section" aria-label={t("machines.pending")}>
                <Header order={4} title={t("machines.pending")} />
                <Stack gap="lg">
                  {view.data.pending.map((item) => (
                    <Approval key={item.code} item={item} />
                  ))}
                </Stack>
              </Card>
            )}
            <MachineList view={view.data} />
          </>
        )}
      </Stack>
    </Card>
  );
}

/** How a new machine joins; its request then shows under this, to compare the codes. */
function JoinGuide({ view: { host, port, fingerprint } }: { view: MachinesView }) {
  const t = useT();
  const hub = useHubStatus();
  const unix = `sh scripts/hub-forward.sh join --hub ${host} --port ${port}`;
  const commands = {
    windows: `powershell -File scripts/hub-forward.ps1 -Action join -Hub ${host} -Port ${port}`,
    linux: unix,
    macos: unix,
  };
  return (
    <Card p="md" withBorder component="section" aria-label={t("machines.add")}>
      <Stack gap="sm">
        <Text size="sm">{t("machines.clients")}</Text>
        <Text size="sm">{t("machines.check")}</Text>
        {hub.isPending ? (
          <Loading />
        ) : hub.isError ? (
          <ErrorMessage error={hub.error} retry={hub.refetch} />
        ) : (
          hub.data.clients?.map((client) => (
            <JoinClient
              key={client.system}
              client={client}
              command={commands[client.system]}
              disabled={Boolean(hub.data.operation)}
            />
          ))
        )}
        <div>
          <Text size="xs" c="dimmed">
            {t("machines.fingerprint")}
          </Text>
          <Code style={{ overflowWrap: "anywhere" }}>{fingerprint || "—"}</Code>
        </div>
      </Stack>
    </Card>
  );
}

const SYSTEMS = { windows: "Windows", linux: "Linux", macos: "macOS" };

/** Whether the Hub builds a system's client, and the command that joins with it once built. */
function JoinClient({
  client: { system, state, reason },
  command,
  disabled,
}: {
  client: HubClient;
  command: string;
  disabled: boolean;
}) {
  const t = useT();
  const queries = useQueryClient();
  const change = useMutation({
    mutationFn: (wanted: boolean) =>
      request("/hub-status/clients", { method: "POST", body: { system, wanted } }),
    onSettled: () => queries.invalidateQueries({ queryKey: ["hub-status"] }),
  });
  const busy = disabled || change.isPending || state === "building";
  return (
    <Stack gap="xxs" align="flex-start">
      <Group gap="sm">
        <Switch
          label={SYSTEMS[system]}
          checked={state !== "none"}
          disabled={busy}
          onChange={(e) => change.mutate(e.currentTarget.checked)}
        />
        {state === "building" && (
          <ActivityIndicator state="starting" label={t("machines.clientBuilding")} />
        )}
      </Group>
      {state === "ready" && (
        <Group gap="xs" wrap="nowrap">
          <Code style={{ overflowWrap: "anywhere" }}>{command}</Code>
          <CopyButton value={command} />
        </Group>
      )}
      {state === "failed" && (
        <>
          <ErrorMessage message={t("machines.clientFailed")} />
          <DiagnosticOutput detail={reason ?? null} />
          <Button
            size="compact-xs"
            variant="default"
            disabled={busy}
            onClick={() => change.mutate(true)}
          >
            {t("machines.clientRetry")}
          </Button>
        </>
      )}
      {change.isError && <ErrorMessage error={change.error} />}
    </Stack>
  );
}

function Approval({ item }: { item: Pending }) {
  const t = useT();
  const decide = useMachineChange();
  const [selected, setSelected] = useState<Role[]>(item.roles ?? []);
  return (
    <Stack gap="sm">
      <Group>
        <Text fw={600}>{item.name}</Text>
        <Code>{item.code}</Code>
      </Group>
      {ROLES.map((role) => (
        <Checkbox
          key={role}
          label={t(`machines.${role}`)}
          description={t(`machines.${role}Help`)}
          checked={selected.includes(role)}
          disabled={decide.isPending}
          onChange={(e) =>
            setSelected(
              e.currentTarget.checked ? [...selected, role] : selected.filter((v) => v !== role),
            )
          }
        />
      ))}
      {(selected.includes("owner") || selected.includes("member")) && (
        <Text size="sm" c="dimmed">
          {t("machines.ownOnly")}
        </Text>
      )}
      {selected.includes("owner") && selected.includes("member") && (
        <Text size="sm" c="var(--color-danger-text)" role="alert">
          {t("machines.warning")}
        </Text>
      )}
      <Group>
        <Button
          disabled={decide.isPending || !selected.length}
          onClick={() => decide.mutate({ action: "approve", id: item.code, roles: selected })}
        >
          {t("machines.approve")}
        </Button>
        <Button
          variant="default"
          disabled={decide.isPending}
          onClick={() => decide.mutate({ action: "reject", id: item.code })}
        >
          {t("machines.reject")}
        </Button>
      </Group>
      {decide.isError && <ErrorMessage error={decide.error} />}
    </Stack>
  );
}

function MachineList({ view }: { view: MachinesView }) {
  const t = useT();
  const ci = useCiSettings();
  const label = useRunnerLabel();
  const environment = useAgentEnvironmentStatus(
    ci.data?.runner.runners.some((runner) => runner.member_runs_enabled) ?? false,
  );
  // The machine status page opens a machine's settings with ?machine=.
  const [searchParams] = useSearchParams();
  const [editing, setEditing] = useState<string | null>(searchParams.get("machine"));
  const [saving, setSaving] = useState(false);
  if (ci.isPending) return <Loading />;
  if (ci.isError) return <ErrorMessage error={ci.error} retry={ci.refetch} />;
  return (
    <SettingsList gap="sm" aria-label={t("machines.title")} className="machine-setting-list">
      {environment.isError && (
        <ErrorMessage error={environment.error} retry={environment.refetch} />
      )}
      {machineRows(view, ci.data.runner.runners, label).map((row) => (
        <MachineItem
          key={row.key}
          row={row}
          tools={environment.data?.tools}
          schedule={view.schedule}
          open={editing === row.key}
          disabled={saving}
          onToggle={() => setEditing(editing === row.key ? null : row.key)}
          onSaving={setSaving}
        />
      ))}
    </SettingsList>
  );
}

function MachineItem({
  row,
  tools,
  schedule,
  open,
  disabled,
  onToggle,
  onSaving,
}: {
  row: MachineRow;
  tools: EnvironmentToolStatus[] | undefined;
  schedule: Schedule;
  open: boolean;
  disabled: boolean;
  onToggle: () => void;
  onSaving: (saving: boolean) => void;
}) {
  const t = useT();
  const { runner } = row;
  return (
    <div role="listitem">
      <SettingsRow
        className="machine-setting-row"
        name={row.name}
        open={open}
        disabled={disabled}
        onToggle={onToggle}
      >
        <Text size="sm" truncate className="machine-setting-name" title={row.name}>
          {row.name}
        </Text>
        <Box className="machine-setting-state">
          <Status row={row} />
        </Box>
        <Text size="xs" c="dimmed" truncate className="machine-setting-roles">
          {row.hub
            ? t("machineStatus.hub")
            : row.roles.map((role) => t(`machines.${role}`)).join(" / ")}
        </Text>
        <Box className="machine-setting-work">{runner && <Work runner={runner} />}</Box>
        {runner?.member_runs_enabled && tools && (
          <MachineTools runner={runner.name} tools={tools} />
        )}
      </SettingsRow>
      {open && <MachineEditor row={row} schedule={schedule} onSaving={onSaving} />}
    </div>
  );
}

/** The connection, and what needs the owner's hand. */
function Status({ row: { hub, roles, machine, runner } }: { row: MachineRow }) {
  const t = useT();
  const backup = machine?.backup_state?.Reason;
  const online = runner?.connection === "online";
  const unlinked = runner && !machine && !hub;
  return (
    <>
      {unlinked && <StateBadge tone="warning">{t("machines.needsRejoin")}</StateBadge>}
      {machine?.paused_at && <StateBadge tone="warning">{t("machines.needsResume")}</StateBadge>}
      {backup && (
        <StateBadge tone="danger">
          {t(backup === "late" ? "machines.backupLate" : "machines.backupFailed")}
        </StateBadge>
      )}
      {online && runner.version_matches === false && (
        <StateBadge tone="warning">{t("machines.versionDiffers")}</StateBadge>
      )}
      {online && runner.executor_state !== null && runner.executor_state !== "ready" && (
        <StateBadge tone="warning">{t("ci.settings.state.executor_unavailable")}</StateBadge>
      )}
      {runner
        ? !(unlinked && runner.connection === "never_seen") && (
            <StateBadge tone={CONNECTION_TONE[runner.connection]}>
              {t(`ci.settings.connection.${runner.connection}`)}
            </StateBadge>
          )
        : !machine?.paused_at && (
            <Text size="xs" c="dimmed" truncate>
              {hub || roles.includes("runner") ? (
                t("machineStatus.runnerAbsent")
              ) : (
                <>
                  {t("machines.seen")} <Time value={machine?.last_seen} />
                </>
              )}
            </Text>
          )}
    </>
  );
}

/** Whether the machine takes CI jobs and member runs; a stopped kind stands out by its badge. */
function Work({ runner }: { runner: CiRunner }) {
  const t = useT();
  return (
    <>
      {runner.ci_state === "enabled" ? (
        <Text size="xs" c="dimmed">
          {t("machines.ciOn")}
        </Text>
      ) : (
        <StateBadge tone={runner.ci_state === "draining" ? "warning" : "neutral"}>
          {t(`ci.settings.ciState.${runner.ci_state}`)}
        </StateBadge>
      )}
      {runner.member_runs_enabled ? (
        <Text size="xs" c="dimmed">
          {t("machines.runsOn")}
        </Text>
      ) : (
        <StateBadge>{t("machines.runsOff")}</StateBadge>
      )}
    </>
  );
}

function MachineTools({ runner, tools }: { runner: string; tools: EnvironmentToolStatus[] }) {
  const { t } = useTranslation();
  const selected = tools.filter((tool) => tool.selection.machines.includes(runner));
  const names = selected.filter(cliToolSelected).map((tool) => tool.label);
  return (
    <Stack gap="xxs" align="flex-start" style={{ gridColumn: "2 / -1" }}>
      {names.length > 0 && (
        <Text size="xs">
          {t("setup.intelligence.environment.chosenTools", {
            tools: names.join(t("setup.intelligence.environment.separator")),
          })}
        </Text>
      )}
      {selected
        .filter((tool) => !cliToolSelected(tool))
        .map((tool) => (
          <Anchor
            key={tool.name}
            component={Link}
            size="sm"
            to={`/setup?section=environment&focus=${encodeURIComponent(agentToolLoginId(tool.name))}`}
          >
            {t("setup.intelligence.environment.resaveTool", { tool: tool.label })}
          </Anchor>
        ))}
      {selected.length === 0 && (
        <Anchor component={Link} size="sm" to="/setup?section=environment">
          {t("setup.intelligence.environment.chooseTools")}
        </Anchor>
      )}
    </Stack>
  );
}
