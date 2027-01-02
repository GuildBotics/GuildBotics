import { useT } from "../../i18n";
import { useCards } from "../../query/hooks";
import { isFresh } from "./graph";

/** Workspace-wide counts, independent of the active filters and expanded frames. */
export function useTicketAttention(workspace: string) {
  const t = useT();
  const { data } = useCards(workspace, "open");
  let unseen = 0;
  let awaiting = 0;
  for (const card of data?.items ?? []) {
    if (isFresh(card) && !card.seen) unseen++;
    if (card.awaiting_start) awaiting++;
  }
  return {
    unseen: unseen ? t("relations.unseenCount", { count: unseen }) : undefined,
    awaiting: awaiting ? t("relations.awaitingStartCount", { count: awaiting }) : undefined,
  };
}
