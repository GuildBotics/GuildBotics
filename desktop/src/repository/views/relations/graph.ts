// Pure layout logic of the relations graph (unit tested).

import { ticketRef, type Card, type Lane, type Ticket, type TicketRef } from "../../api/types";
import { hasFilter, matchesFilter, type CardFilter } from "../board/ordering";

// Cards are identified by their ticketRef and arrive in board order (lane order, then rank).
// The figure puts the lanes that matter most first and keeps the board's order
// within a lane: inside a column and among children. The new tickets panel instead puts
// the tickets created or commented on last first, so a problem reported again comes up.
const PRIORITY: readonly Lane[] = ["in_progress", "ready", "new", "done"];

export interface GraphNode {
  card: Card;
  ref: string;
  /** Whether the graph shows children of it (whether it has an open/close toggle). */
  hasChildren: boolean;
  /** The level of its children while it is open; null while closed or without children. */
  inner: Level | null;
}

/** Columns from left to right; each column in board order. */
export type Level = GraphNode[][];

export interface GraphEdge {
  /** The ref of the shown node the line starts from (the blocker side). */
  from: string;
  /** The ref of the shown node the line ends at (the blocked side). */
  to: string;
  /** Whether an end is a descendant gathered into a closed parent. */
  dashed: boolean;
  /** Solid lines only: the dependency itself. */
  blocker?: Card;
  blocked?: Card;
}

export interface Graph {
  /** The new tickets panel: the last created or commented on first, board order among equals. */
  fresh: Card[];
  level: Level;
  edges: GraphEdge[];
  /** The tickets the filter leaves in the figure, also those inside a closed parent. */
  shown: ReadonlySet<string>;
  /** Those of them that do not match the filter, shown faint for the matches' sake. */
  faint: ReadonlySet<string>;
}

/** Whether a ticket has a parent, a child, or a dependency, shown or not: only one without is new. */
export const hasRelations = (c: Ticket) =>
  !!c.parent || c.children.length + c.blocked_by.length + c.blocks.length > 0;

/** The lanes a ticket's menu offers: its own, and those it can move to (not New while it has relations). */
export const lanesFor = (ticket: Ticket, lanes: readonly Lane[]): Lane[] =>
  lanes.filter((lane) => lane !== "new" || ticket.lane === "new" || !hasRelations(ticket));

export const isFresh = (c: Card) => c.state === "open" && c.lane === "new" && !hasRelations(c);

/** When a ticket was created or last commented on; other changes, such as labels, do not count. */
const reportedAt = (c: Card) => Date.parse(c.comment_summary?.last_at ?? c.created_at);

/** The tickets a ticket is directly related to: its parent, its children, what it waits for, and what waits for it. */
export const directRelations = (c: Card): TicketRef[] =>
  [c.parent, ...c.children, ...c.blocked_by, ...c.blocks].filter((r) => r !== null);

export function buildGraph(
  board: Card[],
  options: {
    includeClosed: boolean;
    /** Tickets shown even when closed: the selected ticket and those directly related to it. */
    related?: ReadonlySet<string>;
    open: ReadonlySet<string>;
    filter?: CardFilter;
    /** Manual opening/closing during this filter or selection; automatic expansion never changes saved preferences. */
    openOverrides?: ReadonlyMap<string, boolean>;
  },
): Graph {
  const cards = board.toSorted((a, b) => PRIORITY.indexOf(a.lane) - PRIORITY.indexOf(b.lane));
  const loaded = new Map(cards.map((c) => [ticketRef(c), c]));
  const ancestorsOf = (members: Card[]) => {
    const ancestors = new Set<string>();
    for (const c of members) {
      for (
        let p = c.parent;
        p && !ancestors.has(ticketRef(p));
        p = loaded.get(ticketRef(p))?.parent ?? null
      )
        ancestors.add(ticketRef(p));
    }
    return ancestors;
  };
  // A closed ticket with an open descendant stays shown.
  const kept = ancestorsOf(cards.filter((c) => c.state === "open"));
  const eligible = cards.filter(
    (c) =>
      options.includeClosed ||
      c.state === "open" ||
      kept.has(ticketRef(c)) ||
      !!options.related?.has(ticketRef(c)),
  );
  const filter = options.filter;
  const filtering = filter !== undefined && hasFilter(filter);
  const matches = eligible.filter((c) => !filtering || matchesFilter(c, filter));
  const matched = new Set(matches.map(ticketRef));
  // Dependencies of matches stay within the same closed-ticket scope as the matches.
  const context = new Set(options.related);
  for (const c of matches) {
    for (const r of [...c.blocked_by, ...c.blocks]) context.add(ticketRef(r));
  }
  // A text match also reveals its immediate children within the current closed-ticket scope.
  if (filter?.text.trim()) {
    for (const c of eligible) {
      if (c.parent && matched.has(ticketRef(c.parent))) context.add(ticketRef(c));
    }
  }
  const members = filtering
    ? eligible.filter((c) => matched.has(ticketRef(c)) || context.has(ticketRef(c)))
    : eligible;
  // A ticket shown is drawn in its ancestors' frames, which open automatically while filtering.
  const framing = ancestorsOf(members);
  const ancestors = filtering ? framing : new Set<string>();
  const survivors = new Set([...members.map(ticketRef), ...framing]);
  const shown = cards.filter((c) => survivors.has(ticketRef(c)));
  // Nor can the selected ticket or one related to it: the frames around them open, and so does the
  // selected ticket's own, its children being related to it.
  const revealed = ancestorsOf(shown.filter((c) => options.related?.has(ticketRef(c))));
  const temporary = filtering || (options.related?.size ?? 0) > 0;
  const isOpen = (ref: string) =>
    (temporary ? options.openOverrides?.get(ref) : undefined) ??
    (options.open.has(ref) || ancestors.has(ref) || revealed.has(ref));
  const byRef = new Map(shown.map((c) => [ticketRef(c), c]));
  const parentOf = (c: Card) => (c.parent ? byRef.get(ticketRef(c.parent)) : undefined);

  const children = new Map<string, Card[]>();
  for (const c of shown) {
    const p = parentOf(c);
    if (p) append(children, ticketRef(p), c);
  }
  /** The refs from the root down to the card. */
  const path = (c: Card): string[] => {
    const p = parentOf(c);
    return [...(p ? path(p) : []), ticketRef(c)];
  };
  /** The card itself, or its topmost closed ancestor. */
  const rep = (c: Card) =>
    path(c)
      .slice(0, -1)
      .find((a) => !isOpen(a)) ?? ticketRef(c);

  // Within a level, sibling a precedes sibling b when a's subtree blocks b's subtree.
  const preds = new Map<string, string[]>();
  const edges = new Map<string, GraphEdge>();
  for (const blocked of shown) {
    for (const r of blocked.blocked_by) {
      const blocker = byRef.get(ticketRef(r));
      if (!blocker) continue;
      const [px, py] = [path(blocker), path(blocked)];
      const i = px.findIndex((a, j) => a !== py[j]);
      const [a, b] = [px[i], py[i]];
      // No line when one end is an ancestor of the other: it would run from inside a frame to the frame.
      if (i === -1 || a === undefined || b === undefined) continue;
      append(preds, b, a);
      const [from, to] = [rep(blocker), rep(blocked)];
      if (from === to) continue;
      const dashed = from !== ticketRef(blocker) || to !== ticketRef(blocked);
      const key = `${from}>${to}`;
      if (dashed && !edges.has(key)) edges.set(key, { from, to, dashed });
      if (!dashed) edges.set(key, { from, to, dashed, blocker, blocked });
    }
  }

  // Column = the longest chain of predecessors; an edge back to a node in progress (a cycle) is ignored.
  const column = new Map<string, number>();
  const visiting = new Set<string>();
  const columnOf = (ref: string): number => {
    const known = column.get(ref);
    if (known !== undefined) return known;
    visiting.add(ref);
    let c = 0;
    for (const p of preds.get(ref) ?? []) if (!visiting.has(p)) c = Math.max(c, columnOf(p) + 1);
    visiting.delete(ref);
    column.set(ref, c);
    return c;
  };
  for (const c of shown) columnOf(ticketRef(c));

  const fresh = shown.filter(isFresh).sort((a, b) => reportedAt(b) - reportedAt(a));
  const levelOf = (members: Card[]): Level => {
    const level: Level = [];
    for (const card of members) {
      const ref = ticketRef(card);
      const kids = children.get(ref);
      (level[columnOf(ref)] ??= []).push({
        card,
        ref,
        hasChildren: !!kids,
        inner: kids && isOpen(ref) ? levelOf(kids) : null,
      });
    }
    return level;
  };

  return {
    fresh,
    level: levelOf(shown.filter((c) => !isFresh(c) && !parentOf(c))),
    edges: [...edges.values()],
    shown: new Set(byRef.keys()),
    faint: new Set(filtering ? [...byRef.keys()].filter((ref) => !matched.has(ref)) : []),
  };
}

function append<T>(map: Map<string, T[]>, key: string, value: T) {
  const list = map.get(key);
  if (list) list.push(value);
  else map.set(key, [value]);
}
