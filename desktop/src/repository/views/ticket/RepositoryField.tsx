import { Select, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { isApiError } from "../../../api/client";
import * as api from "../../api/endpoints";
import type { Ticket } from "../../api/types";
import { useConfirmation } from "../../components/Confirmation";
import { ErrorMessage, Refusal } from "../../components/common";
import { useT } from "../../i18n";
import { useWorkspaceRepos } from "../../query/hooks";

/** Why the service refuses to move a ticket, each with its own message. */
const REFUSALS = ["move_upstream_issue", "move_closing_pull", "move_repair", "conflict"] as const;

/**
 * The repository a ticket is in. Choosing another repository of its workspace
 * moves the ticket once the person confirms its new address and the removal
 * of labels the destination does not define.
 */
export function RepositoryField({
  ticket,
  onMoved,
}: {
  ticket: Ticket;
  onMoved: (moved: Ticket) => void;
}) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const client = useQueryClient();
  const { repos: choices } = useWorkspaceRepos(ticket.repository.split("/")[0]);
  const move = useMutation({
    mutationFn: (target: { repository: string; revision: number }) =>
      api.tickets.move(ticket.repository, ticket.key, target),
    onSuccess: (res) => onMoved(res.ticket),
    onSettled: () => void client.invalidateQueries({ queryKey: ["board"] }),
  });
  // A ticket of an archived repository stays where it is.
  if (choices.length < 2 || !choices.some((r) => r.path === ticket.repository)) {
    return (
      <Text span size="sm">
        {ticket.repository}
      </Text>
    );
  }
  const choose = (path: string | null) => {
    const to = choices.find((r) => r.path === path);
    if (!to || to.path === ticket.repository) return;
    const dropped = ticket.labels.filter((l) => !to.labels.includes(l));
    const message = [
      t("ticket.moveConfirm", { key: `#${ticket.key}`, repository: to.path }),
      ...(dropped.length
        ? [t("ticket.moveDropsLabels", { repository: to.path, labels: dropped.join(", ") })]
        : []),
    ].join("\n\n");
    ask({
      label: t("ticket.move"),
      message,
      onConfirm: () => move.mutate({ repository: to.path, revision: ticket.revision }),
      danger: dropped.length > 0,
    });
  };
  const refusal = REFUSALS.find((code) => isApiError(move.error, code));
  return (
    <Stack gap="xxs" miw={0} maw="100%">
      {dialog}
      <Select
        aria-label={t("ticket.repository")}
        title={ticket.repository}
        value={ticket.repository}
        allowDeselect={false}
        disabled={move.isPending}
        onChange={choose}
        data={choices.map((r) => ({ value: r.path, label: r.path }))}
      />
      {move.isError &&
        (refusal ? (
          <Refusal>{t(`ticket.${refusal}`)}</Refusal>
        ) : (
          <ErrorMessage error={move.error} />
        ))}
    </Stack>
  );
}
