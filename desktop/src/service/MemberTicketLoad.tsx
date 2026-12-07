import { Stack, Text } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { getMemberTicketLoad, type MemberTicketLoads, type RuntimeUnitStatus } from "../api/client";
import { Loading, StateBadge } from "../repository/components/common";

export function useMemberTicketLoad(scheduler: RuntimeUnitStatus | undefined) {
  const { i18n } = useTranslation();
  return useQuery({
    queryKey: ["memberTicketLoad", scheduler?.started_at, i18n.language],
    queryFn: getMemberTicketLoad,
    enabled: scheduler?.state === "running",
    refetchInterval: 5000,
  });
}

export function MemberTicketLoad({
  load,
  loading,
  placeholder,
}: {
  load?: MemberTicketLoads[string];
  loading?: boolean;
  placeholder?: string;
}) {
  const { t } = useTranslation();
  if (loading) return <Loading />;
  if (!load || "error" in load) {
    return (
      <Text size="xs" c="dimmed">
        {placeholder ?? t("service.ticketCountUnavailable")}
      </Text>
    );
  }

  return (
    <Stack gap={4} align="flex-start">
      <Text size="sm">{t("service.ticketLoad", load)}</Text>
      <StateBadge tone={load.deferred ? "warning" : "neutral"}>
        {t(load.deferred ? "service.ticketStartDeferred" : "service.ticketStartAvailable")}
      </StateBadge>
    </Stack>
  );
}
