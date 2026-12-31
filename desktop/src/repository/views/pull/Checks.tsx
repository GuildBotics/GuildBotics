import { Disclosure } from "../../../ui/Disclosure";
import { AttemptSpaces } from "../SpacesView";
import { ActivityIndicator } from "../../../ui/ActivityIndicator";
// The checks of a pull request's head or of a commit: rows on the page, and one
// check's details, actions, and log in a drawer.

import {
  Anchor,
  Box,
  Button,
  Card,
  Drawer,
  Group,
  MultiSelect,
  Select,
  Stack,
  Table,
  Text,
} from "@mantine/core";
import { useMutation, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ChevronRight, ExternalLink } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";
import { Header } from "../../../ui/Header";
import { formatBinarySize } from "../../../ui/binarySize";
import * as api from "../../api/endpoints";
import type {
  Check,
  CheckSet,
  CommitVerification,
  Checks,
  Job,
  PathSkip,
  PullRequest,
  ReusedFrom,
  RunnerMachineSnapshot,
  RunnerRecovery,
  RunnerSelection,
} from "../../api/types";
import {
  useDuration,
  ErrorMessage,
  Loading,
  Sha,
  StateBadge,
  Time,
  type Tone,
} from "../../components/common";
import { useT } from "../../i18n";
import { resourceShortfallText } from "../../i18n/resourceShortfall";
import {
  useChecks,
  useCommitChecks,
  useJob,
  useJobAttempts,
  useJobLog,
  useRunnerLabel,
} from "../../query/hooks";
import { keys } from "../../query/keys";
import { Link, useFragmentTarget } from "../../router/Router";
import {
  href,
  LANDING_CONDITIONS_FRAGMENT,
  POST_MERGE_FRAGMENT,
  PULL_CHECKS_FRAGMENT,
} from "../../router/routes";
import { CI_TONE, rollup, type CiRollup } from "../board/ordering";
import { releaseTiming, VERIFICATION_SHA_LENGTH, verificationTone } from "../verification";

export const TAIL_SIZES = [16 * 1024, 64 * 1024, 256 * 1024];

const FAILED = new Set(["failure", "cancelled", "timed_out", "startup_failure"]);

function toneOf(c: Pick<Check, "status" | "conclusion">): Tone {
  if (c.status !== "completed") return "warning";
  if (c.conclusion === "success") return "success";
  if (c.conclusion && FAILED.has(c.conclusion)) return "danger";
  return "neutral";
}

/** A paths reuse ran on a commit whose files outside the job's `paths` differ, so it is labeled apart. */
const reusedLabel = (r: ReusedFrom) => (r.basis === "paths" ? "ci.reusedPaths" : "ci.reused");

const DECISION_ROLLUP = {
  passed: "passing",
  failed: "failing",
  running: "pending",
} as const;

export function CheckStatusBadge({
  status,
  conclusion,
  path_skip,
}: Pick<Check, "status" | "conclusion" | "path_skip">) {
  const t = useT();
  const label =
    status === "completed" && conclusion === "skipped" && path_skip
      ? t(path_skip.reason === "post_merge" ? "ci.postMergeSkipped" : "ci.pathsSkipped")
      : status === "completed" && conclusion
        ? t(`ci.conclusion.${conclusion}`)
        : t(`ci.status.${status}`);
  return status === "in_progress" ? (
    <ActivityIndicator state="running" label={label} />
  ) : (
    <StateBadge tone={toneOf({ status, conclusion })}>{label}</StateBadge>
  );
}

type PullCheckContext = { base: string; defaultBranch: string };

function PathSkipReason({
  repo,
  skip,
  context,
}: {
  repo: string;
  skip: PathSkip;
  context?: PullCheckContext;
}) {
  const t = useT();
  if (skip.reason === "post_merge")
    return (
      <Text size="xs" c="dimmed">
        {context
          ? t(
              context.base === context.defaultBranch
                ? "ci.postMergeDefaultReason"
                : "ci.postMergeCollectingReason",
              { branch: context.defaultBranch },
            )
          : t("ci.postMergeReason")}
      </Text>
    );
  return (
    <Stack gap={2}>
      <Text size="xs" c="dimmed">
        {t("ci.pathsReason", { paths: skip.paths.join(", ") })}
      </Text>
      {skip.bases.map((b) => (
        <Text key={b.pull} size="xs" c="dimmed">
          !{b.pull} · {b.base} <Sha repo={repo} value={b.base_sha} /> · merge-base{" "}
          {b.merge_base && <Sha repo={repo} value={b.merge_base} />}
        </Text>
      ))}
    </Stack>
  );
}

function RunTime({
  startedAt,
  finishedAt,
  expectedSecs,
  detailId,
}: {
  startedAt?: string | null;
  finishedAt?: string | null;
  expectedSecs?: number;
  detailId?: string;
}) {
  const t = useT();
  const duration = useDuration();
  const running = !!startedAt && !finishedAt;
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!running) return;
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [running]);
  const secs = startedAt
    ? Math.max(
        0,
        Math.floor(((finishedAt ? Date.parse(finishedAt) : now) - Date.parse(startedAt)) / 1000),
      )
    : null;
  const elapsed = secs === null ? null : duration(secs);
  if (!detailId)
    return (
      <Text span size="sm" c="dimmed">
        {elapsed}
      </Text>
    );
  const left = running && expectedSecs !== undefined && secs !== null ? expectedSecs - secs : null;
  const remaining =
    left === null
      ? null
      : left <= 0
        ? t("ci.overEstimate")
        : left < 60
          ? t("ci.underMinute")
          : t("ci.aboutMinutes", { minutes: Math.round(left / 60) });
  return (
    <>
      <Text span className="check-time" id={`${detailId}-time`} size="sm" c="dimmed">
        {elapsed && <span className="visually-hidden">{t("ci.elapsed")} </span>}
        {elapsed}
      </Text>
      <Text
        span
        className="check-time"
        id={`${detailId}-remaining`}
        size="sm"
        c="dimmed"
        title={
          remaining && expectedSecs !== undefined
            ? t("ci.estimate", { time: duration(expectedSecs) })
            : undefined
        }
      >
        {remaining && <span className="visually-hidden">{t("ci.remaining")} </span>}
        {remaining}
      </Text>
    </>
  );
}

/** A check of the upstream host has an id but no Branvil attempt; its page is on the host. */
const isHosted = (c: Check) => !!c.attempt_id && c.attempt === undefined;

function RunnerRecoveryLink({ repo, recovery }: { repo: string; recovery: RunnerRecovery }) {
  const t = useT();
  const label = useRunnerLabel();
  return (
    <Link to={href.job(repo, recovery.failed_attempt)}>
      {t("ci.runnerRecovery", {
        from: label(recovery.failed_runner),
        to: label(recovery.successful_runner),
      })}
    </Link>
  );
}

export function baseFailureForPull(pull: PullRequest, checks: Checks | undefined) {
  const blocker = pull.landing?.blockers.find((b) => b.code === "base_checks_failed");
  const failure =
    pull.state === "open" &&
    checks?.head_sha === pull.head_sha &&
    checks.base_sha === pull.base_sha &&
    checks.base_failure?.branch === pull.base
      ? checks.base_failure
      : undefined;
  // The two requests may reflect different verification attempts of the same base tip.
  const matchesBlocker =
    !!blocker &&
    !!failure &&
    failure.failed_jobs.length === blocker.jobs.length &&
    failure.failed_jobs.every((job) => blocker.jobs.includes(job.name));
  return { blocker, failure, matchesBlocker };
}

/** Evidence for the base check failure shown in either landing or Checks. */
export function BaseFailureDetails({
  repo,
  failure,
}: {
  repo: string;
  failure: NonNullable<Checks["base_failure"]>;
}) {
  return (
    <>
      <Text size="xs" c="dimmed">
        <Sha repo={repo} value={failure.sha} />
      </Text>
      {failure.failed_jobs.map((job) => (
        <Text size="xs" key={job.name} style={{ overflowWrap: "anywhere" }}>
          {job.attempt_id ? (
            <Button
              className="base-failure-job"
              component={Link}
              to={href.job(repo, job.attempt_id)}
              size="compact-xs"
              variant="default"
            >
              {job.name}
            </Button>
          ) : (
            job.name
          )}
        </Text>
      ))}
    </>
  );
}

/** The checks of the pull request's head; a row opens its drawer. */
export function ChecksCard({
  repo,
  pull,
  landingVisible,
  onOpen,
}: {
  repo: string;
  pull: PullRequest;
  landingVisible: boolean;
  onOpen: (check: Check) => void;
}) {
  const t = useT();
  const checks = useChecks(repo, pull.number);
  const behind = checks.data?.behind_by ?? 0;
  if (pull.merged) {
    const decision = checks.data?.merge_checks;
    const confirmation = checks.data?.post_merge_checks;
    const judged: Check[] =
      decision?.checks.map((check) => ({
        ...check,
        runner: null,
      })) ?? [];
    return (
      <>
        <CheckList
          repo={repo}
          title={t(
            decision?.source === "upstream_merge"
              ? "ci.upstreamMergeHeadChecks"
              : "ci.mergeDecision",
          )}
          query={checks}
          data={decision ? { checks: judged, checks_expected: false } : undefined}
          sha={decision?.head_sha}
          state={decision ? DECISION_ROLLUP[decision.required_checks] : undefined}
          empty={t(
            !decision
              ? "ci.mergeDecisionUnavailable"
              : decision.required_checks === "passed"
                ? "ci.mergeDecisionNoRequired"
                : "ci.mergeDecisionNoResults",
          )}
          requiredChecks={judged.map((check) => check.name)}
          onOpen={onOpen}
        >
          {decision?.source === "publication" && (
            <Text size="sm" c="dimmed" mb="xs">
              {t("ci.mergeDecisionAtPublication")}
            </Text>
          )}
          {decision?.source === "upstream_merge" && (
            <Text size="sm" c="dimmed" mb="xs">
              {t("ci.upstreamMergeHeadChecksReason")}
            </Text>
          )}
          {pull.upstream?.state === "merged" && pull.upstream.url && (
            <Anchor href={pull.upstream.url} target="_blank" rel="noopener noreferrer" size="sm">
              {t("ci.openOnHost")}
            </Anchor>
          )}
        </CheckList>
        <CheckList
          repo={repo}
          title={t("ci.postMergeConfirmation")}
          fragment={POST_MERGE_FRAGMENT}
          query={checks}
          data={confirmation ?? undefined}
          sha={confirmation?.sha}
          verification={confirmation?.verification}
          state={confirmation?.status ?? null}
          empty={confirmation ? undefined : t("ci.postMergeUnavailable")}
          onOpen={onOpen}
        >
          {confirmation &&
            !confirmation.verification?.covered_by &&
            confirmation.verification?.mark !== "waiting" && (
              <Group gap="xs" mb="xs">
                <Text size="sm" c="dimmed">
                  {t(
                    confirmation.pulls.length
                      ? "ci.postMergePullReason"
                      : "ci.postMergeBranchReason",
                  )}
                </Text>
                {confirmation.pulls.length ? (
                  confirmation.pulls.map((number) => (
                    <Link key={number} to={href.pull(repo, number)}>
                      !{number}
                    </Link>
                  ))
                ) : (
                  <Link to={href.commit(repo, confirmation.sha)}>{confirmation.branch}</Link>
                )}
              </Group>
            )}
        </CheckList>
      </>
    );
  }
  const { blocker, failure, matchesBlocker } = baseFailureForPull(
    pull,
    checks.isError ? undefined : checks.data,
  );
  const showConditions =
    landingVisible && (blocker || pull.landing?.blockers.some((b) => b.code === "conflict"));
  const baseFailure = landingVisible && matchesBlocker ? undefined : failure;
  return (
    <CheckList
      repo={repo}
      title={t("pull.checks")}
      fragment={PULL_CHECKS_FRAGMENT}
      query={checks}
      data={checks.data}
      sha={checks.data?.head_sha}
      requiredChecks={checks.data?.required_names}
      onOpen={onOpen}
    >
      {showConditions && (
        <Button
          component="a"
          href={`#${LANDING_CONDITIONS_FRAGMENT}`}
          size="compact-xs"
          variant="default"
          mb="xs"
        >
          {t("landing.viewConditions")}
        </Button>
      )}
      {baseFailure && (
        <Disclosure
          heading={
            <Text span size="sm">
              {t("pull.baseFailure", { base: baseFailure.branch })}
            </Text>
          }
        >
          <Stack gap="xxs" align="flex-start" mt="xxs">
            <BaseFailureDetails repo={repo} failure={baseFailure} />
            {baseFailure.repair && (
              <Button
                component="a"
                href={href.ticket(repo, String(baseFailure.repair.number))}
                size="compact-xs"
                variant="default"
              >
                {t("landing.repairLink", { number: baseFailure.repair.number })}
              </Button>
            )}
          </Stack>
        </Disclosure>
      )}
      {pull.state === "open" && !pull.merged && behind > 0 && (
        <Text size="sm" c="dimmed" mb="xs">
          {t("pull.behindBy", { base: pull.base, count: behind })}
        </Text>
      )}
    </CheckList>
  );
}

/** The checks of a commit; a row opens its drawer. */
export function CommitChecksCard({
  repo,
  sha,
  title,
  embedded,
  onOpen,
}: {
  repo: string;
  sha: string;
  title: string;
  embedded?: boolean;
  onOpen: (check: Check) => void;
}) {
  const t = useT();
  const checks = useCommitChecks(repo, sha);
  const verification = checks.data?.verification;
  const timing = verification && releaseTiming(t, verification);
  return (
    <CheckList
      repo={repo}
      title={title}
      query={checks}
      data={checks.data}
      sha={checks.data?.sha}
      embedded={embedded}
      verification={verification}
      onOpen={onOpen}
    >
      {timing && (
        <Text size="xs" c="dimmed">
          {timing}
        </Text>
      )}
    </CheckList>
  );
}

function CheckList({
  repo,
  title,
  fragment,
  query,
  data,
  sha,
  embedded,
  requiredChecks = [],
  empty,
  state = data ? rollup(data) : undefined,
  verification,
  onOpen,
  children,
}: {
  repo: string;
  title: string;
  fragment?: string;
  query: Pick<UseQueryResult<CheckSet>, "isPending" | "error">;
  data?: CheckSet;
  sha: string | undefined;
  embedded?: boolean;
  requiredChecks?: string[];
  empty?: string;
  state?: CiRollup | null;
  verification?: CommitVerification;
  onOpen: (check: Check) => void;
  children?: React.ReactNode;
}) {
  const t = useT();
  const covered = verification?.covered_by;
  const mark = covered?.mark ?? (verification?.mark === "waiting" ? "waiting" : null);
  const sentence =
    covered &&
    t(
      covered.mark === "verifying"
        ? "verification.covered.running"
        : "verification.covered.finished",
    ).split("{{sha}}");
  const target = useFragmentTarget(fragment ?? "");
  const Container = embedded ? Box : Card;
  return (
    <Container
      p={embedded ? 0 : "lg"}
      component="section"
      aria-label={title}
      id={fragment}
      tabIndex={fragment ? -1 : undefined}
      {...(fragment ? target : undefined)}
    >
      <Stack gap="sm">
        <Header
          order={4}
          title={title}
          badge={
            !query.error &&
            (mark ? (
              <StateBadge tone={verificationTone[mark]}>{t(`verification.${mark}`)}</StateBadge>
            ) : (
              state && <StateBadge tone={CI_TONE[state]}>{t(`ci.${state}`)}</StateBadge>
            ))
          }
          action={
            sha !== undefined && (
              <Text size="xs" c="dimmed">
                {t("pull.checksOn")} <Sha repo={repo} value={sha} />
              </Text>
            )
          }
          grow
        />
        {query.isPending ? (
          <Loading />
        ) : query.error ? (
          <ErrorMessage error={query.error} />
        ) : (
          <>
            {covered && sentence && (
              <Text size="sm">
                {sentence[0]}
                <Sha repo={repo} value={covered.sha} shortLength={VERIFICATION_SHA_LENGTH} />
                {sentence[1]}
              </Text>
            )}
            {children}
            {(!mark || !!data?.checks.length) && (
              <ul className="list check-list">
                <li className="list-header check-cols" aria-hidden="true">
                  <span>{t("pull.checks")}</span>
                  <span className="check-time">{t("ci.elapsed")}</span>
                  <span className="check-time">{t("ci.remaining")}</span>
                  <span>{t("ci.statusLabel")}</span>
                </li>
                {!data?.checks.length ? (
                  <li className="empty-row">
                    {empty ?? t(data?.checks_expected ? "ci.notRegisteredHelp" : "ci.noneHelp")}
                  </li>
                ) : (
                  data.checks.map((c) => (
                    <li className="check-list-item" key={`${c.name}#${c.attempt_id ?? "pending"}`}>
                      <CheckRow
                        check={c}
                        repo={repo}
                        required={
                          requiredChecks.includes(c.name) ||
                          (c.name.startsWith("gate/") && requiredChecks.includes(c.name.slice(5)))
                        }
                        onOpen={onOpen}
                      />
                    </li>
                  ))
                )}
              </ul>
            )}
          </>
        )}
      </Stack>
    </Container>
  );
}

/** Why a check is where it is: the runners it lacks or waits for, else the server's details. */
function useCheckReason() {
  const t = useT();
  const label = useRunnerLabel();
  return ({
    details,
    ci_disabled_runners,
    notices,
    awaited_runners,
  }: Pick<Check, "ci_disabled_runners" | "notices" | "awaited_runners"> & {
    details?: string | null;
  }) => {
    const names = (runners: string[]) => ({ names: runners.map((name) => label(name)).join(", ") });
    const sentences = (notices ?? []).map(({ key, params }) =>
      t(`ci.notice.${key}`, { ...params, runner: label(params.runner ?? "") }),
    );
    if (ci_disabled_runners) sentences.unshift(t("ci.runnersDisabled", names(ci_disabled_runners)));
    if (sentences.length) return sentences.join(" ");
    if (awaited_runners) return t("ci.awaitedRunners", names(awaited_runners));
    return details;
  };
}

function CheckRow({
  check,
  repo,
  required,
  onOpen,
}: {
  check: Check;
  repo: string;
  required: boolean;
  onOpen: (check: Check) => void;
}) {
  const t = useT();
  const label = useRunnerLabel();
  const detailId = useId();
  const failed = check.status === "completed" && !!check.conclusion && FAILED.has(check.conclusion);
  const job = useJob(
    repo,
    check.attempt_id ?? "",
    !!check.attempt_id && !isHosted(check) && failed,
  );
  const reason = useCheckReason()({
    details: job.data?.details ?? check.details,
    ci_disabled_runners: job.data?.ci_disabled_runners ?? check.ci_disabled_runners,
    notices: job.data?.notices ?? check.notices,
    awaited_runners: check.awaited_runners,
  });
  const runner = check.runner ? `${t("ci.runner")}: ${label(check.runner)}` : undefined;
  return (
    <button
      type="button"
      className="list-row check-cols"
      onClick={() => onOpen(check)}
      aria-label={t("ci.open", { name: check.name })}
      aria-describedby={`${detailId}-meta ${detailId}-time ${detailId}-remaining ${detailId}-status`}
    >
      <span className="check-name">
        <span className="list-line" title={check.name}>
          {check.name}
        </span>
        <span className="list-line-group" id={`${detailId}-meta`}>
          {required && <StateBadge tone="neutral">{t("ci.required")}</StateBadge>}
          {check.attempt !== undefined && (
            <Text span size="xs" c="dimmed">
              {check.attempt > 1
                ? t("ci.rerunAttempt", { attempt: check.attempt })
                : `#${check.attempt}`}
            </Text>
          )}
          {runner && (
            <Text className="list-line" span size="xs" c="dimmed">
              {runner}
            </Text>
          )}
          {reason && (
            <Text className="list-line" span size="xs" c="dimmed">
              {t("ci.reason")}: {reason}
            </Text>
          )}
        </span>
      </span>
      <RunTime
        key={check.started_at}
        detailId={detailId}
        startedAt={check.started_at}
        finishedAt={check.finished_at}
        expectedSecs={check.status === "in_progress" ? check.expected_secs : undefined}
      />
      <span id={`${detailId}-status`}>
        <CheckStatusBadge
          status={check.status}
          conclusion={check.conclusion}
          path_skip={check.path_skip}
        />
      </span>
      {check.attempt_id && (
        <ChevronRight size={16} color="var(--color-text-muted)" aria-hidden="true" />
      )}
    </button>
  );
}

/** A bounded tail of a CI attempt's log; the user may ask for a larger tail. */
export function LogViewer({
  repo,
  attemptId,
  action,
}: {
  repo: string;
  attemptId: string;
  action?: React.ReactNode;
}) {
  const t = useT();
  const [tail, setTail] = useState(TAIL_SIZES[0] as number);
  const log = useJobLog(repo, attemptId, tail);
  return (
    <Stack gap="xs">
      <Group gap="xs">
        {action}
        <Select
          ml="auto"
          w={140}
          aria-label={t("ci.tailSize")}
          value={String(tail)}
          onChange={(v) => v && setTail(Number(v))}
          allowDeselect={false}
          data={TAIL_SIZES.map((s) => ({
            value: String(s),
            label: t("ci.tail", { size: s / 1024 }),
          }))}
        />
      </Group>
      {log.isPending ? (
        <Loading />
      ) : log.isError ? (
        <ErrorMessage error={log.error} />
      ) : (
        <>
          {log.data.truncated && (
            <Text size="xs" c="dimmed">
              {t("ci.truncated", {
                shown: Math.min(tail, log.data.log_bytes),
                total: log.data.log_bytes,
              })}
            </Text>
          )}
          <pre className="log-text" tabIndex={0} aria-label={t("ci.log")}>
            {log.data.log || t("ci.emptyLog")}
          </pre>
        </>
      )}
    </Stack>
  );
}

/** Which attempt of its job on the commit this is, with a link to each other attempt. */
function JobAttempts({ repo, job }: { repo: string; job: Job }) {
  const t = useT();
  const label = useRunnerLabel();
  const attempts = useJobAttempts(repo, job.id);
  if (attempts.isPending) return null;
  return (
    <>
      <dt>{t("ci.attempts")}</dt>
      <dd>
        {attempts.isError ? (
          <ErrorMessage error={attempts.error} />
        ) : (
          <>
            <div>
              {t("ci.attemptOf", {
                attempt: job.attempt,
                total: Math.max(job.attempt, ...attempts.data.map((a) => a.attempt)),
              })}
            </div>
            {attempts.data.length > 1 && (
              <Stack component="ul" gap={4} m={0} p={0} style={{ listStyle: "none" }}>
                {attempts.data.map((a) => (
                  <Group component="li" key={a.id} gap="xs">
                    {a.id === job.id ? (
                      <span aria-current="true">#{a.attempt}</span>
                    ) : (
                      <Link to={href.job(repo, a.id)}>#{a.attempt}</Link>
                    )}
                    <CheckStatusBadge status={a.status} conclusion={a.conclusion} />
                    {a.runner && (
                      <Text span size="sm" c="dimmed">
                        {label(a.runner)}
                      </Text>
                    )}
                    {a.started_at && (
                      <Text span size="sm" c="dimmed">
                        <Time value={a.started_at} />
                      </Text>
                    )}
                  </Group>
                ))}
              </Stack>
            )}
          </>
        )}
      </dd>
    </>
  );
}

function RetryDetails({ repo, job }: { repo: string; job: Job }) {
  const t = useT();
  const label = useRunnerLabel();
  const retry = job.retry_decision;
  if (!retry) return null;
  const { runner, exclude_runners } = retry.selection;
  const wait = job.retry_wait;
  return (
    <>
      <dt>{t("ci.retryRequestedBy")}</dt>
      <dd>
        {retry.requested_by ?? t("ci.automaticRetry")}
        {" · "}
        <Link to={href.job(repo, retry.source_attempt)}>{t("ci.previousAttempt")}</Link>
      </dd>
      {runner && (
        <>
          <dt>{t("ci.retryRunner")}</dt>
          <dd>{label(runner, true)}</dd>
        </>
      )}
      {!!exclude_runners?.length && (
        <>
          <dt>{t("ci.excludeRunners")}</dt>
          <dd>{exclude_runners.map((name) => label(name, true)).join(", ")}</dd>
        </>
      )}
      {wait && (
        <>
          <dt>{t("ci.reason")}</dt>
          <dd>
            {wait.reason === "prefer_other"
              ? t("ci.retryWait.prefer_other", {
                  name: label(retry.failed_runner ?? ""),
                  until: new Date(wait.until).toLocaleTimeString(),
                })
              : wait.reason === "resources"
                ? resourceShortfallText(t, label(runner ?? ""), wait)
                : t(`ci.retryWait.${wait.reason}`, { name: label(runner ?? "") })}
          </dd>
        </>
      )}
    </>
  );
}

function RetryControls({
  job,
  onRetry,
  pending,
  error,
}: {
  job: Job;
  onRetry: (selection: RunnerSelection) => void;
  pending: boolean;
  error: unknown;
}) {
  const t = useT();
  const label = useRunnerLabel();
  const [runner, setRunner] = useState<string | null>(null);
  const [excluded, setExcluded] = useState<string[]>([]);
  const options = job.retry_runners ?? [];
  const choices = Array.from(new Set([...options, ...excluded, ...(runner ? [runner] : [])])).map(
    (name) => ({ value: name, label: label(name, true), disabled: !options.includes(name) }),
  );
  return (
    <>
      {choices.length > 0 && (
        <>
          <Select
            aria-label={t("ci.retryRunner")}
            w={135}
            placeholder={t("ci.retryRunner")}
            data={choices.filter(({ value }) => !excluded.includes(value))}
            value={runner}
            onChange={setRunner}
            clearable
          />
          <MultiSelect
            aria-label={t("ci.excludeRunners")}
            w={160}
            placeholder={t("ci.excludeRunners")}
            data={choices.filter(({ value }) => value !== runner)}
            value={excluded}
            onChange={setExcluded}
            clearable
          />
        </>
      )}
      {error != null && <ErrorMessage error={error} />}
      <Button
        size="xs"
        variant="default"
        onClick={() => onRetry({ runner: runner ?? undefined, exclude_runners: excluded })}
        disabled={pending || job.retry_supported === false || job.status !== "completed"}
      >
        {t("ci.retry")}
      </Button>
    </>
  );
}

function RunnerMachine({ machine }: { machine: RunnerMachineSnapshot | null }) {
  const t = useT();
  if (!machine) return <div>{t("ci.runnerMachineUnknown")}</div>;
  return (
    <div>
      {t("ci.runnerMachine", {
        cpus: machine.logical_cpus,
        available: machine.available_memory_mib,
        total: machine.total_memory_mib,
      })}
      {machine.commit_available_mib != null &&
        " · " + t("ci.runnerCommitAvailable", { memory: machine.commit_available_mib })}
    </div>
  );
}

function RunnerClaimDetails({ job }: { job: Job }) {
  const t = useT();
  const claim = job.runner_claim;
  if (!claim) return null;
  const { machine, budget, memory_samples: samples } = claim;
  const allocation = job.allocation;
  return (
    <>
      <dt>{t("ci.runnerClaim")}</dt>
      <dd>
        <RunnerMachine machine={machine} />
        {allocation ? (
          <>
            <div>
              {t("ci.claimAllocation", {
                cpus: allocation.cpus,
                memory: allocation.vm_memory_mib,
              })}
            </div>
            <div>
              {samples
                ? t("ci.claimEstimateSamples", { memory: allocation.reserved_memory_mib, samples })
                : t("ci.claimEstimateFallback", { memory: allocation.reserved_memory_mib })}
            </div>
          </>
        ) : (
          <div>{t("ci.claimReuse")}</div>
        )}
        {budget && (
          <div>
            {t("ci.claimBudget", {
              reserve: budget.memory_reserve_mib,
              cpus: budget.remaining_cpus,
              memory: budget.remaining_memory_mib,
            })}
            {budget.remaining_commit_mib != null &&
              " · " + t("ci.claimCommit", { memory: budget.remaining_commit_mib })}
          </div>
        )}
      </dd>
    </>
  );
}

function JobResources({ job }: { job: Job }) {
  const { i18n } = useTranslation();
  const locale = i18n.resolvedLanguage ?? i18n.language;
  const t = useT();
  const duration = useDuration();
  const { resources, peak_memory_mib: host } = job;
  const guest = resources?.guest_peak_memory_mib;
  if (!resources && host == null) return null;
  return (
    <>
      <dt>{t("ci.attemptResources")}</dt>
      <dd>
        {guest != null && <div>{t("ci.guestPeakMemory", { memory: guest })}</div>}
        {host != null && <div>{t("ci.hostPeakMemory", { memory: host })}</div>}
        {resources && (
          <Table.ScrollContainer minWidth={390}>
            <Table>
              <Table.Thead>
                <Table.Tr>
                  <Table.Th scope="col">{t("ci.resourcePhase")}</Table.Th>
                  <Table.Th scope="col">{t("ci.resourceWrites")}</Table.Th>
                  <Table.Th scope="col">{t("ci.resourceCpuTime")}</Table.Th>
                  <Table.Th scope="col">{t("ci.resourceHostCpu")}</Table.Th>
                </Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {(["restore", "commands", "save"] as const).map((phase) => {
                  const {
                    disk_write_bytes: bytes,
                    cpu_time_ms: time,
                    host_cpu_average_bps: average,
                    host_cpu_peak_bps: peak,
                  } = resources[phase];
                  return (
                    <Table.Tr key={phase}>
                      <Table.Th scope="row">{t(`ci.resourcePhase.${phase}`)}</Table.Th>
                      <Table.Td
                        title={
                          bytes == null
                            ? undefined
                            : t("ci.resourceBytesExact", { bytes: bytes.toLocaleString(locale) })
                        }
                      >
                        {bytes == null ? "—" : formatBinarySize(bytes, locale)}
                      </Table.Td>
                      <Table.Td
                        title={time == null ? undefined : `${time.toLocaleString(locale)} ms`}
                      >
                        {time == null ? "—" : time < 1000 ? `${time} ms` : duration(time / 1000)}
                      </Table.Td>
                      <Table.Td>
                        {average == null || peak == null
                          ? "—"
                          : `${average / 100}% / ${peak / 100}%`}
                      </Table.Td>
                    </Table.Tr>
                  );
                })}
              </Table.Tbody>
            </Table>
          </Table.ScrollContainer>
        )}
      </dd>
    </>
  );
}

function JobActions({
  repo,
  job,
  onAttempt,
}: {
  repo: string;
  job: Job;
  onAttempt: (id: string) => void;
}) {
  const t = useT();
  const client = useQueryClient();
  const settle = () => {
    void client.invalidateQueries({ queryKey: keys.job(repo, job.id) });
    void client.invalidateQueries({ queryKey: ["repo", repo, "pull"] });
    void client.invalidateQueries({ queryKey: keys.commitChecks(repo, job.sha) });
  };
  const retry = useMutation({
    mutationFn: (selection: RunnerSelection) => api.jobs.retry(repo, job.id, selection),
    onSuccess: (j) => onAttempt(j.id),
    onSettled: settle,
  });
  const cancel = useMutation({
    mutationFn: () => api.jobs.cancel(repo, job.id),
    onSettled: settle,
  });
  return (
    <Group gap="xs" justify="flex-end">
      <RetryControls
        job={job}
        error={retry.error}
        pending={retry.isPending || cancel.isPending}
        onRetry={(selection) => {
          cancel.reset();
          retry.mutate(selection);
        }}
      />
      {cancel.isError && <ErrorMessage error={cancel.error} />}
      <Button
        size="xs"
        variant="default"
        color="danger"
        onClick={() => {
          retry.reset();
          cancel.mutate();
        }}
        disabled={cancel.isPending || retry.isPending || job.status === "completed"}
      >
        {t("ci.cancel")}
      </Button>
    </Group>
  );
}

/** One attempt of a Branvil job: status, commit, times, reason, artifacts and log. */
function JobDetails({
  repo,
  job: j,
  context,
}: {
  repo: string;
  job: Job;
  context?: PullCheckContext;
}) {
  const t = useT();
  const label = useRunnerLabel();
  const reason = useCheckReason()(j);
  return (
    <Stack gap="md">
      {j.path_skip && <PathSkipReason repo={repo} skip={j.path_skip} context={context} />}
      <dl>
        <dt>{t("ci.commit")}</dt>
        <dd>
          <Sha repo={repo} value={j.sha} />
        </dd>
        <JobAttempts repo={repo} job={j} />
        {j.runner && (
          <>
            <dt>{t("ci.runner")}</dt>
            <dd>{label(j.runner, true)}</dd>
          </>
        )}
        <RunnerClaimDetails job={j} />
        <JobResources job={j} />
        {j.finished_at && <AttemptSpaces repo={repo} id={j.id} />}
        <dt>{t("ci.started")}</dt>
        <dd>{j.started_at ? <Time value={j.started_at} /> : "—"}</dd>
        <dt>{t("ci.finished")}</dt>
        <dd>{j.finished_at ? <Time value={j.finished_at} /> : "—"}</dd>
        <dt>{t("ci.duration")}</dt>
        <dd>
          {j.started_at ? <RunTime startedAt={j.started_at} finishedAt={j.finished_at} /> : "—"}
        </dd>
        {j.reused_from && (
          <>
            <dt>{t(reusedLabel(j.reused_from))}</dt>
            <dd>
              <Link to={href.job(repo, j.reused_from.attempt_id)}>{j.reused_from.attempt_id}</Link>{" "}
              · <Sha repo={repo} value={j.reused_from.sha} />
            </dd>
          </>
        )}
        {reason && (
          <>
            <dt>{t("ci.reason")}</dt>
            <dd>{reason}</dd>
          </>
        )}
        <RetryDetails repo={repo} job={j} />
        {Object.entries(j.runner_deferrals ?? {}).map(([name, wait]) => (
          <div key={name}>
            <dt>{t("ci.runnerDeferral")}</dt>
            <dd>
              <Time value={wait.at} />
              {" · "}
              {resourceShortfallText(t, label(name), wait)}
              <RunnerMachine machine={wait.machine} />
            </dd>
          </div>
        ))}
        {j.runner_recovery && (
          <>
            <dt>{t("ci.runnerChange")}</dt>
            <dd>
              <RunnerRecoveryLink repo={repo} recovery={j.runner_recovery} />
            </dd>
          </>
        )}
        <dt>{t("ci.artifacts")}</dt>
        <dd>
          {j.artifact_names.length === 0 ? (
            <Text span size="sm" c="dimmed">
              {t("ci.noArtifacts")}
            </Text>
          ) : (
            <Group gap="sm">
              {j.artifact_names.map((n) => (
                <Anchor key={n} href={api.jobs.artifactUrl(repo, j.sha, n)} download size="sm">
                  {n}
                </Anchor>
              ))}
            </Group>
          )}
        </dd>
      </dl>
      <Link to={href.testFailures(repo)}>{t("ci.testFailures")}</Link>
      <LogViewer repo={repo} attemptId={j.id} />
    </Stack>
  );
}

function CheckSummary({
  repo,
  check,
  context,
}: {
  repo: string;
  check: Check;
  context?: PullCheckContext;
}) {
  const t = useT();
  const label = useRunnerLabel();
  const reason = useCheckReason()(check);
  return (
    <>
      {check.runner && (
        <Text size="sm">
          {t("ci.runner")}: {label(check.runner, true)}
        </Text>
      )}
      {reason && (
        <Text size="sm">
          {t("ci.reason")}: {reason}
        </Text>
      )}
      {check.runner_recovery && <RunnerRecoveryLink repo={repo} recovery={check.runner_recovery} />}
      {check.reused_from && (
        <Text size="sm">
          <Link to={href.job(repo, check.reused_from.attempt_id)}>
            {t(reusedLabel(check.reused_from))}
          </Link>
          {" · "}
          <Sha repo={repo} value={check.reused_from.sha} />
        </Text>
      )}
      {check.path_skip && <PathSkipReason repo={repo} skip={check.path_skip} context={context} />}
    </>
  );
}

/** The drawer of one check: a Branvil job, or a check of the upstream host. */
export function CheckDrawer({
  repo,
  check,
  context,
  onClose,
}: {
  repo: string;
  context?: PullCheckContext;
  check: CheckTarget | null;
  onClose: () => void;
}) {
  const t = useT();
  const [attempt, setAttempt] = useState<string | null>(null);
  const attemptId = attempt ?? check?.attemptId ?? "";
  const summary = check?.summary;
  const job = useJob(repo, attemptId, !!attemptId && !summary);
  const close = () => {
    setAttempt(null);
    onClose();
  };
  const title = summary ? (
    <Group gap="xs" component="span">
      <Text span style={{ overflowWrap: "anywhere" }}>
        {summary.name}
      </Text>
      <CheckStatusBadge
        status={summary.status}
        conclusion={summary.conclusion}
        path_skip={summary.path_skip}
      />
    </Group>
  ) : job.data ? (
    <Group gap="xs" component="span">
      {job.data.job}
      <Text span c="dimmed">
        #{job.data.attempt}
      </Text>
      <CheckStatusBadge
        status={job.data.status}
        conclusion={job.data.conclusion}
        path_skip={job.data.path_skip}
      />
    </Group>
  ) : (
    t("pull.checks")
  );
  return (
    <Drawer.Root opened={check !== null} onClose={close} position="right" size={780}>
      <Drawer.Overlay />
      <Drawer.Content>
        <Drawer.Header style={{ gap: "var(--mantine-spacing-xs)", flexWrap: "wrap" }}>
          <Drawer.Title style={{ flex: 1, minWidth: "min(12rem, 100%)", overflowWrap: "anywhere" }}>
            {title}
          </Drawer.Title>
          {!summary && job.data && (
            <JobActions key={attemptId} repo={repo} job={job.data} onAttempt={setAttempt} />
          )}
          <Drawer.CloseButton aria-label={t("common.close")} />
        </Drawer.Header>
        <Drawer.Body>
          {check &&
            (summary ? (
              <Stack gap="md">
                <CheckSummary repo={repo} check={summary} context={context} />
                {isHosted(summary) && (
                  <LogViewer
                    repo={repo}
                    attemptId={attemptId}
                    action={
                      summary.details_url && (
                        <Anchor
                          href={summary.details_url}
                          target="_blank"
                          rel="noopener noreferrer"
                          size="sm"
                        >
                          <Group gap={4}>
                            {t("ci.openOnHost")}
                            <ExternalLink size={14} />
                          </Group>
                        </Anchor>
                      )
                    }
                  />
                )}
              </Stack>
            ) : job.isPending ? (
              <Loading />
            ) : job.isError ? (
              <ErrorMessage error={job.error} />
            ) : (
              <JobDetails repo={repo} job={job.data} context={context} />
            ))}
        </Drawer.Body>
      </Drawer.Content>
    </Drawer.Root>
  );
}

/** What a check row asks the drawer to show. */
export type CheckTarget = { attemptId: string; summary?: Check };

export const drawerTarget = (c: Check): CheckTarget => ({
  attemptId: c.attempt_id ?? "",
  summary: !c.attempt_id || isHosted(c) ? c : undefined,
});
