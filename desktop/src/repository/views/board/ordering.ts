import { ticketRef, type Card, type Check, type CheckSet, type Lane } from "../../api/types";
import type { Tone } from "../../components/common";

export type CiRollup = "passing" | "failing" | "pending" | "not_registered" | "none";

export const CI_TONE: Record<CiRollup, Tone> = {
  passing: "success",
  failing: "danger",
  pending: "warning",
  not_registered: "warning",
  none: "neutral",
};

const FAILED = new Set<Check["conclusion"]>([
  "failure",
  "cancelled",
  "timed_out",
  "startup_failure",
]);

/** One status for a commit's checks; never reports success for missing checks. */
export function rollup(checks: CheckSet): CiRollup {
  if (checks.checks.length === 0) return checks.checks_expected ? "not_registered" : "none";
  if (checks.checks.some((c) => c.status === "completed" && FAILED.has(c.conclusion)))
    return "failing";
  if (checks.checks.some((c) => c.status !== "completed")) return "pending";
  return "passing";
}

export const CARD_MODES = ["any", "interactive", "nonInteractive", "awaitingStart"] as const;

export interface CardFilter {
  assignees: string[]; // [] any; each a member name, or "-" for unassigned
  mode: (typeof CARD_MODES)[number];
  lane: Lane | ""; // "" any
  label: string; // "" any
  repository: string; // "" any, otherwise a repository path
  text: string;
}

export const NO_FILTER: CardFilter = {
  assignees: [],
  mode: "any",
  lane: "",
  label: "",
  repository: "",
  text: "",
};

export const hasFilter = (f: CardFilter): boolean =>
  !!(
    f.assignees.length > 0 ||
    f.mode !== "any" ||
    f.lane ||
    f.label ||
    f.repository ||
    f.text.trim()
  );

export function matchesFilter(card: Card, f: CardFilter): boolean {
  if (f.assignees.length > 0 && !f.assignees.includes(card.assignee?.name ?? "-")) return false;
  const interactive = card.interactive || !!card.interactive_ancestor;
  if (f.mode === "awaitingStart") {
    if (!card.awaiting_start) return false;
  } else if (f.mode !== "any" && interactive !== (f.mode === "interactive")) return false;
  if (f.lane && card.lane !== f.lane) return false;
  if (f.label && !card.labels.includes(f.label)) return false;
  if (f.repository && card.repository !== f.repository) return false;
  const text = f.text.trim().toLowerCase();
  if (text && !`${ticketRef(card)} ${card.title} ${card.body}`.toLowerCase().includes(text))
    return false;
  return true;
}
