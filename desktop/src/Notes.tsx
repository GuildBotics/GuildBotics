import type { TFunction } from "i18next";
import { routeOfUrl } from "./repository/router/routes";
import {
  Button,
  Card,
  Checkbox,
  Group,
  Stack,
  Text,
  TextInput,
  Select,
  Anchor,
  Highlight,
} from "@mantine/core";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Link, useSearchParams } from "react-router";
import { useState } from "react";
import { request, getTeam } from "./api/client";
import {
  ReferenceBadge,
  ErrorMessage,
  Loading,
  StateBadge,
  Time,
} from "./repository/components/common";
import { AlertBand } from "./ui/AlertBand";
import { Header } from "./ui/Header";
import { MarkdownView } from "./ui/MarkdownView";

type Note = {
  id: string;
  owner: string;
  archived: boolean;
  restore_conflict?: boolean;
  revision: string;
  body: string;
  meta: {
    title: string;
    summary: string;
    keywords?: string[];
    source?: { url?: string }[];
    created_by: string;
    created_at: string;
    updated_by: string;
    updated_at: string;
    pinned: boolean;
    kind: string;
  };
};

const noteKey = (n: Note) => JSON.stringify([n.owner, n.id]);
function sourcePath(url: string) {
  try {
    return new URL(url, "https://example.invalid").pathname;
  } catch {
    return "";
  }
}
function stamp(n: Note) {
  return n.meta.updated_at || n.meta.created_at;
}

export function Notes({ scope }: { scope: string }) {
  const { t } = useTranslation();
  const [params, setParams] = useSearchParams();
  const update = (values: Record<string, string>) => {
    const next = new URLSearchParams(params);
    for (const [name, value] of Object.entries({ selected: "", doc: "", ...values })) {
      if (value) next.set(name, value);
      else next.delete(name);
    }
    setParams(next, { replace: true });
  };
  const query = useQuery({
    queryKey: ["notes", scope],
    queryFn: () => request<{ notes: Note[]; warnings?: Record<string, number> }>("/notes"),
    retry: false,
  });
  const team = useQuery({ queryKey: ["team"], queryFn: getTeam });
  const all = query.data?.notes ?? [];
  const warnings = Object.entries(query.data?.warnings ?? {});
  const excluded = warnings.reduce((total, [, count]) => total + count, 0);
  const failed = excluded > 0 && !all.length;
  const ownerName = (id: string) => team.data?.members.find((m) => m.person_id === id)?.name || id;
  const label = (id: string) =>
    id ? t("notes.personal", { name: ownerName(id) }) : t("notes.team");
  const doc = params.get("doc");
  const archived = doc ? !!all.find((n) => n.id === doc)?.archived : params.has("archive");
  const filter = params.get("scope") || "all";
  const pinned = !archived && params.has("pin");
  const source = params.get("source");
  const q = params.get("q") || "";
  const search = q.trim().toLowerCase();
  const rows = all
    .filter((n) => {
      if (doc) return n.id === doc && n.archived === archived;
      if (
        n.archived !== archived ||
        (pinned && !n.meta.pinned) ||
        (filter !== "all" && filter !== (n.owner ? "@" + n.owner : "team"))
      )
        return false;
      const links = Array.isArray(n.meta.source)
        ? n.meta.source.flatMap((s) => (typeof s?.url === "string" ? [s.url] : []))
        : [];
      if (source && !links.some((url) => sourcePath(url) === sourcePath(source))) return false;
      return [
        n.meta.title,
        n.meta.summary,
        n.body,
        ...(Array.isArray(n.meta.keywords) ? n.meta.keywords : []),
        ...links.map((url) =>
          url.replace(
            /\/(tickets|pulls)\/(\d+)/g,
            (match, kind, id) => match + " " + (kind === "pulls" ? "!" : "#") + id,
          ),
        ),
      ].some((v) => typeof v === "string" && v.toLowerCase().includes(search));
    })
    .sort((a, b) => Date.parse(stamp(b)) - Date.parse(stamp(a)));
  const current = rows.find((n) => noteKey(n) === params.get("selected")) ?? rows[0];
  return (
    <Stack className="diagnostics-page">
      <Header
        title={t("notes.title")}
        badge={!query.error && !failed && <StateBadge>{rows.length}</StateBadge>}
        action={
          <Button
            variant="default"
            onClick={() => update({ archive: archived ? "" : "1", pin: "" })}
          >
            {archived ? t("notes.active") : t("notes.archived")}
          </Button>
        }
      />
      <Card p="lg">
        <Stack>
          {(source || doc) && (
            <Button
              variant="default"
              onClick={() => update({ source: "", archive: archived ? "1" : "" })}
            >
              {t("notes.clear")}
            </Button>
          )}
          <Group>
            <TextInput
              flex={1}
              miw={180}
              aria-label={t("notes.search")}
              placeholder={t("notes.search")}
              value={q}
              onChange={(e) => update({ q: e.currentTarget.value })}
            />
            <Select
              aria-label={t("notes.scope")}
              value={filter}
              allowDeselect={false}
              onChange={(v) => update({ scope: v || "" })}
              data={[
                { value: "all", label: t("notes.all") },
                { value: "team", label: label("") },
                ...Array.from(new Set(all.map((n) => n.owner).filter(Boolean)), (id) => ({
                  value: "@" + id,
                  label: label(id),
                })),
              ]}
            />
            {!archived && (
              <Checkbox
                label={t("notes.only")}
                checked={pinned}
                onChange={(e) => update({ pin: e.currentTarget.checked ? "1" : "" })}
              />
            )}
          </Group>
          {!query.error && excluded > 0 && (
            <AlertBand
              tone={failed ? "danger" : "warning"}
              title={t(failed ? "notes.failed" : "notes.excluded", { count: excluded })}
            >
              {warnings
                .map(([reason, count]) => t("notes.reasons." + reason, { count }))
                .join(" · ")}
            </AlertBand>
          )}
          {query.error ? (
            <ErrorMessage error={query.error} />
          ) : query.isPending ? (
            <Loading />
          ) : failed ? null : !current ? (
            <Text>{t("notes.empty")}</Text>
          ) : (
            <div className="diagnostics-grid notes-grid">
              <div className="list diagnostics-list">
                <div className="list-header">{t("notes.latest")}</div>
                {rows.map((n) => {
                  const index = search ? n.body.toLowerCase().indexOf(search) : -1;
                  return (
                    <button
                      type="button"
                      key={noteKey(n)}
                      className="list-row diagnostics-item note-row"
                      aria-pressed={current === n}
                      onClick={() =>
                        update({ selected: noteKey(n), archive: n.archived ? "1" : "" })
                      }
                    >
                      <Group gap="xs" wrap="nowrap">
                        <Text size="xs" truncate flex={1}>
                          {label(n.owner)}
                        </Text>
                        {n.meta.pinned && <StateBadge>{t("notes.pinned")}</StateBadge>}
                        <Text size="xs">{stamp(n)?.slice(0, 10)}</Text>
                      </Group>
                      <Text size="sm" fw={600} truncate>
                        {n.meta.title || n.id}
                      </Text>
                      <Text size="xs" truncate>
                        {n.meta.summary}
                      </Text>
                      {index >= 0 && (
                        <Highlight size="xs" truncate highlight={q.trim()}>
                          {n.body.slice(Math.max(0, index - 15), index + search.length + 32)}
                        </Highlight>
                      )}
                    </button>
                  );
                })}
              </div>
              <NoteDetail
                key={current.revision}
                note={current}
                scope={scope}

                audience={label(current.owner)}
                ownerDisplayName={ownerName(current.owner)}
                onChange={(action) => {
                  if (action === "restore" || action === "promote")
                    setParams(
                      {
                        selected: noteKey({
                          ...current,
                          owner: action === "promote" ? "" : current.owner,
                        }),
                      },
                      { replace: true },
                    );
                  else update({ selected: noteKey(current), archive: archived ? "1" : "" });
                }}
              />
            </div>
          )}
        </Stack>
      </Card>
    </Stack>
  );
}

function NoteDetail({
  note,
  scope,

  audience,
  ownerDisplayName,
  onChange,
}: {
  note: Note;
  scope: string;

  audience: string;
  ownerDisplayName: string;
  onChange: (action: string) => void;
}) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const [confirm, setConfirm] = useState("");
  const { owner, id, revision, meta, archived } = note;
  const change = useMutation({
    mutationFn: (action: string) =>
      request("/notes", { method: "POST", body: { owner, id, revision, action } }),
    onSuccess: async (_, action) => {
      onChange(action);
      await client.invalidateQueries({ queryKey: ["notes", scope] });
      await client.invalidateQueries({ queryKey: ["diagnostics-memory-events"] });
    },
  });
  const policy = meta.kind === "policy";
  const recipients = !owner || confirm === "promote" ? t("notes.everyone") : ownerDisplayName;
  const action = (name: string) => (
    <Button
      variant="default"
      disabled={change.isPending}
      onClick={() => {
        change.reset();
        setConfirm(name);
      }}
    >
      {t("notes." + name)}
    </Button>
  );
  return (
    <Stack className="diagnostics-detail" gap="sm">
      <Group gap="xs">
        <StateBadge>{audience}</StateBadge>
        {meta.pinned && <StateBadge>{t("notes.pinned")}</StateBadge>}
        {policy && <StateBadge>{t("diagnostics.memory.kinds.policy")}</StateBadge>}
        <Anchor
          size="sm"
          component={Link}
          to={scope + "/diagnostics?tab=memory&doc_id=" + encodeURIComponent(id)}
        >
          {t("notes.history")}
        </Anchor>
      </Group>
      <Header order={3} title={meta.title || id} description={meta.summary} />
      <Group gap="xs">
        <Text size="xs">
          {t("notes.created")} {meta.created_by}
        </Text>
        <Time value={meta.created_at} />
        <Text size="xs">
          {t("notes.updated")} {meta.updated_by || meta.created_by}
        </Text>
        <Time value={stamp(note)} />
      </Group>
      {note.restore_conflict && <AlertBand tone="warning" title={t("notes.conflict")} />}
      {!policy &&
        !note.restore_conflict &&
        (confirm ? (
          <Card withBorder>
            <Stack gap="xs">
              <Text size="sm">
                {t("notes." + confirm + "Hint", { title: meta.title || id, audience })}
              </Text>
              {confirm === "restore" && !meta.pinned && (
                <Text size="sm">{t("notes.notPinned")}</Text>
              )}
              {meta.pinned && confirm !== "archive" && (
                <Text size="sm">{t("notes.delivered", { recipients })}</Text>
              )}
              <Group justify="end">
                <Button
                  variant="default"
                  disabled={change.isPending}
                  onClick={() => {
                    change.reset();
                    setConfirm("");
                  }}
                >
                  {t("notes.cancel")}
                </Button>
                <Button loading={change.isPending} onClick={() => change.mutate(confirm)}>
                  {t("notes." + confirm)}
                </Button>
              </Group>
            </Stack>
          </Card>
        ) : archived ? (
          action("restore")
        ) : (
          <>
            <Group gap="xs">
              <Button
                variant="default"
                disabled={change.isPending}
                onClick={() => change.mutate(meta.pinned ? "unpin" : "pin")}
              >
                {t(meta.pinned ? "notes.unpin" : "notes.pin")}
              </Button>
              {owner && action("promote")}
              {action("archive")}
            </Group>
            <Text size="xs" c="dimmed">
              {t(meta.pinned ? "notes.delivered" : "notes.delivery", { recipients })}
            </Text>
          </>
        ))}
      {change.error && <ErrorMessage error={change.error} />}
      <MarkdownView source={note.body} />
      <MemorySourceReferences source={meta.source} />
    </Stack>
  );
}

export function MemorySourceReferences({ source }: { source: unknown }) {
  const { t } = useTranslation();
  if (!Array.isArray(source)) return null;
  const references = new Map<string, string>();
  const uses = new Map<string, number>();
  for (const entry of source) {
    if (!entry || typeof entry !== "object") continue;
    const { url, type } = entry as Record<string, unknown>;
    if (typeof url !== "string" || !url.trim() || references.has(url)) continue;
    const reference = memorySourceLabel(t, url, type);
    const number = (uses.get(reference) ?? 0) + 1;
    uses.set(reference, number);
    references.set(
      url,
      number > 1 ? t("diagnostics.memory.repeatedSource", { reference, number }) : reference,
    );
  }
  if (references.size === 0) return null;

  const label = t("diagnostics.memory.fields.source");
  return (
    <Group gap="xxs" role="group" aria-label={label}>
      <Text span c="dimmed" size="xs">
        {label}
      </Text>
      {Array.from(references, ([url, reference]) => (
        <ReferenceBadge key={url} url={url} reference={reference} />
      ))}
    </Group>
  );
}

function memorySourceLabel(t: TFunction, url: string, type: unknown): string {
  const route = routeOfUrl(url);
  if (route?.name === "ticket") return `${route.repo} #${route.key}`;
  if (route?.name === "pull") return `${route.repo} !${route.number}`;
  if (type === "channel") return t("diagnostics.memory.sourceChannel");
  if (type === "thread") return t("diagnostics.memory.sourceThread");

  const pull = type === "pr" || type === "pull_request";
  if (!pull && type !== "ticket" && type !== "issue") {
    return t("diagnostics.memory.fields.source");
  }

  const kind = t(pull ? "diagnostics.executions.pullRequest" : "diagnostics.executions.ticket");
  // URLs may include comment fragments or query parameters. Keep the full
  // destination in the link and show only the repository and item path.
  try {
    const target = new URL(url);
    return target.host ? `${kind} ${target.host}${target.pathname}` : kind;
  } catch {
    return kind;
  }
}
