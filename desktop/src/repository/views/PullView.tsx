import { RelatedNotes } from "../../RelatedNotes";
import { PullStateBadge } from "./pull/PullStateBadge";
import { useNavigate } from "react-router";
import { ActionIcon, Anchor, Button, Group, Menu, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Ellipsis, FileDiff } from "lucide-react";
import { useState } from "react";
import { isApiError } from "../../api/client";
import * as api from "../api/endpoints";
import { saveText, type TextSnapshot } from "../api/saveText";
import { ErrorMessage, Loading, Post, PostHead, Refusal, StateBadge } from "../components/common";
import { BodyEditor, EditableTitle, EditPencil } from "../components/Editable";
import { Markdown } from "../components/Markdown";
import { Header } from "../../ui/Header";
import { ReviewersPicker } from "../components/PeoplePicker";
import { useT } from "../i18n";
import {
  useMemberKinds,
  usePull,
  usePullActivity,
  usePullCommits,
  usePullFiles,
  usePullThreads,
  useRepo,
  usePeople,
} from "../query/hooks";
import { keys } from "../query/keys";
import { Link } from "../router/Router";
import { href } from "../router/routes";
import { CheckDrawer, ChecksCard, drawerTarget, type CheckTarget } from "./pull/Checks";
import { Conversation } from "./pull/Conversation";
import { FilesDrawer } from "./pull/FilesDrawer";
import { MergeCard, PublishCard } from "./pull/Landing";
import { LandingJourney } from "./pull/LandingStatus";
import { Tickets } from "./pull/Tickets";
import { ReviewersCell } from "./pulls/ReviewersCell";

export function PullView({
  repo,
  number,
  openJob,
}: {
  repo: string;
  number: number;
  openJob?: string;
}) {
  const navigate = useNavigate();
  const t = useT();
  const client = useQueryClient();
  const pull = usePull(repo, number);
  const repository = useRepo(repo);
  const activity = usePullActivity(repo, number);
  const threads = usePullThreads(repo, number);
  const commits = usePullCommits(repo, number);
  const files = usePullFiles(repo, number, pull.data?.diff_error ? undefined : pull.data?.head_sha);
  const kindOf = useMemberKinds();
  const [filesOpen, setFilesOpen] = useState<{ focus: string | null } | null>(null);
  const [bodyEdit, setBodyEdit] = useState<TextSnapshot | null>(null);
  const [check, setCheck] = useState<CheckTarget | null>(openJob ? { attemptId: openJob } : null);
  const refresh = () => void client.invalidateQueries({ queryKey: keys.pull(repo, number) });
  const { members, people } = usePeople();

  const updateText = useMutation({
    mutationFn: ({
      field,
      value,
      original,
    }: {
      field: "title" | "body";
      value: string;
      original: TextSnapshot;
    }) =>
      saveText(
        original,
        (revision) => api.pulls.update(repo, number, { [field]: value, revision }),
        async () => {
          const latest = await api.pulls.get(repo, number);
          return { value: latest[field], revision: latest.revision };
        },
      ),
    onSuccess: (p) => client.setQueryData(keys.pull(repo, number), p),
    onSettled: () => client.invalidateQueries({ queryKey: keys.pull(repo, number) }),
  });
  const editError =
    updateText.isError &&
    (isApiError(updateText.error, "conflict") ? (
      <Refusal>{t("settings.conflict")}</Refusal>
    ) : (
      <ErrorMessage error={updateText.error} />
    ));

  const setDraft = useMutation({
    mutationFn: (draft: boolean) => api.pulls.update(repo, number, { draft }),
    onSuccess: (p) => client.setQueryData(keys.pull(repo, number), p),
    onSettled: refresh,
  });
  // `from` says which button asked, so the failure shows next to that button.
  const closeReopen = useMutation({
    mutationFn: ({ close }: { close: boolean; from: "header" | "landing" }) =>
      close ? api.pulls.close(repo, number) : api.pulls.reopen(repo, number),
    onSuccess: (p) => client.setQueryData(keys.pull(repo, number), p),
    onSettled: refresh,
  });
  const reviewer = useMutation({
    mutationFn: ({ name, request }: { name: string; request: boolean }) =>
      request
        ? api.pulls.requestReviewer(repo, number, name)
        : api.pulls.withdrawReviewer(repo, number, name),
    onSettled: () =>
      void client.invalidateQueries({ queryKey: keys.pull(repo, number), exact: true }),
  });

  if (pull.isPending) return <Loading />;
  if (pull.isError) return <ErrorMessage error={pull.error} />;
  const pr = pull.data;
  const isOpen = pr.state === "open";
  const checkContext = repository.data
    ? { base: pr.base, defaultBranch: repository.data.default_branch }
    : undefined;
  const state = pr.merged ? "merged" : pr.state;
  const upstreamPull = pr.upstream;
  const fileItems = files.data?.items;

  return (
    <Stack gap="lg">
      <Header
        back={<Link to={href.repo(repo)}>{t("nav.repositories")}</Link>}
        title={
          <EditableTitle
            prefix={pr.label}
            value={pr.title}
            pending={updateText.isPending}
            onSave={(value) =>
              updateText.mutateAsync({
                field: "title",
                value,
                original: { value: pr.title, revision: pr.revision },
              })
            }
            error={updateText.variables?.field === "title" && editError}
          />
        }
        meta={
          <>
            <RelatedNotes url={pr.url} />
            <PullStateBadge state={state} />
            {!isOpen && pr.review_states.length > 0 && <ReviewersCell pull={pr} />}
            {pr.draft && <StateBadge tone="warning">{t("pull.draft")}</StateBadge>}
            <Text span size="xs" c="dimmed">
              ·
            </Text>
            <Anchor component={Link} to={href.repo(repo)} size="sm" title={t("pull.repoPulls")}>
              {repo}
            </Anchor>
            {upstreamPull?.url && (
              <>
                <Text span size="xs" c="dimmed">
                  ·
                </Text>
                <Anchor
                  href={upstreamPull.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  size="sm"
                  style={{ overflowWrap: "anywhere" }}
                >
                  {upstreamPull.host} {upstreamPull.repository}
                  {upstreamPull.number !== null && `#${upstreamPull.number}`}
                </Anchor>
              </>
            )}
            <Text span size="xs" c="dimmed">
              ·
            </Text>
            <span style={{ whiteSpace: "nowrap" }}>
              <code>{pr.head}</code> → <code>{pr.base}</code>
            </span>
            {!pr.head_sha && (
              <Text span size="sm" c="var(--color-danger-text)">
                ({t("pull.branchGone")})
              </Text>
            )}
            <Text span size="xs" c="dimmed">
              ·
            </Text>
            {pr.diff_error ? (
              <Text span size="sm" c="var(--color-danger-text)">
                {t("pull.noMergeBase")}
              </Text>
            ) : (
              <Button
                variant="default"
                size="compact-xs"
                component="button"
                type="button"
                onClick={() => setFilesOpen({ focus: null })}
              >
                <Group gap={4} wrap="nowrap">
                  <FileDiff size={14} />
                  {t("files.summary", { count: fileItems?.length ?? pr.changed_files })}
                  {fileItems && (
                    <>
                      <span className="add">+{fileItems.reduce((n, f) => n + f.additions, 0)}</span>
                      <span className="del">−{fileItems.reduce((n, f) => n + f.deletions, 0)}</span>
                    </>
                  )}
                </Group>
              </Button>
            )}
          </>
        }
        action={
          !pr.merged && (
            <Stack gap="xs" align="flex-end" maw="min(24rem, 50vw)">
              <Menu position="bottom-end" withinPortal>
                <Menu.Target>
                  <ActionIcon
                    color="neutral"
                    aria-label={t("pull.otherActions")}
                    loading={setDraft.isPending || closeReopen.isPending}
                  >
                    <Ellipsis size={18} />
                  </ActionIcon>
                </Menu.Target>
                <Menu.Dropdown>
                  {isOpen && !pr.draft && (
                    <Menu.Item onClick={() => setDraft.mutate(true)}>
                      {t("pull.markDraft")}
                    </Menu.Item>
                  )}
                  <Menu.Item onClick={() => closeReopen.mutate({ close: isOpen, from: "header" })}>
                    {isOpen ? t("pull.close") : t("pull.reopen")}
                  </Menu.Item>
                </Menu.Dropdown>
              </Menu>
              {setDraft.isError && setDraft.variables === true && (
                <ErrorMessage error={setDraft.error} />
              )}
              {closeReopen.isError && closeReopen.variables.from === "header" && (
                <ErrorMessage error={closeReopen.error} />
              )}
            </Stack>
          )
        }
      />

      {isOpen &&
        (repository.data ? (
          <LandingJourney
            pull={pr}
            repo={repository.data}
            checksRepo={repo}
            onOpenFiles={pr.diff_error ? undefined : (focus) => setFilesOpen({ focus })}
            onOpenCheck={(c) => setCheck(drawerTarget(c))}
            reviewers={
              <>
                {members.isError ? (
                  <ErrorMessage error={members.error} retry={members.refetch} />
                ) : (
                  <ReviewersPicker
                    people={people}
                    states={pr.review_states}
                    author={pr.author}
                    disabled={reviewer.isPending}
                    onToggle={(name, request) => reviewer.mutate({ name, request })}
                  />
                )}
                {reviewer.isError && <ErrorMessage error={reviewer.error} />}
              </>
            }
            closeAction={
              <Stack gap={4} align="flex-start">
                <Button
                  variant="default"
                  size="compact-xs"
                  onClick={() => closeReopen.mutate({ close: true, from: "landing" })}
                  loading={closeReopen.isPending}
                >
                  {t("pull.close")}
                </Button>
                {closeReopen.isError && closeReopen.variables.from === "landing" && (
                  <ErrorMessage error={closeReopen.error} />
                )}
              </Stack>
            }
            readyAction={
              pr.draft && (
                <Stack gap={4} align="flex-start">
                  <Button
                    variant="default"
                    size="compact-xs"
                    onClick={() => setDraft.mutate(false)}
                    loading={setDraft.isPending}
                  >
                    {t("pull.markReady")}
                  </Button>
                  {setDraft.isError && setDraft.variables === false && (
                    <ErrorMessage error={setDraft.error} />
                  )}
                </Stack>
              )
            }
          />
        ) : repository.isError ? (
          <ErrorMessage error={repository.error} retry={repository.refetch} />
        ) : (
          <Loading />
        ))}

      <Post
        head={
          <PostHead author={pr.author} kind={kindOf(pr.author)} at={pr.created_at}>
            {bodyEdit === null && (
              <EditPencil
                label={t("ticket.editBody")}
                onClick={() => setBodyEdit({ value: pr.body, revision: pr.revision })}
              />
            )}
          </PostHead>
        }
      >
        <section aria-label={t("pull.description")}>
          {bodyEdit !== null ? (
            <>
              <BodyEditor
                value={bodyEdit.value}
                label={t("pull.description")}
                pending={updateText.isPending}
                onCancel={() => setBodyEdit(null)}
                onSave={(value) =>
                  void updateText.mutateAsync({ field: "body", value, original: bodyEdit }).then(
                    () => setBodyEdit(null),
                    () => undefined,
                  )
                }
              />
              {updateText.variables?.field === "body" && editError}
            </>
          ) : pr.body.trim() ? (
            <Markdown repo={repo} source={pr.body} />
          ) : (
            <Text size="sm" c="dimmed">
              {t("common.notProvided")}
            </Text>
          )}
        </section>
        <Tickets key={pr.url} pull={pr} />
      </Post>

      <ChecksCard
        repo={repo}
        pull={pr}
        landingVisible={isOpen && !!repository.data}
        onOpen={(c) => setCheck(drawerTarget(c))}
      />

      {isOpen &&
        (repository.data?.upstream && pr.base === repository.data.default_branch ? (
          <PublishCard pull={pr} repo={repository.data} upstream={repository.data.upstream} />
        ) : repository.data ? (
          <MergeCard pull={pr} repo={repository.data} />
        ) : null)}

      <Conversation
        pull={pr}
        activity={activity.data}
        activityError={activity.error}
        threads={threads.data?.items}
        threadsError={threads.error}
        commits={commits.data?.items}
        commitsError={commits.error}
        kindOf={kindOf}
        onOpenFile={pr.diff_error ? undefined : (path) => setFilesOpen({ focus: path })}
      />

      {!pr.diff_error && (
        <FilesDrawer
          repo={repo}
          number={number}
          headSha={pr.head_sha}
          baseSha={pr.base_sha}
          opened={filesOpen !== null}
          focus={filesOpen?.focus ?? null}
          onClose={() => setFilesOpen(null)}
        />
      )}
      <CheckDrawer
        repo={repo}
        check={check}
        context={checkContext}
        onClose={() => {
          setCheck(null);
          // A job's own address showed this page with its drawer; closing it leaves the page.
          if (openJob) navigate(href.pull(repo, number), { replace: true });
        }}
      />
    </Stack>
  );
}
