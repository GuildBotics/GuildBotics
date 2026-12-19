import { ActionIcon } from "@mantine/core";
import { ChevronDown, ChevronRight } from "lucide-react";
import { useT } from "../../i18n";

export function SettingToggle({
  name,
  open,
  disabled,
  onToggle,
}: {
  name?: string;
  open: boolean;
  disabled?: boolean;
  onToggle: () => void;
}) {
  const t = useT();
  const label = name ? t("common.editNamed", { name }) : t("common.edit");
  return (
    <ActionIcon
      size="sm"
      aria-expanded={open}
      aria-label={label}
      title={label}
      disabled={disabled}
      onClick={onToggle}
    >
      {open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
    </ActionIcon>
  );
}
