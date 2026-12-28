import { useUnsavedChanges } from "./SettingsList";
import { HubUpdates } from "../../../HubStatus";
import { RegisteredWorkspaces } from "../../../setup/RegisteredWorkspaces";
import {
  Button,
  Card,
  Code,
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
import { useId, useState } from "react";
import { Header } from "../../../ui/Header";
import * as api from "../../api/endpoints";
import type { CiLimits, CiRunner, CiSettings } from "../../api/types";
import {
  DiagnosticOutput,
  ErrorMessage,
  Loading,
  Notice,
  StateBadge,
  Time,
  type Tone,
} from "../../components/common";
import { useConfirmation } from "../../components/Confirmation";
import { useT, type MessageKey } from "../../i18n";
import { useMachineChange, type Machine, type MachineRow, type Schedule } from "../../machines";
import { useMembers } from "../../query/hooks";
import { keys } from "../../query/keys";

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

type Draft = {
  displayName?: string;
  ciEnabled?: boolean;
  memberRuns?: boolean;
  limits?: Partial<Record<keyof CiLimits, string | number>>;
  schedule?: { Minutes?: string | number; Daily?: string };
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
      {
        key: "max_member_runs",
        label: "ci.settings.parallelRuns",
        description: "ci.settings.parallelRunsHelp",
        min: 1,
        max: 64,
      },
      { key: "member_cpus", label: "ci.settings.memberCpus", min: 1, max: 255 },
      { key: "member_memory_mib", label: "ci.settings.memberMemory", min: 1, max: 4294967295 },
    ],
  },
];

const LIMIT_FIELDS = LIMIT_GROUPS.flatMap(({ fields }) => fields);

const inRange = (value: string | number, min: number, max: number) =>
  value !== "" && Number.isInteger(Number(value)) && Number(value) >= min && Number(value) <= max;

/** The runner's limits with the draft over them: as typed, and as the numbers to save. */
function draftLimits(runner: CiRunner, draft: Draft) {
  const limits = { ...runner.limits, ...draft.limits };
  const values = { ...runner.limits };
  for (const { key } of LIMIT_FIELDS) values[key] = Number(limits[key]);
  return {
    limits,
    values,
    valid: LIMIT_FIELDS.every(({ key, min, max }) => inRange(limits[key], min, max)),
    changed: LIMIT_FIELDS.some(({ key }) => values[key] !== runner.limits[key]),
  };
}

/** Everything about one machine, under its row: what runs on it, its backups and its connection. */
export function MachineEditor({
  row,
  schedule,
  onSaving,
}: {
  row: MachineRow;
  schedule: Schedule;
  onSaving: (saving: boolean) => void;
}) {
  const t = useT();
  const members = useMembers();
  const client = useQueryClient();
  const changeSchedule = useMachineChange();
  const formId = useId();
  const [draft, setDraft] = useState<Draft>({});
  const { runner, machine } = row;
  const title = t("ci.settings.runnerConfiguration", { name: row.name });
  const editable = runner !== undefined || row.hub;

  // A runner without a display name of its own answers its name as one.
  const shownName = members.data?.items.find((m) => m.name === runner?.name)?.display_name ?? "";
  const savedName = shownName === runner?.name ? "" : shownName;
  const displayName = (draft.displayName ?? savedName).trim();
  const limits = runner && draftLimits(runner, draft);
  const ciEnabled = draft.ciEnabled ?? runner?.ci_state === "enabled";
  const memberRuns = draft.memberRuns ?? runner?.member_runs_enabled ?? false;
  const newSchedule = { ...schedule, ...draft.schedule };
  const changed = {
    name: draft.displayName !== undefined && displayName !== savedName,
    limits: limits?.changed ?? false,
    ci: runner !== undefined && ciEnabled !== (runner.ci_state === "enabled"),
    runs: runner !== undefined && memberRuns !== runner.member_runs_enabled,
    schedule:
      Number(newSchedule.Minutes) !== schedule.Minutes || newSchedule.Daily !== schedule.Daily,
  };
  const valid =
    (limits?.valid ?? true) && inRange(newSchedule.Minutes, 1, 1440) && newSchedule.Daily !== "";
  const dirty = Object.values(changed).some(Boolean);
  useUnsavedChanges(dirty);
  const canSave = valid && dirty;

  const save = useMutation({
    mutationFn: async () => {
      // Reflect each successful write before attempting the next. A retry submits only pending edits.
      const settled = (field: keyof Draft) =>
        setDraft((current) => ({ ...current, [field]: undefined }));
      async function apply(settings: CiSettings, field: keyof Draft) {
        await client.cancelQueries({ queryKey: keys.ci() });
        client.setQueryData(keys.ci(), settings);
        settled(field);
      }
      if (runner && limits) {
        const { name } = runner;
        if (changed.name) {
          await api.members.update(name, { display_name: displayName });
          await client.invalidateQueries({ queryKey: keys.members() });
          settled("displayName");
        }
        if (changed.limits)
          await apply(await api.admin.setRunnerLimits(name, limits.values), "limits");
        if (changed.ci) await apply(await api.admin.setRunnerCi(name, ciEnabled), "ciEnabled");
        if (changed.runs)
          await apply(await api.admin.setRunnerMemberRuns(name, memberRuns), "memberRuns");
      }
      if (changed.schedule) {
        await changeSchedule.mutateAsync({
          action: "schedule",
          id: "",
          schedule: { Minutes: Number(newSchedule.Minutes), Daily: String(newSchedule.Daily) },
        });
        settled("schedule");
      }
    },
    onMutate: () => onSaving(true),
    onSettled: () => onSaving(false),
  });
  const pending = save.isPending;
  function edit(change: Draft) {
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
            editable && (
              <Button
                variant="filled"
                size="xs"
                form={formId}
                type="submit"
                loading={pending}
                disabled={pending || !canSave}
              >
                {t("common.save")}
              </Button>
            )
          }
        />
        {save.isError && <ErrorMessage error={save.error} />}
        {save.isSuccess && <Notice>{t("settings.saved")}</Notice>}
      </div>
      <Stack gap="lg">
        {machine?.paused_at && (
          <Paused id={machine.id} since={machine.paused_at} seen={machine.last_seen} />
        )}
        {runner && !machine && !row.hub && <Text size="sm">{t("machines.rejoin")}</Text>}
        {runner && <RunnerReport runner={runner} />}
        {editable && (
          <form
            id={formId}
            aria-label={title}
            onSubmit={(event) => {
              event.preventDefault();
              if (!pending && canSave) save.mutate();
            }}
          >
            <Stack gap="lg">
              {runner && (
                <RunnerFields
                  runner={runner}
                  draft={draft}
                  savedName={savedName}
                  pending={pending}
                  edit={edit}
                />
              )}
              {row.hub && (
                <section aria-label={t("machines.schedule")}>
                  <Header order={5} title={t("machines.schedule")} />
                  <SimpleGrid type="container" cols={{ base: 1, "18rem": 2 }} spacing="sm">
                    <NumberInput
                      label={t("machines.minutes")}
                      min={1}
                      max={1440}
                      allowDecimal={false}
                      allowNegative={false}
                      value={newSchedule.Minutes}
                      disabled={pending}
                      onChange={(Minutes) => edit({ schedule: { ...draft.schedule, Minutes } })}
                    />
                    <TextInput
                      type="time"
                      label={t("machines.daily")}
                      value={newSchedule.Daily}
                      disabled={pending}
                      onChange={(event) =>
                        edit({ schedule: { ...draft.schedule, Daily: event.currentTarget.value } })
                      }
                    />
                  </SimpleGrid>
                </section>
              )}
            </Stack>
          </form>
        )}
        {machine && <BackupStatus machine={machine} />}
        {row.hub && <HubUpdates />}
        {row.hub && <RegisteredWorkspaces disabled={pending} />}
        {machine && <Disconnect id={machine.id} name={row.name} />}
      </Stack>
    </Card>
  );
}

/** A machine restored from a backup, until the owner resumes it. */
function Paused({ id, since, seen }: { id: string; since: string; seen: string }) {
  const t = useT();
  const resume = useMachineChange();
  return (
    <Stack gap="xs" align="flex-start">
      <Text size="sm">
        {t("machines.taken")} <Time value={since} />
      </Text>
      <Text size="sm">
        {t("machines.seen")} <Time value={seen} />
      </Text>
      <Text size="sm">{t("machines.paused")}</Text>
      <Button
        size="xs"
        variant="default"
        loading={resume.isPending}
        onClick={() => resume.mutate({ action: "resume", id })}
      >
        {t("machines.resume")}
      </Button>
      {resume.isError && <ErrorMessage error={resume.error} />}
    </Stack>
  );
}

function Disconnect({ id, name }: { id: string; name: string }) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const disconnect = useMachineChange();
  return (
    <Stack gap="xs" align="flex-start">
      {dialog}
      <Button
        size="xs"
        variant="default"
        color="danger"
        loading={disconnect.isPending}
        onClick={() =>
          ask({
            danger: true,
            label: t("machines.disconnect"),
            message: t("machines.confirm", { name }),
            onConfirm: () => disconnect.mutate({ action: "disconnect", id }),
          })
        }
      >
        {t("machines.disconnect")}
      </Button>
      {disconnect.isError && <ErrorMessage error={disconnect.error} />}
    </Stack>
  );
}

function BackupStatus({ machine }: { machine: Machine }) {
  const t = useT();
  const b = machine.backup_state;
  if (!b) return null;
  const d = b.Destination;
  return (
    <section aria-label={t("machines.backup")}>
      <Header order={5} title={t("machines.backup")} />
      <Stack gap={4}>
        {d.Path && (
          <Text size="sm" style={{ overflowWrap: "anywhere" }}>
            {t("machines.destination")} <Code>{d.Path}</Code>
          </Text>
        )}
        {(
          [
            ["light", b.Light, d.Light],
            ["full", b.Full, d.Full],
          ] as const
        ).map(([kind, at, keep]) => (
          <Text key={kind} size="sm">
            {t(`machines.${kind}`)} {at.startsWith("0001") ? "—" : <Time value={at} />}{" "}
            {d.Path && t("machines.keep", { count: keep })}
          </Text>
        ))}
        {b.Reason && (
          <Text size="sm" role="alert" c="var(--color-danger-text)">
            {t(`machines.${b.Reason}`)} {b.Reason !== "late" && <Time value={b.Failed} />}
          </Text>
        )}
      </Stack>
    </section>
  );
}

/** The runner's name, and what CI jobs and member runs may take of its machine. */
function RunnerFields({
  runner,
  draft,
  savedName,
  pending,
  edit,
}: {
  runner: CiRunner;
  draft: Draft;
  savedName: string;
  pending: boolean;
  edit: (change: Draft) => void;
}) {
  const t = useT();
  const members = useMembers();
  const { name } = runner;
  const { limits, values, valid } = draftLimits(runner, draft);
  const [policy, setPolicy] = useState("spare");
  const newCiEnabled = draft.ciEnabled ?? runner.ci_state === "enabled";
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

  return (
    <>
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
                                    ? key === "max_jobs"
                                      ? "ci.settings.exceedsAlone"
                                      : "ci.settings.runExceedsAlone"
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
                              onClick={() => edit({ limits: { ...draft.limits, [key]: count } })}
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
    </>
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
