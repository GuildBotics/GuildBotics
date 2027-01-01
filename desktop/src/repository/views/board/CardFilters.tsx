import { Checkbox, MultiSelect, Pill, Select, TextInput } from "@mantine/core";
import { Search } from "lucide-react";
import { useMemo } from "react";
import { AttentionCorner } from "../../../ui/AttentionDot";
import { LANES, type Card } from "../../api/types";
import type { Person } from "../../components/PeoplePicker";
import { Person as PersonLabel, usePersonLabel } from "../../components/common";
import { useT } from "../../i18n";
import { CARD_MODES, type CardFilter } from "./ordering";

/** Select values for "any" and "nobody" in the filters (Mantine needs a value). */
const ANY = "*";
const NOBODY = "-";

/**
 * The filters over a workspace's cards (its board, the relations of its
 * tickets): text, assignees, lane, label, repository (when the workspace has
 * more than one), how tickets are handled, and whether closed tickets are
 * shown.
 */
export function CardFilters({
  cards,
  awaiting,
  people,
  repositories,
  filter,
  onFilter,
  includeClosed,
  onIncludeClosed,
}: {
  cards: Card[];
  awaiting?: string;
  people: Person[];
  /** The workspace's repositories. */
  repositories: string[];
  filter: CardFilter;
  onFilter: (filter: CardFilter) => void;
  includeClosed: boolean;
  onIncludeClosed: (include: boolean) => void;
}) {
  const t = useT();
  const personLabel = usePersonLabel();
  const assigneeNames = useMemo(
    () =>
      [
        ...new Set(
          cards
            .flatMap((c) => (c.assignee ? [c.assignee.name] : []))
            .concat(people.map((p) => p.name)),
        ),
      ].sort(),
    [cards, people],
  );
  const labels = useMemo(() => [...new Set(cards.flatMap((c) => c.labels))].sort(), [cards]);
  const hasAssignees = filter.assignees.length > 0;
  return (
    <form
      className="board-toolbar"
      role="search"
      aria-label={t("board.filters")}
      onSubmit={(e) => e.preventDefault()}
    >
      <TextInput
        className="board-search"
        aria-label={t("board.filterText")}
        placeholder={t("board.filterTextPlaceholder")}
        leftSection={<Search size={16} />}
        value={filter.text}
        onChange={(e) => onFilter({ ...filter, text: e.currentTarget.value })}
      />
      <MultiSelect
        aria-label={t("board.filterAssignee")}
        className="board-select board-assignees"
        placeholder={hasAssignees ? undefined : `${t("board.filterAssignee")}: ${t("board.any")}`}
        value={filter.assignees}
        onChange={(assignees) => onFilter({ ...filter, assignees })}
        searchable
        clearable
        clearButtonProps={{ "aria-label": t("board.clearAssignees") }}
        styles={{
          // The pill group already reserves room for the clear button and chevron.
          input: { paddingInlineEnd: hasAssignees ? 0 : undefined },
          inputField: { minWidth: hasAssignees ? "2ch" : undefined },
        }}
        renderPill={({ value, onRemove }) => {
          if (value === undefined) return null;
          const unassigned = value === NOBODY;
          return (
            <Pill
              className="board-assignee-pill"
              styles={{ label: { display: "flex", alignItems: "center" } }}
              withRemoveButton
              onRemove={onRemove}
              removeButtonProps={{
                "aria-hidden": false,
                tabIndex: 0,
                "aria-label": t("board.removeAssignee", {
                  name: unassigned ? t("board.unassigned") : personLabel(value),
                }),
              }}
            >
              {unassigned ? t("board.unassigned") : <PersonLabel name={value} iconOnly size={18} />}
            </Pill>
          );
        }}
        renderOption={({ option }) =>
          option.value === NOBODY ? (
            option.label
          ) : (
            <PersonLabel name={option.value} size={20} className="board-assignee-option" />
          )
        }
        data={[
          ...assigneeNames.map((value) => ({ value, label: personLabel(value) })),
          { group: " ", items: [{ value: NOBODY, label: t("board.unassigned") }] },
        ]}
      />
      <Select
        aria-label={t("board.filterStatus")}
        className="board-select"
        value={filter.lane || ANY}
        onChange={(v) => onFilter({ ...filter, lane: LANES.find((lane) => lane === v) ?? "" })}
        allowDeselect={false}
        data={[
          { value: ANY, label: `${t("board.filterStatus")}: ${t("board.any")}` },
          ...LANES.map((lane) => ({ value: lane, label: t(`lane.${lane}`) })),
        ]}
      />
      <Select
        aria-label={t("board.filterLabel")}
        className="board-select"
        value={filter.label || ANY}
        onChange={(v) => onFilter({ ...filter, label: !v || v === ANY ? "" : v })}
        allowDeselect={false}
        data={[
          { value: ANY, label: `${t("board.filterLabel")}: ${t("board.any")}` },
          ...labels.map((l) => ({ value: l, label: l })),
        ]}
      />
      {repositories.length > 1 && (
        <Select
          aria-label={t("board.repository")}
          className="board-select"
          value={filter.repository || ANY}
          onChange={(v) => onFilter({ ...filter, repository: !v || v === ANY ? "" : v })}
          allowDeselect={false}
          data={[
            { value: ANY, label: `${t("board.repository")}: ${t("board.any")}` },
            ...repositories.map((r) => ({ value: r, label: r })),
          ]}
        />
      )}
      <AttentionCorner title={awaiting} className="board-select">
        <Select<CardFilter["mode"]>
          aria-label={t("board.filterMode")}
          title={awaiting}
          value={filter.mode}
          onChange={(mode) => onFilter({ ...filter, mode: mode ?? "any" })}
          allowDeselect={false}
          data={CARD_MODES.map((mode) => ({
            value: mode,
            label:
              mode === "any"
                ? `${t("board.filterMode")}: ${t("board.any")}`
                : t(`board.mode.${mode}`),
          }))}
        />
      </AttentionCorner>
      <Checkbox
        className="board-option"
        label={t("board.includeClosed")}
        checked={includeClosed}
        disabled={filter.lane === "done"}
        onChange={(e) => onIncludeClosed(e.currentTarget.checked)}
      />
    </form>
  );
}
