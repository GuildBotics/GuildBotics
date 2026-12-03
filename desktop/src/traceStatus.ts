import type { Tone } from "./repository/components/common";

// Trace status vocabulary for the diagnostics execution list and details.
export function traceStatusColor(status: string): Tone {
  if (status === "success") {
    return "success";
  }
  if (status === "failed" || status === "abandoned" || status === "incomplete") {
    return "danger";
  }
  if (status === "retry_scheduled" || status === "awaiting_checks") {
    return "warning";
  }
  if (status === "running") {
    return "info";
  }
  return "neutral";
}

const TERMINAL_TRACE_STATUSES = new Set([
  "success",
  "failed",
  "retry_scheduled",
  "abandoned",
  "incomplete",
  "awaiting_checks",
]);

export function isTerminalTraceStatus(status: string): boolean {
  return TERMINAL_TRACE_STATUSES.has(status);
}
