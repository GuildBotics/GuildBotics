import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Anchor, Button, List, Stack, Text } from "@mantine/core";
import { Fragment, useState, type ReactNode } from "react";
import { AlertBand } from "./ui/AlertBand";
import { request } from "./api/client";
import { ErrorMessage, Notice, Sha } from "./repository/components/common";
import { useTicket } from "./repository/query/hooks";
import { ServiceLink } from "./repository/router/Router";
import { routeOfUrl } from "./repository/router/routes";
export interface HubVersion {
  sha: string;
  subject: string;
  url: string | null;
}
export type HubUpdate =
  | {
      kind: "manual";
      sha: string;
      release: string;
      steps: { version: number; ticket: string }[];
      confirmed: boolean;
    }
  | { kind: "failed"; sha: string; stage: string; reason?: string };
export interface HubStatus {
  current: (HubVersion & { tag: string | null }) | null;
  target: HubVersion | null;
  update?: HubUpdate | null;
  operation: null | {
    kind: "update" | "restart" | "stop";
    phase: "preparing" | "draining";
    since: string;
    waiting: { runs: number; ci_jobs: number | null };
  };
}
type HubTranslate = (
  key: `hub.${"versionLabel" | "preparingTitle" | "updateTitle" | "restartTitle" | "stopTitle" | "preparing" | "preparingVersions" | "update" | "updateVersions" | "restart" | "stop"}`,
  params?: Record<string, string | number>,
) => string;
function HubVersionLabel({ version, t }: { version: HubVersion; t: HubTranslate }) {
  const label = t("hub.versionLabel", { sha: "__HUB_SHA__", subject: "__HUB_SUBJECT__" });
  return (
    <>
      {label.split(/(__HUB_SHA__|__HUB_SUBJECT__)/).map((part, index) => (
        <Fragment key={index}>
          {part === "__HUB_SHA__" ? (
            <Sha value={version.sha} url={version.url} />
          ) : part === "__HUB_SUBJECT__" ? (
            version.subject
          ) : (
            part
          )}
        </Fragment>
      ))}
    </>
  );
}
export function HubStatusBand({ status, t }: { status?: HubStatus | null; t: HubTranslate }) {
  const [dismissed, setDismissed] = useState<string | null>(null);
  const op = status?.operation;
  if (!op) return null;
  const id = `${op.kind}:${op.phase}:${op.since}`;
  if (dismissed === id) return null;
  const version = (v: HubVersion | null | undefined): ReactNode =>
    v ? <HubVersionLabel version={v} t={t} /> : null;
  const hasVersions = Boolean(status?.current && status?.target);
  const phaseKey = op.phase === "preparing" ? "preparing" : op.kind;
  const key =
    hasVersions && (phaseKey === "preparing" || phaseKey === "update")
      ? (`${phaseKey}Versions` as const)
      : phaseKey;
  const message = t(`hub.${key}`, {
    runs: op.waiting.runs,
    ci_jobs: op.waiting.ci_jobs ?? "?",
    current: "__HUB_CURRENT_VERSION__",
    target: "__HUB_TARGET_VERSION__",
  });
  return (
    <AlertBand tone="warning" onClose={() => setDismissed(id)} title={t(`hub.${phaseKey}Title`)}>
      <Text size="sm" span>
        {message.split(/(__HUB_CURRENT_VERSION__|__HUB_TARGET_VERSION__)/).map((part, index) => (
          <Fragment key={index}>
            {part === "__HUB_CURRENT_VERSION__"
              ? version(status?.current)
              : part === "__HUB_TARGET_VERSION__"
                ? version(status?.target)
                : part}
          </Fragment>
        ))}
      </Text>
      {!hasVersions && (status?.current || status?.target) ? (
        <Text component="div" size="sm">
          {version(status.current)}
          {status.current && status.target ? " → " : null}
          {version(status.target)}
        </Text>
      ) : null}
    </AlertBand>
  );
}
export const useHubStatus = () =>
  useQuery({
    queryKey: ["hub-status"],
    queryFn: () => request<HubStatus>("/hub-status"),
    refetchInterval: (query) => (query.state.data?.operation ? 2000 : 30_000),
  });

export function HubUpdateNotice({ update }: { update: HubUpdate }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const confirm = useMutation({
    mutationFn: () => request("/hub-status/confirm", { method: "POST", body: { sha: update.sha } }),
    onSettled: () => client.invalidateQueries({ queryKey: ["hub-status"] }),
  });
  if (update.kind === "failed") {
    if (update.stage === "releases") {
      return (
        <AlertBand tone="danger" title={t("hub.checkFailed")}>
          <Text size="sm">{t("hub.checkRetry")}</Text>
        </AlertBand>
      );
    }
    const gap =
      update.stage === "requirements" &&
      /^(branvil|shared|local) (\d+ → \d+)$/.exec(update.reason ?? "");
    const stage = t(`hub.stage.${update.stage}`, { defaultValue: t("hub.stage.unknown") });
    return (
      <AlertBand tone="danger" title={t("hub.failed")}>
        <Text size="sm">{t("hub.failureStage", { stage })}</Text>
        {gap && <Text size="sm">{t(`hub.gap.${gap[1]}`, { versions: gap[2] })}</Text>}
        <Text size="sm">
          {t(`hub.recovery.${update.stage}`, { defaultValue: t("hub.recovery.default") })}
        </Text>
        {update.sha && <Sha value={update.sha} />}
      </AlertBand>
    );
  }
  return (
    <AlertBand tone="warning" title={t("hub.manualRequired", { release: update.release })}>
      <Stack gap="xs" align="flex-start">
        <List size="sm">
          {update.steps.map((step) => (
            <List.Item key={step.version}>
              <ManualStepLink {...step} />
            </List.Item>
          ))}
        </List>
        {update.confirmed || confirm.isSuccess ? (
          <Notice>{t("hub.manualConfirmed")}</Notice>
        ) : (
          <Button
            variant="filled"
            size="xs"
            loading={confirm.isPending}
            onClick={() => confirm.mutate()}
          >
            {t("hub.confirmManual")}
          </Button>
        )}
        {confirm.error && <ErrorMessage message={t("hub.confirmFailed")} />}
      </Stack>
    </AlertBand>
  );
}

function ManualStepLink({ ticket, version }: { ticket: string; version: number }) {
  const { t } = useTranslation();
  const route = routeOfUrl(ticket);
  const label = t("hub.manualStep", { version });
  return route?.name === "ticket" ? (
    <LocalStepLink url={ticket} repo={route.repo} ticketKey={route.key} fallback={label} />
  ) : (
    <Anchor component={ServiceLink} url={ticket}>
      {label}
    </Anchor>
  );
}

function LocalStepLink({
  url,
  repo,
  ticketKey,
  fallback,
}: {
  url: string;
  repo: string;
  ticketKey: string;
  fallback: string;
}) {
  const ticket = useTicket(repo, ticketKey);
  return (
    <Anchor component={ServiceLink} url={url}>
      #{ticketKey} {ticket.data?.title ?? fallback}
    </Anchor>
  );
}
