// The ticket timeline: each ticket that moved on a day as a Gantt chart, its
// waits left as the blank between bars and spelled out when selected.
import { Card, Center, Stack, Text, Tooltip } from "@mantine/core";
import { useElementSize } from "@mantine/hooks";
import { useQuery } from "@tanstack/react-query";
import { ChevronDown, ChevronLeft, ChevronRight } from "lucide-react";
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
import { focusSpan, ticks, tickLabel, workSpan } from "./scale";

const BAR_KINDS = ["work", "review", "job", "upstreamCheck"] as const;

function barKind(bar: TimedBar) {
  return bar.kind === "interactive" || bar.kind === "workflow" ? "work" : bar.kind;
}
const MIN_BAR_WIDTH = 8;

type Names = Map<string, string>;
type TimelineMember = TicketTimelineResponse["members"][number];
type Members = Map<string, TimelineMember>;
type Selection = { ticket: string; start: number };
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
  const paramsForTimeline = {
    start: range.start.toISOString(),
    end: range.end.toISOString(),
    ticket: focused ? (focus ?? undefined) : undefined,
  };
  const timeline = useQuery({
    queryKey: ["ticket-timeline", paramsForTimeline],
    queryFn: async () => ({
      data: await getTicketTimeline(paramsForTimeline),
      range,
      focused,
      now: Date.now(),
    }),
    // Keep the date, scale and expanded rows together while changing days.
    placeholderData: (previous) => (!focused && !previous?.focused ? previous : undefined),
    // A past span no longer changes; only one that reaches now keeps up.
    refetchInterval: () => (range.end.getTime() > Date.now() ? 30000 : false),
  });
  const locale = i18n.resolvedLanguage === "ja" ? "ja-JP" : "en-US";
  const { data, range: shown = range, now = 0 } = timeline.data ?? {};
  const span = { start: shown.start.getTime(), end: shown.end.getTime() };
  const ticket = focused ? data?.tickets.find((item) => item.url === focus) : undefined;
  const work = ticket && workSpan(ticket, now);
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
              {work && (
                <Text size="sm" c="dimmed">
                  {periodText(t, work, 0)}
                </Text>
              )}
            </div>
          ) : (
            <div className="timeline-header">
              <DateNav
                label={shown.start.toLocaleDateString(locale, {
                  year: "numeric",
                  month: "short",
                  day: "numeric",
                  weekday: "short",
                })}
                value={shown.start}
                onShift={(direction) => setDay((current) => addDays(current, direction))}
                onSelect={(next) => setDay(startOfLocalDay(next))}
              />
              {data?.summary ? (
                <dl className="timeline-summary">
                  {(
                    [
                      ["moved", data.tickets.length],
                      ["closed", data.summary.closed_tickets],
                      ["merged", data.summary.merged_pulls],
                    ] as const
                  ).map(([key, count]) => (
                    <div key={key}>
                      <Text component="dt" size="xs" c="dimmed">
                        {t(`timeline.summary.${key}`)}
                      </Text>
                      <Text component="dd" size="sm">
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
      <Card p="lg" aria-busy={timeline.isPlaceholderData}>
        {timeline.isPlaceholderData && (
          <Center pos="absolute" top={0} left={0} right={0}>
            <Loading />
          </Center>
        )}
        {timeline.error ? (
          <ErrorMessage error={timeline.error} />
        ) : data ? (
          <TimelineChart
            key={`${shown.start.toISOString()}/${focus ?? ""}`}
            data={data}
            day={span}
            now={now}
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
  if (ms < MIN_GAP_MS) return t("timeline.duration.seconds", { seconds: Math.ceil(ms / 1000) });
  const total = Math.floor(ms / 60000);
  const hours = Math.floor(total / 60);
  const minutes = total % 60;
  return hours > 0
    ? t("timeline.duration.hours", { hours, minutes })
    : t("timeline.duration.minutes", { minutes });
}

function periodText(t: TFunction, { start, end }: Span, day: number) {
  return t("timeline.period", {
    start: clock(start, day),
    end: clock(end, day),
    duration: durationText(t, end - start),
  });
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
  const details = [periodText(t, bar, day)];
  if (bar.runner) details.unshift(bar.runner);
  if (bar.queued !== undefined && bar.queued < bar.start)
    details.push(
      t("timeline.bar.queued", {
        time: clock(bar.queued, day),
        duration: durationText(t, bar.start - bar.queued),
      }),
    );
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
      duration: durationText(t, gap.end - gap.start),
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

  const selectedTicket = tickets.findIndex(({ ticket }) => ticket.url === selected?.ticket);
  const selectedGap = tickets[selectedTicket]?.gaps.find((gap) => gap.start === selected?.start);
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
          {BAR_KINDS.filter((kind) => visibleKinds.has(kind)).map((kind) => (
            <Text key={kind} component="span" size="xs">
              <span className="timeline-legend-swatch" data-kind={kind} aria-hidden />
              {t(`timeline.legend.${kind}`)}
            </Text>
          ))}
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
        {rows.map((row, index) => {
          const item = tickets[row.ticket];
          const gaps = item.gaps;
          const visible = row.bars.filter((bar) => shows(bar, day));
          const people = row.showPeople
            ? [...new Set(visible.map((bar) => bar.person_id).filter(Boolean))]
            : [];
          const lanes = row.stack ? barLanes(visible, day, trackWidth) : [visible];
          const hasDetail = row.ticket === selectedTicket && rows[index + 1]?.ticket !== row.ticket;
          const selectGap = (gap: Gap) => {
            setHovered(null);
            setSelected({ ticket: item.ticket.url, start: gap.start });
          };
          return (
            <Fragment key={`${item.ticket.url}:${row.key}`}>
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
                  {row.depth === 0 && (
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
