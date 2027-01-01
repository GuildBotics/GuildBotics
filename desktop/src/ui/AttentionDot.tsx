import { Indicator } from "@mantine/core";
import type { ReactNode } from "react";

/** Marks what needs a look now, among what it stands with. `label` says why, on hover too. */
export function AttentionDot({ label }: { label: string }) {
  return <span className="attention-dot" role="img" aria-label={label} title={label} />;
}

/** A control with the dot on its corner while there is a `title`, which the control carries too. */
export function AttentionCorner({
  title,
  className,
  children,
}: {
  title?: string;
  className?: string;
  children: ReactNode;
}) {
  return (
    <Indicator
      className={className}
      title={title}
      disabled={!title}
      color="var(--color-warning)"
      size={10}
      withBorder
    >
      {children}
    </Indicator>
  );
}
