import { Text } from "@mantine/core";

export function ActivityIndicator({
  state,
  label,
  compact,
}: {
  state: "running" | "starting" | "stopping";
  label: string;
  /** Show running as the dot alone. */
  compact?: boolean;
}) {
  if (compact && state === "running") {
    return <span className="activity-dot" title={label} role="img" aria-label={label} />;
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
