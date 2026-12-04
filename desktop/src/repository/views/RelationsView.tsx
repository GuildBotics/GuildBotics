import { Button, Card as Surface, Group, Text } from "@mantine/core";
import { Plus } from "lucide-react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useSearchParams } from "react-router";
import * as api from "../api/endpoints";
import { ticketRef, type Card, type Lane, type Ticket } from "../api/types";
import { ErrorMessage, Loading, Notice, Refusal, usePersonLabel } from "../components/common";
import { Header } from "../../ui/Header";
import { type Translate, useT } from "../i18n";
import { useBoard, useCards, useMembers, usePeople, useSession } from "../query/hooks";
import { useStored } from "../../ui/storage";
import { CardFilters } from "./board/CardFilters";
import { ciUrlsOf, moveRefusal, type Notice as BoardNotice } from "./board/CardView";
import { NewTicketModal, useTicketRepos } from "./board/NewTicket";
import { ownsEscape } from "../../ui/escape";
import { hasFilter, matchesFilter, NO_FILTER, type CardFilter } from "./board/ordering";
import { readied, type Change, type Edit } from "./relations/edits";
import { Figure } from "./relations/Figure";
import type { Addition, PickupTag } from "./relations/RelationCard";
import { buildGraph, directRelations, type Level } from "./relations/graph";
import { pickupOrders, placements, reordered, restoring, type PickupRow } from "./relations/pickup";
import { PickupPanel, reasonText, type Drop } from "./relations/PickupPanel";

/** A relation written: what it changes, what the notice then says, and what undoes it. */
interface Write {
  at: NoticeLocation;
  /** Written in order. */
  changes: Change[];
  done: string;
  undo?: Undo;
  /** The ticket to bring into view once written (a new one), whether or not the change is made. */
  reveal?: string;
}

/** What undoes a change: the changes, made against the board as it is when Undo is clicked (it may have changed since). */
type Undo = (cards: readonly Card[]) => Change[];

/** What the page says after a change: the board's notice with an undo, or a refusal of the service as the ticket page shows it. */
type Said = (BoardNotice & { undo?: Undo }) | { tone: "error"; error: unknown };

type NoticeLocation = { card: string } | { assignee: string };
type LocatedNotice = { at: NoticeLocation; result: Said };

type Move = {
  card: Card;
  lane: Lane;
  at?: { before: string } | { after: string };
  originalLane: string[];
};

function undoMove({ card, lane, originalLane }: Move): Undo {
  const ref = ticketRef(card);
  return (now) => {
    const current = now.find((c) => ticketRef(c) === ref);
    // A move to Done can hide the ticket from the open-ticket query.
    if (current ? current.lane !== lane : lane !== "done") return [];
    const original = new Set(now.filter((c) => c.lane === card.lane).map(ticketRef));
    original.add(ref);
    const [placement] = restoring(originalLane, [ref], original);
    const ticket = { repo: card.repository, key: card.key };
    const restore = { ...ticket, lane: card.lane, at: placement?.at };
    if (card.lane === "done" && lane !== "done" && card.state_reason === "not_planned") {
      // Placing an open ticket in Done completes it, which can refuse open children.
      const close = { ...ticket, patch: { state: "closed", state_reason: "not_planned" } } as const;
      return restore.at ? [close, restore] : [close];
    }
    return [restore];
  };
}

/** What a new ticket made from a card's menu is made as. */
function addingNote(to: Card, as: Addition | undefined, t: Translate): string {
  const key = ticketRef(to);
  if (as === "parent")
    return to.parent
      ? t("relations.newParentBetween", { key, parent: ticketRef(to.parent) })
      : t("relations.newParentOf", { key });
  return t(as === "child" ? "relations.newChildOf" : "relations.newNextOf", { key });
}

/** A card's tag of its number in its assignee's pickup order, and whether it will not start as things are. */
function tagOf(
  row: PickupRow,
  assignee: string,
  displayName: string,
  open: boolean,
  t: Translate,
): PickupTag {
  const place = t("pickup.tagNext", { name: displayName, n: String(row.n) });
  const detail =
    row.stuck.length > 0
      ? t("pickup.wontStart", { reason: reasonText(row.stuck, t) })
      : row.waits.length > 0
        ? t("pickup.waitHint", { tickets: row.waits.map((w) => w.ticket).join(t("pickup.and")) })
        : null;
  const state = detail ? `${place}${t("pickup.sentence")}${detail}` : place;
  return {
    n: row.n,
    waiting: row.waits.length > 0,
    stuck: row.stuck.length > 0,
    label: t("pickup.hint", { state }),
    open,
    assignee,
  };
}

/** The pickup order panel: whose order it shows, and the card whose tag opened it. */
type Panel = { assignee: string; current: string | null };

/** A reorder of the pickup order to write, with the board's cards it was dropped on. */
type Reorder = Drop & { cards: Card[]; assignee: string };

/** The parents a viewer opened, as kept in the browser (a JSON array of refs). */
function openParents(stored: string | null): Set<string> {
  try {
    const refs: unknown = JSON.parse(stored ?? "[]");
    return new Set(
      Array.isArray(refs) ? refs.filter((r): r is string => typeof r === "string") : [],
    );
  } catch {
    return new Set();
  }
}

/** The cards a figure shows: those of its levels, the open frames' and the new tickets' too. */
function cardsOf(level: Level): Card[] {
  return level
    .flat()
    .flatMap((n) => ("fresh" in n ? n.fresh : [n.card, ...(n.inner ? cardsOf(n.inner) : [])]));
}

/** A workspace's tickets as a figure of their dependencies and parents. */
export function RelationsView({ workspace }: { workspace: string }) {
  const t = useT();
  const personLabel = usePersonLabel();
  const client = useQueryClient();
  const boardQuery = useBoard(workspace);
  const [searchParams] = useSearchParams();
  const [filter, setFilter] = useState<CardFilter>(() => ({
    ...NO_FILTER,
    assignees: searchParams.getAll("assignee"),
    lane: searchParams.get("lane") === "in_progress" ? "in_progress" : "",
  }));
  const [closedShown, showClosed] = useStored("branvil.relations.includeClosed");
  const includeClosed = filter.lane === "done" || closedShown === "true";
  const [opened, keepOpened] = useStored(`branvil.relations.open.${workspace}`);
  const open = useMemo(() => openParents(opened), [opened]);
  const filtering = hasFilter(filter);
  // While filtering or selecting, frames open by themselves (around matches, the selected ticket and
  // its relations), and opening or closing one by hand lasts until the filter or the selection changes:
  // neither changes what is kept in the browser.
  const [expansion, setExpansion] = useState<{
    parents: Map<string, boolean>;
    fresh?: boolean;
  }>({ parents: new Map() });
  const onFilter = (next: CardFilter) => {
    setFilter(next);
    setExpansion({ parents: new Map() });
  };
  const [notice, setNotice] = useState<LocatedNotice | null>(null);
  /** The new ticket being made: unrelated, or related to a card. */
  const [adding, setAdding] = useState<{ to?: Card; as?: Addition } | null>(null);
  const [reveal, setReveal] = useState<string | null>(null);
  const [freshOpen, setFreshOpen] = useState(false);
  const { query: repos, repos: wsRepos, repo, chooseRepo } = useTicketRepos(workspace);
  /** The ticket selected in the figure: it and the tickets directly related to it are shown, closed or not. */
  const [selected, setSelected] = useState<string | null>(null);
  // Only a change of the selection ends what was opened or closed by hand: a click on the background
  // with nothing selected keeps what was done while filtering.
  const select = useCallback(
    (ref: string | null) => {
      if (ref === selected) return;
      setSelected(ref);
      setExpansion((prev) => ({ ...prev, parents: new Map() }));
    },
    [selected],
  );

  // Closed tickets are read only when they are shown, or when one is the
  // parent of an open ticket (then it is shown too): an open ticket below a
  // closed ancestor has a closed parent itself or below an open one. A
  // selected ticket not among the open ones is closed, or has a closed relation.
  const openCards = useCards(workspace, "open");
  const openItems = openCards.data?.items ?? [];
  const lookUp = (items: Card[]) =>
    selected ? items.find((c) => ticketRef(c) === selected) : undefined;
  const selectedOpen = lookUp(openItems);
  const needAll =
    includeClosed ||
    openItems.some((c) => c.parent?.state === "closed") ||
    // While filtering, the closed tickets matching ones wait for or that wait for them are shown.
    (filtering &&
      openItems.some(
        (c) =>
          matchesFilter(c, filter) &&
          [...c.blocked_by, ...c.blocks].some((r) => r.state === "closed"),
      )) ||
    (selected !== null &&
      (!selectedOpen || directRelations(selectedOpen).some((r) => r.state === "closed")));
  const allCards = useCards(workspace, "all", needAll);
  // Relations change only once the cards they need are read; until then the
  // open ones are shown, and a failure to read them is shown with a retry.
  // Tickets read earlier and needed again count only once read again: events
  // only marked them old, and they may lack what was made or changed since.
  const [wanted, setWanted] = useState({ needAll, since: 0, reading: false });
  if (wanted.needAll !== needAll)
    setWanted({
      needAll,
      since: allCards.dataUpdatedAt,
      reading: needAll && (allCards.fetchStatus !== "idle" || allCards.data === undefined),
    });
  const reading = wanted.reading && allCards.dataUpdatedAt === wanted.since;
  const required = needAll ? allCards : openCards;
  const shown = (reading ? undefined : required.data) ?? openCards.data;
  const complete = !reading && required.data !== undefined;
  // Failed refetches keep the previous cards. A reveal waits through a retry.
  const revealing = complete && !required.isFetching && !required.isError ? reveal : null;
  const cards = useMemo(() => shown?.items ?? [], [shown]);
  const selectedCard = lookUp(cards);
  // A ticket deleted while selected is let go, so its closed tickets are not
  // read on: told only by all tickets as read since it was needed.
  if (selected && !selectedOpen && complete && !selectedCard) select(null);
  const temporary = filtering || selectedCard !== undefined;
  const related = useMemo(
    () =>
      new Set(selectedCard ? [selectedCard, ...directRelations(selectedCard)].map(ticketRef) : []),
    [selectedCard],
  );
  const graph = useMemo(
    () =>
      buildGraph(cards, {
        includeClosed,
        related,
        open,
        filter,
        openOverrides: expansion.parents,
      }),
    [cards, includeClosed, related, open, filter, expansion.parents],
  );
  const lanes = useMemo(() => boardQuery.data?.lanes ?? [], [boardQuery.data]);
  const people = usePeople();
  // Checks are loaded for the pull requests of the cards the figure shows.
  const ciUrls = useMemo(() => ciUrlsOf(cardsOf(graph.level)), [graph]);
  const refresh = () => client.invalidateQueries({ queryKey: ["board"] });

  // The owner's pickup orders: only the owner reads members' kinds, and decides what comes first.
  const owner = useSession().data?.me.kind === "owner";
  const members = useMembers();
  const isAgent = useMemo(() => {
    const agents = new Set(
      (members.data?.items ?? [])
        .filter((m) => m.kind === "agent")
        .map((m) => m.name.toLowerCase()),
    );
    return (name: string) => agents.has(name.toLowerCase());
  }, [members.data]);
  const [panel, setPanel] = useState<Panel | null>(null);
  /** A row being moved, shown before it is written (and until the cards are read again after). */
  const [preview, setPreview] = useState<{ assignee: string; order: string[] } | null>(null);
  const pointedAt = panel?.current ?? null;
  const [highlight, setHighlight] = useState<string | null>(null);
  const [point, setPoint] = useState<{ ref: string } | null>(null);
  // Before the filters: a number must not change with what is shown.
  const orders = useMemo(
    () =>
      owner && members.data
        ? pickupOrders(preview ? reordered(cards, preview.assignee, preview.order) : cards, isAgent)
        : null,
    [owner, members.data, preview, cards, isAgent],
  );
  const tags = useMemo(() => {
    if (!orders) return null;
    const tagged = new Map<string, PickupTag>();
    for (const [who, rows] of orders) {
      for (const row of rows) {
        tagged.set(row.ref, tagOf(row, who, personLabel(who), pointedAt === row.ref, t));
      }
    }
    return tagged;
  }, [orders, personLabel, pointedAt, t]);
  // Every change of what the panel shows ends a move shown before it is written: its rows are gone.
  const showPanel = useCallback((next: Panel | null | ((prev: Panel | null) => Panel | null)) => {
    setPanel(next);
    setHighlight(null);
    setPreview(null);
  }, []);
  const closePanel = useCallback(() => showPanel(null), [showPanel]);
  const onTag = useCallback(
    (ref: string, assignee: string) =>
      showPanel((prev) => (prev?.current === ref ? null : { assignee, current: ref })),
    [showPanel],
  );
  useEffect(() => {
    if (!panel && !selected) return;
    // Not an Escape that belongs elsewhere: a field typed in, an open dropdown, a drawer or modal.
    // It closes the pickup order panel first, then lets the selected ticket go.
    const onKey = (e: KeyboardEvent) => {
      if (
        e.key !== "Escape" ||
        e.defaultPrevented ||
        e.isComposing ||
        ownsEscape(e.target as HTMLElement) ||
        document.querySelector('[role="dialog"]')
      )
        return;
      if (panel) closePanel();
      else select(null);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [panel, selected, closePanel, select]);

  // The figure changes once the service has the change: a refusal leaves it as it was.
  const relate = useMutation({
    mutationFn: async ({ changes }: Write) => {
      for (const c of changes)
        await ("patch" in c
          ? api.tickets.update(c.repo, c.key, c.patch)
          : api.tickets.place(c.repo, c.key, { lane: c.lane, ...c.at }));
    },
    onMutate: () => setNotice(null),
    // Wait for the updated figure before attaching a result that can scroll it.
    onSettled: async (_ticket, error, { at, done, undo, reveal }) => {
      await refresh();
      setNotice({
        at,
        result: error ? { tone: "error", error } : { tone: "info", text: done, undo },
      });
      if (reveal) setReveal(reveal);
    },
  });
  const move = useMutation({
    mutationFn: ({ card, lane, at }: Move) =>
      api.tickets.place(card.repository, card.key, { lane, ...at }),
    onMutate: () => setNotice(null),
    onSettled: async (_ticket, error, change) => {
      await refresh();
      const { card, lane, at } = change;
      const ref = ticketRef(card);
      const result: Said = error
        ? moveRefusal(error, card, t)
        : {
            tone: "info",
            text: at
              ? t("board.reordered", { key: ref })
              : t("board.moved", { key: ref, lane: t(`lane.${lane}`) }),
            undo: undoMove(change),
          };
      setNotice({ at: { card: ref }, result });
    },
  });

  // Written in turn; a refusal stops it, and what was written can be undone.
  const reorder = useMutation({
    mutationFn: async ({ moved, order, group, lane, cards: latest }: Reorder): Promise<Said> => {
      const byRef = new Map(latest.map((c) => [ticketRef(c), c]));
      const readyNow = new Set(
        latest.filter((c) => c.state === "open" && c.lane === "ready").map(ticketRef),
      );
      const plan = placements(order, group, readyNow);
      if ("stale" in plan) return { tone: "info", text: t("pickup.stale", { key: plan.stale }) };
      const done: string[] = [];
      // Put back against the board as it is then: a ticket may have left the Ready lane meanwhile.
      const undo = (): Undo | undefined => {
        const moved = [...done];
        if (moved.length === 0) return undefined;
        return (now) => {
          const nowByRef = new Map(now.map((c) => [ticketRef(c), c]));
          const ready = new Set(
            now.filter((c) => c.state === "open" && c.lane === "ready").map(ticketRef),
          );
          return restoring(lane, moved, ready).map(({ ref, at }) => {
            const c = nowByRef.get(ref) as Card;
            return { repo: c.repository, key: c.key, lane: "ready" as const, at };
          });
        };
      };
      for (const { ref, at } of plan.writes) {
        const c = byRef.get(ref) as Card;
        try {
          await api.tickets.place(c.repository, c.key, { lane: "ready", ...at });
        } catch (err) {
          return { ...moveRefusal(err, c, t), undo: undo() };
        }
        done.push(ref);
      }
      const others = group.filter((r) => r !== moved);
      const text =
        others.length > 0
          ? t("pickup.reorderedWith", { key: moved, tickets: others.join(", ") })
          : t("pickup.reordered", { key: moved });
      return { tone: "info", text, undo: undo() };
    },
    onMutate: () => setNotice(null),
    onSuccess: (result, { assignee }) => setNotice({ at: { assignee }, result }),
    onError: (error, { assignee }) =>
      setNotice({ at: { assignee }, result: { tone: "error", error } }),
    // The order shown while it is written stays until the cards are read again with it.
    onSettled: async () => {
      await refresh();
      setPreview(null);
    },
  });

  const { mutate: write } = relate;
  const { mutate: place } = move;
  const moveCard = useCallback(
    (card: Card, lane: Lane, at?: Move["at"]) =>
      place({
        card,
        lane,
        at,
        originalLane: cards.filter((c) => c.lane === card.lane).map(ticketRef),
      }),
    [cards, place],
  );
  const onEdit = useCallback(
    (edit: Edit, card: string) =>
      write({
        at: { card },
        changes: edit.changes,
        done: t(edit.message, edit.params),
        undo: () => edit.inverse,
      }),
    [write, t],
  );
  const onLane = useCallback((card: Card, lane: Lane) => moveCard(card, lane), [moveCard]);
  const onPlace = useCallback(
    (card: Card, at: { before: string } | { after: string }) => moveCard(card, card.lane, at),
    [moveCard],
  );
  const onAdd = useCallback((to: Card, as: Addition) => setAdding({ to, as }), []);
  const onRevealed = useCallback(() => setReveal(null), []);
  // A new ticket made as a child is shown inside its parent: the parents above it are opened.
  useEffect(() => {
    const card = revealing ? cards.find((c) => ticketRef(c) === revealing) : undefined;
    const closed: string[] = [];
    const byRef = new Map(cards.map((c) => [ticketRef(c), c]));
    for (let p = card?.parent; p; p = byRef.get(ticketRef(p))?.parent)
      if (!open.has(ticketRef(p))) closed.push(ticketRef(p));
    if (closed.length > 0) keepOpened(JSON.stringify([...open, ...closed]));
  }, [revealing, cards, open, keepOpened]);
  const onCreated = (ticket: Ticket) => {
    // Creation leaves filtering so the new card can be revealed, even if it
    // does not match. All creation paths share this successful callback.
    onFilter(NO_FILTER);
    const made = ticketRef(ticket);
    const to = adding?.to;
    if (!to) {
      setReveal(made);
      return;
    }
    const key = ticketRef(to);
    const madeChange = (patch: api.TicketPatch) => ({
      repo: ticket.repository,
      key: ticket.key,
      patch,
    });
    // The relation, then the new tickets it relates made ready.
    const related = (changes: Change[], done: string) =>
      write({
        at: { card: made },
        changes: [...changes, ...readied([ticket, to])],
        done,
        reveal: made,
      });
    if (adding.as === "parent") {
      // A parent made for a child keeps it where it was: under the child's parent, if it had one.
      const changes = [
        ...(to.parent ? [madeChange({ parent: to.parent.url })] : []),
        { repo: to.repository, key: to.key, patch: { parent: ticket.url } },
      ];
      // Opened, so the child is seen in it.
      keepOpened(JSON.stringify([...open, made]));
      related(changes, t("relations.createdParent", { parent: made, child: key }));
    } else if (adding.as === "child") {
      related(
        [madeChange({ parent: to.url })],
        t("relations.createdChild", { child: made, parent: key }),
      );
    } else {
      related(
        [madeChange({ add_blocked_by: [to.url] })],
        t("relations.createdNext", { blocked: made, blocker: key }),
      );
    }
  };
  const onToggle = useCallback(
    (ref: string, show: boolean) => {
      if (temporary) {
        setExpansion((prev) => ({
          ...prev,
          parents: new Map(prev.parents).set(ref, show),
        }));
        return;
      }
      const next = new Set(open);
      if (show) next.add(ref);
      else next.delete(ref);
      keepOpened(JSON.stringify([...next]));
    },
    [temporary, open, keepOpened],
  );
  const onFreshOpen = useCallback(
    (show: boolean) => {
      if (filtering) setExpansion((prev) => ({ ...prev, fresh: show }));
      else setFreshOpen(show);
    },
    [filtering],
  );

  if (boardQuery.isPending) return <Loading />;
  if (boardQuery.isError) return <ErrorMessage error={boardQuery.error} />;

  const feedback = notice && (
    <Group gap="xs">
      {"error" in notice.result ? (
        <ErrorMessage error={notice.result.error} />
      ) : notice.result.tone === "error" ? (
        <Refusal>{notice.result.text}</Refusal>
      ) : (
        <Notice>{notice.result.text}</Notice>
      )}
      {"undo" in notice.result && notice.result.undo && (
        <Button
          size="compact-sm"
          variant="default"
          disabled={relate.isPending || reorder.isPending || move.isPending || required.isFetching}
          onClick={() => {
            const changes = "undo" in notice.result ? (notice.result.undo?.(cards) ?? []) : [];
            if (changes.length > 0) write({ at: notice.at, changes, done: t("relations.undone") });
            else
              setNotice({
                at: notice.at,
                result: {
                  tone: "info",
                  text: t("assignee" in notice.at ? "pickup.undoGone" : "board.undoGone"),
                },
              });
          }}
        >
          {t("relations.undo")}
        </Button>
      )}
    </Group>
  );

  return (
    <div className="workspace-fill">
      <Header
        title={t("relations.title")}
        meta={
          <Text size="sm" c="dimmed">
            {t("board.summary", {
              workspace: boardQuery.data.name,
              count: cards.filter((c) => c.state === "open").length,
            })}
          </Text>
        }
        action={
          <Button
            variant="default"
            leftSection={<Plus size={16} />}
            disabled={!repo}
            onClick={() => setAdding({})}
          >
            {t("board.add")}
          </Button>
        }
      />
      <Surface p="lg" className="relations-board">
        <CardFilters
          cards={cards}
          people={people}
          repositories={wsRepos.map((r) => r.path)}
          filter={filter}
          onFilter={onFilter}
          includeClosed={includeClosed}
          onIncludeClosed={(include) => showClosed(String(include))}
          status={required.isFetching && shown && t("common.refreshing")}
        />
        {repos.isError && <ErrorMessage error={repos.error} />}
        {required.isError && (
          <Group gap="sm">
            <ErrorMessage error={required.error} />
            <Button size="compact-sm" variant="default" onClick={refresh}>
              {t("common.retry")}
            </Button>
          </Group>
        )}
        {owner && members.isError && <ErrorMessage error={members.error} />}
        {!shown ? (
          !required.isError && <Loading />
        ) : (
          <div className="relations-body">
            <Figure
              graph={graph}
              cards={cards}
              lanes={lanes}
              people={people}
              loadChecks={ciUrls}
              moving={move.isPending && move.variables ? ticketRef(move.variables.card) : null}
              editable={complete && !relate.isPending && !reorder.isPending && !move.isPending}
              feedback={
                notice &&
                "card" in notice.at &&
                (!reveal ||
                  notice.at.card !== reveal ||
                  revealing ||
                  notice.result.tone === "error")
                  ? { card: notice.at.card, content: feedback }
                  : null
              }
              onToggle={onToggle}
              onLane={onLane}
              onPlace={onPlace}
              onEdit={onEdit}
              onAdd={onAdd}
              reveal={revealing}
              onRevealed={onRevealed}
              freshOpen={filtering ? (expansion.fresh ?? true) : freshOpen}
              onFreshOpen={onFreshOpen}
              tags={tags}
              onTag={onTag}
              highlight={highlight}
              point={point}
              selected={selected}
              onSelect={select}
            />
            {panel && orders && (
              <PickupPanel
                // A move belongs to the rows it started among.
                key={`${panel.assignee}\n${panel.current}`}
                assignees={[...new Set([...orders.keys(), panel.assignee])].map((value) => ({
                  value,
                  label: personLabel(value),
                }))}
                assignee={panel.assignee}
                feedback={
                  notice && "assignee" in notice.at && notice.at.assignee === panel.assignee
                    ? feedback
                    : null
                }
                rows={orders.get(panel.assignee) ?? []}
                current={panel.current}
                cards={cards}
                hidden={(ref) => !graph.shown.has(ref)}
                disabled={!complete || relate.isPending || reorder.isPending || move.isPending}
                onAssignee={(assignee) => showPanel({ assignee, current: null })}
                onClose={closePanel}
                onHighlight={setHighlight}
                onPoint={(ref) => setPoint({ ref })}
                onPreview={(order) => setPreview(order && { assignee: panel.assignee, order })}
                onDrop={(drop) => {
                  setPreview({ assignee: panel.assignee, order: drop.order });
                  reorder.mutate({ ...drop, cards, assignee: panel.assignee });
                }}
              />
            )}
          </div>
        )}
      </Surface>
      <NewTicketModal
        workspace={workspace}
        lanes={lanes}
        // A ticket made related to a card is ready: only one without relations is new.
        initialLane={adding && (adding.to ? "ready" : "new")}
        note={adding?.to && addingNote(adding.to, adding.as, t)}
        onCreated={onCreated}
        repos={wsRepos}
        repo={repo}
        onRepo={chooseRepo}
        onClose={() => setAdding(null)}
      />
    </div>
  );
}
