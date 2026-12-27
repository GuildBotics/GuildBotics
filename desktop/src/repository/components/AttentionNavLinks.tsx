import type { ComponentProps } from "react";
import { GuardedNavLink } from "../../GuardedNavLink";
import { useT } from "../i18n";
import { useOwnerPulls } from "../query/hooks";
import { useUnseenTickets } from "../views/relations/unseen";

type Props = Omit<ComponentProps<typeof GuardedNavLink>, "attention"> & { workspace: string };

/** The ticket management entry, marked while the workspace has unseen new tickets. */
export function TicketsNavLink({ workspace, ...link }: Props) {
  const t = useT();
  const { unseen } = useUnseenTickets(workspace);
  return (
    <GuardedNavLink
      {...link}
      attention={unseen ? t("relations.unseenCount", { count: unseen }) : undefined}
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
