import { useMemo } from "react";
import { useStored } from "../../../ui/storage";
import { ticketRef } from "../../api/types";
import { useT } from "../../i18n";
import { useCards } from "../../query/hooks";
import { isFresh } from "./graph";

/** Ticket references kept in the browser. */
export function storedRefs(stored: string | null): Set<string> {
  try {
    const refs: unknown = JSON.parse(stored ?? "[]");
    return new Set(
      Array.isArray(refs) ? refs.filter((r): r is string => typeof r === "string") : [],
    );
  } catch {
    return new Set();
  }
}

/** Workspace-wide counts, independent of the active filters and expanded frames. */
export function useTicketAttention(workspace: string) {
  const t = useT();
  const { data } = useCards(workspace, "open");
  const [stored, keepSeen] = useStored(`branvil.relations.seen.${workspace}`);
  const seen = useMemo(() => storedRefs(stored), [stored]);
  let unseen = 0;
  let awaiting = 0;
  for (const card of data?.items ?? []) {
    if (isFresh(card) && !seen.has(ticketRef(card))) unseen++;
    if (card.awaiting_start) awaiting++;
  }
  return {
    seen,
    keepSeen,
    unseen: unseen ? t("relations.unseenCount", { count: unseen }) : undefined,
    awaiting: awaiting ? t("relations.awaitingStartCount", { count: awaiting }) : undefined,
  };
}
