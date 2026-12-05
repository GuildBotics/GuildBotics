// The ticket timeline: each ticket that moved on a day as a Gantt chart, its
// waits left as the blank between bars and spelled out when selected.
import { Card, Stack, Text, Tooltip } from "@mantine/core";
import { useElementSize } from "@mantine/hooks";
import { useQuery } from "@tanstack/react-query";
import {
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ClipboardCheck,
  Cloud,
  Hammer,
  MessageSquare,
} from "lucide-react";
import {
  Fragment,
  useMemo,
  useState,
  type CSSProperties,
  type MouseEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";
import { Link, useSearchParams } from "react-router";
import type { TFunction } from "i18next";

import {
  getTicketTimeline,
  memberAvatarUrl,
  type TicketTimelineAttempt,
  type TicketTimelineBar,
  type TicketTimelineResponse,
  type TicketTimelineTicket,
} from "../api/client";
import { DateNav, addDays, startOfLocalDay } from "./DateNav";
import { ErrorMessage, Loading, MemberAvatar, StateBadge } from "../repository/components/common";
import { useT } from "../repository/i18n";
import { inAppPath } from "../repository/router/routes";
import { Header } from "../ui/Header";
import { WorkspaceLink } from "../ui/workspaceLinks";
import {
  attemptBar,
  endingJobs,
  gapAt,
  sessionBars,
  shows,
  ticketGaps,
  upstreamBars,
  type Gap,
  type Span,
  type TimedBar,
  MIN_GAP_MS,
} from "./gaps";
import { focusSpan, ticks, tickLabel } from "./scale";

const BAR_KINDS = ["work", "review", "job", "upstreamCheck"] as const;
const BAR_ICONS = {
  work: Hammer,
  review: MessageSquare,
  job: ClipboardCheck,
  upstreamCheck: Cloud,
};

function barKind(bar: TimedBar) {
  return bar.kind === "interactive" || bar.kind === "workflow" ? "work" : bar.kind;
}
const MIN_BAR_WIDTH = 16;

type Names = Map<string, string>;
type TimelineMember = TicketTimelineResponse["members"][number];
type Members = Map<string, TimelineMember>;
type Selection = { row: string; ticket: string; start: number };
type Row = {
  key: string;
  ticket: number;
  depth: number;
  label: ReactNode;
  assignee?: string | null;
  interactive?: boolean;
  showPeople?: boolean;
  bars: TimedBar[];
  toggle?: { open: boolean; name: string; onToggle: () => void };
  /** The bars of the rows under it laid over each other: unlabelled, as they overlap. */
  summary?: boolean;
  stack?: boolean;
  /** Moments without length, such as a merge: drawn as marks, not bars. */
  milestones?: { at: number; label: string }[];
};

/** The search that focuses the chart on one ticket over the span of its work. */
export function focusSearch(ticket: TicketTimelineTicket, now: number): string {
  const span = focusSpan(ticket, now);
  return new URLSearchParams({
    ticket: ticket.url,
    start: new Date(span.start).toISOString(),
    end: new Date(span.end).toISOString(),
  }).toString();
}

export function TicketTimelinePage() {
  const { t, i18n } = useTranslation();
  const title = t("app.nav.timeline");
  const [params] = useSearchParams();
  const [day, setDay] = useState(() => startOfLocalDay(new Date()));
  // A ticket's name focuses the chart on that ticket, over the span of its work.
  const focus = params.get("ticket");
  const focusStart = Date.parse(params.get("start") ?? "");
  const focusEnd = Date.parse(params.get("end") ?? "");
  const focused = Boolean(focus) && focusStart < focusEnd;
  const range = useMemo(
    () =>
      focused
        ? { start: new Date(focusStart), end: new Date(focusEnd) }
        : { start: day, end: addDays(day, 1) },
    [focused, focusStart, focusEnd, day],
  );
  const timeline = useQuery({
    queryKey: ["ticket-timeline", range.start.toISOString(), range.end.toISOString()],
    queryFn: () =>
      getTicketTimeline({ start: range.start.toISOString(), end: range.end.toISOString() }),
    // A past span no longer changes; only one that reaches now keeps up.
    refetchInterval: () => (range.end.getTime() > Date.now() ? 30000 : false),
  });
  const locale = i18n.resolvedLanguage === "ja" ? "ja-JP" : "en-US";
  const span = { start: range.start.getTime(), end: range.end.getTime() };
  const ticket = focused ? timeline.data?.tickets.find((item) => item.url === focus) : undefined;
  return (
    <Stack className="timeline-page" gap="lg">
      <Header
        title={title}
        meta={
          focused ? (
            <div className="timeline-header">
              <Link to="?" className="timeline-back">
                <ChevronLeft size={16} aria-hidden />
                {t("timeline.focus.back")}
              </Link>
              {ticket ? (
                <Text size="sm" className="timeline-focus-title">
                  <ItemLink url={ticket.url} label={ticket.label} title={ticket.title} />
                </Text>
              ) : null}
              <Text size="sm" c="dimmed">
                {t("timeline.focus.period", {
                  start: clock(span.start, 0),
                  end: clock(span.end, 0),
                })}
              </Text>
            </div>
          ) : (
            <div className="timeline-header">
              <DateNav
                label={day.toLocaleDateString(locale, {
                  year: "numeric",
                  month: "short",
                  day: "numeric",
                  weekday: "short",
                })}
                value={day}
                onShift={(direction) => setDay((current) => addDays(current, direction))}
                onSelect={(next) => setDay(startOfLocalDay(next))}
              />
              {timeline.data?.summary ? (
                <dl className="timeline-summary">
                  {(
                    [
                      ["moved", timeline.data.tickets.length],
                      ["closed", timeline.data.summary.closed_tickets],
                      ["merged", timeline.data.summary.merged_pulls],
                    ] as const
                  ).map(([key, count]) => (
                    <div key={key}>
                      <Text component="dt" size="xs" c="dimmed">
                        {t(`timeline.summary.${key}`)}
                      </Text>
                      <Text component="dd" size="sm" fw={600}>
                        {count}
                      </Text>
                    </div>
                  ))}
                </dl>
              ) : null}
            </div>
          )
        }
      />
      <Card p="lg">
        {timeline.error ? (
          <ErrorMessage error={timeline.error} />
        ) : timeline.data ? (
          <TimelineChart
            key={`${range.start.toISOString()}/${focus ?? ""}`}
            data={timeline.data}
            day={span}
            now={timeline.dataUpdatedAt}
            focus={focused ? focus : null}
          />
        ) : (
          <Loading />
        )}
      </Card>
    </Stack>
  );
}

/**
 * The local time of day, in the 24-hour form of the chart's ticks, with the
 * date when it is not on the day of `day`.
 */
function clock(time: number, day = time): string {
  const date = new Date(time);
  const hhmm = `${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
  return date.toDateString() === new Date(day).toDateString()
    ? hhmm
    : `${date.getMonth() + 1}/${date.getDate()} ${hhmm}`;
}

export function durationText(t: TFunction, ms: number): string {
  const total = Math.floor(ms / 60000);
  const hours = Math.floor(total / 60);
  const minutes = total % 60;
  return hours > 0
    ? t("timeline.duration.hours", { hours, minutes })
    : t("timeline.duration.minutes", { minutes });
}

function outcomeText(t: TFunction, outcome: string | null): string {
  return outcome ? t(`timeline.outcome.${outcome}`, { defaultValue: outcome }) : "";
}

export function barText(t: TFunction, bar: TimedBar, names: Names, day = bar.start): string {
  const what =
    bar.kind === "job"
      ? t("timeline.bar.job", { job: bar.job })
      : bar.kind === "upstreamCheck"
        ? t("timeline.bar.upstreamCheck", { host: bar.host, job: bar.job })
        : t(`timeline.bar.${bar.kind}`, { name: names.get(bar.person_id) ?? bar.person_id });
  const details = [
    t("timeline.bar.time", { start: clock(bar.start, day), end: clock(bar.end, day) }),
  ];
  if (bar.runner) details.unshift(bar.runner);
  if (bar.on) details.unshift(bar.on);
  if (bar.queued !== undefined && bar.queued < bar.start)
    details.push(t("timeline.bar.queued", { time: clock(bar.queued) }));
  if (bar.running) details.push(t("timeline.bar.running"));
  else if (bar.outcome)
    details.push(t("timeline.bar.ended", { outcome: outcomeText(t, bar.outcome) }));
  return t("timeline.bar.detail", { what, details: details.join(t("timeline.separator")) });
}

/** The sentences that spell out a gap: its length and time, and what bounded it. */
export function gapLines(
  t: TFunction,
  gap: Gap,
  ticket: TicketTimelineTicket,
  names: Names,
  bars: TimedBar[] = [],
): string[] {
  const heading = gap.mergeHost
    ? gap.continuing
      ? "mergeContinuing"
      : "merge"
    : gap.continuing
      ? "continuing"
      : "label";
  const lines = [
    t(`timeline.gap.${heading}`, {
      host: gap.mergeHost,
      duration:
        gap.end - gap.start < MIN_GAP_MS
          ? t("timeline.duration.seconds", { seconds: Math.ceil((gap.end - gap.start) / 1000) })
          : durationText(t, gap.end - gap.start),
      start: clock(gap.start),
      end: clock(gap.end),
    }),
  ];
  const before = gap.before
    ? barText(t, gap.before, names, gap.start)
    : gap.fromStart
      ? t("timeline.gap.started", { time: clock(gap.start) })
      : null;
  if (before) lines.push(t("timeline.gap.before", { what: before }));
  if (gap.after) lines.push(t("timeline.gap.after", { what: barText(t, gap.after, names) }));
  const meanwhile = ticket.events
    .filter((event) => {
      const at = Date.parse(event.at);
      return at >= gap.start && at <= gap.end;
    })
    .map((event) => {
      const name = names.get(event.person_id) ?? event.person_id;
      const verdict = event.verdict
        ? t(`timeline.verdict.${event.verdict}`, { defaultValue: event.verdict })
        : "";
      return {
        at: Date.parse(event.at),
        what: t(`timeline.events.${event.kind}`, { name, verdict }),
      };
    });
  for (const bar of bars) {
    if (
      bar.kind === "upstreamCheck" &&
      bar.start === bar.end &&
      bar.start >= gap.start &&
      bar.start <= gap.end
    ) {
      meanwhile.push({ at: bar.start, what: barText(t, bar, names, gap.start) });
    }
  }
  const between = meanwhile
    .sort((a, b) => a.at - b.at)
    .map(({ at, what }) => `${clock(at)} ${what}`);
  if (between.length)
    lines.push(t("timeline.gap.between", { items: between.join(t("timeline.separator")) }));
  return lines;
}

function percent(time: number, day: Span): number {
  const ratio = (time - day.start) / (day.end - day.start);
  return Math.min(100, Math.max(0, ratio * 100));
}

function spanStyle(span: Span, day: Span, minPercent = 0.2): CSSProperties {
  const left = percent(span.start, day);
  return { left: `${left}%`, width: `${Math.max(minPercent, percent(span.end, day) - left)}%` };
}

function TimelineChart({
  data,
  day,
  now,
  focus,
}: {
  data: TicketTimelineResponse;
  /** The span of the day or of the focused ticket's work. */
  day: Span;
  now: number;
  /** The URL of the one ticket shown, opened down to its jobs; none shows every ticket. */
  focus: string | null;
}) {
  const { t } = useTranslation();
  const repoT = useT();
  const { ref: trackHead, width: trackWidth } = useElementSize<HTMLDivElement>();
  const members: Members = useMemo(
    () => new Map(data.members.map((member) => [member.person_id, member])),
    [data.members],
  );
  const names: Names = useMemo(
    () => new Map(data.members.map((member) => [member.person_id, member.name])),
    [data.members],
  );
  const tickets = useMemo(
    () =>
      data.tickets
        .filter((ticket) => !focus || ticket.url === focus)
        .map((ticket) => ({ ticket, ...ticketGaps(ticket, day, now) })),
    [data.tickets, day, now, focus],
  );
  const scale = ticks(day);
  // Focused, the ticket is open down to its jobs; the day's tickets start closed.
  const [open, setOpen] = useState<Set<string>>(
    () =>
      new Set(
        focus
          ? tickets.flatMap(({ ticket }) => [
              ticket.url,
              ...ticket.pulls.flatMap((pull) => [pull.url, `${pull.url}:ci`]),
            ])
          : [],
      ),
  );
  const [selected, setSelected] = useState<Selection | null>(null);
  const [hovered, setHovered] = useState<{ ticket: number; gap: number } | null>(null);

  const toggle = (key: string, name: string): Row["toggle"] => ({
    open: open.has(key),
    name,
    onToggle: () =>
      setOpen((current) => {
        const next = new Set(current);
        if (!next.delete(key)) next.add(key);
        return next;
      }),
  });
  const rows: Row[] = [];
  tickets.forEach(({ ticket, bars }, index) => {
    const key = ticket.url;
    const name = `${ticket.label} ${ticket.title}`;
    const merges = ticket.pulls.flatMap((pull) => {
      const at = Date.parse(pull.merged_at ?? "");
      return at >= Date.parse(ticket.started_at)
        ? [
            {
              at,
              url: pull.url,
              label: t("timeline.milestone.merged", { pull: pull.label, time: clock(at) }),
            },
          ]
        : [];
    });
    rows.push({
      key,
      ticket: index,
      depth: 0,
      label: focus ? (
        name
      ) : (
        <Link to={`?${focusSearch(ticket, now)}`} title={t("timeline.focus.select", { name })}>
          {name}
        </Link>
      ),
      assignee: ticket.assignee_person_id,
      interactive: bars.some((bar) => bar.kind === "interactive" && shows(bar, day)),
      bars,
      toggle: toggle(key, name),
      summary: true,
      milestones: merges,
    });
    if (!open.has(key)) return;
    const work = sessionBars(ticket.work);
    if (work.some((bar) => shows(bar, day)))
      rows.push({
        key: `${key}:work`,
        ticket: index,
        depth: 1,
        label: t("timeline.rows.work"),
        showPeople: Boolean(focus),
        bars: work,
      });
    for (const pull of ticket.pulls) {
      const work = sessionBars(pull.work);
      const reviews = sessionBars(pull.reviews, true);
      const attempts = pull.jobs.flatMap((job) => job.attempts);
      const jobs = jobBars(attempts, now);
      const checks = upstreamBars(pull, now);
      rows.push({
        key: pull.url,
        ticket: index,
        depth: 1,
        label: <ItemLink url={pull.url} label={pull.label} title={pull.title} />,
        bars: [...work, ...reviews, ...jobs, ...checks],
        toggle: toggle(pull.url, `${pull.label} ${pull.title}`),
        summary: true,
        milestones: merges.filter((merge) => merge.url === pull.url),
      });
      if (!open.has(pull.url)) continue;
      const modes = new Set(pull.work.map((bar) => bar.mode));
      const workLabel =
        modes.size === 1 ? t(`timeline.rows.${[...modes][0]}`) : t("timeline.rows.work");
      rows.push(
        {
          key: `${pull.url}:work`,
          ticket: index,
          depth: 2,
          label: workLabel,
          showPeople: Boolean(focus),
          bars: work,
        },
        {
          key: `${pull.url}:reviews`,
          ticket: index,
          depth: 2,
          label: t("timeline.rows.reviews"),
          showPeople: Boolean(focus),
          bars: reviews,
        },
        {
          key: `${pull.url}:ci`,
          ticket: index,
          depth: 2,
          label: t("timeline.rows.ci"),
          bars: jobs,
          summary: true,
          toggle: pull.jobs.length
            ? toggle(`${pull.url}:ci`, `${pull.label} ${t("timeline.rows.ci")}`)
            : undefined,
        },
      );
      if (open.has(`${pull.url}:ci`)) {
        // The jobs that ended the CI explain its wait; the rest fold into one row.
        const ending = endingJobs(pull.jobs, now);
        const jobRow = (job: (typeof pull.jobs)[number], depth: number): Row => ({
          key: `${pull.url}:ci:${job.name}`,
          ticket: index,
          depth,
          label: job.name,
          bars: jobBars(job.attempts, now),
        });
        for (const job of pull.jobs.filter((job) => ending.has(job.name)))
          rows.push(jobRow(job, 3));
        const rest = pull.jobs.filter((job) => !ending.has(job.name));
        if (rest.length) {
          const restKey = `${pull.url}:ci:others`;
          const restLabel = t("timeline.rows.otherJobs", { count: rest.length });
          rows.push({
            key: restKey,
            ticket: index,
            depth: 3,
            label: restLabel,
            bars: jobBars(
              rest.flatMap((job) => job.attempts),
              now,
            ),
            summary: true,
            toggle: toggle(restKey, `${pull.label} ${restLabel}`),
          });
          if (open.has(restKey)) rows.push(...rest.map((job) => jobRow(job, 4)));
        }
      }
      if (pull.upstream)
        rows.push({
          key: `${pull.url}:upstream`,
          ticket: index,
          depth: 2,
          label: pull.upstream.host,
          bars: checks,
          stack: true,
        });
    }
  });

  if (focus && tickets.length) rows.push(...memberRows(t, data, tickets[0].ticket, day));

  const selectedTicket = tickets.findIndex(({ ticket }) => ticket.url === selected?.ticket);
  const selectedGap = rows.some((row) => row.ticket === selectedTicket && row.key === selected?.row)
    ? tickets[selectedTicket]?.gaps.find((gap) => gap.start === selected?.start)
    : undefined;
  const activeGap = hovered ? tickets[hovered.ticket]?.gaps[hovered.gap] : selectedGap;
  const activeTicket = hovered?.ticket ?? selectedTicket;
  const visibleKinds = new Set(
    rows.flatMap(({ bars }) => bars.filter((bar) => shows(bar, day)).map(barKind)),
  );

  /** The gap of `gaps` under the pointer: the gap button it is on, or the one at its time. */
  const gapUnder = (event: MouseEvent<HTMLDivElement>, gaps: Gap[]) => {
    const own = (event.target as HTMLElement).dataset.gap;
    if (own !== undefined) return Number(own);
    const box = event.currentTarget.getBoundingClientRect();
    const ratio = (event.clientX - box.left) / Math.max(1, box.width);
    return gapAt(gaps, day.start + ratio * (day.end - day.start));
  };
  if (!tickets.length)
    return (
      <Text size="sm" c="dimmed">
        {t("timeline.empty")}
      </Text>
    );
  return (
    <Stack gap="sm">
      {visibleKinds.size > 0 && (
        <div className="timeline-legend" role="group" aria-label={t("timeline.legend.label")}>
          {BAR_KINDS.filter((kind) => visibleKinds.has(kind)).map((kind) => {
            const Icon = BAR_ICONS[kind];
            return (
              <Text key={kind} component="span" size="xs">
                <span className="timeline-legend-swatch" data-kind={kind} aria-hidden>
                  <Icon size={11} />
                </span>
                {t(`timeline.legend.${kind}`)}
              </Text>
            );
          })}
        </div>
      )}
      <div className="timeline-chart">
        <div className="timeline-row timeline-row-head">
          <div className="timeline-label">
            <span className="timeline-toggle-space" />
            <span className="timeline-assignee" />
            {t("timeline.ticketColumn")}
          </div>
          <div className="timeline-track timeline-track-head" ref={trackHead}>
            {scale.times.map((time) => (
              <span
                key={time}
                className="timeline-time-tick"
                style={{ left: `clamp(3ch, ${percent(time, day)}%, 100% - 3ch)` }}
              >
                {tickLabel(time, scale.step)}
              </span>
            ))}
          </div>
        </div>
        {rows.map((row) => {
          const item = tickets[row.ticket];
          const gaps = item?.gaps ?? [];
          const visible = row.bars.filter((bar) => shows(bar, day));
          const people = row.showPeople
            ? [...new Set(visible.map((bar) => bar.person_id).filter(Boolean))]
            : [];
          const lanes = row.stack ? barLanes(visible, day, trackWidth) : [visible];
          const hasDetail = row.ticket === selectedTicket && row.key === selected?.row;
          const selectGap = (gap: Gap) => {
            setHovered(null);
            setSelected({ row: row.key, ticket: item.ticket.url, start: gap.start });
          };
          return (
            <Fragment key={`${item?.ticket.url ?? ""}:${row.key}`}>
              <div
                className={row.depth === 0 ? "timeline-row timeline-row-ticket" : "timeline-row"}
              >
                <div className="timeline-label" style={{ paddingLeft: 8 + row.depth * 16 }}>
                  {row.toggle ? (
                    <button
                      type="button"
                      className="timeline-toggle"
                      aria-expanded={row.toggle.open}
                      aria-label={t(row.toggle.open ? "timeline.collapse" : "timeline.expand", {
                        name: row.toggle.name,
                      })}
                      onClick={row.toggle.onToggle}
                    >
                      {row.toggle.open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                    </button>
                  ) : (
                    <span className="timeline-toggle-space" />
                  )}
                  {item && row.depth === 0 && (
                    <span className="timeline-assignee">
                      {row.assignee && (
                        <TimelineAvatar person={row.assignee} member={members.get(row.assignee)} />
                      )}
                    </span>
                  )}
                  <span className="timeline-label-text">{row.label}</span>
                  {people.length > 0 && (
                    <span className="timeline-people">
                      {people.map((person) => (
                        <TimelineAvatar key={person} person={person} member={members.get(person)} />
                      ))}
                    </span>
                  )}
                  {row.interactive && (
                    <StateBadge tone="info">{repoT("board.interactive")}</StateBadge>
                  )}
                </div>
                <div
                  className="timeline-track"
                  style={row.stack ? { minHeight: 12 + 24 * lanes.length } : undefined}
                  data-testid={`track-${row.key}`}
                  onMouseMove={(event) => {
                    const gap = gapUnder(event, gaps);
                    setHovered(gap < 0 ? null : { ticket: row.ticket, gap });
                  }}
                  onMouseLeave={() => setHovered(null)}
                  onClick={(event) => {
                    const gap = gapUnder(event, gaps);
                    if (gap >= 0) selectGap(gaps[gap]);
                  }}
                >
                  {scale.times.map((time) => (
                    <span
                      key={time}
                      className="timeline-grid"
                      style={{ left: `${percent(time, day)}%` }}
                    />
                  ))}
                  {activeGap ? (
                    <div
                      className={`timeline-gap-band${activeTicket === row.ticket ? " timeline-gap-band-strong" : ""}${activeGap.mergeHost ? " timeline-gap-merge" : ""}`}
                      style={spanStyle(activeGap, day)}
                    />
                  ) : null}
                  {row.depth === 0
                    ? gaps.map((gap, index) => (
                        <button
                          type="button"
                          key={gap.start}
                          className={
                            gap.mergeHost ? "timeline-gap timeline-gap-merge" : "timeline-gap"
                          }
                          data-gap={index}
                          style={spanStyle(gap, day)}
                          aria-pressed={selectedTicket === row.ticket && selectedGap === gap}
                          aria-label={gapLines(t, gap, item.ticket, names, item.bars).join(" ")}
                          onFocus={() => selectGap(gap)}
                          onKeyDown={(event) => {
                            if (event.key !== "Escape") return;
                            setHovered(null);
                            setSelected(null);
                            event.currentTarget.blur();
                          }}
                        />
                      ))
                    : null}
                  {row.milestones
                    ?.filter((milestone) => shows({ start: milestone.at, end: milestone.at }, day))
                    .map((milestone) => (
                      <span
                        key={milestone.at}
                        className="timeline-milestone"
                        role="img"
                        aria-label={milestone.label}
                        title={milestone.label}
                        style={{ left: `${percent(milestone.at, day)}%` }}
                      />
                    ))}
                  {/* Only what the span shows: earlier work stays for the gaps' words. */}
                  {lanes.flatMap((lane, index) =>
                    lane.map((bar) => {
                      const label = barText(t, bar, names, day.start);
                      const kind = barKind(bar);
                      const Icon = BAR_ICONS[kind];
                      const key =
                        bar.checkId ?? `${bar.kind}:${bar.start}:${bar.person_id}:${bar.job ?? ""}`;
                      const { left, width } = spanStyle(bar, day, 0);
                      return (
                        <Tooltip
                          key={key}
                          label={label}
                          events={{ hover: true, focus: true, touch: true }}
                        >
                          <div
                            className="timeline-bar"
                            data-kind={kind}
                            style={{
                              left: `min(${left}, 100% - ${MIN_BAR_WIDTH}px)`,
                              minWidth: MIN_BAR_WIDTH,
                              width,
                              ...(row.stack
                                ? { top: 6 + 24 * index, height: 20, bottom: "auto" }
                                : {}),
                            }}
                            aria-label={label}
                            tabIndex={0}
                            role="img"
                          >
                            <Icon size={11} aria-hidden />
                            {!row.summary && bar.job && <span>{bar.runner ?? bar.job}</span>}
                          </div>
                        </Tooltip>
                      );
                    }),
                  )}
                </div>
              </div>
              {hasDetail && selectedGap && (
                <div
                  className="timeline-gap-detail"
                  role="status"
                  aria-label={t("timeline.gap.region")}
                >
                  {gapLines(t, selectedGap, item.ticket, names, item.bars).map((line, index) => (
                    <Text
                      key={index}
                      size={index === 0 ? "sm" : "xs"}
                      c={index === 0 ? undefined : "dimmed"}
                      fw={index === 0 ? 600 : undefined}
                    >
                      {index === 0 ? `${item.ticket.label} ${line}` : line}
                    </Text>
                  ))}
                </div>
              )}
            </Fragment>
          );
        })}
      </div>
    </Stack>
  );
}

/**
 * What the focused ticket's members ran elsewhere at the time, one row each:
 * a review that waited shows its reviewer's run on another ticket.
 */
export function memberRows(
  t: TFunction,
  data: TicketTimelineResponse,
  ticket: TicketTimelineTicket,
  day: Span,
): Row[] {
  const ownSessions = [
    ticket.work,
    ...ticket.pulls.flatMap((pull) => [pull.work, pull.reviews]),
  ].flat();
  const ownTraces = new Set(ownSessions.map((bar) => bar.trace_id));
  const own = sessionBars(ownSessions).filter((bar) => shows(bar, day));
  const people = [...new Set(own.map((bar) => bar.person_id).filter(Boolean))];
  if (!people.length) return [];
  // Only runs: a member keeps working in a conversation alongside other
  // work, so one elsewhere does not mean it was busy.
  const runs = (bars: TicketTimelineBar[]) =>
    bars.filter((bar) => bar.mode === "workflow" && !ownTraces.has(bar.trace_id));
  const elsewhere = data.tickets
    .filter((other) => other.url !== ticket.url)
    .flatMap((other) =>
      [
        ...sessionBars(runs(other.work)),
        ...other.pulls.flatMap((pull) => [
          ...sessionBars(runs(pull.work)),
          ...sessionBars(runs(pull.reviews), true),
        ]),
      ].map((bar) => ({ ...bar, on: other.label })),
    );
  const members = new Map(data.members.map((member) => [member.person_id, member]));
  return [
    { key: "members", ticket: -1, depth: 0, label: t("timeline.rows.others"), bars: [] },
    ...people.map((person) => {
      const member = members.get(person);
      const name = member?.name ?? person;
      return {
        key: `members:${person}`,
        ticket: -1,
        depth: 1,
        label: (
          <span className="timeline-member">
            <TimelineAvatar person={person} member={member} />
            <span className="timeline-label-text" title={name}>
              {t("timeline.rows.elsewhere", { name })}
            </span>
          </span>
        ),
        bars: elsewhere.filter((bar) => bar.person_id === person),
      };
    }),
  ];
}

/** Allow room for the minimum rendered width when stacking upstream checks. */
function barLanes(bars: TimedBar[], day: Span, trackWidth: number): TimedBar[][] {
  const minimum = trackWidth ? (100 * MIN_BAR_WIDTH) / trackWidth : 0;
  const lanes: { bars: TimedBar[]; end: number }[] = [];
  for (const bar of [...bars].sort((a, b) => a.start - b.start || a.end - b.end)) {
    const start = Math.min(percent(bar.start, day), 100 - minimum);
    const end = Math.max(start + minimum, percent(bar.end, day));
    const lane = lanes.find((lane) => lane.end < start);
    if (lane) {
      lane.bars.push(bar);
      lane.end = end;
    } else {
      lanes.push({ bars: [bar], end });
    }
  }
  return lanes.map((lane) => lane.bars);
}

function jobBars(attempts: TicketTimelineAttempt[], now: number): TimedBar[] {
  return attempts
    .map((attempt) => attemptBar(attempt, now))
    .filter((bar): bar is TimedBar => bar !== null);
}

function TimelineAvatar({ person, member }: { person: string; member?: TimelineMember }) {
  const name = member?.name ?? person;
  const label = name === person ? person : `${name} (${person})`;
  return (
    <Tooltip label={label} events={{ hover: true, focus: true, touch: true }}>
      <span className="timeline-avatar" role="img" aria-label={label} tabIndex={0}>
        <MemberAvatar
          name={name}
          kind={member?.person_type === "agent" ? "agent" : undefined}
          avatarUrl={member ? memberAvatarUrl(person) : null}
          decorative
        />
      </span>
    </Tooltip>
  );
}

function ItemLink({ url, label, title }: { url: string; label: string; title: string }) {
  const path = inAppPath(url);
  const text = `${label} ${title}`;
  return path ? (
    <WorkspaceLink to={path} title={`${label} ${title}`}>
      {text}
    </WorkspaceLink>
  ) : (
    <a href={url} title={`${label} ${title}`}>
      {text}
    </a>
  );
}
