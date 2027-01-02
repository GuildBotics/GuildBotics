import { Anchor, Stack, Text } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { ErrorMessage } from "../repository/components/common";
import { getRunFiles, runFileUrl, type TraceRecord } from "../api/client";
import { tracePresentationMessage } from "../tracePresentation";

export function RunFiles({
  traceId,
  finished,
  records,
}: {
  traceId: string;
  finished: boolean;
  records: TraceRecord[];
}) {
  const { t } = useTranslation();
  const files = useQuery({
    queryKey: ["run-files", traceId],
    queryFn: () => getRunFiles(traceId),
    enabled: finished,
    refetchInterval: (query) => (query.state.data?.pending ? 1000 : false),
  });
  if (!finished) return null;
  if (files.error) return <ErrorMessage error={files.error} />;
  // A resumed run keeps its trace: only its last attempt's notice holds. The
  // screens list the records in either order.
  const unsaved = records
    .filter(({ type }) => type === "command.started" || type === "command.artifacts_unsaved")
    .sort((a, b) => a.timestamp.localeCompare(b.timestamp))
    .at(-1);
  const notice =
    unsaved?.type === "command.artifacts_unsaved"
      ? tracePresentationMessage(t, unsaved.presentation)
      : "";
  if (!files.data || (!notice && !files.data.files.length && !files.data.oversized?.length))
    return null;
  return (
    <Stack gap="xs">
      <Text size="sm">{t("commands.runFiles")}</Text>
      {notice ? <Text size="sm">{notice}</Text> : null}
      {files.data.oversized?.map((path) => (
        <Text key={path} size="sm">
          {path}: {t("commands.runFileTooLarge")}
        </Text>
      ))}
      {files.data.files.map((path) => (
        <Anchor key={path} href={runFileUrl(traceId, path)} download={path.split("/").pop()}>
          {path}
        </Anchor>
      ))}
    </Stack>
  );
}
