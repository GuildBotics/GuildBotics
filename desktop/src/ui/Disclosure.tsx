import { Accordion, ActionIcon, Tooltip } from "@mantine/core";
import { ChevronRight } from "lucide-react";
import type { ComponentProps, ReactNode } from "react";

function Mark() {
  return (
    <span className="disclosure-mark" aria-hidden>
      <ChevronRight size={14} />
    </span>
  );
}

export function DisclosureButton({
  label,
  open,
  onToggle,
  disabled,
  controls,
  tooltip,
  mt,
}: {
  label: string;
  open: boolean;
  onToggle: () => void;
  disabled?: boolean;
  controls?: string;
  tooltip?: boolean;
  mt?: number;
}) {
  const button = (
    <ActionIcon
      size="sm"
      className="disclosure-button"
      mt={mt}
      aria-label={label}
      title={tooltip ? undefined : label}
      aria-expanded={open}
      aria-controls={controls}
      disabled={disabled}
      onClick={onToggle}
    >
      <Mark />
    </ActionIcon>
  );
  return tooltip ? <Tooltip label={label}>{button}</Tooltip> : button;
}

// Keep the native button as the single keyboard target, even inside a table cell.
export function DisclosureRow({ className, ...props }: ComponentProps<"div">) {
  return (
    <div
      {...props}
      className={`disclosure-row ${className ?? ""}`}
      onClick={(event) => {
        if (
          event.defaultPrevented ||
          !(event.target instanceof Element) ||
          !event.currentTarget.contains(event.target) ||
          event.currentTarget.contains(
            event.target.closest(
              'a,button,input,select,textarea,label,[role="button"],[tabindex],[contenteditable]',
            ),
          )
        )
          return;
        event.currentTarget.querySelector<HTMLButtonElement>("button.disclosure-button")?.click();
      }}
    />
  );
}

export function Disclosure({
  heading,
  children,
  ...props
}: ComponentProps<"details"> & { heading: ReactNode }) {
  return (
    <details {...props}>
      <summary className="disclosure-heading">
        <Mark />
        {heading}
      </summary>
      {children}
    </details>
  );
}

export function DisclosurePanel({
  heading,
  initiallyOpen,
  children,
}: {
  heading: string;
  initiallyOpen?: boolean;
  children: ReactNode;
}) {
  return (
    <Accordion
      variant="contained"
      chevronPosition="left"
      chevron={<Mark />}
      chevronSize={22}
      disableChevronRotation
      defaultValue={initiallyOpen ? "panel" : null}
    >
      <Accordion.Item value="panel">
        <Accordion.Control>{heading}</Accordion.Control>
        <Accordion.Panel>{children}</Accordion.Panel>
      </Accordion.Item>
    </Accordion>
  );
}
