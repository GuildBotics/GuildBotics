import { DisclosureRow, DisclosureButton } from "../ui/Disclosure";
import { Group, Stack, Table, Text, Tooltip } from "@mantine/core";
import type { TFunction } from "i18next";

import { Fragment, useId, useState, type CSSProperties, type ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import {
  memberAvatarUrl,
  type CliAgentUsage,
  type CliAgentUsageResponse,
  type MemberRateLimit,
  type TeamSummary,
} from "../api/client";
import {
  HUB_MACHINE,
  useMemberCliAgentLabel,
  useMemberCliAgentLastTurn,
  useMemberCliAgentUsage,
} from "../cliAgent";

import {
  ErrorMessage,
  MemberAvatar,
  shownName,
  StateBadge,
  Time,
} from "../repository/components/common";
import { machineRows, useMachines } from "../repository/machines";
import { useRunnerLabel } from "../repository/query/hooks";
import { Heading } from "../ui/Header";

type Member = TeamSummary["members"][number];

// A shared weekly reset identifies a subscription even when the readings
// differ. Without one, keep the machine separate.
function claudeReadings(machines: NonNullable<CliAgentUsageResponse["machines"]>) {
  const readings = new Map<string, { machine: string; usage: CliAgentUsage }>();
  for (const { machine, usage } of machines) {
    if (!usage) continue;
    const reset = usage.windows.find((w) => w.window === "week")?.resets_at;
    const key = reset || machine;
    const previous = readings.get(key);
    if (!previous || Date.parse(usage.checked_at) > Date.parse(previous.usage.checked_at)) {
      readings.set(key, { machine, usage });
    }
  }
  return [...readings.values()];
}

export function MemberCell({
  member,
  observedLimit,
  ticketLoadError,
  children,
}: {
  member: Member;
  observedLimit?: MemberRateLimit;
  ticketLoadError?: string;
  children: ReactNode;
}) {
  const { t } = useTranslation();
  const detailsId = useId();
  const [expanded, setExpanded] = useState(false);
  const cli = useMemberCliAgentLabel(member.person_id, true);
  const turn = useMemberCliAgentLastTurn(member.person_id, true);
  const usage = useMemberCliAgentUsage(member.person_id, true);
  const name = shownName(member.name);
  const agent = [cli, turn?.model, turn?.effort].filter(Boolean).join(" · ");
  const readings = usage?.machines && claudeReadings(usage.machines);
  const label = useRunnerLabel();
  const machines = useMachines(30000, !!readings?.length).data;
  const rows = machines ? machineRows(machines, [], label) : [];
  const readingTitle = (name: string, sample: CliAgentUsage) => {
    const row = rows.find((r) => (r.hub ? name === HUB_MACHINE : r.machine?.runner === name));
    const display = row?.name || label(name);
    const title =
      display !== name ? display : name === HUB_MACHINE ? t("memberStatus.usage.hub") : "";
    return [title, usageReadingStatus(sample, false, true, t)].filter(Boolean).join(" · ");
  };
  const guide = (
    <Text size="xs" c="dimmed">
      {t("memberStatus.usage.claudeGuide")}
    </Text>
  );
  const reading = usage?.usage;
  const current = usage?.check?.status !== "failed";
  const resets =
    current && reading?.agent === "codex" && reading.reset_credits?.available_count
      ? reading.reset_credits
      : null;
  const refreshing = usage?.refreshing ?? false;
  const limit = reading && current ? rateLimitFromUsage(reading) : observedLimit;
  const status = limit
    ? [t("memberStatus.rateLimit"), formatRateLimitReset(limit)].filter(Boolean).join(" ")
    : reading && (!current || refreshing)
      ? usageReadingStatus(reading, refreshing, current, t)
      : "";

  return (
    <>
      <DisclosureRow
        className={`list-row member-status-cols member-status-row${expanded ? " member-status-open" : ""}`}
        role="row"
      >
        <div role="rowheader" aria-label={name}>
          <Group gap="xs" wrap="nowrap" align="flex-start">
            <DisclosureButton
              mt={5}
              label={name}
              open={expanded}
              controls={detailsId}
              onToggle={() => setExpanded(!expanded)}
            />
            <MemberAvatar
              name={name}
              kind="agent"
              size={32}
              avatarUrl={memberAvatarUrl(member.person_id)}
            />
            <div className="member-status-info">
              <span className="list-line">{name}</span>
              {agent && (
                <Text size="xs" c="dimmed" truncate>
                  {agent}
                </Text>
              )}
            </div>
          </Group>
          <div className="member-status-readings">
            {limit ? (
              <div role="status">
                <StateBadge tone="warning" title={status}>
                  {status}
                </StateBadge>
              </div>
            ) : (
              status && (
                <Text size="xs" c="dimmed" truncate role="status">
                  {status}
                </Text>
              )
            )}
            {readings?.length === 0 && guide}
            {readings?.map(({ machine, usage: sample }) => (
              <Fragment key={machine}>
                <Text size="xs" c="dimmed" truncate>
                  {readingTitle(machine, sample)}
                </Text>
                <MemberUsageMeters usage={sample} current refreshing={false} />
              </Fragment>
            ))}
            {reading && (
              <MemberUsageMeters usage={reading} current={current} refreshing={refreshing} />
            )}
            {resets && (
              <Text size="xs" c="dimmed" truncate>
                {t("memberStatus.resets.count", { count: resets.available_count })}
              </Text>
            )}
          </div>
        </div>
        {children}
      </DisclosureRow>
      {/* The row above stays as it was; the details are added right under it, in a frame. */}
      <div
        className="member-status-details member-status-open"
        role="row"
        hidden={!expanded}
        id={detailsId}
      >
        {expanded && (
          <div role="cell" aria-colspan={4}>
            <div className="member-status-panel">
              {(agent || reading) && (
                <Text size="xs" c="dimmed" style={{ overflowWrap: "anywhere" }}>
                  {[agent, reading && usageReadingStatus(reading, refreshing, current, t)]
                    .filter(Boolean)
                    .join(" · ")}
                </Text>
              )}
              {readings?.length === 0 && guide}
              {readings?.map(({ machine, usage: sample }) => (
                <Stack gap="xxs" key={machine}>
                  <Text size="sm" fw={500} style={{ overflowWrap: "anywhere" }}>
                    {readingTitle(machine, sample)}
                  </Text>
                  <MemberUsageTable usage={sample} current />
                </Stack>
              ))}
              {ticketLoadError && <ErrorMessage message={ticketLoadError} />}
              {reading && (reading.windows.length > 0 || resets) && (
                <div className="member-status-panel-sections">
                  {reading.windows.length > 0 && (
                    <MemberUsageTable usage={reading} current={current} />
                  )}
                  {resets && <MemberResetCredits resets={resets} />}
                </div>
              )}
            </div>
          </div>
        )}
      </div>
    </>
  );
}

function MemberResetCredits({ resets }: { resets: NonNullable<CliAgentUsage["reset_credits"]> }) {
  const { t } = useTranslation();
  const remaining = resets.available_count - resets.credits.length;
  return (
    <Stack gap="xxs">
      <Heading order={5}>{t("memberStatus.resets.title")}</Heading>
      {resets.credits.length > 0 && (
        <Stack component="ul" role="list" gap="xxs" p={0} m={0} style={{ listStyleType: "none" }}>
          {resets.credits.map((credit) => (
            <Text component="li" key={credit.id} size="sm" style={{ overflowWrap: "anywhere" }}>
              {credit.expires_at ? (
                <Trans
                  t={t}
                  i18nKey="memberStatus.resets.expires"
                  components={{ date: <Time value={credit.expires_at} /> }}
                />
              ) : (
                t("memberStatus.resets.noExpiry")
              )}
              {" · "}
              {credit.title || t(`memberStatus.resets.type.${credit.reset_type}`)}
            </Text>
          ))}
        </Stack>
      )}
      {remaining > 0 && (
        <Text size="xs" c="dimmed">
          {t("memberStatus.resets.more", { count: remaining })}
        </Text>
      )}
    </Stack>
  );
}

function formatShortTimestamp(iso: string): string {
  return new Date(iso).toLocaleString([], {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

const MS_PER_DAY = 24 * 60 * 60 * 1000;

// The member cell is narrow, so the inline reset drops whichever half is
// redundant: a reset less than 24 hours away shows the time, later resets
// the date. Calendar day is the wrong cut — a 5h window that crosses
// midnight is still soon, and the time is what you need. The full timestamp
// stays in the row tooltip.
export function formatCompactReset(iso: string, now: Date = new Date()): string {
  const date = new Date(iso);
  const remainingMs = date.getTime() - now.getTime();
  if (Number.isFinite(remainingMs) && remainingMs >= 0 && remainingMs < MS_PER_DAY) {
    return date.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }
  return date.toLocaleDateString([], { month: "numeric", day: "numeric" });
}

function formatRateLimitReset(rateLimit: MemberRateLimit): string {
  if (rateLimit.retry_after_at) {
    return formatShortTimestamp(rateLimit.retry_after_at);
  }
  return rateLimit.retry_after_text;
}

// Translate a measured usage snapshot into the badge shape: active only while
// the provider reports the limit as reached, resetting at the earliest reset
// of an exhausted window.
export function rateLimitFromUsage(usage: CliAgentUsage): MemberRateLimit | null {
  if (!usage.limit_reached) {
    return null;
  }
  const exhausted = usage.windows.filter(
    (window) => window.used_percent >= 100 && window.resets_at,
  );
  const candidates = exhausted.length
    ? exhausted
    : usage.windows.filter((window) => window.resets_at);
  const retryAfterAt = candidates.map((window) => window.resets_at).sort()[0] ?? "";
  return { retry_after_at: retryAfterAt, retry_after_text: "" };
}

// The provider decides which budgets exist (e.g. a plan may have only a
// weekly window, reported as "primary"), so the label comes solely from the
// window duration — never guessed from the window name.
function usageWindowLabel(window: CliAgentUsage["windows"][number], t: TFunction): string {
  const minutes = window.window_minutes ?? 0;
  if (minutes >= 7 * 24 * 60) {
    return t("memberStatus.usage.weeks", { count: Math.round(minutes / (7 * 24 * 60)) });
  }
  if (minutes >= 24 * 60) {
    return t("memberStatus.usage.days", { count: Math.round(minutes / (24 * 60)) });
  }
  if (minutes > 0) {
    return minutes >= 60
      ? t("memberStatus.usage.hours", { count: Math.round(minutes / 60) })
      : t("memberStatus.usage.minutes", { count: minutes });
  }
  return "";
}

// The window's display name: the duration ("5h", "1w") plus the provider's
// qualifier when one exists (e.g. a per-model budget's model name).
function usageWindowName(window: CliAgentUsage["windows"][number], t: TFunction): string {
  return [usageWindowLabel(window, t), window.label].filter(Boolean).join(" ");
}

// Where the usage observation sits inside the reset period, as a percent
// clamped to 0-100. Both sides of the pace comparison use the same instant
// (checked_at). Null when the provider does not report a complete period:
// the duration label is never used to synthesize one.
export function usageWindowElapsedPercent(
  window: CliAgentUsage["windows"][number],
  checkedAt: string,
): number | null {
  const resetMs = new Date(window.resets_at).getTime();
  const checkedMs = new Date(checkedAt).getTime();
  const windowMs = (window.window_minutes ?? 0) * 60_000;
  if (!Number.isFinite(resetMs) || !Number.isFinite(checkedMs) || windowMs <= 0) {
    return null;
  }
  const elapsed = ((checkedMs - (resetMs - windowMs)) / windowMs) * 100;
  return Math.max(0, Math.min(100, Math.round(elapsed)));
}

// The tooltip wording: used share, elapsed share and pace, followed by the
// full reset timestamp.
function usageWindowDetail(
  window: CliAgentUsage["windows"][number],
  percent: number,
  elapsed: number | null,
  t: TFunction,
): string {
  const parts = [t("memberStatus.usage.used", { percent })];
  if (elapsed !== null) {
    parts.push(
      t("memberStatus.usage.elapsed", { percent: elapsed }),
      usagePace(percent, elapsed, t),
    );
  }
  if (window.resets_at) {
    parts.push(t("memberStatus.usage.resets", { reset: formatShortTimestamp(window.resets_at) }));
  }
  return parts.join(" · ");
}

// The pace: the elapsed share minus the used share, in points of the
// displayed (rounded) values.
function usagePace(percent: number, elapsed: number, t: TFunction): string {
  const headroom = elapsed - percent;
  return headroom === 0
    ? t("memberStatus.usage.onPace")
    : t(headroom > 0 ? "memberStatus.usage.headroom" : "memberStatus.usage.over", {
        points: Math.abs(headroom),
      });
}

// When the reading was taken, and whether a newer one is coming or the last
// attempt failed, so an old reading never passes for a current one.
function usageReadingStatus(
  usage: CliAgentUsage,
  refreshing: boolean,
  current: boolean,
  t: TFunction,
): string {
  const time = usage.checked_at ? formatShortTimestamp(usage.checked_at) : "";
  const key = refreshing ? "refreshing" : current ? "checkedAt" : "refreshFailed";
  return t(`memberStatus.usage.${key}`, { time });
}

// The row's summary: the single most used period, its bar, and a short value.
function MemberUsageMeters({
  usage,
  refreshing,
  current,
}: {
  usage: CliAgentUsage;
  refreshing: boolean;
  current: boolean;
}) {
  const { t } = useTranslation();
  if (usage.windows.length === 0) {
    return null;
  }
  const window = usage.windows.reduce((highest, candidate) =>
    candidate.used_percent > highest.used_percent ? candidate : highest,
  );
  const status = usageReadingStatus(usage, refreshing, current, t);
  const percent = usagePercent(window);
  const elapsed = usageWindowElapsedPercent(window, usage.checked_at);
  const label = usageWindowName(window, t);
  const reset = window.resets_at ? formatCompactReset(window.resets_at) : "";
  const title = [label, usageWindowDetail(window, percent, elapsed, t), status]
    .filter(Boolean)
    .join(" · ");
  return (
    <div
      className={`member-status-usage${usageLevelClass(percent)}${current ? "" : " member-status-usage-previous"}`}
    >
      {label ? (
        <span className="member-status-usage-window" title={title}>
          {label}
        </span>
      ) : null}
      {/* A native title never shows on keyboard focus, so focus gets the
          same text through a tooltip; hover keeps the native one. */}
      <Tooltip label={title} events={{ hover: false, focus: true, touch: true }} withinPortal>
        <UsageBar label={label} percent={percent} elapsed={elapsed} title={title} focusable />
      </Tooltip>
      <span className="member-status-usage-value" title={title}>
        {`${percent}%${reset ? ` · ${reset}` : ""}`}
      </span>
    </div>
  );
}

// The opened details: one line per period, each figure in its own column.
function MemberUsageTable({ usage, current }: { usage: CliAgentUsage; current: boolean }) {
  const { t } = useTranslation();
  const headingId = useId();
  return (
    <Stack gap="xxs" className={current ? undefined : "member-status-usage-previous"}>
      <Heading order={5} id={headingId}>
        {t("memberStatus.usage.title")}
      </Heading>
      <Table
        className="member-status-usage-table"
        withRowBorders={false}
        aria-labelledby={headingId}
      >
        <Table.Thead>
          <Table.Tr>
            <Table.Th scope="col">{t("memberStatus.usage.period")}</Table.Th>
            <Table.Th scope="col">{t("memberStatus.usage.usedColumn")}</Table.Th>
            <Table.Th scope="col">{t("memberStatus.usage.elapsedColumn")}</Table.Th>
            <Table.Th scope="col">{t("memberStatus.usage.paceColumn")}</Table.Th>
            <Table.Th scope="col">{t("memberStatus.usage.resetColumn")}</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {usage.windows.map((window, index) => {
            const percent = usagePercent(window);
            const elapsed = usageWindowElapsedPercent(window, usage.checked_at);
            const label = usageWindowName(window, t);
            return (
              <Table.Tr key={`${window.window}-${index}`} className={usageLevelClass(percent)}>
                <Table.Th scope="row">{label}</Table.Th>
                <Table.Td>
                  <span className="member-status-usage-cell">
                    <UsageBar label={label} percent={percent} elapsed={elapsed} />
                    {`${percent}%`}
                  </span>
                </Table.Td>
                <Table.Td>{elapsed === null ? "—" : `${elapsed}%`}</Table.Td>
                <Table.Td>{elapsed === null ? "—" : usagePace(percent, elapsed, t)}</Table.Td>
                <Table.Td>{window.resets_at ? <Time value={window.resets_at} /> : "—"}</Table.Td>
              </Table.Tr>
            );
          })}
        </Table.Tbody>
      </Table>
    </Stack>
  );
}

function usagePercent(window: CliAgentUsage["windows"][number]): number {
  return Math.max(0, Math.min(100, Math.round(window.used_percent)));
}

function usageLevelClass(percent: number): string {
  return percent >= 100
    ? " member-status-usage-danger"
    : percent >= 80
      ? " member-status-usage-warning"
      : "";
}

function UsageBar({
  label,
  percent,
  elapsed,
  title,
  focusable = false,
  ...rest
}: {
  label: string;
  percent: number;
  elapsed: number | null;
  title?: string;
  focusable?: boolean;
}) {
  return (
    <span
      {...rest}
      className="member-status-usage-bar"
      role="meter"
      tabIndex={focusable ? 0 : -1}
      title={title}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={percent}
      aria-label={`${label ? `${label} ` : ""}${percent}%`}
    >
      <span className="member-status-usage-fill" style={{ width: `${percent}%` }} />
      {elapsed !== null ? (
        <span
          className="member-status-usage-elapsed"
          style={{ "--usage-elapsed": `${elapsed}%` } as CSSProperties}
          aria-hidden="true"
        />
      ) : null}
    </span>
  );
}
