import {
  ActionIcon,
  Anchor,
  Button,
  Card,
  Group,
  Stack,
  Text,
  TextInput,
  Combobox,
  Tooltip,
  useCombobox,
} from "@mantine/core";
import { useDebouncedValue } from "@mantine/hooks";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus, X } from "lucide-react";
import { useState, type ReactNode } from "react";
import { isApiError } from "../../../api/client";
import * as api from "../../api/endpoints";
import type { Ticket, TicketRef } from "../../api/types";
import { ErrorMessage, Loading, Refusal, StateBadge } from "../../components/common";
import { type Translate, useT } from "../../i18n";
import { useCards, useTicket } from "../../query/hooks";
import { keys } from "../../query/keys";
import { href, routeOfUrl } from "../../router/routes";
import { Header } from "../../../ui/Header";
import { TicketLink } from "./TicketLink";

/** A ticket by its repository and number, with the URL the service knows it by. */
interface Named {
  repo: string;
  key: string;
  url: string;
}

/**
 * The ticket `text` names: `#12` (of `ticket`'s repository), `acme/demo#12`,
 * or its URL; null when it names none.
 */
export function ticketNamed(text: string, ticket: Ticket): Named | null {
  const s = text.trim();
  const base = new URL(ticket.url).origin;
  const named = (repo: string, key: string) => ({
    repo,
    key,
    url: base + href.ticket(repo, key),
  });
  if (/^https?:\/\//.test(s)) {
    // The browser's address, or the URL the service gives (another origin behind a dev proxy).
    const route = routeOfUrl(s) ?? routeOfUrl(s, base);
    return route?.name === "ticket" ? named(route.repo, route.key) : null;
  }
  const m = /^(?:(\S+)#|#)?([1-9][0-9]*)$/.exec(s);
  return m ? named(m[1] ?? ticket.repository, m[2] as string) : null;
}

/** The refusal an API error of a relation's rule stands for, in the GUI's language; null for other errors. */
export function relationRefusal(err: unknown, t: Translate): string | null {
  if (isApiError(err, "children_open")) return t("ticket.childrenOpen");
  if (isApiError(err, "blocked")) return t("ticket.blocked");
  if (isApiError(err, "ticket_related")) return t("ticket.related");
  return null;
}

/** What one change of a relation writes: a patch of one of the two tickets. */
interface Change {
  ticket: { repo: string; key: string };
  patch: api.TicketPatch;
  relation: "parent" | "children" | "blockedBy" | "blocks";
}

/**
 * A ticket's parent, children, the tickets it is blocked by, and those it
 * blocks. Each relation is stored on one side (the child names its parent,
 * the blocked ticket its blockers), so a change from the other side writes
 * the other ticket.
 */
export function Relations({ ticket }: { ticket: Ticket }) {
  const t = useT();
  const client = useQueryClient();
  const relate = useMutation({
    mutationFn: ({ ticket: { repo, key }, patch }: Change) => api.tickets.update(repo, key, patch),
    onSettled: () => {
      void client.invalidateQueries({ queryKey: keys.ticket(ticket.repository, ticket.key) });
      void client.invalidateQueries({ queryKey: ["board"] });
    },
  });
  const change = (relation: Change["relation"], c: Omit<Change, "relation">) =>
    relate.mutateAsync({ ...c, relation });
  const errorFor = (relation: Change["relation"]) =>
    relate.isError && relate.variables?.relation === relation ? (
      <ErrorMessage error={relate.error} />
    ) : null;
  const self = { repo: ticket.repository, key: ticket.key };
  const of = (r: TicketRef) => ({ repo: r.repository, key: r.key });
  const closedChildren = ticket.children.filter((c) => c.state === "closed").length;

  return (
    <Card p="lg" component="section" aria-label={t("ticket.relations")}>
      <Header order={4} title={t("ticket.relations")} />
      <Stack gap="md">
        <RelationList
          error={errorFor("parent")}
          label={t("ticket.parent")}
          refs={ticket.parent ? [ticket.parent] : []}
          ticket={ticket}
          pending={relate.isPending}
          onAdd={
            ticket.parent
              ? undefined
              : (n) => change("parent", { ticket: self, patch: { parent: n.url } })
          }
          onRemove={() => change("parent", { ticket: self, patch: { parent: null } })}
        />
        <RelationList
          error={errorFor("children")}
          label={t("ticket.children")}
          note={
            ticket.children.length > 0
              ? t("ticket.childrenClosed", {
                  closed: closedChildren,
                  total: ticket.children.length,
                })
              : undefined
          }
          refs={ticket.children}
          ticket={ticket}
          pending={relate.isPending}
          onAdd={(n) => change("children", { ticket: n, patch: { parent: ticket.url } })}
          onRemove={(r) => change("children", { ticket: of(r), patch: { parent: null } })}
        />
        <RelationList
          error={errorFor("blockedBy")}
          label={t("ticket.blockedBy")}
          note={ticket.blocked_by.some((b) => b.state === "open") ? t("ticket.blocked") : undefined}
          refs={ticket.blocked_by}
          ticket={ticket}
          pending={relate.isPending}
          onAdd={(n) => change("blockedBy", { ticket: self, patch: { add_blocked_by: [n.url] } })}
          onRemove={(r) =>
            change("blockedBy", { ticket: self, patch: { remove_blocked_by: [r.url] } })
          }
        />
        <RelationList
          error={errorFor("blocks")}
          label={t("ticket.blocks")}
          refs={ticket.blocks}
          ticket={ticket}
          pending={relate.isPending}
          onAdd={(n) => change("blocks", { ticket: n, patch: { add_blocked_by: [ticket.url] } })}
          onRemove={(r) =>
            change("blocks", { ticket: of(r), patch: { remove_blocked_by: [ticket.url] } })
          }
        />
      </Stack>
    </Card>
  );
}

/** How a related ticket is named next to `ticket`: `#12` in the same repository. */
export const labelOf = (r: TicketRef, ticket: Ticket) =>
  r.repository === ticket.repository ? `#${r.key}` : `${r.repository}#${r.key}`;

/** One relation's tickets, each with its state and a button that takes it off, and a form that adds one. */
function RelationList({
  label,
  note,
  refs,
  ticket,
  pending,
  onAdd,
  onRemove,
  error,
}: {
  label: string;
  /** Shown under the label. */
  note?: string;
  refs: TicketRef[];
  ticket: Ticket;
  pending: boolean;
  /** Absent when no ticket can be added (a parent is already set). */
  onAdd?: (named: Named) => Promise<unknown>;
  onRemove: (r: TicketRef) => Promise<unknown>;
  error: ReactNode;
}) {
  const t = useT();
  const [adding, setAdding] = useState(false);
  return (
    <Stack gap={4} role="group" aria-label={label}>
      <Group gap={6} justify="space-between" wrap="nowrap">
        <Text size="sm" fw={500}>
          {label}
        </Text>
        {onAdd && !adding && (
          <ActionIcon
            color="neutral"
            size="sm"
            aria-label={t("ticket.addRelation", { relation: label })}
            onClick={() => setAdding(true)}
          >
            <Plus size={14} />
          </ActionIcon>
        )}
      </Group>
      {note && (
        <Text size="xs" c="dimmed">
          {note}
        </Text>
      )}
      {refs.length === 0 && !adding && (
        <Text size="sm" c="dimmed">
          {t("ticket.noRelation")}
        </Text>
      )}
      {refs.map((r) => (
        <Group key={r.url} gap="xxs" wrap="nowrap">
          <RelationLink r={r} ticket={ticket} />
          <ActionIcon
            color="neutral"
            size="sm"
            aria-label={t("ticket.removeRelation", { ticket: labelOf(r, ticket), relation: label })}
            disabled={pending}
            onClick={() => void onRemove(r).catch(() => undefined)}
          >
            <X size={14} />
          </ActionIcon>
        </Group>
      ))}
      {adding && onAdd && (
        <RelationEditor
          ticket={ticket}
          label={label}
          pending={pending}
          onAdd={onAdd}
          close={() => setAdding(false)}
        />
      )}
      {error}
    </Stack>
  );
}

const tooltipProps = {
  multiline: true,
  w: 280,
  style: { overflowWrap: "anywhere" },
  events: { hover: true, focus: true, touch: false },
} as const;

function RelationLink({
  r,
  ticket,
  preview = false,
}: {
  r: TicketRef;
  ticket: Ticket;
  preview?: boolean;
}) {
  const t = useT();
  const title = `${labelOf(r, ticket)} ${r.title}`;
  const link = (
    <Anchor
      component={TicketLink}
      repo={r.repository}
      ticketKey={r.key}
      size="sm"
      truncate={!preview}
      flex={1}
      miw={0}
      style={{ overflowWrap: "anywhere" }}
    >
      {title}
    </Anchor>
  );
  return (
    <>
      {preview ? (
        link
      ) : (
        <Tooltip {...tooltipProps} label={title}>
          {link}
        </Tooltip>
      )}
      <StateBadge>{t(r.state === "open" ? "ticket.open" : "ticket.closed")}</StateBadge>
    </>
  );
}

function RelationEditor({
  ticket,
  label,
  pending,
  onAdd,
  close,
}: {
  ticket: Ticket;
  label: string;
  pending: boolean;
  onAdd: (named: Named) => Promise<unknown>;
  close: () => void;
}) {
  const t = useT();
  const [input, setInput] = useState("");
  const [choice, setChoice] = useState<TicketRef | null>(null);
  const [settled] = useDebouncedValue(input, 250);
  const text = input.trim();
  const named = ticketNamed(text, ticket);
  const searching = !!text && !named && !choice;
  const cards = useCards(ticket.repository.split("/")[0] as string, "all", searching);
  const direct = useTicket(
    named?.repo ?? "",
    named?.key ?? "",
    !!named && input === settled && !choice,
  );
  const lookup = named ? direct : cards;
  const busy =
    !choice && !!text && ((named && (input !== settled || direct.isFetching)) || lookup.isPending);
  const target = choice ?? (named && !busy && direct.isSuccess ? direct.data : null);
  const matches = searching
    ? cards.data?.items.filter(
        (c) => c.url !== ticket.url && c.title.toLowerCase().includes(text.toLowerCase()),
      )
    : undefined;

  const combobox = useCombobox({
    onDropdownClose: () => combobox.resetSelectedOption(),
  });
  const inputLabel = t("ticket.relationInput", { relation: label });

  return (
    <Stack gap={6}>
      <Combobox
        store={combobox}
        width="min(480px, 95vw)"
        position="bottom-end"
        onOptionSubmit={(url) => {
          setChoice(matches?.find((c) => c.url === url) ?? null);
          combobox.closeDropdown();
        }}
      >
        <Combobox.Target withExpandedAttribute>
          <TextInput
            aria-label={inputLabel}
            value={input}
            disabled={pending}
            onChange={(e) => {
              setChoice(null);
              setInput(e.currentTarget.value);
              combobox.resetSelectedOption();
              combobox.openDropdown();
            }}
            onClick={() => combobox.openDropdown()}
            onFocus={() => combobox.openDropdown()}
            onBlur={() => combobox.closeDropdown()}
            placeholder={t("ticket.relationPlaceholder")}
            autoFocus
          />
        </Combobox.Target>
        {!!matches?.length && !lookup.isError && (
          <Combobox.Dropdown>
            <Combobox.Options
              aria-label={inputLabel}
              mah="min(300px, 40vh)"
              style={{ overflowY: "auto" }}
            >
              {matches.map((c) => {
                const title = `${labelOf(c, ticket)} ${c.title}`;
                return (
                  <Tooltip key={c.url} {...tooltipProps} label={title}>
                    <Combobox.Option value={c.url}>
                      <Group gap="xxs" wrap="nowrap">
                        <Text
                          size="sm"
                          flex={1}
                          miw={0}
                          lineClamp={2}
                          lh={1.5}
                          h="3em"
                          style={{ overflowWrap: "anywhere" }}
                        >
                          {title}
                        </Text>
                        {c.state === "closed" && <StateBadge>{t("ticket.closed")}</StateBadge>}
                      </Group>
                    </Combobox.Option>
                  </Tooltip>
                );
              })}
            </Combobox.Options>
          </Combobox.Dropdown>
        )}
      </Combobox>
      {target ? (
        <Group gap="xxs" wrap="nowrap">
          <RelationLink r={target} ticket={ticket} preview />
        </Group>
      ) : busy ? (
        <Loading />
      ) : text && lookup.isError ? (
        named && isApiError(lookup.error, undefined, 404) ? (
          <Refusal>{t("ticket.relationMissing")}</Refusal>
        ) : (
          <ErrorMessage error={lookup.error} retry={() => void lookup.refetch()} />
        )
      ) : (
        matches?.length === 0 && (
          <Text size="sm" c="dimmed">
            {t("pull.noTicketChoices")}
          </Text>
        )
      )}
      <Group gap={6} justify="flex-end">
        <Button size="xs" variant="default" disabled={pending} onClick={close}>
          {t("common.cancel")}
        </Button>
        <Button
          variant="filled"
          size="xs"
          disabled={!target || pending}
          onClick={() => {
            if (target)
              void onAdd({ repo: target.repository, key: target.key, url: target.url }).then(
                close,
                () => undefined,
              );
          }}
        >
          {t("ticket.addRelationSubmit")}
        </Button>
      </Group>
    </Stack>
  );
}
