import {
  Button,
  Card,
  Group,
  NumberInput,
  SimpleGrid,
  SegmentedControl,
  Stack,
  Switch,
  Text,
  TextInput,
} from "@mantine/core";
import { useDebouncedValue } from "@mantine/hooks";
import { keepPreviousData, useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { FolderGit2 } from "lucide-react";
import { useId, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";
import { workspacePath } from "../../../api/client";
import * as api from "../../api/endpoints";
import type { CiLimits, CiRunner, CiSettings as Settings } from "../../api/types";
import {
  ErrorMessage,
  Loading,
  Notice,
  StateBadge,
  Time,
  type Tone,
} from "../../components/common";
import { ActivityIndicator } from "../../../ui/ActivityIndicator";

import { Header } from "../../../ui/Header";
import { useT, type MessageKey } from "../../i18n";
import { resourceShortfallText } from "../../i18n/resourceShortfall";
import { useCiSettings, useMembers, useRunnerLabel } from "../../query/hooks";
import { keys } from "../../query/keys";
import { Link } from "../../router/Router";
import { href } from "../../router/routes";
import { IMAGE_SECTION_ID } from "../../../setup/EnvironmentImages";

const CONNECTION_TONE: Record<CiRunner["connection"], Tone> = {
  online: "neutral",
  offline: "warning",
  never_seen: "neutral",
};
const RUNNER_TONE: Record<Exclude<Settings["runner"]["state"], "stopping">, Tone> = {
  ready: "neutral",
  no_runner: "warning",
  disabled: "neutral",
  executor_unavailable: "danger",
};

/** The owner's CI runner settings and network access for this workspace's jobs. */
export function CiSettings({ workspace }: { workspace: string | null }) {
  const t = useT();
  const ci = useCiSettings();
  const repositories = (ci.data?.repositories ?? []).filter(
    ({ path }) => workspace === null || path.startsWith(`${workspace}/`),
  );
  const environment = `${workspace ? workspacePath(workspace) : ""}/setup?section=environment#${IMAGE_SECTION_ID}`;
  return (
    <Card p="lg" style={{ overflow: "visible" }}>
      <Header order={3} title={t("ci.settings.title")} description={t("ci.settings.help")} />
      {ci.isPending ? (
        <Loading />
      ) : ci.isError ? (
        <ErrorMessage error={ci.error} />
      ) : (
        <Stack gap="md">
          <RunnerList runner={ci.data.runner} />
          <Section title={t("ci.settings.shared")}>
            <Stack gap="lg">
              <section aria-label={t("ci.settings.executor")}>
                <Header order={4} title={t("ci.settings.executor")} />
                <dl>
                  <dt>{t("ci.settings.msb")}</dt>
                  <dd>
                    {ci.data.executor.msb ? (
                      <code>{ci.data.executor.msb}</code>
                    ) : (
                      <Text span size="sm" c="var(--color-danger-text)">
                        {t("ci.settings.msbUnavailable")}
                      </Text>
                    )}
                  </dd>
                </dl>
                <DiagnosticOutput detail={ci.data.executor.problem} />
                <Button variant="default" size="compact-xs" component={Link} to={environment}>
                  {t("ci.settings.manageImages")}
                </Button>
              </section>
              <ResourceQueue runners={ci.data.runner.runners} />
              <section aria-label={t("ci.settings.network")}>
                <Header
                  order={4}
                  title={t("ci.settings.network")}
                  description={t("ci.settings.networkHelp")}
                />
                {repositories.length === 0 ? (
                  <Text size="sm" c="dimmed">
                    {t("settings.noRepos")}
                  </Text>
                ) : (
                  <Stack gap={6} role="list" aria-label={t("ci.settings.network")}>
                    {repositories.map((r) => (
                      <div key={r.path} role="listitem" className="setting-row">
                        <FolderGit2 size={18} color="var(--color-text-subtle)" />
                        <Text
                          size="sm"
                          className="setting-row-name"
                          style={{ overflowWrap: "anywhere" }}
                        >
                          {r.path}
                        </Text>
                        <StateBadge tone={r.ci_network ? "warning" : "neutral"}>
                          {t(
                            r.ci_network
                              ? "ci.settings.networkAllowed"
                              : "ci.settings.networkDenied",
                          )}
                        </StateBadge>
                        <Button
                          variant="default"
                          size="compact-xs"
                          component={Link}
                          to={href.repoSettings(r.path)}
                          aria-label={t("ci.settings.editNetworkFor", { repo: r.path })}
                        >
                          {t("ci.settings.editNetwork")}
                        </Button>
                      </div>
                    ))}
                  </Stack>
                )}
              </section>
            </Stack>
          </Section>
        </Stack>
      )}
    </Card>
  );
}

function ResourceQueue({ runners }: { runners: CiRunner[] }) {
  const t = useT();
  const label = useRunnerLabel();
  const waiting = runners.flatMap((r) =>
    r.resource_wait ? [{ name: r.name, ...r.resource_wait }] : [],
  );
  if (!waiting.length) return null;
  return (
    <section aria-label={t("ci.settings.resourceQueue")}>
      <Header order={4} title={t("ci.settings.resourceQueue")} />
      <Stack gap="xs">
        {waiting.map(({ name, repo, job, attempt_id, ...shortfall }) => {
          const message = resourceShortfallText(t, label(name), shortfall);
          return (
            <Text size="sm" key={name}>
              <Link to={href.job(repo, attempt_id)}>
                {repo} · {job}
              </Link>
              {message && ` — ${message}`}
            </Text>
          );
        })}
      </Stack>
    </section>
  );
}

function Section({
  title,
  action,
  children,
}: {
  title: string;
  action?: ReactNode;
  children: ReactNode;
}) {
  return (
    <Card p="md" withBorder component="section" aria-label={title} style={{ overflow: "visible" }}>
      <Header order={4} title={title} action={action} />
      {children}
    </Card>
  );
}

function RunnerList({ runner }: { runner: Settings["runner"] }) {
  const t = useT();
  const label = useRunnerLabel();
  // The machine status page opens a runner's settings with ?runner=.
  const [searchParams] = useSearchParams();
  const [editing, setEditing] = useState<string | null>(searchParams.get("runner"));

  const [saving, setSaving] = useState(false);
  if (editing !== null && !runner.runners.some((row) => row.name === editing)) {
    setEditing(null);
  }
  const count = runner.runners.filter((row) => row.connection === "online").length;
  const description = {
    ready: t("ci.settings.connected", { count }),
    no_runner: t("ci.settings.noRunnerDetail", { seconds: runner.absent_secs }),
    disabled: t("ci.settings.connectedRunnersDisabled"),
    stopping: (
      <>
        {t("ci.settings.stoppingDetail")}{" "}
        {runner.stopping_until && (
          <>
            {t("ci.settings.stoppingDeadline")} <Time value={runner.stopping_until} />
          </>
        )}
      </>
    ),
    executor_unavailable: runner.version_mismatch
      ? t("ci.runnerVersionMismatch", {
          ...runner.version_mismatch,
          name: label(runner.version_mismatch.name),
        })
      : t("ci.settings.executorUnavailable"),
  }[runner.state];

  return (
    <Section
      title={t("ci.settings.runner")}
      action={<Link to={href.settings("machines")}>{t("machines.title")}</Link>}
    >
      <Stack gap="md">
        <Group gap="xs">
          {runner.state === "stopping" ? (
            <ActivityIndicator state={runner.state} label={t("ci.settings.state.stopping")} />
          ) : (
            <StateBadge tone={RUNNER_TONE[runner.state]}>
              {t(`ci.settings.state.${runner.state}`)}
            </StateBadge>
          )}
          <Text span size="sm">
            {description}
          </Text>
        </Group>
        <Text size="sm" c="dimmed">
          {t("machines.rejoin")}
        </Text>
        {runner.runners.length === 0 ? (
          <div className="empty-row">{t("ci.settings.noRunners")}</div>
        ) : (
          <Stack gap={6} role="list" aria-label={t("ci.settings.runners")}>
            {runner.runners.map((row) => (
              <div key={row.name} role="listitem">
                <div className="setting-row ci-runner-row">
                  <Text size="sm" truncate className="setting-row-name">
                    {label(row.name)}
                  </Text>
                  <Text size="xs" className="setting-row-summary" c="dimmed">
                    {row.connection === "online" && row.max_jobs !== null
                      ? t("ci.settings.capacity", {
                          running: row.running.length,
                          max: row.max_jobs,
                        })
                      : t("ci.settings.active", { running: row.running.length })}
                  </Text>
                  <Group gap={4} wrap="nowrap" className="ci-runner-row-state">
                    <StateBadge tone={CONNECTION_TONE[row.connection]}>
                      {t(`ci.settings.connection.${row.connection}`)}
                    </StateBadge>
                    <RunnerCiState runner={row} />
                  </Group>
                  <Button
                    className="ci-runner-row-edit"
                    size="xs"
                    variant="default"
                    aria-label={t("ci.settings.editRunner", { name: label(row.name, true) })}
                    aria-expanded={editing === row.name}
                    disabled={saving}
                    onClick={() => setEditing(editing === row.name ? null : row.name)}
                  >
                    {t("common.edit")}
                  </Button>
                </div>
                {editing === row.name && <RunnerEditor runner={row} onSaving={setSaving} />}
              </div>
            ))}
          </Stack>
        )}
      </Stack>
    </Section>
  );
}

function DiagnosticOutput({ detail }: { detail: string | null }) {
  const t = useT();
  if (!detail) return null;
  return (
    <Text component="details" size="xs" c="dimmed" style={{ overflowWrap: "anywhere" }}>
      <summary>{t("ci.settings.diagnosticOutput")}</summary>
      <code>{detail}</code>
    </Text>
  );
}

function RunnerCiState({ runner }: { runner: CiRunner }) {
  const t = useT();
  if (runner.ci_state === "enabled") return null;
  return (
    <StateBadge tone={runner.ci_state === "draining" ? "warning" : "neutral"}>
      {t(`ci.settings.ciState.${runner.ci_state}`)}
    </StateBadge>
  );
}

function RunnerReport({ runner: r }: { runner: CiRunner }) {
  const t = useT();
  if (!r.last_seen_at) return null;
  const online = r.connection === "online";
  const reportTone = (ok: boolean): Tone => (online && !ok ? "warning" : "neutral");
  return (
    <Stack gap={4}>
      <Text size="xs" c="dimmed">
        {t(online ? "ci.settings.lastSeen" : "ci.settings.lastReport")}{" "}
        <Time value={r.last_seen_at} />
      </Text>
      <Group gap="xs">
        {r.executor_state && (
          <StateBadge tone={reportTone(r.executor_state === "ready")}>
            {r.executor} ·{" "}
            {t(
              r.executor_state === "ready"
                ? "ci.settings.state.ready"
                : "ci.settings.state.executor_unavailable",
            )}
          </StateBadge>
        )}
        {r.version && (
          <StateBadge tone={reportTone(r.version_matches === true)}>
            {t(r.version_matches ? "ci.settings.versionMatches" : "ci.settings.versionMismatch", {
              version: r.version,
            })}
          </StateBadge>
        )}
      </Group>
      {!online && r.max_jobs !== null && (
        <Text size="xs" c="dimmed">
          {t("ci.settings.reportedCapacity", { max: r.max_jobs })}
        </Text>
      )}
      <DiagnosticOutput detail={r.executor_detail} />
      <Text size="xs" c="dimmed">
        {r.machine
          ? t("ci.settings.machine", {
              cpus: r.machine.logical_cpus,
              total: r.machine.total_memory_mib,
              available: r.machine.available_memory_mib,
            })
          : t("ci.settings.machineUnknown")}
      </Text>
      {!!r.missing_images?.length && (
        <Text size="xs">
          {t("ci.settings.runnerMissingImages", {
            cpu: r.architecture ?? "",
            images: r.missing_images.join(", "),
          })}
        </Text>
      )}
    </Stack>
  );
}

type RunnerDraft = {
  displayName?: string;
  ciEnabled?: boolean;
  memberRuns?: boolean;
  limits?: Partial<Record<keyof CiLimits, string | number>>;
};

type LimitField = {
  key: keyof CiLimits;
  label: MessageKey;
  description?: MessageKey;
  min: number;
  max: number;
};

const LIMIT_GROUPS: { title: MessageKey; help: MessageKey; fields: LimitField[] }[] = [
  {
    title: "ci.settings.machineLimits",
    help: "ci.settings.machineLimitsHelp",
    fields: [
      { key: "memory_reserve_percent", label: "ci.settings.memoryReserve", min: 0, max: 100 },
    ],
  },
  {
    title: "ci.settings.ciSwitch",
    help: "ci.settings.ciSwitchHelp",
    fields: [
      { key: "max_jobs", label: "ci.settings.maxJobs", min: 1, max: 64 },
      { key: "max_cpus", label: "ci.settings.maxCpus", min: 1, max: 64 },
      { key: "max_memory_mib", label: "ci.settings.maxMemory", min: 128, max: 65536 },
      {
        key: "work_quota_mib",
        label: "ci.settings.workQuota",
        description: "ci.settings.workQuotaHelp",
        min: 1024,
        max: 1048576,
      },
      {
        key: "max_timeout_secs",
        label: "ci.settings.maxTimeout",
        description: "ci.settings.maxTimeoutHelp",
        min: 1,
        max: 86400,
      },
      { key: "cache_max_mib", label: "ci.settings.cacheMax", min: 0, max: 1048576 },
    ],
  },
  {
    title: "ci.settings.memberRunsSwitch",
    help: "ci.settings.memberRunsSwitchHelp",
    fields: [
      { key: "max_member_runs", label: "ci.settings.parallelRuns", min: 1, max: 64 },
      { key: "member_cpus", label: "ci.settings.memberCpus", min: 1, max: 255 },
      { key: "member_memory_mib", label: "ci.settings.memberMemory", min: 1, max: 4294967295 },
    ],
  },
];

function RunnerEditor({
  runner,
  onSaving,
}: {
  runner: CiRunner;
  onSaving: (saving: boolean) => void;
}) {
  const t = useT();

  const label = useRunnerLabel();
  const members = useMembers();
  const client = useQueryClient();
  const formId = useId();
  const [draft, setDraft] = useState<RunnerDraft>({});
  const { name } = runner;
  const title = t("ci.settings.runnerConfiguration", { name: label(name, true) });
  const savedName = members.data?.items.find((m) => m.name === name)?.display_name ?? name;
  const ciEnabled = runner.ci_state === "enabled";
  const limits = { ...runner.limits, ...draft.limits };
  const fields = LIMIT_GROUPS.flatMap(({ fields }) => fields);
  const valid = fields.every(({ key, min, max }) => {
    const value = limits[key];
    return (
      value !== "" &&
      Number.isInteger(Number(value)) &&
      Number(value) >= min &&
      Number(value) <= max
    );
  });
  const values = { ...runner.limits };
  for (const { key } of fields) values[key] = Number(limits[key]);
  const [policy, setPolicy] = useState("spare");
  const newCiEnabled = draft.ciEnabled ?? ciEnabled;
  const memberRuns = draft.memberRuns ?? runner.member_runs_enabled;
  const request = { limits: values, ci_enabled: newCiEnabled, member_runs_enabled: memberRuns };
  const signature = JSON.stringify(values);
  const [settled] = useDebouncedValue(signature, 250);
  const ready = valid && runner.machine !== null && settled === signature;
  const preview = useQuery({
    queryKey: [
      "runner-capacity",
      name,
      request,
      runner.machine?.logical_cpus,
      runner.machine?.total_memory_mib,
    ],
    queryFn: () => api.admin.runnerCapacity(name, request),
    enabled: ready,
    placeholderData: keepPreviousData,
    retry: false,
  });
  const totals = runner.machine ? preview.data : null;
  const outdated =
    !ready || preview.isPlaceholderData || preview.fetchStatus !== "idle" || preview.isError;
  const advice = policy === "full" ? totals?.full : totals?.spare;
  const changedLimits = fields.some(({ key }) => Number(limits[key]) !== runner.limits[key]);
  const displayName = (draft.displayName ?? savedName).trim();
  const changedName = draft.displayName !== undefined && displayName !== savedName;
  const changedCi = newCiEnabled !== ciEnabled;
  const changedRuns = memberRuns !== runner.member_runs_enabled;
  const canSave = valid && (changedName || changedCi || changedRuns || changedLimits);
  const save = useMutation({
    mutationFn: async () => {
      // Reflect each successful write before attempting the next. A retry submits only pending edits.
      async function apply(settings: Settings, field: keyof RunnerDraft) {
        await client.cancelQueries({ queryKey: keys.ci() });
        client.setQueryData(keys.ci(), settings);
        setDraft((current) => ({ ...current, [field]: undefined }));
      }
      if (changedName) {
        await api.members.update(name, { display_name: displayName });
        await client.invalidateQueries({ queryKey: keys.members() });
        setDraft((current) => ({ ...current, displayName: undefined }));
      }
      if (changedLimits) {
        await apply(await api.admin.setRunnerLimits(name, values), "limits");
      }
      if (changedCi) await apply(await api.admin.setRunnerCi(name, newCiEnabled), "ciEnabled");
      if (changedRuns)
        await apply(await api.admin.setRunnerMemberRuns(name, memberRuns), "memberRuns");
    },
    onMutate: () => onSaving(true),
    onSettled: () => onSaving(false),
  });

  const pending = save.isPending;
  function edit(change: RunnerDraft) {
    save.reset();
    setDraft({ ...draft, ...change });
  }

  return (
    <Card
      p="md"
      mt="sm"
      mb="sm"
      withBorder
      component="section"
      aria-label={title}
      style={{ overflow: "visible" }}
    >
      <div className="setting-editor-header">
        <Header
          order={4}
          title={title}
          action={
            <Button
              variant="filled"
              size="xs"
              form={formId}
              type="submit"
              loading={save.isPending}
              disabled={pending || !canSave}
            >
              {t("common.save")}
            </Button>
          }
        />
        {save.isError && <ErrorMessage error={save.error} />}
        {save.isSuccess && <Notice>{t("settings.saved")}</Notice>}
      </div>
      <Stack gap="lg">
        <RunnerReport runner={runner} />
        <form
          id={formId}
          aria-label={title}
          onSubmit={(event) => {
            event.preventDefault();
            if (!pending && canSave) save.mutate();
          }}
        >
          <Stack gap="lg">
            <section aria-label={t("ci.settings.displayName")}>
              <Header order={5} title={t("ci.settings.displayName")} />
              {members.isPending ? (
                <Loading />
              ) : members.isError ? (
                <ErrorMessage error={members.error} retry={members.refetch} />
              ) : (
                <TextInput
                  aria-label={t("ci.settings.displayName")}
                  description={t("ci.settings.displayNameHelp", { name })}
                  value={draft.displayName ?? savedName}
                  disabled={pending}
                  onChange={(event) => edit({ displayName: event.currentTarget.value })}
                />
              )}
            </section>

            <section aria-label={t("ci.settings.limits")}>
              <Header order={5} title={t("ci.settings.limits")} />
              <Stack gap="md">
                <Text size="xs" c="dimmed">
                  {t(`ci.settings.limitsSource.${runner.limits_source}`)}
                </Text>
                {runner.machine && (
                  <Stack gap="xs">
                    <Group gap="sm">
                      <Text size="sm" fw={500}>
                        {t("ci.settings.basis")}
                      </Text>
                      <SegmentedControl
                        size="xs"
                        aria-label={t("ci.settings.basis")}
                        value={policy}
                        onChange={setPolicy}
                        data={[
                          { value: "full", label: t("ci.settings.full") },
                          { value: "spare", label: t("ci.settings.spare") },
                        ]}
                      />
                    </Group>
                    {ready && preview.isError && <ErrorMessage error={preview.error} />}
                    {totals && advice && (
                      <Stack
                        gap={4}
                        aria-live="polite"
                        aria-busy={outdated}
                        c={outdated ? "dimmed" : undefined}
                      >
                        <Text size="sm">
                          {t("ci.settings.cpuTotals", {
                            allocated: totals.allocated_cpus,
                            estimated: Number(totals.estimated_cpus.toFixed(2)),
                            logical: runner.machine.logical_cpus,
                            limit: advice.cpu_limit,
                          })}
                        </Text>
                        <Text size="sm">
                          {t("ci.settings.memoryTotals", {
                            estimated: totals.estimated_memory_mib,
                            available: totals.full.memory_limit_mib,
                            limit: advice.memory_limit_mib,
                          })}
                        </Text>
                      </Stack>
                    )}
                  </Stack>
                )}
                {LIMIT_GROUPS.map(({ title, help, fields }) => (
                  <Stack gap="sm" component="section" key={title} aria-label={t(title)}>
                    {title === "ci.settings.machineLimits" ? (
                      <Header order={5} title={t(title)} description={t(help)} />
                    ) : title === "ci.settings.ciSwitch" ? (
                      <Switch
                        label={t("ci.settings.ciSwitch")}
                        aria-label={t("ci.settings.ciSwitch")}
                        description={t(help)}
                        checked={newCiEnabled}
                        disabled={pending}
                        onChange={(event) => edit({ ciEnabled: event.currentTarget.checked })}
                      />
                    ) : (
                      <>
                        <Switch
                          label={t("ci.settings.memberRunsSwitch")}
                          aria-label={t("ci.settings.memberRunsSwitch")}
                          description={t(help)}
                          checked={memberRuns}
                          disabled={pending}
                          onChange={(event) => edit({ memberRuns: event.currentTarget.checked })}
                        />
                        <MemberPreparation runner={runner} />
                      </>
                    )}
                    <SimpleGrid
                      type="container"
                      cols={fields.length === 1 ? 1 : { base: 1, "18rem": 2, "32rem": 3 }}
                      spacing="sm"
                    >
                      {fields.map((field) => {
                        const key = field.key;
                        const count =
                          (key === "max_jobs" && newCiEnabled) ||
                          (key === "max_member_runs" && memberRuns)
                            ? advice?.[key]
                            : undefined;
                        const source = key === "max_jobs" ? totals?.ci : totals?.members;
                        return (
                          <Stack key={key} gap={4}>
                            <NumberInput
                              inputWrapperOrder={["label", "input", "description", "error"]}
                              label={t(field.label)}
                              description={field.description && t(field.description)}
                              min={field.min}
                              max={field.max}
                              allowDecimal={false}
                              allowNegative={false}
                              value={limits[field.key]}
                              disabled={pending}
                              onChange={(value) =>
                                edit({ limits: { ...draft.limits, [field.key]: value } })
                              }
                            />
                            {count !== undefined && source && (
                              <Stack gap={4}>
                                {count === 0 ? (
                                  (key === "max_jobs"
                                    ? advice?.job_shortfalls
                                    : advice?.run_shortfalls
                                  )?.map(({ resource, estimate, limit, other_count }) => (
                                    <Text key={resource} size="xs">
                                      {t(
                                        other_count === 0
                                          ? "ci.settings.exceedsAlone"
                                          : key === "max_jobs"
                                            ? "ci.settings.exceedsWithRuns"
                                            : "ci.settings.exceedsWithJobs",
                                        {
                                          n: other_count,
                                          detail: t(
                                            resource === "cpu"
                                              ? "ci.settings.cpuExcess"
                                              : "ci.settings.memoryExcess",
                                            { estimate: Number(estimate.toFixed(2)), limit },
                                          ),
                                        },
                                      )}
                                    </Text>
                                  ))
                                ) : (
                                  <Button
                                    type="button"
                                    size="xs"
                                    variant="default"
                                    disabled={pending || outdated || count === values[key]}
                                    onClick={() =>
                                      edit({ limits: { ...draft.limits, [key]: count } })
                                    }
                                  >
                                    {t("ci.settings.applyCount", { n: count })}
                                  </Button>
                                )}
                                {(source.cpu_fallback || source.memory_fallback) && (
                                  <Text size="xs" c="dimmed">
                                    {t(
                                      source.cpu_fallback
                                        ? source.memory_fallback
                                          ? "ci.settings.assumeBoth"
                                          : "ci.settings.assumeCpu"
                                        : "ci.settings.assumeMemory",
                                    )}
                                  </Text>
                                )}
                              </Stack>
                            )}
                          </Stack>
                        );
                      })}
                    </SimpleGrid>
                  </Stack>
                ))}
              </Stack>
            </section>
          </Stack>
        </form>
      </Stack>
    </Card>
  );
}

function MemberPreparation({ runner }: { runner: CiRunner }) {
  const t = useT();
  if (!runner.member_runs_enabled || runner.connection !== "online" || !runner.version_matches)
    return null;
  const preparation = runner.member_run_preparation;
  if (preparation?.state === "preparing") {
    return (
      <Text size="sm" c="dimmed" role="status">
        {t("ci.settings.memberPreparation.preparing")}
      </Text>
    );
  }
  if (preparation?.state !== "failed") return null;
  const { reason } = preparation;
  const detail = t(`ci.settings.memberPreparation.reason.${reason}`);
  return (
    <Text size="sm" c="var(--color-danger-text)" role="status">
      {reason === "image_mismatch" || reason === "image_architecture"
        ? detail
        : t("ci.settings.memberPreparation.failed", { reason: detail })}
    </Text>
  );
}
