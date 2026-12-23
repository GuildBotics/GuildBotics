import { Disclosure } from "./ui/Disclosure";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Anchor, Button, NativeSelect, Switch, List, Stack, Text } from "@mantine/core";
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
      steps: { version: number; ticket: string; document?: string }[];
      confirmed: boolean;
    }
  | { kind: "failed"; sha: string; stage: string; reason?: string };
/** The client the Hub builds for another machine's system. */
export interface HubClient {
  system: "windows" | "linux" | "macos";
  state: "none" | "building" | "failed" | "ready";
  reason?: string;
}
type Preferences = { channel: string; paused: boolean; until: string };
export interface HubStatus {
  preferences?: Preferences;
  clients?: HubClient[];
  check?: {
    state: "available" | "invalid" | "offline" | "empty" | "current";
    sha: string;
    tag: string;
    checked: string;
  } | null;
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
              {step.document ? (
                <Disclosure
                  heading={
                    <>
                      {t("hub.guide")} · {step.version}
                    </>
                  }
                >
                  <Text size="sm" style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
                    {step.document}
                  </Text>
                </Disclosure>
              ) : (
                <ManualStepLink {...step} />
              )}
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

export function HubUpdates() {
  const { t } = useTranslation();
  const client = useQueryClient();
  const { data } = useHubStatus();
  const save = useMutation({
    mutationFn: (body: Preferences) => request("/hub-status/preferences", { method: "POST", body }),
    onSettled: () => client.invalidateQueries({ queryKey: ["hub-status"] }),
  });
  const prefs = data?.preferences;
  if (!prefs) return null;
  const { current, check, update } = data;
  const tag = current?.tag;
  const preview = tag?.startsWith("preview/");
  const disabled = save.isPending || Boolean(data.operation);
  return (
    <Stack gap="xs" align="flex-start">
      <Text fw={600} size="sm">
        {t("hub.updates")}
      </Text>
      {tag && (
        <Text size="sm">
          {t("hub.running")}{" "}
          {preview || tag.startsWith("stable/") ? (
            <Anchor
              href={`https://github.com/GuildBotics/GuildBotics/releases/tag/${tag}`}
              target="_blank"
              rel="noreferrer"
            >
              {tag} ({t(preview ? "hub.preview" : "hub.stable")})
            </Anchor>
          ) : (
            tag
          )}
        </Text>
      )}
      <NativeSelect
        size="sm"
        label={t("hub.channel")}
        disabled={disabled}
        value={prefs.channel}
        onChange={(e) => save.mutate({ ...prefs, channel: e.currentTarget.value, until: "" })}
      >
        {!prefs.channel && (
          <option value="" disabled>
            {t("hub.unselected")}
          </option>
        )}
        <option value="stable">{t("hub.stable")}</option>
        <option value="preview">{t("hub.early")}</option>
      </NativeSelect>
      {preview && prefs.channel === "stable" && <Text size="sm">{t("hub.catchUp")}</Text>}
      {prefs.channel && (
        <>
          <Switch
            label={t("hub.automatic")}
            disabled={save.isPending || (Boolean(data.operation) && prefs.paused)}
            checked={!prefs.paused}
            onChange={() => save.mutate({ ...prefs, paused: !prefs.paused, until: "" })}
          />
          {prefs.paused && <Text size="sm">{t("hub.paused")}</Text>}
          <Text size="sm">
            {update?.kind === "manual"
              ? t("hub.waiting")
              : check
                ? t(`hub.${check.state}`, { tag: check.tag })
                : t("hub.pending")}
          </Text>
          {check && (
            <Text size="xs" c="dimmed">
              {t("hub.checked", { date: new Date(check.checked).toLocaleString() })}
            </Text>
          )}
          {prefs.paused && check?.state === "available" && (
            <Button
              size="xs"
              variant="default"
              disabled={disabled || Boolean(prefs.until)}
              onClick={() => save.mutate({ ...prefs, until: check.sha })}
            >
              {t("hub.once")}
            </Button>
          )}
        </>
      )}
      {save.error && <ErrorMessage error={save.error} />}
    </Stack>
  );
}
