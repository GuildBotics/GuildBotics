import { Stack, Text } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import {
  getMemberPullRequests,
  type MemberPullRequests,
  type RuntimeUnitStatus,
} from "../api/client";
import { Loading, StateBadge } from "../repository/components/common";

export function useMemberPullRequestLoad(scheduler: RuntimeUnitStatus | undefined) {
  const { i18n } = useTranslation();
  return useQuery({
    queryKey: ["memberPullRequests", scheduler?.started_at, i18n.language],
    queryFn: getMemberPullRequests,
    enabled: scheduler?.state === "running",
    refetchInterval: 5000,
  });
}

export function MemberPullRequestLoad({
  load,
  loading,
  placeholder,
}: {
  load?: MemberPullRequests[string];
  loading?: boolean;
  placeholder?: string;
}) {
  const { t } = useTranslation();
  if (loading) return <Loading />;
  if (!load || "error" in load) {
    return (
      <Text size="xs" c="dimmed">
        {placeholder ?? t("service.pullRequestUnavailable")}
      </Text>
    );
  }

  return (
    <Stack gap={4} align="flex-start">
      <Text size="sm">{t("service.pullRequestLoad", load)}</Text>
      <StateBadge tone={load.deferred ? "warning" : "success"}>
        {t(load.deferred ? "service.pullRequestDeferred" : "service.pullRequestAvailable")}
      </StateBadge>
    </Stack>
  );
}
