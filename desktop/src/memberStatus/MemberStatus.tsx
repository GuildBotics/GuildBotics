import { ActivityIndicator } from "../ui/ActivityIndicator";
import { Button, Modal, Group, Card, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient, useQuery } from "@tanstack/react-query";
import { Pause, Play } from "lucide-react";
import { Fragment, useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import {
  controlMemberRun,
  getMemberStatus,
  getSchedulerStatus,
  getTeam,
  getTraceDetail,
  type RuntimeActiveWork,
  type RuntimeWorkTarget,
} from "../api/client";
import { tickets, workspaces } from "../repository/api/endpoints";
import { ticketRef, type Card as TicketCard, type PullSummary } from "../repository/api/types";
import {
  ErrorMessage,
  errorText,
  Loading,
  StateBadge,
  Time,
} from "../repository/components/common";
import { useWorkspaceRepos } from "../repository/query/hooks";
import { keys } from "../repository/query/keys";
import { Link, ServiceLink } from "../repository/router/Router";
import { href, routeOfUrl } from "../repository/router/routes";
import { MemberTicketLoad, useMemberTicketLoad } from "../service/MemberTicketLoad";
import { tracePresentationLabel } from "../tracePresentation";
import { Header } from "../ui/Header";
import { WorkspaceLink } from "../ui/workspaceLinks";
import { MemberCell } from "./MemberCell";
import {
  assignedTickets,
  authoredPullForTicket,
  elapsedMinutes,
  memberWork,
  sameItem,
  visibleTickets,
  workTargetsTicket,
} from "./status";

const POLL_MS = 5000;

export function MemberStatusPage({ workspace }: { workspace?: string }) {
  const { t } = useTranslation();
  const title = t("memberStatus.title");
  const team = useQuery({ queryKey: ["team"], queryFn: getTeam });
  const status = useQuery({
    queryKey: ["member-status", workspace],
    queryFn: getMemberStatus,
    refetchInterval: POLL_MS,
  });
  const scheduler = useQuery({ queryKey: ["scheduler"], queryFn: getSchedulerStatus });
  const schedulerRunning = scheduler.data?.scheduler.state === "running";
  const ticketLoads = useMemberTicketLoad(scheduler.data?.scheduler);
  const ticketLoadError = scheduler.error ?? (schedulerRunning ? ticketLoads.error : null);
  const cards = useQuery({
    queryKey: [...keys.cards(workspace ?? "", "open"), "in_progress"],
    queryFn: () => workspaces.cards(workspace ?? "", "open", "in_progress"),
    refetchInterval: POLL_MS,
    enabled: Boolean(workspace),
  });
  const error = team.error ?? status.error ?? cards.error ?? team.data?.problem;
  const loading = team.isPending || status.isPending || (Boolean(workspace) && cards.isPending);
  const members = team.data?.members.filter((m) => m.person_type === "agent" && m.is_active) ?? [];
  const paused = status.data?.paused_works ?? [];
  const workRows = [
    ...paused,
    ...(status.data?.active_works ?? []).filter((work) => !paused.some((p) => p.id === work.id)),
  ];
  const inProgress = cards.data?.items ?? [];
  const repositories = useWorkspaceRepos(workspace ?? "").repos;
  const onlyRepo = repositories.length === 1 ? repositories[0].path : undefined;

  return (
    <Stack gap="lg">
      <Header title={title} />
      <Card p="lg">
        <div className="list member-status-list" role="table" aria-label={title}>
          <div className="list-header member-status-cols" role="row">
            <span role="columnheader">{t("memberStatus.member")}</span>
            <span role="columnheader">{t("memberStatus.running")}</span>
            <span role="columnheader">{t("memberStatus.tickets")}</span>
            <span role="columnheader">{t("memberStatus.ticketLoad")}</span>
          </div>
          {error ? (
            <ListMessage>
              <ErrorMessage error={error} />
            </ListMessage>
          ) : loading ? (
            <ListMessage>
              <Loading />
            </ListMessage>
          ) : members.length === 0 ? (
            <ListMessage>{t("memberStatus.noMembers")}</ListMessage>
          ) : (
            members.map((member) => {
              const routine = status.data?.member_routines.find(
                (r) => r.person_id === member.person_id,
              );
              const assigned = assignedTickets(inProgress, member.person_id);
              const works = memberWork(workRows, member.person_id).map((work) => ({
                work,
                ticket: assigned.find((card) => workTargetsTicket(work, card)),
              }));
              const waits =
                status.data?.thread_waits?.filter((wait) => wait.person_id === member.person_id) ??
                [];
              const shown = waits.slice(0, works.length ? 1 : 2);
              const remaining = assigned.filter(
                (card) => !works.some(({ ticket }) => ticket === card),
              );
              const load =
                schedulerRunning && !ticketLoadError
                  ? ticketLoads.data?.[member.person_id]
                  : undefined;
              const loadError = ticketLoadError
                ? t("service.ticketLoadsError") + " " + errorText(ticketLoadError, t)
                : load && "error" in load
                  ? t("service.ticketCountError") + " " + load.error
                  : undefined;
              const loadingLoad =
                scheduler.isPending || (schedulerRunning && ticketLoads.isPending);
              const placeholder =
                !schedulerRunning && !ticketLoadError
                  ? t("service.ticketLoadWhileRunning")
                  : undefined;
              return (
                <MemberCell
                  key={member.person_id}
                  member={member}
                  ticketLoadError={loadError}
                  observedLimit={status.data?.rate_limits[member.person_id]}
                >
                  <div role="cell">
                    {works.length > 0 || waits.length > 0 ? (
                      <Stack gap="sm">
                        {works.map(({ work, ticket }) => (
                          <ActiveWork
                            key={work.id}
                            work={work}
                            stopping={Boolean(
                              work.paused &&
                              status.data?.active_works.some((active) => active.id === work.id),
                            )}
                            cards={inProgress}
                            assignedTicket={ticket}
                            onlyRepo={onlyRepo}
                          />
                        ))}
                        {shown.map(({ channel, thread, owner, paused }) => {
                          const label = t("memberStatus.chat", { channel, thread });
                          const reason = t(
                            paused
                              ? "memberStatus.waitingForResume"
                              : "memberStatus.waitingForCompletion",
                            { owner },
                          );
                          return (
                            <div
                              className="member-status-lines member-status-wait"
                              key={JSON.stringify([channel, thread])}
                            >
                              <Text size="sm" lineClamp={2} title={label}>
                                {label}
                              </Text>
                              <div className="list-line-group">
                                <StateBadge tone="warning" title={reason}>
                                  {reason}
                                </StateBadge>
                              </div>
                            </div>
                          );
                        })}
                        {waits.length > shown.length && (
                          <Text size="xs" c="dimmed">
                            {t("memberStatus.moreWaits", { count: waits.length - shown.length })}
                          </Text>
                        )}
                      </Stack>
                    ) : (
                      <Text size="xs" c="dimmed" truncate>
                        {t("memberStatus.idle")}
                        {routine?.last_routine_at && (
                          <>
                            {" "}
                            · {t("memberStatus.patrol")} <Time value={routine.last_routine_at} />
                          </>
                        )}
                      </Text>
                    )}
                  </div>
                  <div role="cell">
                    <AssignedTickets cards={remaining} workspace={workspace} onlyRepo={onlyRepo} />
                  </div>
                  <div role="cell">
                    <MemberTicketLoad load={load} loading={loadingLoad} placeholder={placeholder} />
                  </div>
                </MemberCell>
              );
            })
          )}
        </div>
      </Card>
    </Stack>
  );
}

function ListMessage({ children }: { children: ReactNode }) {
  return (
    <div className="empty-row" role="row">
      <div role="cell" aria-colspan={4}>
        {children}
      </div>
    </div>
  );
}

function ItemLink({ url, label }: { url: string; label: string }) {
  return (
    <ServiceLink className="list-line" url={url}>
      {label}
    </ServiceLink>
  );
}

function pullLabel(pull: PullSummary, repo: string | null) {
  const route = routeOfUrl(pull.url);
  const prefix = route?.name === "pull" && repo && route.repo !== repo ? route.repo + " " : "";
  return `${prefix}${pull.label} ${pull.title}`;
}

function OpenPull({
  pulls,
  repo,
  except,
}: {
  pulls: PullSummary[];
  repo: string | null;
  except?: PullSummary;
}) {
  const pull = pulls.find((candidate) => candidate.state === "open");
  return pull && pull !== except ? <ItemLink url={pull.url} label={pullLabel(pull, repo)} /> : null;
}

function RunningDot() {
  const { t } = useTranslation();
  return <ActivityIndicator state="running" label={t("memberStatus.running")} compact="labeled" />;
}

function ticketLabel(card: TicketCard, onlyRepo?: string) {
  const ref = card.repository === onlyRepo ? `#${card.key}` : ticketRef(card);
  return `${ref} ${card.title}`;
}

function TicketLine({
  card,
  running,
  onlyRepo,
}: {
  card: TicketCard;
  running?: boolean;
  onlyRepo?: string;
}) {
  const { t } = useTranslation();
  const ancestor = card.interactive_ancestor;
  const ancestorLabel =
    ancestor &&
    (ancestor.repository === card.repository
      ? `#${ancestor.key}`
      : `${ancestor.repository}#${ancestor.key}`);
  return (
    <div className="list-line-group member-status-ticket">
      {running && <RunningDot />}
      <ItemLink url={card.url} label={ticketLabel(card, onlyRepo)} />
      {(card.interactive || ancestorLabel) && (
        <StateBadge tone="info">
          {ancestorLabel
            ? t("board.interactiveInherited", { ticket: ancestorLabel })
            : t("board.interactive")}
        </StateBadge>
      )}
    </div>
  );
}

function AssignedTickets({
  cards,
  workspace,
  onlyRepo,
}: {
  cards: TicketCard[];
  workspace?: string;
  onlyRepo?: string;
}) {
  const { t } = useTranslation();
  if (cards.length === 0)
    return (
      <Text size="xs" c="dimmed">
        {t("memberStatus.none")}
      </Text>
    );
  const shown = visibleTickets(cards);
  const hidden = cards.length - shown.length;
  const params = new URLSearchParams();
  for (const name of new Set(
    cards.flatMap((card) => (card.assignee ? [card.assignee.name] : [])),
  )) {
    params.append("assignee", name);
  }
  params.set("lane", "in_progress");
  return (
    <div className="member-status-lines">
      {shown.map((card) => (
        <Fragment key={card.url}>
          <TicketLine card={card} onlyRepo={onlyRepo} />
          <OpenPull pulls={card.pull_requests} repo={card.repository} />
        </Fragment>
      ))}
      {hidden > 0 && workspace && (
        <Link className="list-line" to={`${href.workspace(workspace)}?${params}`}>
          {t("memberStatus.moreTickets", { count: hidden })}
        </Link>
      )}
    </div>
  );
}

function ActiveWork({
  stopping,
  work,
  cards,
  assignedTicket,
  onlyRepo,
}: {
  stopping: boolean;
  work: RuntimeActiveWork;
  cards: TicketCard[];
  assignedTicket?: TicketCard;
  onlyRepo?: string;
}) {
  const { t } = useTranslation();
  const trace = useQuery({
    queryKey: ["member-status-trace", work.id],
    queryFn: () => getTraceDetail(work.id),
    enabled: !work.paused && !work.waiting_for_capacity,
    refetchInterval: 1000,
    retry: false,
  });
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (work.paused) return;
    const interval = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(interval);
  }, [work.paused]);
  const minutes = elapsedMinutes(work.started_at, now);
  const target = work.target;
  const diagnostics = `/diagnostics?tab=executions&trace_id=${encodeURIComponent(work.id)}`;
  const record = trace.data?.records.at(-1);
  const route = target?.kind === "ticket" ? routeOfUrl(target.url) : null;
  const repo = route?.name === "ticket" ? route.repo : "";
  const key = route?.name === "ticket" ? route.key : "";
  const authoredPull = assignedTicket && authoredPullForTicket(work, assignedTicket);
  const card =
    assignedTicket ??
    (target?.kind === "ticket"
      ? cards.find((candidate) => sameItem(candidate.url, target.url))
      : undefined);
  const label = assignedTicket
    ? ticketLabel(assignedTicket, onlyRepo)
    : targetLabel(target, work.command, t, onlyRepo);
  const url = target && target.kind !== "chat" ? target.url : null;
  const step = [
    record?.command,
    record?.presentation && tracePresentationLabel(t, record.presentation),
  ].find((value) => value && value !== label && value !== work.command);
  const stepLabel = step || t("memberStatus.execution");
  const elapsed = Number.isFinite(minutes) ? t("memberStatus.elapsed", { count: minutes }) : null;
  const linked = useQuery({
    queryKey: keys.ticketPart(repo, key, "pulls"),
    queryFn: () => tickets.pulls(repo, key),
    enabled: !card && Boolean(repo),
    refetchInterval: POLL_MS,
  });

  return (
    <div className="member-status-lines">
      {assignedTicket ? (
        <TicketLine
          card={assignedTicket}
          running={!work.paused && !work.waiting_for_capacity}
          onlyRepo={onlyRepo}
        />
      ) : (
        <div className="list-line-group">
          {!work.paused && !work.waiting_for_capacity && <RunningDot />}
          {url ? (
            <ItemLink url={url} label={label} />
          ) : (
            <WorkspaceLink className="list-line" to={diagnostics}>
              {label}
            </WorkspaceLink>
          )}
        </div>
      )}
      {authoredPull && assignedTicket && (
        <ItemLink
          url={authoredPull.url}
          label={pullLabel(authoredPull, assignedTicket.repository)}
        />
      )}
      <OpenPull
        pulls={card?.pull_requests ?? linked.data?.items ?? []}
        repo={card?.repository ?? repo}
        except={authoredPull}
      />
      <div className="list-line-group member-status-progress">
        {stopping ? (
          <ActivityIndicator state="stopping" label={t("overview.runtimeStates.stopping")} />
        ) : work.paused ? (
          <StateBadge tone="warning">{t("memberStatus.paused")}</StateBadge>
        ) : (
          <>
            {work.waiting_for_capacity && (
              <StateBadge tone="warning">{t("memberStatus.waitingForCapacity")}</StateBadge>
            )}
            <WorkspaceLink
              className="list-line-group"
              to={diagnostics}
              aria-label={elapsed ? `${stepLabel} ${elapsed}` : stepLabel}
            >
              {(!work.waiting_for_capacity || !elapsed) && (
                <Text span size="xs" truncate>
                  {stepLabel}
                </Text>
              )}
              {elapsed && (
                <Text span size="xs" c="dimmed" style={{ flexShrink: 0 }}>
                  {elapsed}
                </Text>
              )}
            </WorkspaceLink>
          </>
        )}
        {!stopping && (work.stoppable || work.paused) && <WorkControl work={work} label={label} />}
      </div>
    </div>
  );
}

export function targetLabel(
  target: RuntimeWorkTarget | null | undefined,
  command: string,
  t: ReturnType<typeof useTranslation>["t"],
  onlyRepo?: string,
) {
  if (!target) return command;
  if (target.kind === "chat")
    return t("memberStatus.chat", { channel: target.channel, thread: target.thread });
  const route = routeOfUrl(target.url);
  const ref =
    route?.name === "ticket"
      ? `${route.repo === onlyRepo ? "" : route.repo}#${route.key}`
      : route?.name === "pull"
        ? [route.repo === onlyRepo ? "" : route.repo, `!${route.number}`].filter(Boolean).join(" ")
        : target.label;
  return [ref, target.title].filter(Boolean).join(" ") || command;
}

function WorkControl({ work, label }: { work: RuntimeActiveWork; label: string }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const [confirm, setConfirm] = useState(false);
  const action = useMutation({
    mutationFn: () => controlMemberRun(work.id, work.paused ? "resume" : "stop"),
    onSettled: () => client.invalidateQueries({ queryKey: ["member-status"] }),
  });
  const submit = () => {
    setConfirm(false);
    action.mutate();
  };
  return (
    <>
      {work.paused ? (
        <Button
          className="member-status-control"
          size="compact-xs"
          leftSection={<Play size={12} />}
          loading={action.isPending}
          onClick={submit}
        >
          {t("memberStatus.resume")}
        </Button>
      ) : (
        <Button
          className="member-status-control"
          size="compact-xs"
          color="danger"
          leftSection={<Pause size={12} />}
          loading={action.isPending}
          onClick={() => setConfirm(true)}
        >
          {t("memberStatus.stop")}
        </Button>
      )}
      {action.error && <ErrorMessage error={action.error} />}
      <Modal
        opened={confirm && !work.paused}
        onClose={() => setConfirm(false)}
        title={t("memberStatus.confirmStop")}
      >
        <Stack gap="sm">
          <Text size="sm">{label}</Text>
          <Text size="sm">{t("memberStatus.stopWarning")}</Text>
          <Group justify="flex-end">
            <Button onClick={() => setConfirm(false)}>{t("memberStatus.cancel")}</Button>
            <Button color="danger" onClick={submit}>
              {t("memberStatus.stop")}
            </Button>
          </Group>
        </Stack>
      </Modal>
    </>
  );
}
