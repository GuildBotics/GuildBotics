import { useMemo } from "react";
import { useStored } from "../../../ui/storage";
import { ticketRef } from "../../api/types";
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

/** A workspace's new tickets, and those of them this browser has shown in the New panel. */
export function useUnseenTickets(workspace: string) {
  const { data } = useCards(workspace, "open");
  const [stored, keepSeen] = useStored(`branvil.relations.seen.${workspace}`);
  const seen = useMemo(() => storedRefs(stored), [stored]);
  const fresh = (data?.items ?? []).filter(isFresh).map(ticketRef);
  return { seen, unseen: fresh.filter((ref) => !seen.has(ref)).length, keepSeen };
}
