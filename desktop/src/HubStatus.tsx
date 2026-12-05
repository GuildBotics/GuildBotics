import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Anchor, Button, List, Stack, Text } from "@mantine/core";
import type { HubStatus, HubUpdate } from "./ui/HubStatus";
import { AlertBand } from "./ui/AlertBand";
import { request } from "./api/client";
import { ErrorMessage, Notice, Sha } from "./repository/components/common";
import { useTicket } from "./repository/query/hooks";
import { ServiceLink } from "./repository/router/Router";
import { routeOfUrl } from "./repository/router/routes";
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
    const stage = t(`hub.stage.${update.stage}`, { defaultValue: t("hub.stage.unknown") });
    return (
      <AlertBand tone="danger" title={t("hub.failed")}>
        <Text size="sm">{t("hub.failureStage", { stage })}</Text>
        <Text size="sm">
          {t(`hub.recovery.${update.stage}`, { defaultValue: t("hub.recovery.default") })}
        </Text>
        <Sha value={update.sha} />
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
