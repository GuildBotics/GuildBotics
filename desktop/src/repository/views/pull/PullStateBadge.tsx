import { StateBadge } from "../../components/common";
import { useT } from "../../i18n";

type PullState = "open" | "merged" | "closed";

export function PullStateIcon({ state }: { state: PullState }) {
  return <span className="pull-state-icon" data-branvil-state={state} aria-hidden />;
}

export function PullStateBadge({ state }: { state: PullState }) {
  const t = useT();
  return (
    <StateBadge leftSection={<PullStateIcon state={state} />}>
      {t(`pull.state.${state}`)}
    </StateBadge>
  );
}
