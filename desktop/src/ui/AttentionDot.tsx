/** Marks what needs a look now, among what it stands with. `label` says why. */
export function AttentionDot({ label }: { label: string }) {
  return <span className="attention-dot" role="img" aria-label={label} />;
}
