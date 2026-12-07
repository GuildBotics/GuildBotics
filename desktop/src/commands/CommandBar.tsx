import { Group, Select, Text } from "@mantine/core";
import { useTranslation } from "react-i18next";

import type { CommandFileSummary } from "../api/client";
import { CommandPathActions } from "./CommandPathActions";

export type CommandBarProps = {
  files: CommandFileSummary[];
  selectedFileId: string | null;
  onSelectFile: (fileId: string | null) => void;
  /** Absolute path, used for the tooltip and the copy action. */
  path: string;
  /** Short path shown in the bar, relative to the commands directory. */
  pathLabel: string;
  disabled?: boolean;
};

export function CommandBar({
  files,
  selectedFileId,
  onSelectFile,
  path,
  pathLabel,
  disabled = false,
}: CommandBarProps) {
  const { t } = useTranslation();

  return (
    <Group className="command-bar" gap="sm" wrap="nowrap">
      <Select
        className="command-bar-select"
        aria-label={t("commands.editSelectLabel")}
        searchable
        allowDeselect={false}
        nothingFoundMessage={t("commands.noCommandOptions")}
        value={selectedFileId}
        disabled={disabled}
        onChange={onSelectFile}
        data={files.map((file) => ({
          value: file.id,
          label: `${file.label} (${file.command})`,
        }))}
      />
      {pathLabel ? (
        // The bar shows the path relative to the commands directory; the
        // absolute one stays available through the tooltip and the copy action.
        <Text className="command-bar-path" size="xs" c="dimmed" title={path} truncate="end">
          {pathLabel}
        </Text>
      ) : null}
      <CommandPathActions path={path} />
    </Group>
  );
}
