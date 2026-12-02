import { Alert, Loader, Stack, Table, Title } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  getMemberStatus,
  getTeam,
  getTraceDetail,
  type RuntimeActiveWork,
  type RuntimeWorkTarget,
} from "../api/client";
import { tickets, workspaces } from "../repository/api/endpoints";
import type { Card, PullSummary } from "../repository/api/types";
import { useSession } from "../repository/query/hooks";
import { keys } from "../repository/query/keys";
import { ServiceLink } from "../repository/router/Router";
import { routeOfUrl } from "../repository/router/routes";
import {
  latestPresentation,
  tracePresentationLabel,
  tracePresentationMessage,
  tracePresentationTone,
} from "../tracePresentation";
import { WorkspaceLink } from "../ui/workspaceLinks";
import { MemberCell } from "./MemberCell";
import {
  assignedTickets,
  authoredPullForTicket,
  elapsedMinutes,
  memberWork,
  sameItem,
  workTargetsTicket,
} from "./status";

const POLL_MS = 5000;

export function MemberStatusPage({ workspace }: { workspace?: string }) {
  const { t } = useTranslation();
  const title = t("memberStatus.title");
  useEffect(() => {
    const previous = document.title;
    document.title = title;
    return () => {
      document.title = previous;
    };
  }, [title]);
  const team = useQuery({ queryKey: ["team"], queryFn: getTeam });
  const status = useQuery({
    queryKey: ["member-status", workspace],
    queryFn: getMemberStatus,
    refetchInterval: POLL_MS,
  });
  const session = useSession(Boolean(workspace));
  const cards = useQuery({
    queryKey: [...keys.cards(workspace ?? "", "open"), "in_progress"],
    queryFn: () => workspaces.cards(workspace ?? "", "open", "in_progress"),
    refetchInterval: POLL_MS,
    enabled: Boolean(workspace),
  });
  const error =
    team.isError || status.isError || cards.isError || session.isError || team.data?.problem;
  const loading =
    team.isPending ||
    status.isPending ||
    (Boolean(workspace) && (cards.isPending || session.isPending));

  return (
    <Stack gap="lg">
      <Title order={2}>{title}</Title>
      {error && <Alert color="danger">{t("memberStatus.loadError")}</Alert>}
      {loading && !error ? (
        <Loader size="sm" aria-label={t("memberStatus.loading")} />
      ) : (
        <Table.ScrollContainer minWidth={640}>
          <Table className="member-status" withTableBorder withColumnBorders>
            <Table.Thead>
              <Table.Tr>
                <Table.Th scope="col">{t("memberStatus.member")}</Table.Th>
                <Table.Th scope="col">{t("memberStatus.running")}</Table.Th>
                <Table.Th scope="col">{t("memberStatus.tickets")}</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {(team.data?.members ?? []).map((member) => {
                const human = member.person_type === "human";
                const works = human
                  ? []
                  : memberWork(status.data?.active_works ?? [], member.person_id);
                const routine = status.data?.member_routines.find(
                  (r) => r.person_id === member.person_id,
                );
                const assignee = human
                  ? (session.data?.me.name ?? member.person_id)
                  : member.person_id;
                const assigned = assignedTickets(cards.data?.items ?? [], assignee);
                return (
                  <Table.Tr key={member.person_id}>
                    <Table.Th scope="row">
                      <MemberCell
                        member={member}
                        observedLimit={status.data?.rate_limits[member.person_id]}
                      />
                    </Table.Th>
                    <Table.Td>
                      {works.map((work) => (
                        <ActiveWork
                          key={work.id}
                          work={work}
                          cards={cards.data?.items ?? []}
                          assigned={assigned}
                        />
                      ))}
                      {!human && works.length === 0 && routine?.last_routine_at && (
                        <span className="member-status-secondary">
                          {t("memberStatus.patrol", {
                            last: new Date(routine.last_routine_at).toLocaleTimeString([], {
                              hour: "2-digit",
                              minute: "2-digit",
                            }),
                          })}
                        </span>
                      )}
                    </Table.Td>
                    <Table.Td>
                      {assigned.map((card) => (
                        <TicketItem
                          key={card.url}
                          card={card}
                          running={works.some((work) => workTargetsTicket(work, card))}
                        />
                      ))}
                      {assigned.length === 0 && !cards.isError && (
                        <span className="member-status-secondary">{t("memberStatus.none")}</span>
                      )}
                    </Table.Td>
                  </Table.Tr>
                );
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </Stack>
  );
}

function TargetLink({ target }: { target: Exclude<RuntimeWorkTarget, { kind: "chat" }> }) {
  const route = routeOfUrl(target.url);
  const reference =
    route?.name === "ticket" ? `#${route.key}` : route?.name === "pull" ? `!${route.number}` : null;
  return (
    <ServiceLink url={target.url}>
      {[target.label || reference, target.title].filter(Boolean).join(" ") || target.url}
    </ServiceLink>
  );
}

function OpenPulls({ pulls }: { pulls: PullSummary[] }) {
  const open = pulls.filter((pull) => pull.state === "open");
  return (
    open.length > 0 && (
      <ul className="member-status-pulls">
        {open.map((pull) => (
          <li key={pull.url}>
            <ServiceLink url={pull.url}>
              {pull.label} {pull.title}
            </ServiceLink>
          </li>
        ))}
      </ul>
    )
  );
}

function RunningDot() {
  const { t } = useTranslation();
  return <span className="member-status-dot" role="img" aria-label={t("memberStatus.running")} />;
}

function TicketItem({ card, running }: { card: Card; running: boolean }) {
  const { t } = useTranslation();
  return (
    <div className="member-status-item">
      <div className="member-status-subject">
        {running && <RunningDot />}
        <ServiceLink url={card.url}>
          #{card.key} {card.title}
        </ServiceLink>
        {(card.interactive || card.interactive_ancestor) && (
          <span className="member-status-tag">{t("memberStatus.interactive")}</span>
        )}
      </div>
      <OpenPulls pulls={card.pull_requests} />
    </div>
  );
}

function ActiveTicket({
  target,
  cards,
}: {
  target: Exclude<RuntimeWorkTarget, { kind: "chat" }>;
  cards: Card[];
}) {
  const card = cards.find((card) => sameItem(card.url, target.url));
  const route = routeOfUrl(target.url);
  const repo = route?.name === "ticket" ? route.repo : "";
  const key = route?.name === "ticket" ? route.key : "";
  const linked = useQuery({
    queryKey: keys.ticketPart(repo, key, "pulls"),
    queryFn: () => tickets.pulls(repo, key),
    enabled: !card && Boolean(repo),
    refetchInterval: POLL_MS,
  });
  const { t } = useTranslation();
  return (
    <>
      <div className="member-status-subject">
        <RunningDot />
        <TargetLink target={target} />
      </div>
      <OpenPulls pulls={card?.pull_requests ?? linked.data?.items ?? []} />
      {linked.isError && !card && (
        <span className="member-status-secondary">{t("memberStatus.loadError")}</span>
      )}
    </>
  );
}

function ActiveWork({
  work,
  cards,
  assigned,
}: {
  work: RuntimeActiveWork;
  cards: Card[];
  assigned: Card[];
}) {
  const { t } = useTranslation();
  const trace = useQuery({
    queryKey: ["member-status-trace", work.id],
    queryFn: () => getTraceDetail(work.id),
    refetchInterval: 1000,
    retry: false,
  });
  const presentation = latestPresentation(trace.data?.records ?? []);
  const message =
    (presentation && tracePresentationMessage(t, presentation)) ||
    (presentation && tracePresentationLabel(t, presentation)) ||
    work.command;
  const tone = presentation ? tracePresentationTone(presentation) : "neutral";
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const interval = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(interval);
  }, []);
  const minutes = elapsedMinutes(work.started_at, now);
  const target = work.target;
  const linkedTickets = assigned.flatMap((card) => {
    const pull = authoredPullForTicket(work, card);
    return pull ? [{ card, pull }] : [];
  });
  return (
    <div className="member-status-item">
      {target?.kind === "ticket" ? (
        <ActiveTicket target={target} cards={cards} />
      ) : linkedTickets.length > 0 ? (
        linkedTickets.map(({ card, pull }) => (
          <div key={card.url} className="member-status-item">
            <div className="member-status-subject">
              <RunningDot />
              <ServiceLink url={card.url}>
                #{card.key} {card.title}
              </ServiceLink>
            </div>
            <OpenPulls pulls={[pull]} />
          </div>
        ))
      ) : (
        <div className="member-status-subject">
          <RunningDot />
          {target?.kind === "pull_request" ? (
            <TargetLink target={target} />
          ) : target?.kind === "chat" ? (
            t("memberStatus.chat", { channel: target.channel, thread: target.thread })
          ) : (
            work.command
          )}
        </div>
      )}
      <WorkspaceLink
        className={`member-status-step member-status-step-${tone}`}
        to={`/diagnostics?tab=executions&trace_id=${encodeURIComponent(work.id)}`}
      >
        <span>{message}</span>
        {Number.isFinite(minutes) && <span>{t("memberStatus.elapsed", { count: minutes })}</span>}
      </WorkspaceLink>
    </div>
  );
}
