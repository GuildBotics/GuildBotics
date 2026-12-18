import { PullStateIcon } from "./PullStateBadge";
import {
  href,
  LANDING_ACTION_FRAGMENT,
  LANDING_CONDITIONS_FRAGMENT,
  PULL_CHECKS_FRAGMENT,
  REVIEW_FORM_FRAGMENT,
} from "../../router/routes";
import { workspacePath } from "../../../api/client";
import { Button, Card, Group, Stack, Text, VisuallyHidden } from "@mantine/core";
import {
  Check,
  CircleCheck,
  CircleDashed,
  CircleX,
  Cloud,
  ExternalLink,
  Hand,
  GitBranch,
  GitMerge,
  ListChecks,
  X,
} from "lucide-react";
import type { CSSProperties, ReactNode } from "react";
import { Header } from "../../../ui/Header";
import type {
  Check as PullCheck,
  LandingCondition,
  PullRequest,
  Repository,
} from "../../api/types";
import { useT, type MessageKey } from "../../i18n";
import { StateBadge } from "../../components/common";
import { useChecks } from "../../query/hooks";
import { baseFailureForPull, BaseFailureDetails } from "./Checks";

export type CheckState =
  | "checking"
  | "check.missing"
  | "check.running"
  | "check.pathsSkipped"
  | "check.postMergeSkipped"
  | "check.success"
  | "check.failure";
const satisfied = (state: CheckState) =>
  state === "check.success" || state === "check.pathsSkipped" || state === "check.postMergeSkipped";

/** Each required check on this head, as check_landable reads it: real success or a service path selection. */
export function useRequiredChecks(
  pull: PullRequest,
  required: string[],
  load = true,
  checksRepo = pull.repository,
): { name: string; state: CheckState }[] {
  const query = useChecks(checksRepo, pull.number, load && required.length > 0);
  const current = !query.isError && query.data?.head_sha === pull.head_sha ? query.data : undefined;
  return required.map((name) => {
    const c = current?.checks.find((check) => check.name === name);
    const state: CheckState = !current
      ? "checking"
      : !c
        ? "check.missing"
        : c.status !== "completed"
          ? "check.running"
          : c.conclusion === "success"
            ? "check.success"
            : c.conclusion === "skipped" && c.path_skip
              ? c.path_skip.reason === "post_merge"
                ? "check.postMergeSkipped"
                : "check.pathsSkipped"
              : "check.failure";
    return { name, state };
  });
}

export type Stop = "conditions" | "host" | "merge" | "base";
export type Mark = "now" | "turn" | "failed";
export function whereabouts(
  pull: PullRequest,
  repo: Repository,
  personNeeded: boolean,
): { stops: Stop[]; at: Stop; mark: Mark } {
  const publishes = repo.upstream && pull.base === repo.default_branch;
  const stops: Stop[] = publishes
    ? ["conditions", "host", "merge", "base"]
    : ["conditions", "merge", "base"];
  const next = pull.landing?.next ?? "conditions";
  const at = next.includes("following")
    ? "base"
    : ["owner_merge_host", "owner_merge", "auto_merge"].includes(next)
      ? "merge"
      : next === "conditions"
        ? "conditions"
        : publishes
          ? "host"
          : "merge";
  return {
    stops,
    at,
    mark:
      next.startsWith("owner_fix") || next === "host_closed"
        ? "failed"
        : next.startsWith("owner_") || personNeeded
          ? "turn"
          : "now",
  };
}
const stopIcons = { conditions: ListChecks, host: Cloud, merge: GitMerge, base: GitBranch };
const markColors = {
  now: "var(--color-brand)",
  turn: "var(--color-warning-text)",
  failed: "var(--color-danger-text)",
};
const blockerName = (code: string) => `landing.blocker.${code}` as MessageKey;

function useBlockerDetails(pull: PullRequest, load = true, checksRepo = pull.repository) {
  const t = useT();
  const blockers = pull.landing?.blockers ?? [];
  const jobs = blockers.find((b) => b.code === "head_checks")?.jobs ?? [];
  const checks = useRequiredChecks(pull, jobs, load, checksRepo);
  return blockers.map((b) => {
    switch (b.code) {
      case "head_checks":
        return checks.length
          ? checks.map(
              (c) =>
                `${c.name} · ${t(c.state === "checking" || satisfied(c.state) ? "landing.check.checking" : `landing.${c.state}`)}`,
            )
          : [t("landing.detail.head_checks")];
      case "held":
        return b.held
          ? [
              t(b.held.assignee ? "landing.held" : "landing.heldUnassigned", {
                number: b.held.number,
                name: b.held.assignee ?? "",
              }),
            ]
          : [];
      case "base_checks_failed":
        return [b.jobs.join(", ")];
      case "required_removal":
        return b.jobs.map((name) => t("landing.requiredRemoval", { name }));
      case "approvals":
        return [t("merge.approvals", { count: b.count!, required: b.required! })];
      case "unanswered":
        return [t("landing.unanswered")];
      case "conflict":
        if (pull.diff_error) return [t("pull.noMergeBaseShort")];
        return [t("landing.detail.conflict", { files: b.files.join(", ") })];
      case "host_failed":
        return [t("landing.detail.host_failed", { jobs: b.jobs.join(", ") })];
      default:
        return [t(`landing.detail.${b.code}` as MessageKey)];
    }
  });
}

/** Conditions that failed rather than wait for something to happen. */
const FAILED_CONDITIONS = new Set(["conflict", "host_failed", "base_checks_failed", "held"]);
const conditionIcons = { met: CircleCheck, unmet: CircleDashed, failed: CircleX };

/** One landing condition: whether it is met, its name, and what to see or do about it. */
function Condition({
  state,
  title,
  children,
  action,
}: {
  state?: "met" | "unmet" | "failed";
  title: string;
  children?: ReactNode;
  action?: ReactNode;
}) {
  const t = useT();
  const Icon = state && conditionIcons[state];
  return (
    <li className="condition" data-state={state}>
      {Icon && (
        <Icon
          size={16}
          className="condition-icon"
          role="img"
          aria-label={t(state === "met" ? "landing.condition.met" : "landing.condition.unmet")}
        />
      )}
      <Stack gap={2} miw={0} align="flex-start" className="condition-body">
        <Text size="sm">{title}</Text>
        {children}
        {action && (
          <Group gap="xs" className="condition-actions">
            {action}
          </Group>
        )}
      </Stack>
    </li>
  );
}

export function LandingJourney({
  pull,
  repo,
  readyAction,
  closeAction,
  checksRepo = pull.repository,
  reviewers,
  onOpenFiles,
  onOpenCheck,
}: {
  pull: PullRequest;
  repo: Repository;
  readyAction?: ReactNode;
  /** Closes the pull request where a condition or the next step asks for it. */
  closeAction?: ReactNode;
  checksRepo?: string;
  /** Shown in the approvals condition, where approvals are counted. */
  reviewers?: ReactNode;
  onOpenFiles?: (path: string | null) => void;
  onOpenCheck?: (check: PullCheck) => void;
}) {
  const t = useT();
  const l = pull.landing;
  const checkQuery = useChecks(checksRepo, pull.number);
  const current =
    !checkQuery.isError && checkQuery.data?.head_sha === pull.head_sha
      ? checkQuery.data
      : undefined;
  const { failure: baseFailure, matchesBlocker } = baseFailureForPull(pull, current);
  const blockers = l?.blockers ?? [];
  const details = useBlockerDetails(pull, true, checksRepo);
  const headChecks = useRequiredChecks(
    pull,
    blockers.find((b) => b.code === "head_checks")?.jobs ?? [],
    true,
    checksRepo,
  );
  const headChecksFailed = headChecks.some((c) => c.state === "check.failure");
  // However many checks are left, the condition counts them by state; the checks card lists them.
  const headChecksSummary = (
    ["check.failure", "check.missing", "check.running", "checking"] as const
  )
    .map((state) => ({
      state,
      count: headChecks.filter(
        (c) => (c.state === "checking" || satisfied(c.state) ? "checking" : c.state) === state,
      ).length,
    }))
    .filter(({ count }) => count > 0)
    .map(({ state, count }) =>
      t("landing.checkCount", {
        count,
        state: t(state === "checking" ? "landing.check.checking" : `landing.${state}`),
      }),
    )
    .join(" · ");
  const failed = (code: string) =>
    FAILED_CONDITIONS.has(code) || (code === "head_checks" && headChecksFailed);
  const showReviewersApart =
    !!reviewers &&
    !blockers.some((b) => b.code === "approvals") &&
    !l?.met.some((m) => m.code === "approvals");
  const { stops, at, mark } = whereabouts(pull, repo, pull.unanswered.length > 0);
  const HeadingIcon = mark === "failed" ? X : stopIcons[at];
  const currentChecks = current?.checks ?? [];
  const met = l?.met ?? [];
  const reviewLink = (
    <Button component="a" href={`#${REVIEW_FORM_FRAGMENT}`} size="compact-xs" variant="default">
      {t("landing.writeReview")}
    </Button>
  );
  const checksLink = (
    <Button component="a" href={`#${PULL_CHECKS_FRAGMENT}`} size="compact-xs" variant="default">
      {t("landing.viewChecks")}
    </Button>
  );
  const publishes = !!repo.upstream && pull.base === repo.default_branch;
  const landingLink = (
    <Button component="a" href={`#${LANDING_ACTION_FRAGMENT}`} size="compact-xs" variant="default">
      {publishes ? t("publish.title", { host: repo.upstream?.host ?? "" }) : t("merge.title")}
    </Button>
  );
  const hostUrl = l?.host_url ?? pull.upstream?.url;
  // Merging on the host is the owner's one step left, so it is the card's main button.
  const mergeOnHost = l?.next === "owner_merge_host";
  const hostLink = hostUrl && (
    <Button
      component="a"
      href={hostUrl}
      target="_blank"
      rel="noopener noreferrer"
      size={mergeOnHost ? "sm" : "compact-xs"}
      variant={mergeOnHost ? "filled" : "default"}
      rightSection={mergeOnHost && <ExternalLink size={14} aria-hidden="true" />}
    >
      {mergeOnHost
        ? t("landing.mergeOnHost", { host: repo.upstream?.host ?? "" })
        : t("landing.action")}
    </Button>
  );
  const unanswered = pull.unanswered.map((u) => (
    <Button
      component="a"
      key={u.id}
      href={`#${encodeURIComponent(u.id)}`}
      size="compact-xs"
      variant="default"
    >
      {t(`landing.statement.${u.kind}`, { author: u.author })}
    </Button>
  ));
  const repoSettingsLink = (
    <Button
      component="a"
      href={href.repoSettings(pull.repository)}
      size="compact-xs"
      variant="default"
    >
      {t("landing.repositorySettings")}
    </Button>
  );

  const blockerAction = ({ code, jobs, files }: LandingCondition) => {
    switch (code) {
      case "draft":
        return readyAction;
      case "approvals":
      case "required_removal":
        return reviewLink;
      case "unanswered":
        return unanswered;
      case "head_checks": {
        const failedChecks = currentChecks.filter(
          (c) =>
            jobs.includes(c.name) &&
            c.attempt_id &&
            c.status === "completed" &&
            c.conclusion !== "success" &&
            !(c.conclusion === "skipped" && c.path_skip),
        );
        return (
          <>
            {checksLink}
            {onOpenCheck &&
              failedChecks.map((c) => (
                <Button
                  key={c.name}
                  size="compact-xs"
                  variant="default"
                  onClick={() => onOpenCheck(c)}
                >
                  {t("ci.open", { name: c.name })}
                </Button>
              ))}
          </>
        );
      }
      case "conflict":
        return (
          onOpenFiles && (
            <Button
              size="compact-xs"
              variant="default"
              onClick={() => onOpenFiles(files.length === 1 ? files[0]! : null)}
            >
              {t("landing.viewFiles")}
            </Button>
          )
        );
      case "already_in_base":
        return closeAction;
      case "public_text_missing":
      case "public_text_hub_links":
        return landingLink;
      case "publish_requirements":
        return (
          <Button
            component="a"
            href={`${workspacePath(pull.repository.split("/")[0]!)}/setup?section=members`}
            size="compact-xs"
            variant="default"
          >
            {t("landing.memberSettings")}
          </Button>
        );
      case "host_failed":
        return hostLink || checksLink;
      default:
        return null;
    }
  };

  const showUnanswered = !blockers.some((b) => b.code === "unanswered") && unanswered.length > 0;
  const showHost =
    hostLink && l && ["owner_merge_host", "host_closed", "host_checks"].includes(l.next);
  const showLanding = l && ["owner_publish", "owner_merge", "owner_fix_auto"].includes(l.next);
  return (
    <Card p="lg" component="section" aria-label={t("landing.journey", { base: pull.base })}>
      <Stack gap="sm">
        <Header
          order={4}
          grow
          title={
            <span
              className="landing-heading"
              style={{ color: mark === "now" ? undefined : markColors[mark] }}
            >
              <HeadingIcon size={18} color={markColors[mark]} aria-hidden="true" />
              {!l || l.next === "conditions"
                ? t("landing.missing")
                : t(`landing.next.${l.next}`, { host: repo.upstream?.host ?? "", base: pull.base })}
            </span>
          }
        />
        {l?.next_detail && (
          <Text size="sm" style={{ overflowWrap: "anywhere" }}>
            {l.next_detail}
          </Text>
        )}
        {!blockers.some((b) => b.code === "draft") && readyAction && (
          <Stack gap="xxs" align="flex-start">
            <Text size="sm">{t("landing.detail.draft")}</Text>
            {readyAction}
          </Stack>
        )}
        {(showUnanswered ||
          showHost ||
          l?.next === "host_closed" ||
          l?.next === "owner_fix_following" ||
          showLanding) && (
          <Group gap="xs">
            {showUnanswered && unanswered}
            {showHost && hostLink}
            {l?.next === "host_closed" && closeAction}
            {l?.next === "owner_fix_following" && repoSettingsLink}
            {showLanding && landingLink}
          </Group>
        )}
        <ol className="journey">
          {stops.map((stop, index) => {
            const state = index < stops.indexOf(at) ? "done" : stop === at ? mark : "todo";
            const Icon =
              state === "done"
                ? Check
                : state === "failed"
                  ? X
                  : state === "turn"
                    ? Hand
                    : stopIcons[stop];
            return (
              <li
                key={stop}
                className="journey-stop"
                data-stop={stop}
                data-state={state}
                aria-current={stop === at ? "step" : undefined}
              >
                <span className="journey-dot" aria-hidden="true">
                  <Icon size={16} />
                </span>
                {stop === "host"
                  ? repo.upstream?.host
                  : stop === "base"
                    ? pull.base
                    : t(`landing.stop.${stop}`)}
                {stop === "conditions" && l && (
                  <span className="journey-count">
                    <span aria-hidden="true">
                      {met.length} / {met.length + blockers.length}
                    </span>
                    <VisuallyHidden>
                      {t("landing.conditionsMet", {
                        count: met.length,
                        total: met.length + blockers.length,
                      })}
                    </VisuallyHidden>
                  </span>
                )}
              </li>
            );
          })}
        </ol>
        {/* The conditions hang from their stop, so they don't read as notes on the other stops. */}
        <section
          className="conditions"
          id={LANDING_CONDITIONS_FRAGMENT}
          tabIndex={-1}
          role="group"
          aria-label={t("landing.stop.conditions")}
          style={{ "--stop-center": `${50 / stops.length}%` } as CSSProperties}
        >
          {/* What is left reads on its own row, apart from what is done. */}
          {(blockers.length > 0 || showReviewersApart) && (
            <ul className="condition-row">
              {blockers.map((b, i) => {
                const failure =
                  b.code === "base_checks_failed" && matchesBlocker ? baseFailure : undefined;
                const repair = b.held ?? failure?.repair;
                const showRepair =
                  repair &&
                  (b.code !== "base_checks_failed" ||
                    !blockers.some(
                      (other) => other.code === "held" && other.held?.number === repair.number,
                    ));
                const action = blockerAction(b);
                return (
                  <Condition
                    key={b.code}
                    state={failed(b.code) ? "failed" : "unmet"}
                    title={
                      b.code === "approvals"
                        ? t("merge.approvals", { count: b.count!, required: b.required! })
                        : b.code === "base_checks_failed"
                          ? t("pull.baseFailure", { base: pull.base })
                          : t(blockerName(b.code))
                    }
                    action={
                      (action || showRepair) && (
                        <>
                          {action}
                          {showRepair && (
                            <Button
                              component="a"
                              href={href.ticket(pull.repository, String(repair.number))}
                              size="compact-xs"
                              variant="default"
                            >
                              {t("landing.repairLink", { number: repair.number })}
                            </Button>
                          )}
                        </>
                      )
                    }
                  >
                    {failure ? (
                      <BaseFailureDetails repo={pull.repository} failure={failure} />
                    ) : (
                      b.code !== "approvals" &&
                      (b.code === "head_checks" && headChecksSummary
                        ? [headChecksSummary]
                        : details[i]
                      )?.map((text, j) => (
                        <Text key={j} size="xs" c="dimmed" style={{ overflowWrap: "anywhere" }}>
                          {text}
                        </Text>
                      ))
                    )}
                    {b.code === "approvals" && reviewers}
                    {b.code === "held" && b.held && l?.host_url && (
                      <Text size="xs">
                        {t("landing.heldPublished", { host: repo.upstream?.host ?? "" })}
                      </Text>
                    )}
                  </Condition>
                );
              })}
              {showReviewersApart && (
                <Condition title={t("landing.met.approvals")}>{reviewers}</Condition>
              )}
            </ul>
          )}
          {met.length > 0 && (
            <ul className="condition-row">
              {met.map((m) => (
                <Condition
                  key={m.code}
                  state="met"
                  title={
                    m.code === "approvals" && m.required
                      ? t("merge.approvals", { count: m.count!, required: m.required })
                      : t(`landing.met.${m.code}` as MessageKey)
                  }
                >
                  {m.code === "approvals" && reviewers}
                </Condition>
              ))}
            </ul>
          )}
        </section>
      </Stack>
    </Card>
  );
}
export function JourneyBadge({
  pull,
  repo,
  load,
}: {
  pull: PullRequest;
  repo: Repository;
  load: boolean;
}) {
  const t = useT();
  const l = pull.landing;
  const details = useBlockerDetails(pull, load);
  const unmet = l?.next === "conditions" ? l.blockers : [];
  const text =
    !l || l.next === "conditions"
      ? t("landing.badge.conditions")
      : t(`landing.badge.${l.next}`, { host: repo.upstream?.host ?? "", base: pull.base });
  const title = details.flat().join(" / ");
  const color =
    l?.next === "conditions" && l.blockers[0]?.code === "held"
      ? "warning"
      : l?.next === "conditions"
        ? l.blockers.some((b) => b.code === "conflict" || b.code === "host_failed")
          ? "danger"
          : "neutral"
        : l && ["owner_fix_auto", "owner_fix_following"].includes(l.next)
          ? "danger"
          : l && ["owner_publish", "owner_merge_host", "owner_merge"].includes(l.next)
            ? "warning"
            : "neutral";
  const badge = (
    <StateBadge tone={color} title={title} leftSection={<PullStateIcon state="open" />}>
      {pull.base === repo.default_branch ? text : `${pull.base} · ${text}`}
    </StateBadge>
  );
  if (!unmet.length) return badge;
  return (
    <Stack component="span" gap={2} align="flex-start">
      {badge}
      <Text span c="dimmed" truncate size="xs" className="unmet-requirements" title={title}>
        {unmet.map((b) => t(blockerName(b.code))).join(t("landing.badge.and"))}
      </Text>
    </Stack>
  );
}
