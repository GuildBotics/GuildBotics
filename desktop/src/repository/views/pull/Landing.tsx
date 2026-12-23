import { Disclosure } from "../../../ui/Disclosure";
import { PullStateBadge } from "./PullStateBadge";
// How a pull request lands: merged here, or, in a repository with an upstream,
// published to the upstream host and merged there by people.

import { Button, Card, Group, Stack, Text, Textarea, TextInput } from "@mantine/core";
import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CloudUpload, GitCommitVertical, GitMerge, Users } from "lucide-react";
import { isApiError } from "../../../api/client";
import * as api from "../../api/endpoints";
import type {
  MergeMethod,
  Published,
  PublicPullText,
  PublishPreview,
  PullRequest,
  Repository,
  Upstream,
} from "../../api/types";
import { ErrorMessage, errorText, Loading, Notice, Refusal, Sha } from "../../components/common";
import { useT, type Translate } from "../../i18n";
import { usePublishPreview, useSession } from "../../query/hooks";
import { useConfirmation } from "../../components/Confirmation";
import { EditPencil } from "../../components/Editable";
import { keys } from "../../query/keys";
import { Header, Heading } from "../../../ui/Header";

import { LANDING_ACTION_FRAGMENT } from "../../router/routes";

function refusalOf(
  t: Translate,
  err: unknown,
  notReady: "merge.notMergeable" | "publish.notReady",
): string {
  if (isApiError(err, "head_moved")) return t("merge.headMoved");
  if (isApiError(err, "base_moved")) return t("merge.baseMoved");
  if (isApiError(err, "not_mergeable")) return t(notReady, { message: err.message });
  return errorText(err, t);
}

/** Pull requests without an upstream publication merge here. */
export function MergeCard({ pull, repo }: { pull: PullRequest; repo: Repository }) {
  const t = useT();
  const blocked = pull.landing?.next !== "owner_merge";
  const client = useQueryClient();
  const merge = useMutation({
    mutationFn: (method: MergeMethod) =>
      api.pulls.merge(pull.repository, pull.number, pull.head_sha, pull.base_sha, method),
    onSuccess: (p) => client.setQueryData(keys.pull(pull.repository, pull.number), p),
    onSettled: () => {
      void client.invalidateQueries({ queryKey: keys.repo(pull.repository) });
      void client.invalidateQueries({ queryKey: ["board"] });
    },
  });
  return (
    <Card
      p="lg"
      component="section"
      id={LANDING_ACTION_FRAGMENT}
      tabIndex={-1}
      aria-label={t("merge.title")}
    >
      <Stack gap="sm">
        <Header order={4} grow title={t("merge.title")} />
        <Disclosure
          heading={
            <Text span size="sm">
              {t("merge.revisions")}
            </Text>
          }
        >
          <Text size="xs" c="dimmed" mt="xxs">
            {t("merge.expected")} <Sha repo={pull.repository} value={pull.head_sha} /> /{" "}
            <Sha repo={pull.repository} value={pull.base_sha} />
          </Text>
        </Disclosure>
        {merge.isError && <Refusal>{refusalOf(t, merge.error, "merge.notMergeable")}</Refusal>}
        {merge.isSuccess && <Notice>{t("merge.done")}</Notice>}
        {repo.auto_land && (
          <Text size="sm" c="dimmed">
            {t("merge.auto")}
          </Text>
        )}
        <Text size="sm" c="dimmed">
          {t("merge.methods")}
        </Text>
        <Group justify="flex-end">
          {(["squash", "merge"] as const).map((method) => (
            <Button
              key={method}
              variant={method === "merge" ? "filled" : "default"}
              leftSection={
                method === "merge" ? <GitMerge size={16} /> : <GitCommitVertical size={16} />
              }
              disabled={
                merge.isPending || pull.draft || !pull.head_sha || !pull.base_sha || blocked
              }
              onClick={() => merge.mutate(method)}
            >
              {merge.isPending && merge.variables === method
                ? t("merge.merging")
                : t(method === "merge" ? "merge.submit" : "merge.squash")}
            </Button>
          ))}
        </Group>
      </Stack>
    </Card>
  );
}

/** The state of the upstream copy and why sending stopped or failed. */
function PublishedState({ publication: x }: { publication: Published }) {
  const t = useT();
  return (
    <Stack gap={6}>
      <Group gap="xs">
        {!x.url && (
          <Text size="sm" c="dimmed">
            {t("publish.noPullYet")}
          </Text>
        )}
        {x.state !== "none" && <PullStateBadge state={x.state} />}
        <Text size="xs" c="dimmed">
          {t("publish.as", { account: x.account })}
        </Text>
        {x.auto && (
          <Text size="xs" c="dimmed">
            {t("publish.automatically")}
          </Text>
        )}
      </Group>
      {x.stopped && <Refusal>{t("publish.stopped", { reason: x.stopped })}</Refusal>}
      {x.error && (
        <Text size="sm" c="var(--color-warning-text)">
          {t("publish.failing", { reason: x.error })}
        </Text>
      )}
    </Stack>
  );
}

function PublicTextEditor({
  pull,
  host,
  preview,
}: {
  pull: PullRequest;
  host: string;
  preview?: PublishPreview;
}) {
  const t = useT();
  const me = useSession().data?.me;
  const canEdit = me?.kind === "owner" || me?.name === pull.author;
  const client = useQueryClient();
  const [draft, setDraft] = useState<(PublicPullText & { revision: number }) | null>(null);
  const update = useMutation({
    mutationFn: ({ revision, ...public_text }: PublicPullText & { revision: number }) =>
      api.pulls.update(pull.repository, pull.number, { revision, public_text }),
    onSuccess: async (updated) => {
      client.setQueryData(keys.pull(pull.repository, pull.number), updated);
      await client.invalidateQueries({ queryKey: keys.pull(pull.repository, pull.number) });
      setDraft(null);
    },
  });
  const start = () => {
    update.reset();
    setDraft({
      title: pull.public_text?.title ?? "",
      body: pull.public_text?.body ?? "",
      revision: pull.revision,
    });
  };
  const composed = pull.public_text && preview;
  const text = composed ?? pull.public_text;
  const heading = t(composed ? "publish.preview" : "publish.publicText");
  return (
    <Stack
      role={composed ? "figure" : undefined}
      aria-label={composed ? heading : undefined}
      className={composed ? "preview" : undefined}
      m={0}
      gap="xs"
      justify="stretch"
    >
      <Group justify="space-between">
        <Heading order={5}>{heading}</Heading>
        {canEdit && !draft && <EditPencil label={t("publish.editPublicText")} onClick={start} />}
      </Group>
      {draft ? (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            if (draft.title.trim() && draft.body.trim() && !update.isPending) update.mutate(draft);
          }}
        >
          <Stack gap="xs">
            <TextInput
              label={t("publish.publicTitle")}
              value={draft.title}
              onChange={(event) => setDraft({ ...draft, title: event.currentTarget.value })}
              required
            />
            <Textarea
              label={t("publish.publicBody")}
              value={draft.body}
              onChange={(event) => setDraft({ ...draft, body: event.currentTarget.value })}
              required
              autosize
              minRows={3}
              maxRows={10}
            />
            {update.isError && <ErrorMessage error={update.error} />}
            <Group justify="flex-end">
              <Button variant="default" onClick={() => setDraft(null)} disabled={update.isPending}>
                {t("common.cancel")}
              </Button>
              <Button
                variant="filled"
                type="submit"
                loading={update.isPending}
                disabled={!draft.title.trim() || !draft.body.trim()}
              >
                {t("common.save")}
              </Button>
            </Group>
          </Stack>
        </form>
      ) : text ? (
        <Stack gap="xs" className={composed ? undefined : "preview"}>
          <Text style={{ overflowWrap: "anywhere" }}>{text.title}</Text>
          <pre>{text.body || t("common.notProvided")}</pre>
        </Stack>
      ) : (
        <Text size="sm" c="dimmed">
          {t("common.notProvided")}
        </Text>
      )}
      {preview && (
        <div
          className={composed ? undefined : "preview"}
          role={composed ? undefined : "figure"}
          aria-label={composed ? undefined : t("publish.preview")}
        >
          {preview.login ? (
            <Group gap={6}>
              <Users size={14} color="var(--color-text-muted)" />
              <Text size="xs" c="dimmed">
                {t("publish.postedAs", { host, login: preview.login })}
              </Text>
            </Group>
          ) : (
            <Text size="sm" c="var(--color-warning-text)">
              {t("publish.noAccount", { account: preview.account, host })}
            </Text>
          )}
        </div>
      )}
    </Stack>
  );
}

/**
 * Pull requests targeting the default branch of an upstream repository merge on the host:
 * this says why, shows exactly what publishing posts there and as whom, and
 * publishes.
 */
export function PublishCard({
  pull,
  repo,
  upstream,
}: {
  pull: PullRequest;
  repo: Repository;
  upstream: Upstream;
}) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const blocked = pull.landing?.next !== "owner_publish";
  const client = useQueryClient();
  const host = upstream.host;
  // Published to this upstream: one published to an earlier upstream is published again here.
  const x =
    pull.upstream?.provider === upstream.provider &&
    pull.upstream.repository === upstream.repository
      ? pull.upstream
      : null;
  const published = x !== null && x.number !== null && x.stopped === null;
  const preview = usePublishPreview(pull.repository, pull.number, !published);
  const publish = useMutation({
    mutationFn: ({
      head,
      base,
    }: {
      head: PullRequest["head_sha"];
      base: PullRequest["base_sha"];
    }) => api.pulls.publish(pull.repository, pull.number, head, base),
    onSuccess: (p) => client.setQueryData(keys.pull(pull.repository, pull.number), p),
    onSettled: () =>
      void client.invalidateQueries({ queryKey: keys.pull(pull.repository, pull.number) }),
  });
  const again = x?.stopped != null;
  const p = preview.data;
  return (
    <Card
      p="lg"
      component="section"
      aria-label={t("publish.title", { host })}
      id={LANDING_ACTION_FRAGMENT}
      tabIndex={-1}
    >
      <Stack gap="sm">
        {dialog}
        <Header order={4} grow title={t("publish.title", { host })} />
        <Text size="sm" c="var(--color-text-subtle)">
          {t(published ? "publish.mergeThere" : "publish.explain", {
            host,
            repository: upstream.repository,
          })}
        </Text>
        {x && <PublishedState publication={x} />}
        <PublicTextEditor
          key={pull.url}
          pull={pull}
          host={host}
          preview={!published && !preview.isError ? p : undefined}
        />
        {!published && preview.isError && <ErrorMessage error={preview.error} />}
        {!published && !preview.isError && !p && <Loading />}
        {publish.isError && <Refusal>{refusalOf(t, publish.error, "publish.notReady")}</Refusal>}
        {!published && repo.auto_land && (
          <Text size="sm" c="dimmed">
            {t("publish.auto", { host })}
          </Text>
        )}
        {!published && (
          <Group justify="flex-end">
            <Button
              variant="filled"
              leftSection={<CloudUpload size={16} />}
              disabled={
                publish.isPending ||
                pull.draft ||
                !pull.head_sha ||
                !pull.base_sha ||
                blocked ||
                (p !== undefined && p.login === null)
              }
              onClick={() => {
                const revision = { head: pull.head_sha, base: pull.base_sha };
                if (again) {
                  ask({
                    label: t("publish.again", { host }),
                    message: t("publish.confirmAgain", { host }),
                    onConfirm: () => publish.mutate(revision),
                  });
                } else {
                  publish.mutate(revision);
                }
              }}
            >
              {publish.isPending
                ? t("publish.publishing")
                : t(again ? "publish.again" : "publish.submit", { host })}
            </Button>
          </Group>
        )}
      </Stack>
    </Card>
  );
}
