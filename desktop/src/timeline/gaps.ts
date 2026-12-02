// Where a ticket's work stood still: the time it was open in the day that no
// run, conversation, review or CI job of it covered.
import type {
  TicketTimelineAttempt,
  TicketTimelineBar,
  TicketTimelineTicket,
  TicketTimelinePull,
} from "../api/client";

export type Span = { start: number; end: number };

/** A bar of the chart: something of the ticket that was running. */
export type TimedBar = Span & {
  kind: "workflow" | "interactive" | "review" | "job" | "upstreamCheck";
  checkId?: string;
  host?: string;
  person_id: string;
  outcome: string | null;
  /** The job's name, for a CI job. */
  job?: string;
  runner?: string | null;
  /** When a CI job began to wait for a runner. */
  queued?: number;
  /** The other ticket it ran on, for a member's work elsewhere. */
  on?: string;
  /** A run still going on, until now. */
  running?: boolean;
};

export type Gap = Span & {
  mergeHost?: string;
  /** The bar that ended where the gap begins; none for the day's first wait. */
  before: TimedBar | null;
  /** The gap begins when the ticket's work started (it moved into progress). */
  fromStart: boolean;
  /** The bar that begins where the gap ends; none while it continues. */
  after: TimedBar | null;
  /** The ticket is still open and nothing ran since. */
  continuing: boolean;
};

/** Shorter stillness between two bars is the hand-over, not a wait. */
export const MIN_GAP_MS = 60 * 1000;

function workBar(bar: TicketTimelineBar, kind: TimedBar["kind"]): TimedBar | null {
  const start = Date.parse(bar.started_at);
  const end = Date.parse(bar.ended_at);
  if (Number.isNaN(start) || Number.isNaN(end)) return null;
  return {
    start,
    end: Math.max(start, end),
    kind,
    person_id: bar.person_id,
    outcome: bar.outcome,
    running: bar.running,
  };
}

/** Whether `span` shows in `day`: it overlaps it, or is a moment within it. */
export function shows(span: Span, day: Span): boolean {
  return span.start === span.end
    ? span.start >= day.start && span.start <= day.end
    : span.start < day.end && span.end > day.start;
}

export function sessionBars(bars: TicketTimelineBar[], review = false): TimedBar[] {
  return bars
    .map((bar) => workBar(bar, review ? "review" : bar.mode))
    .filter((bar): bar is TimedBar => bar !== null);
}

/** A CI job runs from its start; the time it was queued before that is a wait. */
export function attemptBar(attempt: TicketTimelineAttempt, now: number): TimedBar | null {
  if (!attempt.started_at) return null;
  const start = Date.parse(attempt.started_at);
  const end = attempt.finished_at ? Date.parse(attempt.finished_at) : now;
  if (Number.isNaN(start) || Number.isNaN(end)) return null;
  return {
    start,
    end: Math.max(start, end),
    kind: "job",
    person_id: "",
    outcome: attempt.conclusion ?? attempt.status,
    job: attempt.job,
    runner: attempt.runner,
    queued: Date.parse(attempt.created_at),
  };
}

export function upstreamBars({ upstream, url }: TicketTimelinePull, now: number): TimedBar[] {
  return (upstream?.checks ?? []).flatMap((check) => {
    const start = Date.parse(check.started_at);
    const end = check.completed_at ? Date.parse(check.completed_at) : now;
    if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return [];
    return [
      {
        start,
        end,
        kind: "upstreamCheck",
        person_id: "",
        job: check.name,
        host: upstream?.host,
        checkId: `${url}:${check.id}`,
        outcome: check.conclusion ?? check.status,
        running: !check.completed_at && check.status === "in_progress",
      },
    ];
  });
}

/**
 * The jobs that ended the CI of a pull request's heads: on each head, the job
 * that finished last (or still runs), until which its CI had not finished.
 */
export function endingJobs(
  jobs: { name: string; attempts: TicketTimelineAttempt[] }[],
  now: number,
): Set<string> {
  const last = new Map<string, { end: number; job: string }>();
  for (const job of jobs) {
    for (const attempt of job.attempts) {
      const bar = attemptBar(attempt, now);
      const ended = last.get(attempt.sha);
      if (bar && (!ended || bar.end > ended.end))
        last.set(attempt.sha, { end: bar.end, job: job.name });
    }
  }
  return new Set([...last.values()].map((ended) => ended.job));
}

/** Every bar of the ticket, of every row under it. Spans of being open are none of them. */
export function ticketBars(ticket: TicketTimelineTicket, now: number): TimedBar[] {
  const bars = sessionBars(ticket.work);
  for (const pull of ticket.pulls) {
    bars.push(
      ...sessionBars(pull.work),
      ...sessionBars(pull.reviews, true),
      ...upstreamBars(pull, now),
    );
    for (const job of pull.jobs) {
      for (const attempt of job.attempts) {
        const bar = attemptBar(attempt, now);
        if (bar) bars.push(bar);
      }
    }
  }
  return bars.sort((a, b) => a.start - b.start || a.end - b.end);
}

/**
 * The time in `day` the ticket's work went on, up to now: from when it moved
 * into progress until it closed. Before that it was planned or waited to be
 * picked up.
 */
export function openSpan(ticket: TicketTimelineTicket, day: Span, now: number): Span | null {
  const started = Date.parse(ticket.started_at);
  const closed = ticket.closed_at ? Date.parse(ticket.closed_at) : Infinity;
  const start = Math.max(day.start, started);
  const end = Math.min(day.end, now, closed);
  return end > start ? { start, end } : null;
}

/**
 * The gaps of `bars` within `open`: the stretches no bar covers, each with
 * the bar before and after it. Bars overlapping each other count as one.
 * What ran before `open` is left to the focus view.
 */
export function findGaps(
  bars: TimedBar[],
  open: Span,
  stillOpen: boolean,
  started = NaN,
  minimum = MIN_GAP_MS,
): Gap[] {
  const gaps: Gap[] = [];
  let cursor = open.start;
  let before: TimedBar | null = null;
  const sorted = [...bars].sort((a, b) => a.start - b.start || a.end - b.end);
  const push = (end: number, after: TimedBar | null) => {
    if (end <= cursor || end - cursor < minimum) return;
    gaps.push({
      start: cursor,
      end,
      before,
      after,
      fromStart: before === null && cursor === started,
      continuing: after === null && stillOpen,
    });
  };
  for (const bar of sorted) {
    if (bar.end <= cursor) {
      if (bar.end > open.start && (!before || bar.end >= before.end)) before = bar;
      continue;
    }
    if (bar.start >= open.end) break;
    if (bar.start > cursor) push(bar.start, bar);
    cursor = Math.max(cursor, bar.end);
    if (!before || bar.end >= before.end) before = bar;
  }
  if (cursor < open.end) push(open.end, null);
  return gaps;
}

/** Split idle intervals where an upstream merge wait begins or ends. */
function upstreamGaps(gaps: Gap[], ticket: TicketTimelineTicket, now: number): Gap[] {
  const waits = ticket.pulls.flatMap(({ upstream }) => {
    if (!upstream?.merge_wait) return [];
    const start = Date.parse(upstream.merge_wait.started_at);
    const end = upstream.merge_wait.ended_at ? Date.parse(upstream.merge_wait.ended_at) : now;
    return end > start
      ? [{ start, end, host: upstream.host, live: !upstream.merge_wait.ended_at }]
      : [];
  });
  return gaps.flatMap((gap) => {
    const overlapping = waits.filter((wait) => shows(wait, gap));
    if (!overlapping.length) return [gap];
    const edges = new Set([gap.start, gap.end]);
    for (const wait of overlapping) {
      edges.add(Math.max(gap.start, wait.start));
      edges.add(Math.min(gap.end, wait.end));
    }
    const sorted = [...edges].sort((a, b) => a - b);
    return sorted.slice(1).map((end, index) => {
      const start = sorted[index];
      const wait = overlapping.find((wait) => wait.start <= start && wait.end >= end);
      return {
        start,
        end,
        mergeHost: wait?.host,
        before: start === gap.start ? gap.before : null,
        fromStart: start === gap.start && gap.fromStart,
        after: end === gap.end ? gap.after : null,
        continuing: end === gap.end && gap.continuing && (!wait || wait.live || wait.end > end),
      };
    });
  });
}

export function ticketGaps(
  ticket: TicketTimelineTicket,
  day: Span,
  now: number,
): { bars: TimedBar[]; gaps: Gap[] } {
  const bars = ticketBars(ticket, now);
  const open = openSpan(ticket, day, now);
  if (!open) return { bars, gaps: [] };
  // Open past the gap's end: it went on after the day (or until now).
  const stillOpen = !ticket.closed_at || Date.parse(ticket.closed_at) > open.end;
  const started = Date.parse(ticket.started_at);
  const activity = bars.filter((bar) => bar.kind !== "upstreamCheck" || bar.start !== bar.end);
  const gaps = upstreamGaps(findGaps(activity, open, stillOpen, started, 0), ticket, now);
  return { bars, gaps: gaps.filter((gap) => gap.mergeHost || gap.end - gap.start >= MIN_GAP_MS) };
}

/** The gap containing `time`, if any. */
export function gapAt(gaps: Gap[], time: number): number {
  return gaps.findIndex((gap) => time >= gap.start && time < gap.end);
}
