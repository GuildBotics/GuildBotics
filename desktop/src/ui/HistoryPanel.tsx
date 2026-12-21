import { ActionIcon, Card, Select, Text, TextInput } from "@mantine/core";
import { Search, XCircle } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { Header } from "./Header";

type HistoryProps = {
  section: "memory" | "executions";
  count: number;
  limit: number;
  loaded: boolean;
  error: ReactNode;
  loading: ReactNode;
  members: { value: string; label: string }[];
  allPeople: string;
  personId: string;
  onPersonChange: (value: string | null) => void;
  filter: ReactNode;
  searchInput: string;
  onInput: (value: string) => void;
  activeSearch: boolean;
  onSearch: () => void;
  onClear: () => void;
  target?: ReactNode;
  pinned?: ReactNode;
  rows: ReactNode;
  children: ReactNode;
};

export function HistoryPanel({
  section,
  count,
  limit,
  loaded,
  error,
  loading,
  members,
  allPeople,
  personId,
  onPersonChange,
  filter,
  searchInput,
  onInput,
  activeSearch,
  onSearch,
  onClear,
  target,
  pinned,
  rows,
  children,
}: HistoryProps) {
  const { t } = useTranslation();
  const prefix = `diagnostics.${section}` as const;
  const title = t(`${prefix}.history`);
  return (
    <Card p="lg">
      <Header
        order={3}
        title={title}
        meta={loaded && t(`${prefix}.displayedValue`, { count, limit })}
        description={t(`${prefix}.description`)}
      />
      <div className="diagnostics-toolbar" role="search" aria-label={title}>
        <Select
          aria-label={t(`${prefix}.person`)}
          data={[{ value: allPeople, label: t(`${prefix}.allPeople`) }, ...members]}
          value={personId}
          onChange={onPersonChange}
        />
        {filter}
        <TextInput
          className="exec-search"
          aria-label={t(`${prefix}.search`)}
          placeholder={t(`${prefix}.searchPlaceholder`)}
          leftSection={<Search size={15} />}
          rightSection={
            searchInput || activeSearch ? (
              <ActionIcon
                size="sm"
                color="neutral"
                aria-label={t(`${prefix}.searchClear`)}
                onClick={onClear}
              >
                <XCircle size={16} />
              </ActionIcon>
            ) : null
          }
          rightSectionPointerEvents="auto"
          value={searchInput}
          onChange={(event) => onInput(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter") onSearch();
          }}
        />
        {target}
      </div>
      <div className="diagnostics-grid">
        <div className="list diagnostics-list">
          <div className="list-header">{t(`${prefix}.entry`)}</div>
          {pinned}
          {error || loading || !count ? (
            <div className="empty-row">{error || loading || t(`${prefix}.empty`)}</div>
          ) : (
            rows
          )}
        </div>
        <div className="diagnostics-detail">{children}</div>
      </div>
    </Card>
  );
}

export function HistoryRow({
  label,
  selected,
  onSelect,
  title,
  summary,
  badges,
  children,
}: {
  label?: string;
  selected: boolean;
  onSelect: () => void;
  title: string;
  summary?: string;
  badges: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="list-row diagnostics-item">
      {badges}
      <button
        type="button"
        className="list-line diagnostics-select"
        title={title}
        aria-label={label}
        aria-pressed={selected}
        onClick={onSelect}
      >
        {title}
      </button>
      <Text span className="list-line" c="dimmed" size="xs" title={summary}>
        {summary}
      </Text>
      {children}
    </div>
  );
}
