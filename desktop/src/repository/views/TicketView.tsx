import { PullStateBadge } from "./pull/PullStateBadge";
import { useNavigate } from "react-router";
import {
  ActionIcon,
  Anchor,
  Box,
  Button,
  Card,
  Chip,
  Group,
  Menu,
  Select,
  Stack,
  Switch,
  Text,
  TextInput,
} from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ChevronDown, Pencil, TicketCheck } from "lucide-react";
import { useCallback, useContext, useEffect, useState, type ReactNode } from "react";
import { isApiError } from "../../api/client";
import * as api from "../api/endpoints";
import { saveText, type TextSnapshot } from "../api/saveText";
import { LANES, type Lane, type Reaction, type Ticket, type TicketRef } from "../api/types";
import {
  ComposeForm,
  CopyButton,
  ErrorMessage,
  Loading,
  Post,
  PostHead,
  Refusal,
  StateBadge,
} from "../components/common";
import { BodyEditor, EditableTitle, EditPencil } from "../components/Editable";
import { Markdown } from "../components/Markdown";
import { Header } from "../../ui/Header";
import { AssigneePicker } from "../components/PeoplePicker";
import { useT } from "../i18n";
import {
  useMemberKinds,
  useRepo,
  useTicket,
  useTicketComments,
  useTicketPulls,
  usePeople,
} from "../query/hooks";
import { keys } from "../query/keys";
import { Link, ServiceLink } from "../router/Router";
import { href, routeOfUrl } from "../router/routes";
import { labelOf, Relations, relationRefusal } from "./ticket/Relations";
import { RepositoryField } from "./ticket/RepositoryField";
import { TicketComment } from "./ticket/TicketComment";
import { TicketLink, TicketOpener } from "./ticket/TicketLink";
import { useDeleteTicket } from "./ticket/useDeleteTicket";

type TextEdit = { field: "title" | "body"; value: string; original: TextSnapshot };

/** A ticket: its page, or, in a `drawer` over a page, whose URL it does not take: then it offers its own to copy. */
export function TicketView({
  repo,
  ticketKey,
  closeDrawer,
}: {
  repo: string;
  ticketKey: string;
  closeDrawer?: () => void;
}) {
  const navigate = useNavigate();
  const t = useT();
  const client = useQueryClient();
  const ticket = useTicket(repo, ticketKey);
  // The repository defines the labels its tickets may carry.
  const repoQuery = useRepo(repo);
  const comments = useTicketComments(repo, ticketKey);
  const pulls = useTicketPulls(repo, ticketKey);
  const kindOf = useMemberKinds();
  const [bodyEdit, setBodyEdit] = useState<TextSnapshot | null>(null);
  const taskFlow = href.workspace(repo.split("/")[0] ?? "");
  const remove = useDeleteTicket(
    { repository: repo, key: ticketKey },
    closeDrawer ?? (() => navigate(taskFlow, { replace: true })),
  );
  const refresh = () => void client.invalidateQueries({ queryKey: keys.ticket(repo, ticketKey) });
  const refreshBoards = () => void client.invalidateQueries({ queryKey: ["board"] });
  const { members, people } = usePeople();

  const addComment = useMutation({
    mutationFn: (body: string) => api.tickets.addComment(repo, ticketKey, body),
    onSettled: refresh,
  });
  const react = useMutation({
    mutationFn: ({ id, reaction, on }: { id: string; reaction: Reaction; on: boolean }) =>
      api.tickets.react(repo, ticketKey, id, reaction, on),
    onSettled: refresh,
  });
  const update = useMutation({
    mutationFn: (change: api.TicketPatch | TextEdit) => {
      if (!("field" in change)) return api.tickets.update(repo, ticketKey, change);
      const { field, value, original } = change;
      return saveText(
        original,
        (revision) => api.tickets.update(repo, ticketKey, { [field]: value, revision }),
        async () => {
          const latest = await api.tickets.get(repo, ticketKey);
          return { value: latest[field], revision: latest.revision };
        },
      );
    },
    onSuccess: (res) => client.setQueryData(keys.ticket(repo, ticketKey), res.ticket),
    onError: (err) => {
      if (isApiError(err, "conflict")) refresh();
    },
    onSettled: () => {
      refresh();
      refreshBoards();
    },
  });
  const assignee = useMutation({
    mutationFn: (name: string | null) =>
      name ? api.tickets.assign(repo, ticketKey, name) : api.tickets.unassign(repo, ticketKey),
    onSettled: () => {
      refresh();
      refreshBoards();
    },
  });
  const place = useMutation({
    mutationFn: (lane: Lane) => api.tickets.place(repo, ticketKey, { lane }),
    onSettled: () => {
      refresh();
      refreshBoards();
    },
  });

  // A ticket moved to another repository is shown where it is now: its old
  // address leads to it, and so does a move made here.
  const opener = useContext(TicketOpener);
  const relocate = useCallback(
    (at: Ticket) =>
      closeDrawer && opener
        ? opener(at.repository, at.key)
        : navigate(href.ticket(at.repository, at.key), { replace: true }),
    [closeDrawer, navigate, opener],
  );
  const moved =
    ticket.data && (ticket.data.repository !== repo || ticket.data.key !== ticketKey)
      ? ticket.data
      : null;
  useEffect(() => {
    if (moved) relocate(moved);
  }, [moved, relocate]);

  if (ticket.isPending || moved) return <Loading />;
  if (ticket.isError) return <ErrorMessage error={ticket.error} />;
  const tk = ticket.data;
  const updateError = (field: keyof api.TicketPatch) => {
    const change = update.variables;
    return update.isError &&
      change &&
      ("field" in change ? change.field === field : field in change) ? (
      <TicketError error={update.error} />
    ) : null;
  };

  return (
    <Stack gap="lg">
      <Header
        back={!closeDrawer && <Link to={taskFlow}>{t("nav.relations")}</Link>}
        grow
        title={
          <Group gap={4} wrap="nowrap" align="center" w="100%">
            <EditableTitle
              prefix={`#${tk.key}`}
              value={tk.title}
              pending={update.isPending}
              onSave={(value) =>
                update.mutateAsync({
                  field: "title",
                  value,
                  original: { value: tk.title, revision: tk.revision },
                })
              }
              error={updateError("title")}
            />
            {closeDrawer && <CopyButton value={tk.url} label={t("ticket.copyUrl")} />}
          </Group>
        }
        meta={
          <>
            {tk.repair && <StateBadge tone="warning">{t("ticket.repair")}</StateBadge>}
            <StateBadge>{t(tk.state === "open" ? "ticket.open" : "ticket.closed")}</StateBadge>
            {tk.state_reason && (
              <Text span size="sm" c="dimmed">
                {t(`ticket.reason.${tk.state_reason}`)}
              </Text>
            )}
            <RepositoryField ticket={tk} onMoved={relocate} />
          </>
        }
        action={
          <Stack gap="xs" maw="16rem">
            <Group gap="xs" justify="flex-end">
              <CloseButton
                ticket={tk}
                pending={update.isPending || remove.pending}
                onChange={update.mutate}
              />
              {remove.allowed && (
                <Button
                  color="danger"
                  disabled={remove.pending || update.isPending}
                  onClick={remove.confirm}
                >
                  {t("ticket.delete")}
                </Button>
              )}
            </Group>
            {updateError("state")}
            {remove.dialog}
            {remove.error && <ErrorMessage error={remove.error} />}
          </Stack>
        }
      />

      <div className="detail">
        <Stack gap="md">
          <Post
            head={
              <PostHead author={tk.author} kind={kindOf(tk.author)} at={tk.created_at}>
                {bodyEdit === null && (
                  <EditPencil
                    label={t("ticket.editBody")}
                    onClick={() => setBodyEdit({ value: tk.body, revision: tk.revision })}
                  />
                )}
              </PostHead>
            }
          >
            {bodyEdit !== null ? (
              <BodyEditor
                value={bodyEdit.value}
                pending={update.isPending}
                attachTo={repo}
                onCancel={() => setBodyEdit(null)}
                error={updateError("body")}
                onSave={(value) =>
                  void update.mutateAsync({ field: "body", value, original: bodyEdit }).then(
                    () => setBodyEdit(null),
                    () => undefined,
                  )
                }
              />
            ) : tk.body.trim() ? (
              <Markdown repo={repo} source={tk.body} />
            ) : (
              <Text size="sm" c="dimmed">
                {t("common.notProvided")}
              </Text>
            )}
          </Post>

          <Card component="section" aria-label={t("ticket.comments")} p="lg">
            <Header order={4} title={t("ticket.comments")} />
            <div className="timeline">
              {comments.isPending ? (
                <Loading />
              ) : comments.isError ? (
                <ErrorMessage error={comments.error} />
              ) : comments.data.items.length === 0 ? (
                <Text size="sm" c="dimmed">
                  {t("ticket.noComments")}
                </Text>
              ) : (
                comments.data.items.map((c) => (
                  <TicketComment
                    key={c.id}
                    repo={repo}
                    ticketKey={ticketKey}
                    comment={c}
                    kind={kindOf(c.author)}
                    reactionError={react.variables?.id === c.id ? react.error : null}
                    onReact={(reaction, on) => react.mutate({ id: c.id, reaction, on })}
                  />
                ))
              )}
              <ComposeForm
                label={t("comment.new")}
                submitLabel={t("comment.submit")}
                pending={addComment.isPending}
                error={addComment.error}
                onSubmit={(body) => addComment.mutateAsync(body)}
                attachTo={repo}
              />
            </div>
          </Card>
        </Stack>

        <aside className="detail-side">
          <Card p="lg" component="section" aria-label={t("ticket.settings")}>
            <Header order={4} title={t("ticket.settings")} />
            <Stack gap="md">
              <Stack gap={4} align="flex-start">
                <Text size="sm" fw={500}>
                  {t("ticket.assignee")}
                </Text>
                {members.isError ? (
                  <ErrorMessage error={members.error} retry={members.refetch} />
                ) : (
                  <AssigneePicker
                    current={tk.assignee?.name ?? null}
                    people={people}
                    disabled={assignee.isPending}
                    onChoose={assignee.mutate}
                  />
                )}
                {assignee.isError && <ErrorMessage error={assignee.error} />}
              </Stack>
              <Select
                label={t("ticket.lane")}
                value={tk.lane}
                disabled={place.isPending}
                allowDeselect={false}
                onChange={(v) => v && place.mutate(v as Lane)}
                data={LANES.map((l) => ({ value: l, label: t(`lane.${l}`) }))}
              />
              {place.isError && <TicketError error={place.error} />}
              <Stack gap={6} role="group" aria-label={t("ticket.labels")}>
                <Text size="sm" fw={500}>
                  {t("ticket.labels")}
                </Text>
                {repoQuery.data && repoQuery.data.labels.length === 0 ? (
                  <Text size="xs" c="dimmed">
                    {t("ticket.noLabelsDefined")}
                  </Text>
                ) : (
                  <Group gap={6}>
                    {(repoQuery.data?.labels ?? tk.labels).map((l) => (
                      <Chip
                        key={l}
                        size="xs"
                        checked={tk.labels.includes(l)}
                        disabled={update.isPending}
                        onChange={(on) =>
                          update.mutate(on ? { add_labels: [l] } : { remove_labels: [l] })
                        }
                      >
                        {l}
                      </Chip>
                    ))}
                  </Group>
                )}
                {repoQuery.isError && (
                  <ErrorMessage error={repoQuery.error} retry={repoQuery.refetch} />
                )}
                {updateError("add_labels") ?? updateError("remove_labels")}
              </Stack>
              <Stack gap={4}>
                <Switch
                  label={t("ticket.interactive")}
                  description={
                    tk.interactive_ancestor ? (
                      <InheritedInteractive ancestor={tk.interactive_ancestor} ticket={tk} />
                    ) : (
                      t("ticket.interactiveHelp")
                    )
                  }
                  checked={tk.interactive || tk.interactive_ancestor !== null}
                  disabled={update.isPending || tk.interactive_ancestor !== null}
                  onChange={(e) => update.mutate({ interactive: e.currentTarget.checked })}
                />
                {updateError("interactive")}
              </Stack>
              {repoQuery.data?.upstream && (
                <UpstreamIssueField
                  host={repoQuery.data.upstream.host}
                  ticket={tk}
                  pending={update.isPending}
                  error={updateError("upstream_issue")}
                  onSave={(url) => update.mutateAsync({ upstream_issue: url })}
                />
              )}
            </Stack>
          </Card>

          <Relations ticket={tk} />

          <Card p="lg" component="section" aria-label={t("ticket.linkedPulls")}>
            <Header order={4} title={t("ticket.linkedPulls")} />
            {pulls.isPending ? (
              <Loading />
            ) : pulls.isError ? (
              <ErrorMessage error={pulls.error} />
            ) : pulls.data.items.length === 0 ? (
              <Text size="sm" c="dimmed">
                {t("ticket.noPulls")}
              </Text>
            ) : (
              <div className="list" style={{ gridAutoRows: "1fr" }}>
                {pulls.data.items.map((p) => {
                  const route = routeOfUrl(p.url);
                  const prefix = route?.name === "pull" && route.repo !== repo ? route.repo : "";
                  const title = [prefix, p.label, p.title].filter(Boolean).join(" ");
                  const closes = p.closes ? t("ticket.closesThis") : undefined;
                  return (
                    <ServiceLink key={p.url} url={p.url} className="list-row">
                      <Group gap="xxs" wrap="nowrap" miw={0}>
                        <Text size="sm" truncate flex={1} miw={0} title={title}>
                          {title}
                        </Text>
                        <Group gap="xxs" wrap="nowrap" flex="none">
                          <PullStateBadge state={p.merged ? "merged" : p.state} />
                          <Box w={14} c="dimmed" display="flex" title={closes}>
                            {closes && <TicketCheck size={14} role="img" aria-label={closes} />}
                          </Box>
                        </Group>
                      </Group>
                    </ServiceLink>
                  );
                })}
              </div>
            )}
          </Card>
        </aside>
      </div>
    </Stack>
  );
}

/** A refused change of the ticket, in the GUI's language where its reason is known. */
function TicketError({ error }: { error: unknown }) {
  const t = useT();
  if (isApiError(error, "conflict")) return <Refusal>{t("ticket.conflict")}</Refusal>;
  const refusal = relationRefusal(error, t);
  return refusal ? <Refusal>{refusal}</Refusal> : <ErrorMessage error={error} />;
}

/** Close (as completed, or as not planned from its menu), or reopen. */
function CloseButton({
  ticket,
  pending,
  onChange,
}: {
  ticket: Ticket;
  pending: boolean;
  onChange: (patch: api.TicketPatch) => void;
}) {
  const t = useT();
  if (ticket.state === "closed") {
    return (
      <Button
        variant="default"
        disabled={pending}
        onClick={() => onChange({ state: "open", state_reason: null })}
      >
        {t("ticket.reopen")}
      </Button>
    );
  }
  return (
    <Group gap={0} wrap="nowrap">
      <Button
        variant="default"
        style={{ flex: 1, borderTopRightRadius: 0, borderBottomRightRadius: 0 }}
        disabled={pending}
        onClick={() => onChange({ state: "closed", state_reason: "completed" })}
      >
        {t("ticket.close")}
      </Button>
      <Menu position="bottom-end" withinPortal>
        <Menu.Target>
          <ActionIcon
            size={36}
            aria-label={t("ticket.closeReason")}
            disabled={pending}
            style={{ borderTopLeftRadius: 0, borderBottomLeftRadius: 0, borderLeft: 0 }}
          >
            <ChevronDown size={16} />
          </ActionIcon>
        </Menu.Target>
        <Menu.Dropdown>
          <Menu.Item onClick={() => onChange({ state: "closed", state_reason: "completed" })}>
            {t("ticket.closeCompleted")}
          </Menu.Item>
          <Menu.Item onClick={() => onChange({ state: "closed", state_reason: "not_planned" })}>
            {t("ticket.closeNotPlanned")}
          </Menu.Item>
        </Menu.Dropdown>
      </Menu>
    </Group>
  );
}

/** The issue on the upstream host a ticket stands for: closed by its published pull request. */
function UpstreamIssueField({
  host,
  ticket,
  pending,
  onSave,
  error,
}: {
  host: string;
  ticket: Ticket;
  pending: boolean;
  onSave: (url: string | null) => Promise<unknown>;
  error: ReactNode;
}) {
  const t = useT();
  const [editing, setEditing] = useState<string | null>(null);
  const label = t("ticket.upstreamIssue", { host });
  if (editing === null) {
    return (
      <Stack gap={4}>
        <Text size="sm" fw={500}>
          {label}
        </Text>
        <Group gap={6} wrap="nowrap">
          {ticket.upstream_issue ? (
            <Anchor
              href={ticket.upstream_issue}
              target="_blank"
              rel="noopener noreferrer"
              size="sm"
              style={{ overflowWrap: "anywhere", minWidth: 0 }}
            >
              {issueLabel(ticket.upstream_issue)}
            </Anchor>
          ) : (
            <Text size="sm" c="dimmed">
              {t("ticket.noUpstreamIssue")}
            </Text>
          )}
          <ActionIcon
            color="neutral"
            size="sm"
            aria-label={t("ticket.editUpstreamIssue")}
            onClick={() => setEditing(ticket.upstream_issue ?? "")}
          >
            <Pencil size={14} />
          </ActionIcon>
        </Group>
      </Stack>
    );
  }
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void onSave(editing.trim() || null).then(
          () => setEditing(null),
          () => undefined,
        );
      }}
    >
      <Stack gap={6}>
        <TextInput
          label={label}
          aria-label={t("ticket.upstreamIssueUrl")}
          value={editing}
          onChange={(e) => setEditing(e.currentTarget.value)}
          placeholder="https://github.com/owner/name/issues/1"
          autoFocus
        />
        <Group gap={6} justify="flex-end">
          <Button size="xs" variant="default" onClick={() => setEditing(null)}>
            {t("common.cancel")}
          </Button>
          <Button variant="filled" size="xs" type="submit" disabled={pending}>
            {t("common.save")}
          </Button>
        </Group>
        {error}
      </Stack>
    </form>
  );
}

/** `owner/name#7` for an issue URL of the usual shape; the URL itself otherwise. */
function issueLabel(url: string): string {
  const m = /^https?:\/\/[^/]+\/([^/]+\/[^/]+)\/issues\/(\d+)/.exec(url);
  return m ? `${m[1]}#${m[2]}` : url;
}

/** Why a ticket is interactive through its `ancestor`: the message, naming the ancestor with a link to it. */
function InheritedInteractive({ ancestor, ticket }: { ancestor: TicketRef; ticket: Ticket }) {
  const t = useT();
  const [before, after] = t("ticket.interactiveInherited").split("{{ticket}}");
  return (
    <>
      {before}
      <Anchor component={TicketLink} repo={ancestor.repository} ticketKey={ancestor.key} inherit>
        {labelOf(ancestor, ticket)} {ancestor.title}
      </Anchor>
      {after}
    </>
  );
}
