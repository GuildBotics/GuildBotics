// The ticket updates the relations graph's drags make (unit tested).

import type { TicketPatch } from "../../api/endpoints";
import { ticketRef, type Card, type Lane } from "../../api/types";

/** A ticket's update, or its move in a lane of its board: just before or after a ticket of it (`at`), or to its start. */
export type Change = { repo: string; key: string } & (
  { patch: TicketPatch } | { lane: Lane; at?: { before: string } | { after: string } }
);

export interface Edit {
  /** Written in order. The server makes the new tickets a relation joins ready. */
  changes: Change[];
}

const edit = (card: Card, patch: TicketPatch): Edit => ({
  changes: [{ repo: card.repository, key: card.key, patch }],
});

/**
 * The update for dropping a card onto `target` (null: the graph's background);
 * null when it changes no relation. Cycles are left to the server to refuse.
 */
export function parentEdit(dragged: Card, target: Card | null): Edit | null {
  const parent = dragged.parent;
  const child = ticketRef(dragged);
  if (!target) return parent && edit(dragged, { parent: null });
  if (ticketRef(target) === child || (parent && ticketRef(target) === ticketRef(parent)))
    return null;
  return edit(dragged, { parent: target.url });
}

/** A panel row enters Ready at the chosen gap, inside its enclosing parent if any. */
export function insertReady(
  card: Card,
  parent: Card | undefined,
  at: { before: string } | { after: string },
): Edit {
  const ticket = { repo: card.repository, key: card.key };
  const changes: Change[] = [];
  if (parent) changes.push({ ...ticket, patch: { parent: parent.url } });
  changes.push({ ...ticket, lane: "ready", at });
  return { changes };
}

/** The update for drawing a line from `blocker` to `blocked`; null when it changes nothing. */
export function linkEdit(blocker: Card, blocked: Card): Edit | null {
  const ref = ticketRef(blocker);
  if (ref === ticketRef(blocked) || blocked.blocked_by.some((r) => ticketRef(r) === ref))
    return null;
  return edit(blocked, { add_blocked_by: [blocker.url] });
}

/** The update for the × on a solid line. */
export function unlinkEdit(blocker: Card, blocked: Card): Edit {
  return edit(blocked, { remove_blocked_by: [blocker.url] });
}
