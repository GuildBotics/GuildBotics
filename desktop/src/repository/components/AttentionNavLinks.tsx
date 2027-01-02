import type { ComponentProps } from "react";
import { GuardedNavLink } from "../../GuardedNavLink";
import { useT } from "../i18n";
import { useOwnerPulls, useUnseenNotices } from "../query/hooks";
import { useTicketAttention } from "../views/relations/attention";

type Props = Omit<ComponentProps<typeof GuardedNavLink>, "attention"> & { workspace: string };

/** The ticket management entry, marked for unseen tickets and pending interactive starts. */
export function TicketsNavLink({ workspace, ...link }: Props) {
  const t = useT();
  const { unseen, awaiting } = useTicketAttention(workspace);
  return (
    <GuardedNavLink
      {...link}
      attention={
        unseen && awaiting ? t("relations.attention", { unseen, awaiting }) : (unseen ?? awaiting)
      }
    />
  );
}

/** The notifications entry, marked while the owner has yet to see some. */
export function NotificationsNavLink({ workspace, ...link }: Props) {
  const t = useT();
  const count = useUnseenNotices(workspace).data?.count;
  return (
    <GuardedNavLink
      {...link}
      attention={count ? t("relations.unseenCount", { count }) : undefined}
    />
  );
}

/** The repositories entry, marked while pull requests of the workspace wait on the owner. */
export function RepositoriesNavLink({ workspace, ...link }: Props) {
  const t = useT();
  const { data } = useOwnerPulls(workspace);
  const count = (data?.items ?? []).reduce((sum, repo) => sum + repo.count, 0);
  return (
    <GuardedNavLink {...link} attention={count ? t("pulls.ownerCount", { count }) : undefined} />
  );
}
