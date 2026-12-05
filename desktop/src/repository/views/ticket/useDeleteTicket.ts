import { useMutation, useQueryClient } from "@tanstack/react-query";
import { isApiError } from "../../../api/client";
import { tickets } from "../../api/endpoints";
import { ticketRef, type TicketRef } from "../../api/types";
import { useConfirmation } from "../../components/Confirmation";
import { useT } from "../../i18n";
import { applyChange } from "../../query/events";
import { useSession } from "../../query/hooks";

export function useDeleteTicket(
  ticket: Pick<TicketRef, "repository" | "key">,
  onDeleted?: () => void,
) {
  const { repository, key } = ticket;
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const client = useQueryClient();
  const allowed = useSession().data?.me.kind === "owner";
  const remove = useMutation({
    mutationFn: () => tickets.delete(repository, key),
    onSuccess: () => {
      applyChange({ kind: "ticket", path: repository, id: key }, client);
      applyChange({ kind: "board", path: repository.split("/")[0] ?? "" }, client);
    },
  });
  const refusal = (
    [
      "delete_has_children",
      "delete_blocks_tickets",
      "delete_linked_pull",
      "delete_upstream_issue",
    ] as const
  ).find((code) => isApiError(remove.error, code));
  return {
    allowed,
    pending: remove.isPending,
    error: refusal ? new Error(t(`ticket.${refusal}`)) : remove.error,
    dialog,
    confirm: () => {
      if (!allowed || remove.isPending) return;
      ask({
        label: t("ticket.delete"),
        message: t("ticket.confirmDelete", { key: ticketRef(ticket) }),
        danger: true,
        onConfirm: () => remove.mutate(undefined, { onSuccess: onDeleted }),
      });
    },
  };
}
