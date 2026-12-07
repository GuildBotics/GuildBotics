import { Group, Popover } from "@mantine/core";
import { ChevronDown, Tag } from "lucide-react";
import { useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { StateBadge } from "../../components/common";
import { useT } from "../../i18n";

export function CardLabels({ labels, filterLabel }: { labels: string[]; filterLabel: string }) {
  const t = useT();
  const ordered = useMemo(
    () =>
      labels.includes(filterLabel)
        ? [filterLabel, ...labels.filter((label) => label !== filterLabel)]
        : labels,
    [labels, filterLabel],
  );
  const row = useRef<HTMLDivElement>(null);
  const [visible, setVisible] = useState(labels.length);
  const [opened, setOpened] = useState(false);
  const listId = useId();

  useLayoutEffect(() => {
    const element = row.current;
    if (!element || ordered.length < 2) return;
    const measure = () => {
      const available = element.getBoundingClientRect().width;
      const gap = parseFloat(getComputedStyle(element).columnGap) || 0;
      const widths = [...element.children].map((chip) => chip.getBoundingClientRect().width);
      const button = widths.pop()!;
      const total = widths.reduce((sum, width) => sum + width, 0) + gap * (widths.length - 1);
      if (total <= available) {
        setVisible(widths.length);
        setOpened(false);
        return;
      }
      let used = button;
      let count = 0;
      for (const width of widths) {
        used += width + gap;
        if (used > available) break;
        count++;
      }
      setVisible(Math.max(1, count));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [ordered]);

  const chip = (label: string) => (
    <StateBadge tone="info" title={label} leftSection={<Tag size={14} />}>
      {label}
    </StateBadge>
  );
  const remaining = Math.max(0, ordered.length - visible);
  const description = t("board.moreLabels", { count: remaining });
  const summary = (
    <div
      ref={row}
      className="card-row card-labels"
      data-single-label={ordered.length - remaining === 1 || undefined}
      role="group"
      aria-label={t("ticket.labels")}
    >
      {ordered.map((label, index) => (
        <span
          key={label}
          className="card-label"
          data-match={label === filterLabel || undefined}
          data-measure={index >= visible || undefined}
        >
          {chip(label)}
        </span>
      ))}
      {ordered.length > 1 && (
        <button
          type="button"
          className="card-control"
          data-measure={remaining === 0 || undefined}
          aria-label={description}
          aria-haspopup="dialog"
          aria-expanded={opened && remaining > 0}
          aria-controls={opened && remaining > 0 ? listId : undefined}
          onClick={() => setOpened(!opened)}
        >
          <span aria-hidden>
            +
            <span
              className="card-label-count"
              style={{ minWidth: `${String(ordered.length - 1).length}ch` }}
            >
              {Math.max(1, remaining)}
            </span>
          </span>
          <ChevronDown size={12} aria-hidden />
        </button>
      )}
    </div>
  );
  if (ordered.length === 1) return summary;

  return (
    <Popover
      position="bottom-start"
      width="target"
      opened={opened && remaining > 0}
      onChange={setOpened}
      withRoles={false}
      trapFocus
      returnFocus
    >
      <Popover.Target>{summary}</Popover.Target>
      <Popover.Dropdown role="dialog" aria-label={description} id={listId} p="xxs">
        <Group
          gap="xxs"
          mah="min(20rem, 50dvh)"
          style={{ overflowY: "auto" }}
          tabIndex={-1}
          data-autofocus
        >
          {ordered.slice(visible).map((label) => (
            <span className="card-label" key={label}>
              {chip(label)}
            </span>
          ))}
        </Group>
      </Popover.Dropdown>
    </Popover>
  );
}
