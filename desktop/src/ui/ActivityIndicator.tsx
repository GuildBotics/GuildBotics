import { Text } from "@mantine/core";

export type ActivityState = "running" | "starting" | "stopping";

export function ActivityIndicator({
  state,
  label,
  compact,
}: {
  state: ActivityState;
  label: string;
  compact?: "labeled" | "decorative";
}) {
  if (compact && state === "running") {
    const accessibility =
      compact === "labeled" ? { role: "img", "aria-label": label } : { "aria-hidden": true };
    return <span className="activity-dot" title={label} {...accessibility} />;
  }
  return (
    <Text
      span
      size="xs"
      className="activity-indicator"
      aria-hidden={compact === "decorative" || undefined}
    >
      <span
        className="activity-dot"
        data-transition={state !== "running" || undefined}
        aria-hidden
      />
      {label}
    </Text>
  );
}
