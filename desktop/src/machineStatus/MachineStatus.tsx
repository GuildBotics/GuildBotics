import { ActionIcon, Card, Group, Stack, Switch, Text } from "@mantine/core";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { diskTone, freeGiB } from "../repository/components/DiskWarnings";
import { Settings, TriangleAlert } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { getMemberStatus, getTeam, memberAvatarUrl, type RuntimeActiveWork } from "../api/client";
import { admin } from "../repository/api/endpoints";
import type { CiRunner, CiSettings } from "../repository/api/types";
import { ErrorMessage, Loading, Person, StateBadge, Time } from "../repository/components/common";
import { useT } from "../repository/i18n";
import { resourceShortfallText } from "../repository/i18n/resourceShortfall";
import { machineRows, useMachines, type MachineRow as Row } from "../repository/machines";
import { useRunnerLabel, useWorkspaceRepos } from "../repository/query/hooks";
import { keys } from "../repository/query/keys";
import { Link, ServiceLink, useFragmentTarget } from "../repository/router/Router";
import { href } from "../repository/router/routes";
import { targetLabel } from "../memberStatus/MemberStatus";
import { ActivityIndicator } from "../ui/ActivityIndicator";
import { Header } from "../ui/Header";

const POLL_MS = 5000;

// Memory in GiB with one decimal, short enough for the narrow columns.
function gib(mib: number, locale: string) {
  return (mib / 1024).toLocaleString(locale, {
    minimumFractionDigits: 1,
    maximumFractionDigits: 1,
  });
}
// A cell lists this many running items; the rest are counted.
const SHOWN = 2;

export function MachineStatusPage({ workspace }: { workspace?: string }) {
  const { t } = useTranslation();
  const repoT = useT();
  const title = t("app.nav.machines");
  const label = useRunnerLabel();
  const machines = useMachines(POLL_MS);
  const ci = useQuery({ queryKey: keys.ci(), queryFn: admin.ci, refetchInterval: POLL_MS });
  const status = useQuery({
    queryKey: ["member-status", workspace],
    queryFn: getMemberStatus,
    refetchInterval: POLL_MS,
  });
  const team = useQuery({ queryKey: ["team"], queryFn: getTeam });
  const repositories = useWorkspaceRepos(workspace ?? "").repos;
  const onlyRepo = repositories.length === 1 ? repositories[0].path : undefined;
  const error = machines.error ?? ci.error ?? status.error;
  const loading = machines.isPending || ci.isPending || status.isPending;

  const rows =
    machines.data && ci.data ? machineRows(machines.data, ci.data.runner.runners, label) : [];
  const works = status.data?.active_works ?? [];
  const people = new Map(team.data?.members.map((m) => [m.person_id, m.name]));

  return (
    <Stack gap="lg">
      <Header title={title} />
      <Card p="lg">
        <div className="list machine-status-list" role="table" aria-label={title}>
          <div className="list-header machine-status-cols" role="row">
            <span role="columnheader">{repoT("machineStatus.machine")}</span>
            <span role="columnheader">{repoT("machineStatus.spec")}</span>
            <span role="columnheader">{repoT("ci.settings.ciSwitch")}</span>
            <span role="columnheader">{repoT("ci.settings.memberRunsSwitch")}</span>
          </div>
          {error ? (
            <ListMessage>
              <ErrorMessage error={error} />
            </ListMessage>
          ) : loading ? (
            <ListMessage>
              <Loading />
            </ListMessage>
          ) : (
            rows.map((row) => (
              <MachineRow
                key={row.key}
                row={row}
                works={row.runner ? works.filter((w) => w.runner === row.runner?.name) : []}
                people={people}
                workspace={workspace}
                onlyRepo={onlyRepo}
              />
            ))
          )}
        </div>
      </Card>
    </Stack>
  );
}

function ListMessage({ children }: { children: ReactNode }) {
  return (
    <div className="empty-row" role="row">
      <div role="cell" aria-colspan={4}>
        {children}
      </div>
    </div>
  );
}

function MachineRow({
  row,
  works,
  people,
  workspace,
  onlyRepo,
}: {
  row: Row;
  works: RuntimeActiveWork[];
  people: Map<string, string>;
  workspace?: string;
  onlyRepo?: string;
}) {
  const repoT = useT();
  const { runner } = row;
  const id = "runner-" + (runner?.name ?? row.key);
  const target = useFragmentTarget<HTMLDivElement>(id);
  return (
    <div id={id} {...target} className="list-row machine-status-cols machine-status-row" role="row">
      <div role="cell" className="machine-status-lines">
        <Group gap={4} wrap="nowrap">
          {/* The machine's settings change the whole row, so they open from its start. */}
          <ActionIcon
            variant="subtle"
            component={Link}
            to={`${href.settings("machines", workspace)}?machine=${encodeURIComponent(row.key)}`}
            aria-label={repoT("ci.settings.runnerConfiguration", { name: row.name })}
            title={repoT("ci.settings.runnerConfiguration", { name: row.name })}
          >
            <Settings size={16} />
          </ActionIcon>
          <Text size="sm" truncate title={row.name}>
            {row.name}
          </Text>
        </Group>
        <div className="machine-status-badges">
          {row.hub && <StateBadge tone="neutral">{repoT("machineStatus.hub")}</StateBadge>}
          {row.roles.map((role) => (
            <StateBadge key={role} tone="neutral">
              {repoT(`machines.${role}`)}
            </StateBadge>
          ))}
        </div>
        <Connection row={row} />
        {runner?.version_matches === false && (
          <div>
            <StateBadge tone="warning">
              {repoT("ci.settings.versionMismatch", { version: runner.version ?? "" })}
            </StateBadge>
          </div>
        )}
      </div>
      {runner ? (
        <>
          <div role="cell" className="machine-status-lines">
            <Spec runner={runner} />
          </div>
          <div role="cell" className="machine-status-lines">
            <CiCell runner={runner} name={row.name} onlyRepo={onlyRepo} />
          </div>
          <div role="cell" className="machine-status-lines">
            <MemberRunsCell
              runner={runner}
              name={row.name}
              works={works}
              people={people}
              onlyRepo={onlyRepo}
            />
          </div>
        </>
      ) : (
        <div role="cell" className="machine-status-none">
          <Text size="xs" c="dimmed">
            {repoT(
              row.machine?.paused_at
                ? "machineStatus.paused"
                : row.hub || row.roles.includes("runner")
                  ? "machineStatus.runnerAbsent"
                  : "machineStatus.notRunner",
            )}
          </Text>
        </div>
      )}
    </div>
  );
}

function Connection({ row }: { row: Row }) {
  const repoT = useT();
  const connection = row.runner?.connection;
  if (connection === "online")
    return (
      <div>
        <StateBadge tone="success">{repoT("ci.settings.connection.online")}</StateBadge>
      </div>
    );
  const seen = row.runner?.last_seen_at ?? row.machine?.last_seen ?? null;
  // The time alone for today and the date alone before, to fit the narrow column.
  const today = seen !== null && new Date(seen).toDateString() === new Date().toDateString();
  return seen ? (
    <Text size="xs" c="dimmed" truncate>
      {repoT("machines.seen")} <Time value={seen} timeOnly={today} date={!today} />
    </Text>
  ) : connection ? (
    <Text size="xs" c="dimmed" truncate>
      {repoT(`ci.settings.connection.${connection}`)}
    </Text>
  ) : null;
}

function Spec({ runner }: { runner: CiRunner }) {
  const repoT = useT();
  const { i18n } = useTranslation();
  const locale = i18n.language;
  const machine = runner.machine;
  const ciEnabled = runner.ci_state === "enabled";
  const request = {
    limits: runner.limits,
    ci_enabled: ciEnabled,
    member_runs_enabled: runner.member_runs_enabled,
  };
  // The same query as the runner's settings, so both read one estimate.
  const capacity = useQuery({
    queryKey: [
      "runner-capacity",
      runner.name,
      request,
      machine?.logical_cpus,
      machine?.total_memory_mib,
    ],
    queryFn: () => admin.runnerCapacity(runner.name, request),
    enabled: machine !== null,
    retry: false,
  });
  if (!machine)
    return (
      <Text size="xs" c="dimmed">
        {repoT("machineStatus.noSpec")}
      </Text>
    );
  const totals = capacity.data;
  const disk = machine.disk;
  const tone = disk && diskTone(disk);
  return (
    <>
      <Text size="sm" truncate>
        {repoT("machineStatus.machineSpec", {
          cpus: machine.logical_cpus,
          memory: gib(machine.total_memory_mib, locale),
        })}
      </Text>
      <Text size="xs" c="dimmed" truncate>
        {repoT("machineStatus.free", { memory: gib(machine.available_memory_mib, locale) })}
      </Text>
      {capacity.isError ? (
        <ErrorMessage error={capacity.error} />
      ) : (
        totals && (
          <>
            <Meter
              label={repoT("machineStatus.cpu", {
                estimated: Number(totals.estimated_cpus.toFixed(1)),
                limit: machine.logical_cpus,
              })}
              value={totals.estimated_cpus}
              limit={totals.full.cpu_limit}
            />
            <Meter
              label={repoT("machineStatus.memory", {
                estimated: gib(totals.estimated_memory_mib, locale),
                limit: gib(totals.full.memory_limit_mib, locale),
              })}
              value={totals.estimated_memory_mib}
              limit={totals.full.memory_limit_mib}
            />
          </>
        )
      )}
      {disk ? (
        <Meter
          label={repoT("machineStatus.disk", {
            percent: Math.round((disk.used / disk.total) * 100),
          })}
          value={disk.used}
          limit={disk.total}
          warning={!!tone}
        >
          <Text span size="xs" c={tone ? "var(--color-" + tone + "-text)" : undefined}>
            {repoT("machineStatus.diskFree", { free: freeGiB(disk) })}
          </Text>
          {tone && (
            <StateBadge tone={tone}>
              {repoT(tone === "danger" ? "machineStatus.warning" : "machineStatus.caution")}
            </StateBadge>
          )}
        </Meter>
      ) : (
        <Text size="xs" c="dimmed">
          {repoT("machineStatus.unknown")}
        </Text>
      )}
    </>
  );
}

function Meter({
  label,
  value,
  limit,
  warning,
  children,
}: {
  label: string;
  value: number;
  limit: number;
  warning?: boolean;
  children?: ReactNode;
}) {
  const repoT = useT();
  const over = value > limit;
  const percent = limit > 0 ? Math.min(100, Math.round((value / limit) * 100)) : 100;
  return (
    <span
      className={`machine-status-meter${over || warning ? " member-status-usage-warning" : ""}`}
    >
      <span
        className="member-status-usage-bar"
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={percent}
      >
        <span className="member-status-usage-fill" style={{ width: `${percent}%` }} />
      </span>
      <Text span size="xs">
        {label}
      </Text>
      {children}
      {over && <StateBadge tone="warning">{repoT("machineStatus.over")}</StateBadge>}
    </span>
  );
}

function useRunnerSwitch(name: string, kind: "ci" | "members") {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (enabled: boolean) =>
      kind === "ci" ? admin.setRunnerCi(name, enabled) : admin.setRunnerMemberRuns(name, enabled),
    onSuccess: (settings: CiSettings) => client.setQueryData(keys.ci(), settings),
  });
}

function KindHead({
  label,
  checked,
  pending,
  onChange,
  state,
}: {
  label: string;
  checked: boolean;
  pending: boolean;
  onChange: (enabled: boolean) => void;
  state: ReactNode;
}) {
  return (
    <span className="list-line-group">
      <Switch
        size="sm"
        aria-label={label}
        checked={checked}
        disabled={pending}
        onChange={(event) => onChange(event.currentTarget.checked)}
      />
      {state}
    </span>
  );
}

function RunningDot() {
  const repoT = useT();
  return (
    <ActivityIndicator state="running" label={repoT("machineStatus.running")} compact="labeled" />
  );
}

function More({ count }: { count: number }) {
  const repoT = useT();
  return count > 0 ? (
    <Text size="xs" c="dimmed">
      {repoT("machineStatus.more", { count })}
    </Text>
  ) : null;
}

function CiCell({ runner, name, onlyRepo }: { runner: CiRunner; name: string; onlyRepo?: string }) {
  const repoT = useT();
  const { i18n } = useTranslation();
  const toggle = useRunnerSwitch(runner.name, "ci");
  const { running, resource_wait: wait } = runner;
  // The job waiting for room takes one of the lines.
  const paused = runner.disk_paused && runner.ci_state === "enabled";
  const shown = wait || (paused && running.length > SHOWN) ? SHOWN - 1 : SHOWN;
  // A stopped kind still shows its saved limit, to read before turning it back on.
  const max = runner.limits.max_jobs;
  const state =
    runner.ci_state === "enabled"
      ? repoT("machineStatus.count", { running: running.length, max })
      : runner.ci_state === "draining"
        ? repoT("machineStatus.draining", { running: running.length, max })
        : repoT("machineStatus.off", { max });
  return (
    <>
      <KindHead
        label={repoT("machineStatus.ciSwitch", { name })}
        checked={runner.ci_state === "enabled"}
        pending={toggle.isPending}
        onChange={(enabled) => toggle.mutate(enabled)}
        state={
          <Text size="sm" className="machine-status-state">
            {state}
          </Text>
        }
      />
      {toggle.error && <ErrorMessage error={toggle.error} />}
      <Text size="xs" c="dimmed" truncate>
        {repoT("machineStatus.size", {
          cpus: runner.limits.max_cpus,
          memory: gib(runner.limits.max_memory_mib, i18n.language),
        })}
      </Text>
      {running.slice(0, shown).map((job) => (
        <span key={job.id} className="list-line-group">
          <RunningDot />
          <Link className="list-line" to={href.job(job.repo, job.id)}>
            {[job.repo === onlyRepo ? "" : job.repo, job.job, job.sha.slice(0, 7)]
              .filter(Boolean)
              .join(" ")}
          </Link>
        </span>
      ))}
      <More count={running.length - shown} />
      {paused ? (
        <DiskPause />
      ) : wait ? (
        <span className="list-line-group" title={resourceShortfallText(repoT, name, wait)}>
          <StateBadge tone="warning">{repoT("machineStatus.jobWaits")}</StateBadge>
          <Link className="list-line" to={href.job(wait.repo, wait.attempt_id)}>
            {[wait.repo === onlyRepo ? "" : wait.repo, wait.job].filter(Boolean).join(" ")}
          </Link>
        </span>
      ) : (
        runner.ci_state === "enabled" && running.length === 0 && <Idle runner={runner} />
      )}
    </>
  );
}

function MemberRunsCell({
  runner,
  name,
  works,
  people,
  onlyRepo,
}: {
  runner: CiRunner;
  name: string;
  works: RuntimeActiveWork[];
  people: Map<string, string>;
  onlyRepo?: string;
}) {
  const repoT = useT();
  const { t: appT, i18n } = useTranslation();
  const toggle = useRunnerSwitch(runner.name, "members");
  const shown =
    runner.disk_paused && runner.member_runs_enabled && works.length > SHOWN ? SHOWN - 1 : SHOWN;
  const enabled = runner.member_runs_enabled;
  // Turning member runs off takes no new ones; the placed ones still finish.
  const max = runner.limits.max_member_runs;
  const running = works.length;
  const state = enabled
    ? repoT("machineStatus.count", { running, max })
    : running > 0
      ? repoT("machineStatus.draining", { running, max })
      : repoT("machineStatus.off", { max });
  return (
    <>
      <KindHead
        label={repoT("machineStatus.memberRunsSwitch", { name })}
        checked={enabled}
        pending={toggle.isPending}
        onChange={(value) => toggle.mutate(value)}
        state={
          <Text size="sm" className="machine-status-state">
            {state}
          </Text>
        }
      />
      {toggle.error && <ErrorMessage error={toggle.error} />}
      <Text size="xs" c="dimmed" truncate>
        {repoT("machineStatus.size", {
          cpus: runner.limits.member_cpus,
          memory: gib(runner.limits.member_memory_mib, i18n.language),
        })}
      </Text>
      {works.slice(0, shown).map((work) => {
        const label = targetLabel(work.target, work.command, appT, onlyRepo);
        const url = work.target && work.target.kind !== "chat" ? work.target.url : null;
        return (
          <span key={work.id} className="list-line-group">
            <RunningDot />
            <Person
              name={work.person_id}
              displayName={people.get(work.person_id)}
              kind="agent"
              size={20}
              avatarUrl={memberAvatarUrl(work.person_id)}
              iconOnly
            />
            {url ? (
              <ServiceLink className="list-line" url={url}>
                {label}
              </ServiceLink>
            ) : (
              <Text span size="sm" truncate>
                {label}
              </Text>
            )}
          </span>
        );
      })}
      <More count={works.length - shown} />
      {enabled && runner.disk_paused ? (
        <DiskPause />
      ) : (
        enabled && works.length === 0 && <Idle runner={runner} />
      )}
    </>
  );
}

function DiskPause() {
  const repoT = useT();
  return (
    <Group gap={4} wrap="nowrap" c="var(--color-danger-text)">
      <TriangleAlert size={14} aria-hidden="true" />
      <Text size="xs">{repoT("machineStatus.diskPaused")}</Text>
    </Group>
  );
}

function Idle({ runner }: { runner: CiRunner }) {
  const repoT = useT();
  return (
    <Text size="xs" c="dimmed">
      {runner.connection === "online"
        ? repoT("machineStatus.idle")
        : repoT("machineStatus.waiting")}
    </Text>
  );
}
