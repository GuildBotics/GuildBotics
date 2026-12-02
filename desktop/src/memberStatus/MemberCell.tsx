import { Avatar, Loader, Tooltip } from "@mantine/core";
import type { TFunction } from "i18next";
import { CircleAlert } from "lucide-react";
import type { CSSProperties } from "react";
import { useTranslation } from "react-i18next";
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

type Member = TeamSummary["members"][number];

export function MemberCell({
  member,
  observedLimit,
}: {
  member: Member;
  observedLimit?: MemberRateLimit;
}) {
  const { t } = useTranslation();
  const human = member.person_type === "human";
  const cli = useMemberCliAgentLabel(member.person_id, !human);
  const turn = useMemberCliAgentLastTurn(member.person_id, !human);
  const usage = useMemberCliAgentUsage(member.person_id, !human);
  const model = turn?.model ? [turn.model, turn.effort].filter(Boolean).join(" · ") : "";
  const reading = human ? null : usage?.usage;
  const current = usage?.check?.status !== "failed";
  const limit = human ? null : reading && current ? rateLimitFromUsage(reading) : observedLimit;
  const reset = limit ? formatRateLimitReset(limit) : "";
  return (
    <div className="member-status-identity">
      <Avatar src={memberAvatarUrl(member.person_id)} size={32} radius="xl">
        {member.name.slice(0, 1)}
      </Avatar>
      <div className="member-status-info">
        <span className="member-status-name">{member.name}</span>
        <span className="member-status-role">
          {[human ? t("memberStatus.human") : cli, human ? "" : model].filter(Boolean).join(" · ")}
        </span>
        {limit && (
          <span className="member-status-rate-limit">
            <CircleAlert size={12} aria-hidden="true" />
            {t("memberStatus.rateLimit")} {reset}
          </span>
        )}
        {reading && (
          <MemberUsageMeters
            usage={reading}
            refreshing={usage?.refreshing ?? false}
            current={current}
          />
        )}
      </div>
    </div>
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
export function usageWindowLabel(window: CliAgentUsage["windows"][number]): string {
  const minutes = window.window_minutes ?? 0;
  if (minutes >= 7 * 24 * 60) {
    return `${Math.round(minutes / (7 * 24 * 60))}w`;
  }
  if (minutes >= 24 * 60) {
    return `${Math.round(minutes / (24 * 60))}d`;
  }
  if (minutes > 0) {
    return minutes >= 60 ? `${Math.round(minutes / 60)}h` : `${minutes}m`;
  }
  return "";
}

// The window's display name: the duration ("5h", "1w") plus the provider's
// qualifier when one exists (e.g. a per-model budget's model name).
function usageWindowName(window: CliAgentUsage["windows"][number]): string {
  return [usageWindowLabel(window), window.label].filter(Boolean).join(" ");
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
}: {
  usage: CliAgentUsage;
  refreshing: boolean;
  current: boolean;
}) {
  const { t } = useTranslation();
  if (usage.windows.length === 0) {
    return null;
  }
  // The reading time is secondary, so it lives in the tooltip; only a reading
  // that is no longer current earns a line of its own in the narrow cell.
  const status = usageReadingStatus(usage, refreshing, current, t);
  return (
    <div className={`member-status-usage${current ? "" : " member-status-usage-previous"}`}>
      {current ? null : (
        <span className="member-status-usage-status" role="status">
          {refreshing ? <Loader size={8} aria-hidden="true" /> : null}
          {status}
        </span>
      )}
      {usage.windows.map((window, index) => {
        const percent = Math.max(0, Math.min(100, Math.round(window.used_percent)));
        const elapsed = usageWindowElapsedPercent(window, usage.checked_at);
        const detail = usageWindowDetail(window, percent, elapsed, t);
        const label = usageWindowName(window);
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
                tabIndex={0}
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
              {`${percent}%${reset ? ` · ${reset}` : ""}`}
            </span>
          </span>
        );
      })}
    </div>
  );
}
