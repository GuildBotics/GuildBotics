// Text edited where it is shown: a page title (click it) and a body (the
// pencil in its header strip).

import { ActionIcon, Button, Group, Stack, TextInput } from "@mantine/core";
import { Heading } from "../../ui/Header";
import { Pencil } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useT } from "../i18n";
import { MarkdownField } from "./MarkdownField";

/** A page title that turns into a field when clicked; `onSave` resolves when saved. */
export function EditableTitle({
  prefix,
  value,
  onSave,
  pending,
  error,
}: {
  prefix: ReactNode;
  value: string;
  onSave: (title: string) => Promise<unknown>;
  pending: boolean;
  error?: ReactNode;
}) {
  const t = useT();
  const [editing, setEditing] = useState<{ title: string; save: typeof onSave } | null>(null);
  if (editing === null) {
    return (
      <Heading
        order={2}
        className="editable-title"
        tabIndex={0}
        title={t("edit.clickToEdit")}
        onClick={() => setEditing({ title: value, save: onSave })}
        onKeyDown={(e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            setEditing({ title: value, save: onSave });
          }
        }}
      >
        <span className="page-key">{prefix}</span> {value}
        <Pencil size={18} className="pencil" aria-hidden />
      </Heading>
    );
  }
  const save = () =>
    void editing.save(editing.title.trim()).then(
      () => setEditing(null),
      () => undefined,
    );
  return (
    <form
      style={{ flex: 1, minWidth: 0 }}
      onSubmit={(e) => {
        e.preventDefault();
        if (!pending && editing.title.trim()) save();
      }}
    >
      <Group gap="xs">
        <span className="page-key">{prefix}</span>
        <TextInput
          aria-label={t("ticket.title")}
          value={editing.title}
          onChange={(e) => setEditing({ ...editing, title: e.currentTarget.value })}
          onKeyDown={(e) => e.key === "Escape" && setEditing(null)}
          flex="1 1 10rem"
          miw={0}
          required
          autoFocus
        />
        <Button variant="default" onClick={() => setEditing(null)}>
          {t("common.cancel")}
        </Button>
        <Button variant="filled" type="submit" disabled={pending || !editing.title.trim()}>
          {t("common.save")}
        </Button>
      </Group>
      {error}
    </form>
  );
}

/** The pencil of a body's header strip. */
export function EditPencil({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <ActionIcon variant="default" color="gray" ml="auto" aria-label={label} onClick={onClick}>
      <Pencil size={16} />
    </ActionIcon>
  );
}

/** A body's Markdown field with Cancel and Save; `attachTo` (a repository) lets it attach images. */
export function BodyEditor({
  value,
  onSave,
  onCancel,
  pending,
  label,
  required = false,
  attachTo,
  error,
}: {
  value: string;
  onSave: (body: string) => void;
  onCancel: () => void;
  pending: boolean;
  label?: string;
  required?: boolean;
  attachTo?: string;
  error?: ReactNode;
}) {
  const t = useT();
  const [body, setBody] = useState(value);
  const [uploading, setUploading] = useState(false);
  const blocked = pending || uploading || (required && !body.trim());
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        if (!blocked) onSave(body);
      }}
    >
      <Stack gap="xs">
        <MarkdownField
          aria-label={label ?? t("ticket.body")}
          value={body}
          onChange={setBody}
          rows={8}
          required={required}
          autoFocus
          attachTo={attachTo}
          onUploading={setUploading}
        />
        <Group justify="flex-end" gap="xs">
          <Button variant="default" onClick={onCancel} disabled={pending}>
            {t("common.cancel")}
          </Button>
          <Button variant="filled" type="submit" disabled={blocked}>
            {t("common.save")}
          </Button>
        </Group>
        {error}
      </Stack>
    </form>
  );
}
