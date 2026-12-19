import { Button, Chip, CloseButton, Group, Stack, Text, TextInput } from "@mantine/core";
import { useState, type ReactNode } from "react";
import { useT } from "../../i18n";

export function TicketLabels({
  options,
  selected,
  pending,
  onToggle,
  children,
}: {
  options: string[];
  selected: string[];
  pending: boolean;
  onToggle: (name: string, on: boolean, done?: () => void) => void;
  children?: ReactNode;
}) {
  const t = useT();
  const [input, setInput] = useState<string | null>(null);
  const name = input?.trim() ?? "";
  const tooLong = new TextEncoder().encode(name).length > 64;
  const close = () => setInput(null);
  function confirm() {
    if (!name || tooLong || pending) return;
    if (selected.includes(name)) close();
    else onToggle(name, true, close);
  }
  return (
    <Stack gap={6} role="group" aria-label={t("ticket.labels")}>
      <Text size="sm" fw={500}>
        {t("ticket.labels")}
      </Text>
      <Group gap={6}>
        {options.map((label) => (
          <Chip
            key={label}
            size="xs"
            maw="100%"
            styles={{
              label: {
                maxWidth: "100%",
                height: "auto",
                minHeight: "var(--chip-size)",
                whiteSpace: "normal",
                overflowWrap: "anywhere",
              },
            }}
            checked={selected.includes(label)}
            disabled={pending}
            onChange={(on) => onToggle(label, on)}
          >
            {label}
          </Chip>
        ))}
        {input === null && (
          <Button variant="default" size="xs" disabled={pending} onClick={() => setInput("")}>
            {t("ticket.newLabel")}
          </Button>
        )}
      </Group>
      {input !== null && (
        <Group gap={6} align="flex-start">
          <TextInput
            autoFocus
            size="xs"
            style={{ flex: "1 1 8rem" }}
            miw={0}
            aria-label={t("ticket.labelName")}
            error={tooLong && t("ticket.labelTooLong")}
            placeholder={t("ticket.labelName")}
            value={input}
            disabled={pending}
            data-mantine-stop-propagation="true"
            onChange={(e) => setInput(e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key !== "Enter" && e.key !== "Escape") return;
              e.stopPropagation();
              if (e.nativeEvent.isComposing || e.keyCode === 229) return;
              e.preventDefault();
              if (e.key === "Escape") close();
              else confirm();
            }}
          />
          <Button
            size="xs"
            variant="default"
            disabled={!name || tooLong || pending}
            onClick={confirm}
          >
            {t("ticket.createLabel")}
          </Button>
          <CloseButton
            size="sm"
            aria-label={t("common.close")}
            disabled={pending}
            onClick={close}
          />
        </Group>
      )}
      {children}
    </Stack>
  );
}
