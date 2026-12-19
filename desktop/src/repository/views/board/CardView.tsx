import { PullStateIcon } from "../pull/PullStateBadge";
import {
  ActionIcon,
  Button,
  Menu,
  Popover,
  Stack,
  Text,
  Tooltip,
  useMenuContext,
} from "@mantine/core";
import { useClipboard } from "@mantine/hooks";
import { useMutation, useQueries, useQueryClient } from "@tanstack/react-query";
import { Check, ChevronDown, CircleX, Copy, Trash2, TriangleAlert } from "lucide-react";
import { useEffect, useId, useRef, useState, type ReactElement, type ReactNode } from "react";
import { isApiError } from "../../../api/client";
import * as api from "../../api/endpoints";
import { ticketRef, type Card, type Lane, type PullSummary } from "../../api/types";
import {
  ErrorMessage,
  errorText,
  MemberAvatar,
  ReferenceBadge,
  usePersonLabel,
  StateBadge,
} from "../../components/common";
import { CheckSlot, PeopleItems, type Person as PersonChoice } from "../../components/PeoplePicker";
import { type Translate, useT } from "../../i18n";
import { checkOptions, useMemberKinds } from "../../query/hooks";
import { useDeleteTicket } from "../ticket/useDeleteTicket";
import { href, routeOfUrl } from "../../router/routes";
import { relationRefusal } from "../ticket/Relations";
import { TicketLink } from "../ticket/TicketLink";
import { CardLabels } from "./CardLabels";
import { CI_TONE, rollup } from "./ordering";

/** The most pull requests whose checks a page of cards loads (one request each). */
const CI_BUDGET = 30;

/** How long a menu keeps "copied" on screen before it closes. */
const COPIED_MS = 1500;

const pullState = (pull: PullSummary) => (pull.merged ? "merged" : pull.state);

/** Keep head checks within the budget first, then load post-merge checks. */
export function ciUrlsOf(cards: Card[]): Set<string> {
  const urls = new Set<string>();
  for (const state of ["open", "merged"]) {
    for (const card of cards) {
      for (const pull of card.pull_requests) {
        if (pullState(pull) === state && routeOfUrl(pull.url)?.name === "pull") {
          urls.add(pull.url);
          if (urls.size === CI_BUDGET) return urls;
        }
      }
    }
  }
  return urls;
}

/** A line the page says about a change it made. */
export interface Notice {
  tone: "error" | "info";
  text: string;
}

/** What the page says when moving `card` to another lane or place failed. */
export function moveRefusal(err: unknown, card: Card, t: Translate): Notice {
  const key = ticketRef(card);
  // A neighbour card that moved meanwhile is answered with 404: also a concurrent change.
  if (isApiError(err, "conflict") || isApiError(err, "not_found"))
    return { tone: "info", text: t("board.moveConflict", { key }) };
  return {
    tone: "error",
    text: t("board.moveFailed", { key, message: relationRefusal(err, t) ?? errorText(err, t) }),
  };
}

function CardPulls({
  pulls,
  repository,
  loadChecks,
}: {
  pulls: PullSummary[];
  repository: string;
  loadChecks: Set<string>;
}) {
  const t = useT();
  const [opened, setOpened] = useState(false);
  const [listAbove, setListAbove] = useState(false);
  const listId = useId();
  const checked = pulls.flatMap((pull) => {
    if (!loadChecks.has(pull.url) || pullState(pull) === "closed") return [];
    const route = routeOfUrl(pull.url);
    return route?.name === "pull" ? [{ pull, route }] : [];
  });
  const checks = useQueries({
    queries: checked.map(({ route }) => checkOptions(route.repo, route.number)),
  });
  const problems = checked.flatMap(({ pull, route }, index) => {
    const query = checks[index];
    if (query.isError || !query.data) return [];
    const merged = pull.merged;
    const status = merged ? query.data.post_merge_checks?.status : rollup(query.data);
    if (status !== "failing" && status !== "not_registered") return [];
    return [
      {
        pull,
        status,
        url: merged ? href.pullVerification(route.repo, route.number) : pull.url,
        reason: merged
          ? t("ci.postMergeStatus", { status: t(`ci.${status}`) })
          : `${t("ci.label")}: ${t(`ci.${status}`)}`,
      },
    ];
  });
  const problem = problems.find(({ status }) => status === "failing") ?? problems[0];
  const primary = problem?.pull ?? pulls.find((pull) => pullState(pull) === "open") ?? pulls[0];
  const multiple = pulls.length > 1;
  const allPulls = t("board.allPulls", { count: pulls.length });
  const reference = (pull: PullSummary) => {
    const warning = problems.find((problem) => problem.pull === pull);
    const state = pullState(pull);
    const route = routeOfUrl(pull.url);
    const repo = route?.name === "pull" && route.repo !== repository ? route.repo : undefined;
    const status = [t(`pull.state.${state}`), warning?.reason, repo].filter(Boolean).join(" · ");
    return (
      <ReferenceBadge
        key={pull.url}
        url={warning?.url ?? pull.url}
        icon={
          warning ? (
            warning.status === "failing" ? (
              <CircleX size={14} />
            ) : (
              <TriangleAlert size={14} />
            )
          ) : (
            <PullStateIcon state={state} />
          )
        }
        reference={pull.label}
        state={status}
        tone={warning && CI_TONE[warning.status]}
      />
    );
  };
  const summary = (
    <div
      className="card-pulls"
      data-multiple={multiple || undefined}
      data-list-side={opened ? (listAbove ? "top" : "bottom") : undefined}
      role="group"
      aria-label={t("ticket.linkedPulls")}
    >
      {reference(primary)}
      {multiple && (
        <Button
          className="card-pull-list-trigger"
          size="compact-xs"
          variant="default"
          flex="none"
          aria-label={allPulls}
          aria-haspopup="dialog"
          aria-expanded={opened}
          aria-controls={opened ? listId : undefined}
          onClick={() => setOpened(!opened)}
          rightSection={<ChevronDown size={12} aria-hidden />}
        >
          <span aria-hidden>+{pulls.length - 1}</span>
        </Button>
      )}
    </div>
  );
  if (!multiple) return summary;

  return (
    <Popover
      position="bottom-start"
      offset={-1}
      width="target"
      opened={opened}
      onChange={setOpened}
      onPositionChange={(position) => setListAbove(position.startsWith("top"))}
      withRoles={false}
      trapFocus
      returnFocus
    >
      <Popover.Target>{summary}</Popover.Target>
      <Popover.Dropdown
        className="card-pull-dropdown"
        id={listId}
        role="dialog"
        aria-label={allPulls}
        p={0}
      >
        <Stack
          align="flex-start"
          gap="xxs"
          p="xxs"
          mah="min(20rem, 50dvh)"
          style={{ overflowY: "auto" }}
        >
          {pulls.map(reference)}
        </Stack>
      </Popover.Dropdown>
    </Popover>
  );
}

/**
 * A menu built only once its trigger is pressed: a menu in every card costs a
 * board of 1,700 cards seconds. `trigger` gets the function that opens it.
 */
export function LazyMenu({
  trigger,
  children,
}: {
  trigger: (open: () => void) => ReactElement;
  children: ReactNode;
}) {
  const [opened, setOpened] = useState(false);
  const target = trigger(() => setOpened(true));
  if (!opened) return target;
  return (
    <Menu opened onChange={setOpened} position="bottom-end" withinPortal>
      <Menu.Target>{target}</Menu.Target>
      <Menu.Dropdown>{children}</Menu.Dropdown>
    </Menu>
  );
}

/** Menu items choosing a lane; choosing the current one does nothing. */
export function LaneItems({
  lanes,
  current,
  onChoose,
}: {
  lanes: Lane[];
  current: Lane;
  onChoose: (lane: Lane) => void;
}) {
  const t = useT();
  return lanes.map((l) => (
    <Menu.Item
      key={l}
      leftSection={<CheckSlot on={l === current} />}
      onClick={() => l !== current && onChoose(l)}
    >
      {t(`lane.${l}`)}
    </Menu.Item>
  ));
}

/** A card's lane, pressed to move the card to another one. */
export function LaneButton({
  card,
  lanes,
  onLane,
  disabled,
}: {
  card: Card;
  lanes: Lane[];
  onLane: (card: Card, lane: Lane) => void;
  disabled?: boolean;
}) {
  const t = useT();
  const lane = t(`lane.${card.lane}`);
  return (
    <LazyMenu
      trigger={(open) => (
        <button
          type="button"
          className={card.lane === "in_progress" ? "card-control in-progress" : "card-control"}
          aria-label={t("relations.lane", { key: ticketRef(card), lane })}
          onClick={open}
          disabled={disabled}
        >
          {lane}
        </button>
      )}
    >
      <LaneItems lanes={lanes} current={card.lane} onChoose={(l) => onLane(card, l)} />
    </LazyMenu>
  );
}

/**
 * A menu item that copies the ticket's own URL and says so.
 * The item stays open until "copied" has been shown, then the menu closes.
 * A failed copy leaves the label and the menu as they were, so it does not
 * look like success. The hook keeps `copied` longer than the menu stays open:
 * clearing it on the same timer would cancel the close.
 */
export function CopyUrlItem({ url }: { url: string }) {
  const t = useT();
  const clipboard = useClipboard({ timeout: COPIED_MS + 1_000 });
  const close = useMenuContext().closeDropdownImmediately;
  const closeRef = useRef(close);

  useEffect(() => {
    closeRef.current = close;
  }, [close]);

  useEffect(() => {
    if (!clipboard.copied) return;
    const id = window.setTimeout(() => closeRef.current(), COPIED_MS);
    return () => window.clearTimeout(id);
  }, [clipboard.copied]);

  return (
    <Menu.Item
      closeMenuOnClick={false}
      leftSection={clipboard.copied ? <Check size={14} /> : <Copy size={14} />}
      onClick={() => clipboard.copy(url)}
    >
      {clipboard.copied ? t("common.copied") : t("board.copyUrl")}
    </Menu.Item>
  );
}

/**
 * Turns a ticket's own "interactive" on or off from either card menu. A ticket
 * interactive through an ancestor shows it checked and cannot turn it off.
 * The menu stays open until the change is written, and keeps a refusal visible.
 */
export function InteractiveItem({ card }: { card: Card }) {
  const t = useT();
  const client = useQueryClient();
  const close = useMenuContext().closeDropdownImmediately;
  const toggle = useMutation({
    mutationFn: () =>
      api.tickets.update(card.repository, card.key, { interactive: !card.interactive }),
    onSuccess: close,
    // Descendants inherit it, so every card is read again.
    onSettled: () => void client.invalidateQueries({ queryKey: ["board"] }),
  });
  return (
    <>
      <Menu.Item
        leftSection={<CheckSlot on={card.interactive || card.interactive_ancestor !== null} />}
        closeMenuOnClick={false}
        disabled={toggle.isPending || card.interactive_ancestor !== null}
        onClick={() => toggle.mutate()}
      >
        {t("ticket.interactive")}
      </Menu.Item>
      {toggle.isError && (
        <Menu.Label>
          <ErrorMessage error={toggle.error} />
        </Menu.Label>
      )}
    </>
  );
}

/** Last action of either card menu. Keep a refusal visible until it is closed. */
export function DeleteCardItem({ card }: { card: Card }) {
  const t = useT();
  const remove = useDeleteTicket(card);
  if (!remove.allowed) return null;
  return (
    <>
      {remove.dialog}
      <Menu.Divider />
      <Menu.Item
        color="danger"
        leftSection={<Trash2 size={14} />}
        closeMenuOnClick={false}
        disabled={remove.pending}
        onClick={remove.confirm}
      >
        {t("ticket.delete")}
      </Menu.Item>
      {remove.error && (
        <Menu.Label>
          <ErrorMessage error={remove.error} />
        </Menu.Label>
      )}
    </>
  );
}

/** Opens or closes a card's children (or the frame of new tickets'). */
export function ChildrenToggle({ open, onToggle }: { open: boolean; onToggle: () => void }) {
  const t = useT();
  const label = t(open ? "relations.closeChildren" : "relations.openChildren");
  return (
    <Tooltip label={label}>
      <ActionIcon size="sm" fz={12} aria-label={label} aria-expanded={open} onClick={onToggle}>
        {open ? "▼" : "▶"}
      </ActionIcon>
    </Tooltip>
  );
}

/**
 * One card: its key, state, title, labels, pull requests, and its assignee,
 * pressed to change. `lead` comes before the key (the toggle of a parent's
 * children), `lane` follows it, `status` adds a badge, and `children` are laid over the card (its
 * menu).
 */
export function CardView({
  card,
  people,
  loadChecks,
  filterLabel,
  busy,
  className,
  lane,
  lead,
  status,
  children,
}: {
  card: Card;
  people: PersonChoice[];
  /** URLs of the pull requests whose checks this card loads. */
  loadChecks: Set<string>;
  filterLabel: string;
  busy: boolean;
  className?: string;
  lane?: ReactNode;
  lead?: ReactNode;
  status?: ReactNode;
  children?: ReactNode;
}) {
  const t = useT();
  const client = useQueryClient();
  const ref = ticketRef(card);
  const assign = useMutation({
    mutationFn: (name: string | null) =>
      name
        ? api.tickets.assign(card.repository, card.key, name)
        : api.tickets.unassign(card.repository, card.key),
    onSettled: () => void client.invalidateQueries({ queryKey: ["board"] }),
  });
  const assignee = card.assignee?.name ?? null;
  const personLabel = usePersonLabel();
  const kindOf = useMemberKinds();
  const assigneeMenu = (
    <LazyMenu
      trigger={(open) =>
        assignee ? (
          <ActionIcon
            size={24}
            aria-label={t("board.assignee", { key: ref, name: personLabel(assignee) })}
            onClick={open}
            disabled={busy}
          >
            <MemberAvatar name={assignee} kind={kindOf(assignee)} size={20} decorative />
          </ActionIcon>
        ) : (
          <button
            type="button"
            className="card-control"
            aria-label={t("board.assignee", { key: ref, name: t("board.unassigned") })}
            onClick={open}
            disabled={busy}
          >
            {t("board.unassigned")}
          </button>
        )
      }
    >
      <PeopleItems
        current={assignee}
        people={people}
        onChoose={(name) => name !== assignee && assign.mutate(name)}
      />
    </LazyMenu>
  );

  return (
    <article
      className={["card", busy && "busy", className].filter(Boolean).join(" ")}
      aria-busy={busy}
      aria-label={`${ref} ${card.title}`}
    >
      <div className="card-row card-head">
        {lead}
        <TicketLink repo={card.repository} ticketKey={card.key} className="key">
          {ref.slice(ref.indexOf("/") + 1)}
        </TicketLink>
        {lane}
        {card.repair && <StateBadge tone="warning">{t("ticket.repair")}</StateBadge>}
        {card.state === "closed" && <StateBadge>{t("ticket.closed")}</StateBadge>}
        {status}
        {card.state === "open" && card.blocked_by.some((b) => b.state === "open") && (
          <StateBadge tone="warning">{t("board.blocked")}</StateBadge>
        )}
        {(card.interactive || card.interactive_ancestor) && (
          <StateBadge tone="info">
            {card.interactive_ancestor
              ? t("board.interactiveInherited", { ticket: ticketRef(card.interactive_ancestor) })
              : t("board.interactive")}
          </StateBadge>
        )}
        {busy && (
          <Text span size="xs" c="dimmed">
            {t("board.moving")}
          </Text>
        )}
      </div>
      <p className="title">
        <TicketLink repo={card.repository} ticketKey={card.key}>
          {card.title}
        </TicketLink>
      </p>
      <div className="card-footer">
        <div className="card-details">
          {card.labels.length > 0 && <CardLabels labels={card.labels} filterLabel={filterLabel} />}
          {card.pull_requests.length > 0 && (
            <CardPulls
              pulls={card.pull_requests}
              repository={card.repository}
              loadChecks={loadChecks}
            />
          )}
        </div>
        <Tooltip
          label={assignee && personLabel(assignee)}
          disabled={!assignee}
          events={{ hover: true, focus: true, touch: false }}
        >
          <div className="card-who">{assigneeMenu}</div>
        </Tooltip>
      </div>
      {assign.isError && <ErrorMessage error={assign.error} />}
      {children}
    </article>
  );
}
