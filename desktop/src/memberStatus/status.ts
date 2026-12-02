import type { RuntimeActiveWork } from "../api/client";
import type { Card } from "../repository/api/types";
import { inAppPath } from "../repository/router/routes";

export function memberWork(works: RuntimeActiveWork[], person: string): RuntimeActiveWork[] {
  return works
    .filter((work) => work.person_id === person)
    .sort((a, b) => Date.parse(b.started_at) - Date.parse(a.started_at));
}

export function assignedTickets(cards: Card[], assignee: string): Card[] {
  return cards.filter(
    (card) =>
      card.state === "open" &&
      card.lane === "in_progress" &&
      card.assignee?.name.toLowerCase() === assignee.toLowerCase(),
  );
}

export function sameItem(a: string, b: string): boolean {
  return (inAppPath(a) ?? a) === (inAppPath(b) ?? b);
}

export function authoredPullForTicket({ target }: RuntimeActiveWork, card: Card) {
  if (target?.kind !== "pull_request" || !target.authored) return undefined;
  return card.pull_requests.find((pull) => pull.state === "open" && sameItem(target.url, pull.url));
}

export function workTargetsTicket(work: RuntimeActiveWork, card: Card): boolean {
  return work.target?.kind === "ticket"
    ? sameItem(work.target.url, card.url)
    : Boolean(authoredPullForTicket(work, card));
}

export function elapsedMinutes(startedAt: string, now: number): number {
  return Math.max(0, Math.floor((now - Date.parse(startedAt)) / 60_000));
}

/** Each ticket gets one line and its first open PR gets a second. Save the last
 * line for the task-flow link when the five-line column would overflow. */
export function visibleTickets(cards: Card[]): Card[] {
  const lines = cards.map((card) =>
    card.pull_requests.some((pull) => pull.state === "open") ? 2 : 1,
  );
  if (lines.reduce((total, count) => total + count, 0) <= 5) return cards;
  let used = 0;
  return cards.slice(
    0,
    lines.findIndex((count) => (used += count) > 4),
  );
}
