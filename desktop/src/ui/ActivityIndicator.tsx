import { Text } from "@mantine/core";

export type ActivityState = "running" | "starting" | "stopping";

export function ActivityIndicator({
  state,
  label,
  compact,
}: {
  state: ActivityState;
  label: string;
  compact?: boolean;
}) {
  if (compact && state === "running") {
    return <span className="activity-dot" role="img" aria-label={label} title={label} />;
  }
  return (
    <Text span size="xs" className="activity-indicator">
      <span
        className="activity-dot"
        data-transition={state !== "running" || undefined}
        aria-hidden
      />
      {label}
    </Text>
  );
}
