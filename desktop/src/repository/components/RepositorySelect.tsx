import { Select } from "@mantine/core";
import { useT } from "../i18n";

export const ALL_REPOS = "*";

export function RepositorySelect({
  selected,
  paths,
  allowAll = false,
  onChange,
}: {
  selected: string;
  paths: string[];
  allowAll?: boolean;
  onChange: (path: string) => void;
}) {
  const t = useT();
  // An archived repository can still be opened directly.
  const options =
    selected !== ALL_REPOS && !paths.includes(selected) ? [selected, ...paths] : paths;
  return (
    <Select
      aria-label={t("pulls.repository")}
      w={220}
      maw="100%"
      value={selected}
      allowDeselect={false}
      onChange={(path) => path && onChange(path)}
      data={[
        ...(allowAll
          ? [{ value: ALL_REPOS, label: `${t("pulls.repository")}: ${t("board.any")}` }]
          : []),
        ...options,
      ]}
    />
  );
}
