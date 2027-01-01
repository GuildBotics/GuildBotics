// The relations figure: the levels of cards and frames laid out by CSS, the
// lines between them drawn over it in SVG, and the drags that relate and order tickets.

import { ActionIcon, Button, Text } from "@mantine/core";
import { ListStart, Plus } from "lucide-react";
import { AttentionDot } from "../../../ui/AttentionDot";
import { TicketLink } from "../ticket/TicketLink";
import { PanelHeader } from "./PanelHeader";
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type DragEvent,
  type MouseEvent,
  type PointerEvent,
  type RefObject,
  type ReactNode,
} from "react";
import { ticketRef, type Card, type Lane } from "../../api/types";
import type { Person } from "../../components/PeoplePicker";
import { useT } from "../../i18n";
import { insertReady, linkEdit, parentEdit, unlinkEdit, type Edit } from "./edits";
import { hasRelations, type Graph, type GraphEdge, type Level } from "./graph";
import { RelationCard, type Addition, type PickupTag } from "./RelationCard";

/** How long a gap the card could not go into stays marked after the drag: the dragged card hid it. */
const REFUSAL_MS = 4000;

/** The drop target meaning "the figure's background": out of every parent. */
const BACKGROUND = "\u0000background";

/** A drop back into the new tickets panel. */
const FRESH = "\u0000fresh";

/** Where in its lane a card is put: just before or after another ticket. */
type Place = { before: string } | { after: string };

/** Where a drop goes: onto a card or frame, or the background (`ref`), or beside a card among its siblings (`side`). */
interface Aim {
  ref: string;
  side?: "before" | "after";
  /** What the drop does (a lane: the card moved to its start); null beside a card where it cannot go (only among tickets of its own lane). */
  drop: Edit | Place | { lane: Lane } | null;
  /** What can be placed here, or where a panel row can go. */
  refused?: string;
}

/** What the figure is drawn with and reports back. */
interface Props {
  graph: Graph;
  cards: Card[];
  lanes: Lane[];
  people: Person[];
  loadChecks: Set<string>;
  filterLabel: string;
  /** The ticket whose lane is being changed. */
  moving: string | null;
  /** Whether relations may be changed (false while the tickets shown are incomplete or a change is being written). */
  editable: boolean;
  onToggle: (ref: string, open: boolean) => void;
  onLane: (card: Card, lane: Lane) => void;
  /** Puts a card in its lane just before or after another ticket. */
  onPlace: (card: Card, at: Place) => void;
  onEdit: (edit: Edit, card: string) => void;
  /** What is said of a card: in the panel while it is open, if the change was made there. */
  feedback: { card: string; inPanel?: boolean; content: ReactNode } | null;
  onAdd: (card: Card, addition: Addition) => void;
  /** A ticket to bring into view once the figure shows it (a new one); `onRevealed` is called then. */
  reveal: string | null;
  onRevealed: () => void;
  freshPanel: {
    rows: Card[];
    marked: ReadonlySet<string>;
    onClose: () => void;
    onAdd?: () => void;
    /** Moves a row's ticket to the top of Ready. */
    onReady: (card: Card) => void;
  } | null;
  /** The cards' places in their assignees' pickup orders (the owner's only). */
  tags: ReadonlyMap<string, PickupTag> | null;
  onTag: (ref: string, assignee: string) => void;
  /** The ticket a row of the pickup order points at: its card, or the closed parent it is in, is marked. */
  highlight: string | null;
  /** A ticket to scroll to (a new object each time), as `highlight` finds it; the frames stay as they are. */
  point: { ref: string } | null;
  /** The selected ticket: its card is marked. */
  selected: string | null;
  /** Selects a ticket, or (null) lets the selected one go. */
  onSelect: (ref: string | null) => void;
}

const edgeKey = (e: GraphEdge) => `${e.from}>${e.to}`;

// Dependencies can push a card far down its column. Only the normal row
// spacing beside a card is a gap. Leave other space to the enclosing frame or canvas.
function gapAnchor(column: Element, { clientX, clientY }: DragEvent) {
  const spacing = parseFloat(getComputedStyle(column).rowGap);
  return [...column.children].find((child) => {
    const box = child.getBoundingClientRect();
    if (clientX < box.left || clientX > box.right) return false;
    const distance = Math.max(box.top - clientY, clientY - box.bottom);
    return distance >= 0 && distance <= spacing;
  });
}

export function Figure({
  graph,
  cards,
  lanes,
  people,
  loadChecks,
  filterLabel,
  moving,
  editable,
  onToggle,
  onLane,
  onPlace,
  onEdit,
  feedback,
  onAdd,
  reveal,
  onRevealed,
  freshPanel,
  tags,
  onTag,
  highlight,
  point,
  selected,
  onSelect,
}: Props) {
  const t = useT();
  const scrollRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const canvasRef = useRef<HTMLDivElement>(null);
  const linkingRef = useRef(false);
  const startLinkRef = useRef<(card: Card, e: PointerEvent<HTMLElement>) => void>(() => {});
  const draggedRef = useRef<Element | null>(null);
  const [dragging, setDragging] = useState<Card | null>(null);
  const [target, setTarget] = useState<Aim | null>(null);
  const byRef = useMemo(() => new Map(cards.map((c) => [ticketRef(c), c])), [cards]);
  // Where a ticket is in the figure: its card, or the closed parent it is in; null when the filter hides it.
  const standIn = useMemo(() => {
    const drawn = new Set<string>();
    const walk = (l: Level) => {
      for (const n of l.flat()) {
        drawn.add(n.ref);
        if (n.inner) walk(n.inner);
      }
    };
    walk(graph.level);
    return (ref: string): string | null => {
      if (!graph.shown.has(ref)) return null;
      let at: string | undefined = ref;
      while (at && !drawn.has(at)) {
        const parent: Card["parent"] | undefined = byRef.get(at)?.parent;
        at = parent ? ticketRef(parent) : undefined;
      }
      return at ?? null;
    };
  }, [graph, byRef]);
  const lit = highlight ? standIn(highlight) : null;
  const feedbackRef = useRef<HTMLDivElement>(null);
  const feedbackCard = feedback?.card ?? null;
  const madeInPanel = freshPanel && feedback?.inPanel;
  const feedbackAnchor = !madeInPanel && feedbackCard && standIn(feedbackCard);
  const panelFeedback =
    madeInPanel || (!feedbackAnchor && freshPanel?.rows.some((c) => ticketRef(c) === feedbackCard));
  useEffect(() => {
    if (feedbackAnchor)
      feedbackRef.current?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [feedbackAnchor, feedbackCard, graph]);
  // The reveal will open collapsed frames. Attach the notice once its card appears.
  const resultAt = (ref: string) =>
    feedbackAnchor === ref &&
    (feedbackCard !== reveal || feedbackCard === ref) && (
      <div className="rel-feedback" ref={feedbackRef}>
        {feedback?.content}
      </div>
    );

  // Only a new request scrolls: the figure changing under a row does not.
  const pointedRef = useRef<{ ref: string } | null>(null);
  useEffect(() => {
    if (point === pointedRef.current) return;
    pointedRef.current = point;
    const ref = point && standIn(point.ref);
    const el = ref
      ? [...(contentRef.current?.querySelectorAll("[data-ticket]") ?? [])].find(
          (e) => e.getAttribute("data-ticket") === ref,
        )
      : undefined;
    el?.scrollIntoView({ block: "center", inline: "center", behavior: "smooth" });
  }, [point, standIn]);

  const freshRef = useRef<HTMLElement>(null);
  useEffect(() => {
    if (!reveal) return;
    const el = [
      ...(contentRef.current?.querySelectorAll("[data-ticket]") ?? []),
      ...(freshRef.current?.querySelectorAll("[data-ticket]") ?? []),
    ].find((e) => e.getAttribute("data-ticket") === reveal);
    if (!el) return;
    el.scrollIntoView({ block: "center", inline: "center", behavior: "smooth" });
    const card = el.querySelector(":scope > .rel-card > .card");
    const ring = card ? "0 0 0 4px" : "inset 0 0 0 3px";
    (card ?? el).animate?.(
      [{ boxShadow: ring + " var(--color-brand)" }, { boxShadow: ring + " transparent" }],
      { duration: 2000, easing: "ease-out" },
    );
    onRevealed();
  }, [reveal, graph, onRevealed]);

  // A gap the card could not go into stays marked for a while after the drag.
  useEffect(() => {
    if (dragging || !target) return;
    const timer = setTimeout(() => setTarget(null), REFUSAL_MS);
    return () => clearTimeout(timer);
  }, [dragging, target]);

  // A line drawn from a handle ends in a click on what both ends share: not a selection.
  const linkedRef = useRef(false);
  const onLinkStart = useCallback((card: Card, e: PointerEvent<HTMLElement>) => {
    linkedRef.current = true;
    startLinkRef.current(card, e);
  }, []);
  // A click on a card selects it (again: lets it go), one on the background lets it go;
  // one on a control of a card or a line does what the control does.
  const onClick = (e: MouseEvent) => {
    if (linkedRef.current) return;
    const el = e.target instanceof Element ? e.target : null;
    // Not one in what a card opens over the page (its menus), nor on a control.
    if (
      !el ||
      !contentRef.current?.contains(el) ||
      el.closest("a, button, input, svg, .rel-handle")
    )
      return;
    const card = el.closest(".rel-card")?.closest("[data-ticket]")?.getAttribute("data-ticket");
    onSelect(card && card !== selected ? card : null);
  };

  // The selected ticket, or the one just let go, stays where it is on the screen while the figure is
  // laid out again around it (its closed relations come and go): the figure scrolls as far as its
  // card moves, until the viewer scrolls or presses in the figure. Places are the cards' in the
  // figure, so scrolling does not change them.
  const keptRef = useRef<string | null>(null);
  const lastSelectedRef = useRef<string | null>(null);
  const placesRef = useRef(new Map<string, { left: number; top: number }>());
  useLayoutEffect(() => {
    keptRef.current = selected ?? lastSelectedRef.current;
    lastSelectedRef.current = selected;
  }, [selected]);
  const letGo = () => {
    keptRef.current = null;
  };

  // Cards are put level with what they wait for, and lines follow the cards:
  // done once the layout is and whenever a card or the figure changes size.
  useLayoutEffect(() => {
    const scroll = scrollRef.current;
    const content = contentRef.current;
    if (!scroll || !content) return;
    const draw = () => {
      // A line meets a ticket's own card: an open parent's is its frame's header, as wide as the frame.
      const cardOf = (el: Element) =>
        (el.querySelector(":scope > .rel-card") ?? el).getBoundingClientRect();
      const anchors = new Map(
        [...content.querySelectorAll<HTMLElement>("[data-ticket]")].map((el) => [
          el.dataset["ticket"] as string,
          el,
        ]),
      );
      // In document order, so what a ticket waits for (in a column to its left) already stands where it stays:
      // a ticket is pushed down so its card's middle meets the topmost of their middles, its column's order kept.
      // Only what comes before it counts: a cycle would push its tickets down without end.
      for (const [ref, el] of anchors) {
        const card = cardOf(el);
        const middles = graph.edges.flatMap((e) => {
          const from = e.to === ref ? anchors.get(e.from) : undefined;
          if (!from || !(from.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING))
            return [];
          const r = cardOf(from);
          return [r.top + r.height / 2];
        });
        const natural = card.top - (parseFloat(el.style.marginTop) || 0);
        const push =
          middles.length > 0 ? Math.round(Math.min(...middles) - card.height / 2 - natural) : 0;
        el.style.marginTop = push > 0 ? `${push}px` : "";
      }
      const origin = content.getBoundingClientRect();
      const rects = new Map([...anchors].map(([ref, el]) => [ref, cardOf(el)]));
      for (const g of content.querySelectorAll<SVGGElement>("g[data-from]")) {
        const a = rects.get(g.dataset["from"] as string);
        const b = rects.get(g.dataset["to"] as string);
        if (!a || !b) continue;
        const [x1, y1] = [a.right - origin.left, a.top + a.height / 2 - origin.top];
        const [x2, y2] = [b.left - origin.left, b.top + b.height / 2 - origin.top];
        const d = curve(x1, y1, x2, y2);
        for (const p of g.querySelectorAll("path")) p.setAttribute("d", d);
        const remove = g.querySelector("foreignObject");
        remove?.setAttribute("x", String(x2 - 38));
        remove?.setAttribute("y", String(y2 - 12));
      }
      const places = new Map(
        [...rects].map(([ref, r]) => [
          ref,
          { left: r.left - origin.left, top: r.top - origin.top },
        ]),
      );
      const kept = keptRef.current;
      const was = kept ? placesRef.current.get(kept) : undefined;
      const now = kept ? places.get(kept) : undefined;
      placesRef.current = places;
      if (was && now) {
        // The figure is made large enough to scroll that far: the cards around may end short of it.
        const left = Math.max(0, scroll.scrollLeft + now.left - was.left);
        const top = Math.max(0, scroll.scrollTop + now.top - was.top);
        content.style.minWidth = `max(100%, ${left + scroll.clientWidth}px)`;
        content.style.minHeight = `max(100%, ${top + scroll.clientHeight}px)`;
        scroll.scrollLeft = left;
        scroll.scrollTop = top;
      }
    };
    draw();
    const observer = new ResizeObserver(draw);
    observer.observe(scroll);
    observer.observe(content);
    for (const el of content.querySelectorAll("[data-ticket]")) observer.observe(el);
    return () => observer.disconnect();
  }, [graph]);

  // A panel row enters Ready at any level. Cards already in the figure reorder among siblings.
  const aimFor = (dragged: Card, e: DragEvent): Aim | null => {
    const from = draggedRef.current;
    if (e.currentTarget === freshRef.current)
      return from && !hasRelations(dragged) && dragged.lane !== "new"
        ? { ref: FRESH, drop: { lane: "new" } }
        : null;
    const refOf = (n: Element | null) => n?.getAttribute("data-ticket") ?? "";
    const target = e.target instanceof Element ? e.target : null;
    const column = target?.matches(".rel-column") ? target : null;
    const gap = column && (!from || column === from.parentElement) && gapAnchor(column, e);
    const el = gap ?? target?.closest("[data-ticket]");
    if (el && (from ? el !== from && el.parentElement === from.parentElement : !column || gap)) {
      const box = el.getBoundingClientRect();
      const band =
        (el.querySelector(":scope > .rel-card") ?? el).getBoundingClientRect().height / 4;
      const side =
        e.clientY < box.top + band ? "before" : e.clientY > box.bottom - band ? "after" : null;
      if (side) {
        const [above, below] =
          side === "before" ? [el.previousElementSibling, el] : [el, el.nextElementSibling];
        if (from && (above === from || below === from)) return null;
        const lane = from ? dragged.lane : "ready";
        const inLane = (n: Element | null) => byRef.get(refOf(n))?.lane === lane;
        const at = inLane(below)
          ? { before: refOf(below) }
          : inLane(above)
            ? { after: refOf(above) }
            : null;
        if (at) {
          const parent = byRef.get(refOf(el.parentElement?.closest("[data-ticket]") ?? null));
          return { ref: refOf(el), side, drop: from ? at : insertReady(dragged, parent, at) };
        }
        const lanes = [above, below].flatMap((n) => byRef.get(refOf(n))?.lane ?? []);
        return {
          ref: refOf(el),
          side,
          drop: null,
          refused: from
            ? t("relations.lanesOnly", {
                lanes: [...new Set(lanes)].map((lane) => t(`lane.${lane}`)).join(t("relations.or")),
              })
            : t("relations.readyGap"),
        };
      }
    }
    const ref = el
      ? refOf(el)
      : e.target instanceof Node && canvasRef.current?.contains(e.target)
        ? BACKGROUND
        : null;
    if (ref === null) return null;
    const over = ref === BACKGROUND ? null : byRef.get(ref);
    if (over === undefined) return null;
    const drop =
      parentEdit(dragged, over) ??
      (!over && dragged.lane === "new" ? { lane: "ready" as const } : null);
    return drop && { ref, drop };
  };
  const dragProps = (card: Card) => ({
    draggable: editable,
    onDragStart: (e: DragEvent<HTMLElement>) => {
      e.stopPropagation();
      if (linkingRef.current) {
        e.preventDefault();
        return;
      }
      e.dataTransfer.setData("text/plain", ticketRef(card));
      e.dataTransfer.effectAllowed = "move";
      draggedRef.current = freshRef.current?.contains(e.currentTarget)
        ? null
        : e.currentTarget.closest("[data-ticket]");
      setDragging(card);
    },
    onDragEnd: () => {
      setDragging(null);
      setTarget((aim) => (aim?.refused ? aim : null));
    },
  });
  const onDragOver = (e: DragEvent) => {
    if (!dragging) return;
    const aim = aimFor(dragging, e);
    if (aim?.drop) e.preventDefault();
    setTarget((prev) =>
      prev?.ref === aim?.ref && prev?.side === aim?.side && prev?.refused === aim?.refused
        ? prev
        : aim,
    );
  };
  const onDrop = (e: DragEvent) => {
    if (!dragging) return;
    e.preventDefault();
    const drop = aimFor(dragging, e)?.drop;
    setDragging(null);
    setTarget(null);
    if (!drop) return;
    if ("changes" in drop) onEdit(drop, ticketRef(dragging));
    else if ("lane" in drop) onLane(dragging, drop.lane);
    else onPlace(dragging, drop);
  };

  const node = (card: Card, isOpen: boolean | undefined) => (
    <RelationCard
      busy={moving === ticketRef(card)}
      editable={editable}
      card={card}
      lanes={lanes}
      people={people}
      loadChecks={loadChecks}
      filterLabel={filterLabel}
      open={isOpen}
      dim={graph.faint.has(ticketRef(card))}
      tag={tags?.get(ticketRef(card))}
      highlighted={lit === ticketRef(card)}
      onTag={onTag}
      onToggle={onToggle}
      onLane={onLane}
      onLinkStart={onLinkStart}
      onAdd={onAdd}
    />
  );
  const anchorClass = (base: string, ref: string) =>
    [
      base,
      target?.ref === ref &&
        (target.side ? `insert-${target.side}${target.refused ? " refused" : ""}` : "drop-target"),
      dragging && ticketRef(dragging) === ref && "dragging",
    ]
      .filter(Boolean)
      .join(" ");
  // An anchor is a card, or an open parent's frame: its card as the header, then its children's level.
  // Opening keeps the card where it was in the tree, so it keeps the focus.
  const anchor = (card: Card, inner: Level | null, isOpen: boolean | undefined) => {
    const ref = ticketRef(card);
    return (
      <div
        key={ref}
        className={anchorClass(inner ? "rel-frame" : "rel-node", ref)}
        data-ticket={ref}
      >
        <div
          className={`rel-card${selected === ref ? " selected" : ""}`}
          aria-current={selected === ref || undefined}
          {...dragProps(card)}
        >
          {node(card, isOpen)}
          {resultAt(ref)}
        </div>
        {target?.ref === ref && target.refused && (
          <span className={`rel-refused ${target.side}`} role="status">
            {target.refused}
          </span>
        )}
        {inner && level(inner)}
      </div>
    );
  };
  const level = (l: Level) => (
    <div className="rel-level">
      {l.map((column, i) => (
        <div className="rel-column" key={i}>
          {column.map((n) => anchor(n.card, n.inner, n.hasChildren ? n.inner !== null : undefined))}
        </div>
      ))}
    </div>
  );

  return (
    <>
      <div className="relations-scroll" ref={scrollRef} onPointerDown={letGo} onWheel={letGo}>
        {feedback && !panelFeedback && !feedbackAnchor && (
          <div className="rel-feedback rel-feedback-sticky">{feedback.content}</div>
        )}
        <div
          ref={contentRef}
          className={`relations-content${dragging ? " relating" : ""}`}
          onDragOver={onDragOver}
          onDrop={onDrop}
          onPointerDownCapture={() => {
            linkedRef.current = false;
          }}
          onClick={onClick}
        >
          <div
            ref={canvasRef}
            className={`relations-canvas${target?.ref === BACKGROUND ? " drop-target" : ""}`}
          >
            {graph.level.length === 0 ? (
              <p className="relations-empty">
                {t(
                  graph.fresh.length === 0
                    ? "relations.empty"
                    : freshPanel
                      ? "relations.freshShown"
                      : "relations.openFresh",
                )}
              </p>
            ) : (
              level(graph.level)
            )}
          </div>
          <Lines edges={graph.edges} editable={editable} onEdit={onEdit} />
          <LinkDraft
            contentRef={contentRef}
            startRef={startLinkRef}
            linkingRef={linkingRef}
            byRef={byRef}
            editable={editable}
            onEdit={onEdit}
          />
        </div>
      </div>
      {freshPanel && (
        <aside
          ref={freshRef}
          className={anchorClass("pickup-panel", FRESH)}
          aria-label={t("relations.fresh", { count: freshPanel.rows.length })}
          onDragOver={onDragOver}
          onDrop={onDrop}
        >
          <PanelHeader
            title={t("relations.fresh", { count: freshPanel.rows.length })}
            close={t("relations.closeFresh")}
            onClose={freshPanel.onClose}
          />
          <Button
            variant="default"
            leftSection={<Plus size={16} />}
            disabled={!freshPanel.onAdd}
            onClick={freshPanel.onAdd}
          >
            {t("board.add")}
          </Button>
          {freshPanel.rows.length === 0 ? (
            <Text size="sm" c="dimmed" className="empty-row">
              {t("relations.noFresh")}
            </Text>
          ) : (
            <ul className="list pickup-list">
              {freshPanel.rows.map((card) => (
                <li
                  key={ticketRef(card)}
                  data-ticket={ticketRef(card)}
                  className="list-row pickup-row fresh-row"
                  // A related ticket is placed by its card in the figure.
                  {...(!hasRelations(card) && dragProps(card))}
                >
                  {freshPanel.marked.has(ticketRef(card)) ? (
                    <AttentionDot label={t("relations.unseen")} />
                  ) : (
                    <span />
                  )}
                  <TicketLink
                    draggable={false}
                    repo={card.repository}
                    ticketKey={card.key}
                    title={card.title}
                  >
                    <Text component="div" size="sm" truncate>
                      {card.title}
                    </Text>
                    <Text component="div" size="xs" c="dimmed" truncate>
                      {ticketRef(card)} {card.labels.join(" · ")}
                    </Text>
                  </TicketLink>
                  <ActionIcon
                    color="neutral"
                    title={t("relations.topReady")}
                    aria-label={t("relations.topReady")}
                    disabled={!editable}
                    onClick={() => freshPanel.onReady(card)}
                  >
                    <ListStart size={16} />
                  </ActionIcon>
                </li>
              ))}
            </ul>
          )}
          {panelFeedback && feedback?.content}
        </aside>
      )}
    </>
  );
}

/** A horizontal S-curve from the right of one box to the left of another. */
function curve(x1: number, y1: number, x2: number, y2: number): string {
  const dx = Math.max(40, Math.abs(x2 - x1) / 2);
  return `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`;
}

/** The arrowhead of a layer's lines (each layer colours its own). */
const arrow = (id: string) => (
  <defs>
    <marker
      id={id}
      viewBox="0 0 10 10"
      refX="9"
      refY="5"
      markerWidth="7"
      markerHeight="7"
      orient="auto-start-reverse"
    >
      <path d="M 0 0 L 10 5 L 0 10 z" />
    </marker>
  </defs>
);

/**
 * The lines, behind the cards so the cards stay readable: they show in the gaps
 * between them. A line hovered there (or whose "×" has the focus) is drawn
 * again in front of the cards, so it can be followed across them. Its own
 * state, so a hover re-renders only the lines.
 */
function Lines({
  edges,
  editable,
  onEdit,
}: {
  edges: GraphEdge[];
  editable: boolean;
  onEdit: (edit: Edit, card: string) => void;
}) {
  const t = useT();
  const [front, setFront] = useState<string | null>(null);
  return (
    <>
      <svg className="rel-lines" role="group" aria-label={t("relations.title")}>
        {arrow("rel-arrow")}
        {edges.map((e) => {
          const key = edgeKey(e);
          const show = () => setFront(key);
          const hide = () => setFront((k) => (k === key ? null : k));
          return (
            <g
              key={key}
              className={`rel-edge${e.dashed ? " dashed" : ""}`}
              data-from={e.from}
              data-to={e.to}
              onPointerEnter={show}
              onPointerLeave={hide}
              onFocus={show}
              onBlur={hide}
            >
              <path className="rel-edge-line" markerEnd="url(#rel-arrow)" />
              <path className="rel-edge-hit" />
              {e.blocker && e.blocked && (
                // Just before the arrow, in the gap left of its card: never under a card.
                <foreignObject width="24" height="24">
                  <button
                    type="button"
                    className="rel-edge-remove"
                    aria-label={t("relations.unlink", { blocked: e.to, blocker: e.from })}
                    title={t("relations.unlink", { blocked: e.to, blocker: e.from })}
                    disabled={!editable}
                    onClick={() => onEdit(unlinkEdit(e.blocker as Card, e.blocked as Card), e.to)}
                  >
                    ×
                  </button>
                </foreignObject>
              )}
            </g>
          );
        })}
      </svg>
      <svg className="rel-front" aria-hidden>
        {arrow("rel-arrow-front")}
        {edges.map((e) => (
          <g
            key={edgeKey(e)}
            className={`rel-edge${e.dashed ? " dashed" : ""}${front === edgeKey(e) ? " front" : ""}`}
            data-from={e.from}
            data-to={e.to}
          >
            <path className="rel-edge-line" markerEnd="url(#rel-arrow-front)" />
          </g>
        ))}
      </svg>
    </>
  );
}

interface Draft {
  from: Card;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
  /** The card under the pointer that the line can be dropped on. */
  to: Card | null;
}

/**
 * The line being drawn from a card's handle to the pointer. Its state is its
 * own, so following the pointer re-renders only it; the figure calls it through `startRef`.
 */
function LinkDraft({
  contentRef,
  startRef,
  linkingRef,
  byRef,
  editable,
  onEdit,
}: {
  contentRef: RefObject<HTMLDivElement | null>;
  startRef: RefObject<(card: Card, e: PointerEvent<HTMLElement>) => void>;
  linkingRef: RefObject<boolean>;
  byRef: Map<string, Card>;
  editable: boolean;
  onEdit: (edit: Edit, card: string) => void;
}) {
  const t = useT();
  const [draft, setDraft] = useState<Draft | null>(null);
  const stopRef = useRef<() => void>(() => {});

  useLayoutEffect(() => {
    startRef.current = (from, e) => {
      const content = contentRef.current;
      if (!editable || !content || e.button !== 0) return;
      const at = (x: number, y: number) => {
        const origin = content.getBoundingClientRect();
        return [x - origin.left, y - origin.top] as const;
      };
      const handle = e.currentTarget.getBoundingClientRect();
      const [x1, y1] = at(handle.left + handle.width / 2, handle.top + handle.height / 2);
      const origin = e.currentTarget.closest("[data-ticket]");
      // Not its own frame or a card in its frame: a dependency between a parent and its descendant is not drawn.
      const toUnder = (target: EventTarget | null) => {
        const el = target instanceof Element ? target.closest("[data-ticket]") : null;
        if (!el || !origin || el.contains(origin) || origin.contains(el)) return null;
        const over = byRef.get(el.getAttribute("data-ticket") ?? "");
        return over && linkEdit(from, over) ? over : null;
      };
      const move = (ev: globalThis.PointerEvent) => {
        const [x2, y2] = at(ev.clientX, ev.clientY);
        setDraft({ from, x1, y1, x2, y2, to: toUnder(ev.target) });
      };
      const up = (ev: globalThis.PointerEvent) => {
        const to = toUnder(ev.target);
        stopRef.current();
        const edit = to && linkEdit(from, to);
        if (to && edit) onEdit(edit, ticketRef(to));
      };
      stopRef.current = () => {
        window.removeEventListener("pointermove", move);
        window.removeEventListener("pointerup", up);
        window.removeEventListener("pointercancel", stopRef.current);
        content.classList.remove("relating");
        linkingRef.current = false;
        setDraft(null);
      };
      window.addEventListener("pointermove", move);
      window.addEventListener("pointerup", up);
      window.addEventListener("pointercancel", stopRef.current);
      // Lines under the pointer would hide the cards from it.
      content.classList.add("relating");
      linkingRef.current = true;
      setDraft({ from, x1, y1, x2: x1, y2: y1, to: null });
    };
  }, [startRef, contentRef, linkingRef, byRef, editable, onEdit]);
  useEffect(() => () => stopRef.current(), []);

  if (!draft) return null;
  return (
    <>
      <svg className="rel-draft" aria-hidden>
        {arrow("rel-arrow-draft")}
        <path d={curve(draft.x1, draft.y1, draft.x2, draft.y2)} markerEnd="url(#rel-arrow-draft)" />
      </svg>
      {draft.to && (
        <div
          className="rel-draft-hint"
          role="status"
          style={{ left: draft.x2 + 14, top: draft.y2 + 14 }}
        >
          {t("relations.waits", { blocked: ticketRef(draft.to), blocker: ticketRef(draft.from) })}
        </div>
      )}
    </>
  );
}
