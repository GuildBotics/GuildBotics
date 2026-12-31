import { DisclosureButton } from "../../ui/Disclosure";
import {
  ActionIcon,
  Button,
  Card,
  Group,
  Modal,
  Popover,
  Stack,
  Text,
  TextInput,
  Tooltip,
} from "@mantine/core";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, Info, Tag } from "lucide-react";
import { useState, type ReactNode } from "react";
import * as api from "../api/endpoints";
import type {
  Release,
  Publication,
  ReleasePoint,
  Releases,
  VerificationCommit,
} from "../api/types";
import {
  ErrorMessage,
  Loading,
  CommitAuthor,
  Refusal,
  Sha,
  StateBadge,
  Time,
} from "../components/common";
import { Header } from "../../ui/Header";
import { InfoCallout } from "../../ui/formParts";
import { useT, type Translate } from "../i18n";
import { useSession } from "../query/hooks";
import { keys } from "../query/keys";
import { Link } from "../router/Router";
import { href } from "../router/routes";
import { releaseTiming, VERIFICATION_SHA_LENGTH, verificationTone } from "./verification";

export function ReleasesView({ repo }: { repo: string }) {
  const t = useT();
  const owner = useSession().data?.me.kind === "owner";
  const releases = useQuery({
    queryKey: keys.releases(repo),
    queryFn: () => api.repos.releases(repo),
  });
  const [target, setTarget] = useState<VerificationCommit | null>(null);
  const data = releases.data;
  return (
    <>
      {data?.publish_previews && data.releases.some((r) => r.publication?.status === "stopped") && (
        <Refusal>
          <a href="#release-history">{t("preview.banner")}</a>
        </Refusal>
      )}
      <Card p="lg">
        <Stack gap="sm">
          {releases.error && <ErrorMessage error={releases.error} />}
          {releases.isPending && <Loading />}
          {data && <ReleaseRule repo={repo} owner={owner} data={data} />}
        </Stack>
      </Card>
      {data && (
        <>
          <CandidatesCard repo={repo} data={data} owner={owner} onRelease={setTarget} />
          <HistoryCard key={repo} repo={repo} data={data} />
          {target && (
            <ReleaseModal repo={repo} data={data} commit={target} onClose={() => setTarget(null)} />
          )}
        </>
      )}
    </>
  );
}

const timeLabel = (t: Translate, time: string) =>
  time.startsWith("*:")
    ? t("release.hourly", { minute: time.slice(2) })
    : t("release.daily", { time });

function ReleaseRule({ repo, owner, data }: { repo: string; owner: boolean; data: Releases }) {
  const t = useT();
  return (
    <Stack gap="sm" component="section" aria-label={t("release.method")}>
      <Header order={4} grow title={t("release.method")} />
      {owner && (
        <Text size="sm">
          <Link to={href.repoSettings(repo)}>{t("release.edit")}</Link>
        </Text>
      )}
      {data.problem ? (
        <Refusal>{t("release.problem", { problem: data.problem })}</Refusal>
      ) : data.schedule.length > 0 ? (
        <>
          <Text size="sm">
            {t("release.schedule", {
              times: data.schedule.map((time) => timeLabel(t, time)).join(t("release.and")),
              zone: data.time_zone,
            })}
          </Text>
          {data.next_at && (
            <Text size="sm">
              {t("release.nextAt")}: <Time value={data.next_at} />
            </Text>
          )}
        </>
      ) : (
        <Text size="sm" c="dimmed">
          {t("release.manualOnly", { zone: data.time_zone })}
        </Text>
      )}
      <Text size="sm" c="dimmed">
        {t("release.prefix", { prefix: data.tag_prefix })}
      </Text>
    </Stack>
  );
}

function ReleaseList({
  label,
  candidates = false,
  github = false,
  children,
}: {
  label: string;
  candidates?: boolean;
  github?: boolean;
  children: ReactNode;
}) {
  const t = useT();
  return (
    <div
      className={`list release-list ${candidates ? "release-candidates" : github ? "release-history release-preview" : "release-history"}`}
      role="table"
      aria-label={label}
      tabIndex={candidates || github ? 0 : undefined}
    >
      <div className="list-header release-cols" role="row">
        {!candidates && <span role="columnheader" />}
        <span role="columnheader">{t("release.sha")}</span>
        <span role="columnheader">{t("ticket.title")}</span>
        {candidates && <span role="columnheader">{t("pulls.state")}</span>}
        {!candidates && <span role="columnheader">{t("release.tags")}</span>}
        <span role="columnheader">{t("ticket.author")}</span>
        <span role="columnheader">{t("commit.authoredAt")}</span>
        {github && <span role="columnheader">GitHub</span>}
        {candidates && <span role="columnheader">{t("release.actions")}</span>}
      </div>
      {children}
    </div>
  );
}

function ListMessage({ columns, children }: { columns: number; children: ReactNode }) {
  return (
    <div role="row">
      <div className="empty-row" role="cell" aria-colspan={columns}>
        {children}
      </div>
    </div>
  );
}

function PointMark({ repo, point }: { repo: string; point: ReleasePoint }) {
  const t = useT();
  return (
    <>
      <StateBadge tone="warning">{t("release.point")}</StateBadge>
      {point.notes.length > 0 && (
        <Popover position="bottom-start" trapFocus returnFocus>
          <Popover.Target>
            <ActionIcon size="sm" aria-label={t("release.pointDetails")}>
              <Info size={14} />
            </ActionIcon>
          </Popover.Target>
          <Popover.Dropdown maw={360}>
            <Stack gap="xs">
              {point.notes.map((note) => (
                <Text size="sm" key={`${note.attempt_id}:${note.message}`}>
                  <Link to={href.job(repo, note.attempt_id)}>{note.job}</Link>: {note.message}
                </Text>
              ))}
            </Stack>
          </Popover.Dropdown>
        </Popover>
      )}
    </>
  );
}

function ReleaseTag({ name }: { name: string }) {
  return (
    <Tooltip
      label={name}
      events={{ hover: true, focus: true, touch: true }}
      multiline
      maw={360}
      styles={{ tooltip: { overflowWrap: "anywhere" } }}
    >
      <span className="release-tag-label" tabIndex={0}>
        <StateBadge>{name}</StateBadge>
      </span>
    </Tooltip>
  );
}

function useCommits(repo: string, range: string) {
  return useInfiniteQuery({
    queryKey: [...keys.verificationCommits(repo), range],
    initialPageParam: null as string | null,
    queryFn: ({ pageParam }) => api.repos.verificationCommits(repo, range, pageParam),
    getNextPageParam: (page) => page.next_cursor,
  });
}

function OtherCommits({ repo, sha }: { repo: string; sha: string }) {
  const t = useT();
  const query = useCommits(repo, sha);
  return (
    <div className="release-others">
      {query.isPending && <Loading />}
      {query.data?.pages
        .flatMap((page) => page.items)
        .map((commit) => (
          <div key={commit.sha} className="release-other">
            <Sha repo={repo} value={commit.sha} label={commit.title} />
            <span className="list-line" title={commit.title}>
              {commit.title}
            </span>
            <span>
              {commit.author && (
                <CommitAuthor
                  author={commit.author}
                  author_member={commit.author_member}
                  iconOnly
                />
              )}
            </span>
            <Text size="xs" c="dimmed">
              <Time value={commit.authored_at} />
            </Text>
          </div>
        ))}
      {query.error && <ErrorMessage error={query.error} />}
      {query.hasNextPage && (
        <Button
          variant="default"
          loading={query.isFetchingNextPage}
          onClick={() => void query.fetchNextPage()}
        >
          {t("verification.more")}
        </Button>
      )}
    </div>
  );
}

function ReleaseRow({
  repo,
  sha,
  title,
  author,
  authorMember,
  at,
  release,
  labels,
  candidate,
  github,
}: {
  repo: string;
  sha: string;
  title: string;
  author: string;
  authorMember?: string | null;
  at: string;
  release?: Release;
  labels?: ReactNode;
  github?: ReactNode;
  candidate?: { status: ReactNode; action: ReactNode };
}) {
  const t = useT();
  const [open, setOpen] = useState(false);

  return (
    <>
      <div className="list-row release-cols" role="row">
        {release && (
          <div role="cell">
            {release.has_other_commits && (
              <DisclosureButton
                label={t("release.others", { tag: release.name })}
                open={open}
                onToggle={() => setOpen(!open)}
              />
            )}
          </div>
        )}
        <span className="release-sha" role="cell">
          <Sha repo={repo} value={sha} label={title} />
        </span>
        <span className="list-line" role="cell" title={title}>
          {title}
        </span>
        {candidate && (
          <Group gap="xxs" wrap="nowrap" miw={230} role="cell">
            {candidate.status}
          </Group>
        )}
        {release && <div role="cell">{labels ?? <ReleaseTag name={release.name} />}</div>}
        <Group gap={6} wrap="nowrap" role="cell">
          {author && <CommitAuthor author={author} author_member={authorMember} iconOnly />}
        </Group>
        <Text span size="xs" c="dimmed" className="list-line" role="cell">
          <Time value={at} />
        </Text>
        {github && <div role="cell">{github}</div>}
        {candidate && <div role="cell">{candidate.action}</div>}
      </div>
      {open && release?.has_other_commits && (
        <div role="row">
          <div role="cell" aria-colspan={github ? 7 : 6}>
            <OtherCommits repo={repo} sha={sha} />
          </div>
        </div>
      )}
    </>
  );
}

function CandidatesCard({
  repo,
  data,
  owner,
  onRelease,
}: {
  repo: string;
  data: Releases;
  owner: boolean;
  onRelease: (commit: VerificationCommit) => void;
}) {
  const t = useT();
  const client = useQueryClient();
  const query = useCommits(repo, "unreleased");
  const reserve = useMutation({
    mutationFn: (body: Parameters<typeof api.repos.reserveRelease>[1]) =>
      api.repos.reserveRelease(repo, body),
    onError: () => {
      void client.invalidateQueries({ queryKey: keys.releases(repo) });
      void query.refetch();
    },
    onSuccess: (view) => {
      client.setQueryData(keys.releases(repo), view);
    },
  });
  const reserved = new Map(data.reserved.map((row) => [row.sha, row]));
  const points = new Map(data.points.map((point) => [point.sha, point]));
  const oldestPoint = data.points.at(-1)?.sha;

  let waiting = oldestPoint !== undefined;
  const commits = query.data?.pages.flatMap((page) => page.items);
  return (
    <Card p="lg" component="section" aria-label={t("release.candidates")}>
      <Stack gap="sm">
        <Header order={4} grow title={t("release.candidates")} />
        {data.points.length > 0 && (
          <InfoCallout title={t("release.point")}>{t("release.pointsHelp")}</InfoCallout>
        )}
        {data.reserved
          .filter(({ mark }) => mark === "failed")
          .map(({ sha, target_sha }) => (
            <Refusal key={sha}>
              {t(target_sha ? "release.batchFailed" : "release.reservationFailed", {
                sha: sha.slice(0, VERIFICATION_SHA_LENGTH),
                target: target_sha?.slice(0, VERIFICATION_SHA_LENGTH) ?? "",
              })}
            </Refusal>
          ))}
        {(data.reserved.some((row) => row.include_later) ||
          (owner && commits?.some(({ mark }) => mark === "waiting"))) && (
          <Text size="sm" id="waiting-release-help">
            {t("release.waitingHelp")}
          </Text>
        )}
        {reserve.error && <ErrorMessage error={reserve.error} />}
        <ReleaseList label={t("release.candidates")} candidates>
          {query.isPending && (
            <ListMessage columns={6}>
              <Loading />
            </ListMessage>
          )}
          {query.error && !commits && (
            <ListMessage columns={6}>
              <ErrorMessage error={query.error} />
            </ListMessage>
          )}
          {commits?.length === 0 && (
            <ListMessage columns={6}>
              {t(data.releases.length ? "release.allReleased" : "release.noCommits")}
            </ListMessage>
          )}
          {commits?.map((commit) => {
            const point = points.get(commit.sha);
            const blocked = waiting && commit.sha !== oldestPoint;
            if (commit.sha === oldestPoint) waiting = false;
            const reservation = reserved.get(commit.sha);
            const target = reservation ? reservation.target_sha : commit.covered_by?.sha;
            const mark = reservation?.mark ?? commit.covered_by?.mark ?? commit.mark;
            const timing = reservation ? null : releaseTiming(t, commit);
            const waitingForCheck = commit.mark === "waiting";
            return (
              <ReleaseRow
                key={commit.sha}
                repo={repo}
                sha={commit.sha}
                title={commit.title}
                author={commit.author}
                authorMember={commit.author_member}
                at={commit.authored_at}
                candidate={{
                  status: (
                    <>
                      {mark && (
                        <StateBadge tone={verificationTone[mark]}>
                          {target && target !== commit.sha && mark !== "waiting"
                            ? t(`verification.covered.${mark}`, {
                                sha: target.slice(0, VERIFICATION_SHA_LENGTH),
                              })
                            : t(`verification.${mark}`)}
                        </StateBadge>
                      )}
                      {reservation && <StateBadge tone="info">{t("release.reserved")}</StateBadge>}
                      {point && <PointMark repo={repo} point={point} />}
                    </>
                  ),
                  action:
                    owner && (reservation || waitingForCheck || commit.mark === "verifying") ? (
                      <Button
                        size="xs"
                        variant="default"
                        loading={reserve.isPending && reserve.variables.sha === commit.sha}
                        aria-describedby={waitingForCheck ? "waiting-release-help" : undefined}
                        onClick={() =>
                          reserve.mutate({
                            sha: commit.sha,
                            reserve: !reservation,
                            include_later: !reservation && waitingForCheck ? true : undefined,
                          })
                        }
                      >
                        {t(reservation ? "release.withdraw" : "release.reserve")}
                      </Button>
                    ) : owner && commit.mark === "verified" ? (
                      <Button
                        size="xs"
                        variant="default"
                        leftSection={<Tag size={14} />}
                        disabled={blocked}
                        onClick={() => onRelease(commit)}
                      >
                        {t("release.release")}
                      </Button>
                    ) : timing ? (
                      <Text size="xs" c="dimmed" className="list-line">
                        {timing}
                      </Text>
                    ) : null,
                }}
              />
            );
          })}
        </ReleaseList>
      </Stack>
      {commits && query.error && <ErrorMessage error={query.error} />}
      {query.hasNextPage && (
        <Button
          variant="default"
          mt="sm"
          loading={query.isFetchingNextPage}
          onClick={() => void query.fetchNextPage()}
        >
          {t("verification.more")}
        </Button>
      )}
    </Card>
  );
}

function PreviewStatus({ repo, tag, value }: { repo: string; tag: string; value?: Publication }) {
  const t = useT();
  const owner = useSession().data?.me.kind === "owner";
  const client = useQueryClient();
  const retry = useMutation({
    mutationFn: () => api.repos.retryPreview(repo, tag),
    onSuccess: (view) => {
      client.setQueryData(keys.releases(repo), view);
    },
  });
  if (!value) return <>—</>;
  if (value.status === "published")
    return (
      <Group
        renderRoot={(props) => <a {...props} href={value.url} target="_blank" rel="noreferrer" />}
        gap="xxs"
        wrap="nowrap"
        w="fit-content"
      >
        <StateBadge tone="success">{t("preview.published")}</StateBadge>
        <ExternalLink size={14} aria-hidden />
      </Group>
    );
  return (
    <Stack gap="xxs" align="flex-start">
      <Group gap="xxs">
        <StateBadge
          tone={
            value.status === "stopped" ? "danger" : value.status === "waiting" ? "warning" : "info"
          }
        >
          {t(`preview.${value.status}`)}
        </StateBadge>
        <Text size="xs">{t(`preview.${value.stage}`)}</Text>
      </Group>
      {value.reason && <Text size="xs">{t(`preview.${value.reason}`)}</Text>}
      {value.next_at && (
        <Text size="xs">
          {t("preview.nextRetry")} <Time value={value.next_at} />
        </Text>
      )}
      {owner && value.status !== "running" && (
        <Button
          size="compact-xs"
          variant="default"
          loading={retry.isPending}
          onClick={() => retry.mutate()}
        >
          {t(value.status === "waiting" ? "preview.now" : "preview.retry")}
        </Button>
      )}
      {retry.error && <ErrorMessage error={retry.error} />}
    </Stack>
  );
}
function HistoryCard({ repo, data }: { repo: string; data: Releases }) {
  const t = useT();
  const owner = useSession().data?.me.kind === "owner";
  const [target, select] = useState<Release | null>(null);
  const stable = new Map(
    data.releases
      .filter((r) => data.publish_previews && r.publication && r.name.startsWith("stable/"))
      .map((r) => [r.sha, r]),
  );
  const paired = new Set(
    data.releases
      .filter((r) => r.name.startsWith("preview/") && stable.has(r.sha))
      .map((r) => r.sha),
  );
  // Keep the oldest visible tag in view through retries and new releases.
  const [visible, setVisible] = useState({ count: 10, oldest: "" });
  const rows = data.releases
    .filter((r) => !paired.has(r.sha) || r !== stable.get(r.sha))
    .map((release) => {
      const pair = release.name.startsWith("preview/") ? stable.get(release.sha) : undefined;
      return { release, pair, editions: pair ? [pair, release] : [release] };
    });
  const boundary = rows.findLastIndex(({ editions }) =>
    editions.some(
      (r) =>
        r.name === visible.oldest ||
        r.running ||
        r.publication?.status === "waiting" ||
        r.publication?.status === "stopped",
    ),
  );
  const through = (count: number) => ({
    count,
    oldest: rows[Math.min(count, rows.length) - 1]?.release.name ?? "",
  });
  const limit = Math.max(visible.count, boundary + 1);
  const next = through(limit);
  if (limit !== visible.count || next.oldest !== visible.oldest) setVisible(next);
  return (
    <Card id="release-history" p="lg" component="section" aria-label={t("release.history")}>
      <Stack gap="sm">
        <Header order={4} grow title={t("release.history")} />
        {owner && data.pending_stable && (
          <Text size="sm">{t("stable.pending", { tag: data.pending_stable })}</Text>
        )}
        <ReleaseList github={data.publish_previews} label={t("release.history")}>
          {data.releases.length === 0 && (
            <ListMessage columns={data.publish_previews ? 7 : 6}>{t("release.none")}</ListMessage>
          )}
          {rows.slice(0, limit).map(({ release, pair, editions }) => {
            return (
              <ReleaseRow
                key={release.name}
                repo={repo}
                sha={release.sha}
                title={release.title}
                author={release.author}
                authorMember={release.author_member}
                at={release.authored_at}
                release={release}
                labels={
                  data.publish_previews && (release.publication || release.running) ? (
                    <Stack gap="xxs" align="flex-start">
                      {editions.some((r) => r.running) && (
                        <StateBadge tone="success">{t("stable.running")}</StateBadge>
                      )}
                      {editions.map((r) => (
                        <div key={r.name}>
                          {r.publication && (
                            <Text size="xs">
                              {t(r.name.startsWith("stable/") ? "stable.stable" : "stable.preview")}
                            </Text>
                          )}
                          <ReleaseTag name={r.name} />
                        </div>
                      ))}
                    </Stack>
                  ) : undefined
                }
                github={
                  data.publish_previews && (
                    <Stack gap="xs" align="flex-start">
                      {editions.map((r) => (
                        <div key={r.name}>
                          {pair && (
                            <Text size="xs">
                              {t(r === pair ? "stable.stable" : "stable.preview")}
                            </Text>
                          )}
                          <PreviewStatus repo={repo} tag={r.name} value={r.publication} />
                        </div>
                      ))}
                      {owner &&
                        release.promotable &&
                        release.publication?.status === "published" &&
                        !pair && (
                          <Button
                            size="compact-xs"
                            variant="default"
                            onClick={() => select(release)}
                          >
                            {t("stable.promote")}
                          </Button>
                        )}
                    </Stack>
                  )
                }
              />
            );
          })}
        </ReleaseList>
        {rows.length > limit && (
          <Button
            variant="default"
            onClick={() => setVisible(through(Math.min(limit + 30, rows.length)))}
          >
            {t("release.more")}
          </Button>
        )}
        {target && (
          <PromotionModal
            key={target.name}
            repo={repo}
            release={target}
            releases={data.releases}
            select={select}
          />
        )}
      </Stack>
    </Card>
  );
}

function ReleaseModal({
  repo,
  data,
  commit,
  onClose,
}: {
  repo: string;
  data: Releases;
  commit: VerificationCommit;
  onClose: () => void;
}) {
  const t = useT();
  const client = useQueryClient();
  const suggested = data.next_name.slice(data.tag_prefix.length);
  const [name, setName] = useState(suggested);
  const release = useMutation({
    mutationFn: () =>
      api.repos.release(repo, commit.sha, name.trim() === suggested ? undefined : name.trim()),
    onSuccess: (view) => {
      client.setQueryData(keys.releases(repo), view);
      void client.invalidateQueries({ queryKey: keys.verificationCommits(repo) });
      onClose();
    },
  });
  return (
    <Modal opened onClose={onClose} title={t("release.confirmTitle")}>
      <Stack gap="sm">
        <Group gap="xs">
          <Sha repo={repo} value={commit.sha} />
          <Text size="sm">{commit.title}</Text>
        </Group>
        <TextInput
          label={t("release.name")}
          description={t("release.nameHelp")}
          leftSection={
            <Text size="sm" c="dimmed" pl="xs">
              {data.tag_prefix}
            </Text>
          }
          leftSectionWidth={Math.max(48, data.tag_prefix.length * 8 + 16)}
          value={name}
          onChange={(e) => setName(e.currentTarget.value)}
        />
        {data.publish_previews && <Text size="sm">{t("preview.confirm")}</Text>}
        {release.error && <ErrorMessage error={release.error} />}
        <Group justify="flex-end" gap="xs">
          <Button variant="default" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            variant="filled"
            leftSection={<Tag size={14} />}
            loading={release.isPending}
            disabled={name.trim() === ""}
            onClick={() => release.mutate()}
          >
            {t("release.release")}
          </Button>
        </Group>
      </Stack>
    </Modal>
  );
}

function PromotionModal({
  repo,
  release,
  releases,
  select,
}: {
  repo: string;
  release: Release;
  releases: Release[];
  select: (value: Release | null) => void;
}) {
  const t = useT();
  const client = useQueryClient();
  const close = () => select(null);
  const check = useQuery({
    queryKey: ["promotion", repo, release.name],
    queryFn: () => api.repos.promotion(repo, release.name),
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: false,
  });
  const plan = check.data?.promotion;
  const required = releases.find((r) => r.name === plan?.required && r.promotable);
  const publish = useMutation({
    mutationFn: (name: string) => api.repos.promote(repo, release.name, name),
    onSuccess: (view) => {
      client.setQueryData(keys.releases(repo), view);
      close();
    },
    onError: () => void check.refetch(),
  });
  return (
    <Modal opened onClose={close} title={t("stable.promote")} size="lg">
      <Stack gap="sm">
        <Group gap="xs">
          <ReleaseTag name={release.name} />
          <Sha repo={repo} value={release.sha} />
          <Time value={release.authored_at} />
          {release.running && <StateBadge tone="success">{t("stable.running")}</StateBadge>}
        </Group>
        {check.isPending && <Loading />}
        {check.error && <ErrorMessage error={check.error} />}
        {plan && (
          <>
            <Text size="sm" fw={600}>
              {t("stable.stable")} · {plan.name}
            </Text>
            <Text size="sm" fw={600}>
              {plan.previous
                ? t("stable.changes", { tag: plan.previous, count: plan.changes.length })
                : t("stable.first")}
            </Text>
            {plan.changes.length > 0 && (
              <Text
                component="ol"
                size="sm"
                my={0}
                style={{ listStylePosition: "inside", overflowWrap: "anywhere" }}
              >
                {plan.changes.map((change, i) => (
                  <li key={i}>{change}</li>
                ))}
              </Text>
            )}
            <Text size="sm" fw={600}>
              {t("stable.manual")}
            </Text>
            {plan.manual.length === 0 ? (
              <Text size="sm">{t("stable.none")}</Text>
            ) : (
              plan.manual.map((step) => (
                <a
                  key={step.manual_update_version}
                  href={step.instructions}
                  target="_blank"
                  rel="noreferrer"
                >
                  {t("stable.step", { version: step.manual_update_version })}
                </a>
              ))
            )}
            {plan.reason && (
              <Refusal>{t(`stable.${plan.reason}`, { tag: plan.required ?? "" })}</Refusal>
            )}
            {required && (
              <Button variant="default" onClick={() => select(required)}>
                {required.name}
              </Button>
            )}
          </>
        )}
        {publish.error && !plan?.reason && <ErrorMessage error={publish.error} />}
        <Group justify="flex-end" gap="xs">
          <Button variant="default" onClick={close}>
            {t("common.cancel")}
          </Button>
          <Button
            loading={publish.isPending}
            disabled={!plan || !!plan.reason || check.isFetching || check.isError}
            onClick={() => plan && publish.mutate(plan.name)}
          >
            {t("stable.publish")}
          </Button>
        </Group>
      </Stack>
    </Modal>
  );
}
