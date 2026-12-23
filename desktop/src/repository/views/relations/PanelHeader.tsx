import { ActionIcon } from "@mantine/core";
import { X } from "lucide-react";
import { Header } from "../../../ui/Header";

export function PanelHeader({
  title,
  close,
  onClose,
}: {
  title: string;
  close: string;
  onClose: () => void;
}) {
  return (
    <Header
      order={4}
      title={title}
      action={
        <ActionIcon color="neutral" size="sm" aria-label={close} title={close} onClick={onClose}>
          <X size={16} />
        </ActionIcon>
      }
    />
  );
}
