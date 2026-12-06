import { ActionIcon, Group, Stack, Text, Tooltip } from "@mantine/core";
import type { TFunction } from "i18next";
import { ChevronDown, ChevronRight } from "lucide-react";
import { useId, useState, type CSSProperties, type ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import {
  memberAvatarUrl,
  type CliAgentUsage,
  type MemberRateLimit,
  type TeamSummary,
} from "../api/client";
import {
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
import { Heading } from "../ui/Header";

type Member = TeamSummary["members"][number];

export function MemberCell({
  member,
  observedLimit,
  pullRequestError,
  otherWork,
  children,
}: {
  member: Member;
  observedLimit?: MemberRateLimit;
  pullRequestError?: string;
  otherWork: ReactNode[];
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
      <div className="list-row member-status-cols member-status-row" role="row">
        <div role="rowheader" aria-label={name}>
          <Group gap="xs" wrap="nowrap" align="flex-start">
            {/* Only the mark opens the details: the row's other cells hold their own links. */}
            <ActionIcon
              size="sm"
              mt={5}
              aria-label={name}
              aria-expanded={expanded}
              aria-controls={detailsId}
              onClick={() => setExpanded(!expanded)}
            >
              {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
            </ActionIcon>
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
            {reading && (
              <MemberUsageMeters
                usage={reading}
                current={current}
                refreshing={refreshing}
                compact
              />
            )}
            {resets && (
              <Text size="xs" c="dimmed" truncate>
                {t("memberStatus.resets.count", { count: resets.available_count })}
              </Text>
            )}
          </div>
        </div>
        {children}
      </div>
      <div className="member-status-details" role="row" hidden={!expanded} id={detailsId}>
        {expanded && (
          <div role="cell" aria-colspan={4}>
            <Stack gap="xs">
              <Text size="sm" style={{ overflowWrap: "anywhere" }}>
                {name}
              </Text>
              {agent && (
                <Text size="xs" c="dimmed" style={{ overflowWrap: "anywhere" }}>
                  {agent}
                </Text>
              )}
              {pullRequestError && <ErrorMessage message={pullRequestError} />}
              {limit && (
                <div>
                  <StateBadge tone="warning">{status}</StateBadge>
                </div>
              )}
              {reading && (
                <Stack gap={4}>
                  <Text size="xs" c="dimmed">
                    {usageReadingStatus(reading, refreshing, current, t)}
                  </Text>
                  <MemberUsageMeters usage={reading} current={current} refreshing={refreshing} />
                  {resets && <MemberResetCredits resets={resets} />}
                </Stack>
              )}
              {otherWork}
            </Stack>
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
    <Stack gap="xxs" mt="xs">
      <Heading order={5}>{t("memberStatus.resets.title")}</Heading>
      {resets.credits.length > 0 && (
        <Stack component="ul" role="list" gap="xs" p={0} m={0} style={{ listStyleType: "none" }}>
          {resets.credits.map((credit) => (
            <Group component="li" key={credit.id} gap="xs" align="baseline" justify="space-between">
              <Stack gap="xxs" style={{ overflowWrap: "anywhere", minWidth: 0, flex: 1 }}>
                <Text size="sm">
                  {credit.title || t(`memberStatus.resets.type.${credit.reset_type}`)}
                </Text>
                {credit.description && (
                  <Text size="xs" c="dimmed">
                    {credit.description}
                  </Text>
                )}
              </Stack>
              <Text size="xs" c="dimmed">
                {credit.expires_at ? (
                  <Trans
                    t={t}
                    i18nKey="memberStatus.resets.expires"
                    components={{ date: <Time value={credit.expires_at} /> }}
                  />
                ) : (
                  t("memberStatus.resets.noExpiry")
                )}
              </Text>
            </Group>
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

// The pace wording: the elapsed share minus the used share, in points of the
// displayed (rounded) values, followed by the full reset timestamp.
function usageWindowDetail(
  window: CliAgentUsage["windows"][number],
  percent: number,
  elapsed: number | null,
  t: TFunction,
): string {
  const parts = [t("memberStatus.usage.used", { percent })];
  if (elapsed !== null) {
    const headroom = elapsed - percent;
    parts.push(
      t("memberStatus.usage.elapsed", { percent: elapsed }),
      headroom === 0
        ? t("memberStatus.usage.onPace")
        : t(headroom > 0 ? "memberStatus.usage.headroom" : "memberStatus.usage.over", {
            points: Math.abs(headroom),
          }),
    );
  }
  if (window.resets_at) {
    parts.push(t("memberStatus.usage.resets", { reset: formatShortTimestamp(window.resets_at) }));
  }
  return parts.join(" · ");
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

function MemberUsageMeters({
  usage,
  refreshing,
  current,
  compact = false,
}: {
  usage: CliAgentUsage;
  refreshing: boolean;
  current: boolean;
  compact?: boolean;
}) {
  const { t } = useTranslation();
  if (usage.windows.length === 0) {
    return null;
  }
  const windows = compact
    ? [
        usage.windows.reduce((highest, window) =>
          window.used_percent > highest.used_percent ? window : highest,
        ),
      ]
    : usage.windows;
  const status = usageReadingStatus(usage, refreshing, current, t);
  return (
    <div className={`member-status-usage${current ? "" : " member-status-usage-previous"}`}>
      {windows.map((window, index) => {
        const percent = Math.max(0, Math.min(100, Math.round(window.used_percent)));
        const elapsed = usageWindowElapsedPercent(window, usage.checked_at);
        const detail = usageWindowDetail(window, percent, elapsed, t);
        const label = usageWindowName(window, t);
        const labelPrefix = label ? `${label} ` : "";
        const reset = window.resets_at ? formatCompactReset(window.resets_at) : "";
        const level = percent >= 100 ? "danger" : percent >= 80 ? "warning" : "";
        const title = [label, detail, status].filter(Boolean).join(" · ");
        return (
          <span
            key={`${window.window}-${index}`}
            className={`member-status-usage-row${level ? ` member-status-usage-${level}` : ""}`}
          >
            {label ? (
              <span className="member-status-usage-window" title={title}>
                {label}
              </span>
            ) : null}
            {/* A native title never shows on keyboard focus, so focus gets the
                same text through a tooltip; hover keeps the native one. */}
            <Tooltip label={title} events={{ hover: false, focus: true, touch: true }} withinPortal>
              <span
                className="member-status-usage-bar"
                role="meter"
                tabIndex={compact ? 0 : -1}
                title={title}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={percent}
                aria-label={`${labelPrefix}${percent}%`}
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
            </Tooltip>
            <span className="member-status-usage-value" title={title}>
              {compact ? `${percent}%${reset ? ` · ${reset}` : ""}` : detail}
            </span>
          </span>
        );
      })}
    </div>
  );
}
