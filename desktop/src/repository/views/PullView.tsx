import { useNavigate } from "react-router";
import { Anchor, Button, Group, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FileDiff } from "lucide-react";
import { useState } from "react";
import { isApiError } from "../../api/client";
import * as api from "../api/endpoints";
import { saveText, type TextSnapshot } from "../api/saveText";
import {
  ErrorMessage,
  Loading,
  MemberAvatar,
  Post,
  PostHead,
  Refusal,
  StateBadge,
  usePersonLabel,
} from "../components/common";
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
import { href, PULL_ACTIONS_FRAGMENT } from "../router/routes";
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
  const files = usePullFiles(repo, number, pull.data?.head_sha);
  const kindOf = useMemberKinds();
  const [filesOpen, setFilesOpen] = useState<{ focus: string | null } | null>(null);
  const [bodyEdit, setBodyEdit] = useState<TextSnapshot | null>(null);
  const [check, setCheck] = useState<CheckTarget | null>(openJob ? { attemptId: openJob } : null);
  const refresh = () => void client.invalidateQueries({ queryKey: keys.pull(repo, number) });
  const people = usePeople();
  const personLabel = usePersonLabel();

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
  const closeReopen = useMutation({
    mutationFn: (close: boolean) =>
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
  const workspace = repo.split("/")[0] as string;
  const fileItems = files.data?.items;

  return (
    <Stack gap="lg">
      <Header
        back={<Link to={href.pulls(workspace)}>{t("nav.pulls")}</Link>}
        lead={<MemberAvatar name={pr.author} kind={kindOf(pr.author)} size={36} decorative />}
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
            <Text span size="sm" fw={500} c="var(--mantine-color-text)">
              {personLabel(pr.author)}
            </Text>
            <Text span c="dimmed">
              ·
            </Text>
            <StateBadge tone={state === "closed" ? "neutral" : "success"}>
              {t(`pull.state.${state}`)}
            </StateBadge>
            {!isOpen && pr.review_states.length > 0 && <ReviewersCell pull={pr} />}
            {pr.draft && <StateBadge tone="warning">{t("pull.draft")}</StateBadge>}
            <Text span c="dimmed">
              ·
            </Text>
            <Anchor component={Link} to={href.repo(repo)} size="sm" title={t("pull.repoPulls")}>
              {repo}
            </Anchor>
            {upstreamPull?.url && (
              <>
                <Text span c="dimmed">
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
            <Text span c="dimmed">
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
            <Text span c="dimmed">
              ·
            </Text>
            <Anchor
              component="button"
              type="button"
              size="sm"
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
            </Anchor>
          </>
        }
        action={
          !pr.merged && (
            <Group
              gap="xs"
              justify="flex-end"
              align="flex-start"
              maw="min(24rem, 50vw)"
              component="section"
              aria-label={t("pull.otherActions")}
              id={PULL_ACTIONS_FRAGMENT}
              tabIndex={-1}
            >
              {isOpen && !pr.draft && (
                <Stack gap="xs" align="flex-end" maw="10rem">
                  <Button
                    variant="default"
                    onClick={() => setDraft.mutate(true)}
                    disabled={setDraft.isPending}
                  >
                    {t("pull.markDraft")}
                  </Button>
                  {setDraft.isError && setDraft.variables === true && (
                    <ErrorMessage error={setDraft.error} />
                  )}
                </Stack>
              )}
              <Stack gap="xs" align="flex-end" maw="10rem">
                <Button
                  color={isOpen ? "danger" : undefined}
                  variant={isOpen ? undefined : "default"}
                  onClick={() => closeReopen.mutate(isOpen)}
                  disabled={closeReopen.isPending}
                >
                  {isOpen ? t("pull.close") : t("pull.reopen")}
                </Button>
                {closeReopen.isError && closeReopen.variables === isOpen && (
                  <ErrorMessage error={closeReopen.error} />
                )}
              </Stack>
            </Group>
          )
        }
      />

      {isOpen &&
        (repository.data ? (
          <LandingJourney
            pull={pr}
            repo={repository.data}
            onOpenFiles={(focus) => setFilesOpen({ focus })}
            onOpenCheck={(c) => setCheck(drawerTarget(c))}
            reviewers={
              <ReviewersPicker
                people={people}
                states={pr.review_states}
                author={pr.author}
                disabled={reviewer.isPending}
                onToggle={(name, request) => reviewer.mutate({ name, request })}
              />
            }
            reviewersError={reviewer.isError && <ErrorMessage error={reviewer.error} />}
            readyAction={
              pr.draft && (
                <Stack gap={4} align="flex-start">
                  <Button
                    size="xs"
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
          <ErrorMessage error={repository.error} />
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

      <ChecksCard repo={repo} pull={pr} onOpen={(c) => setCheck(drawerTarget(c))} />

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
        onOpenFile={(path) => setFilesOpen({ focus: path })}
      />

      <FilesDrawer
        repo={repo}
        number={number}
        headSha={pr.head_sha}
        baseSha={pr.base_sha}
        opened={filesOpen !== null}
        focus={filesOpen?.focus ?? null}
        onClose={() => setFilesOpen(null)}
      />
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
