import { Button, Card, Center, Code, Group, Modal, Stack, Text } from "@mantine/core";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ErrorMessage, Loading, Refusal } from "../repository/components/common";
import { Header } from "../ui/Header";

export function Connecting() {
  return (
    <Center mih="100vh" p="lg">
      <Loading />
    </Center>
  );
}

/** A page of its own, in place of the App. */
export function GuideCard({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Center mih="100vh" p="lg">
      <Stack gap="lg" maw={560}>
        <Header title={title} />
        <Card p="lg">
          <Stack gap="md">{children}</Stack>
        </Card>
      </Stack>
    </Center>
  );
}

/** Without a session every page says how to get one from the server machine. */
export function NoSessionGuide({
  lead,
  notice,
  error,
  onRetry,
}: {
  lead?: string;
  notice?: string;
  error?: unknown;
  onRetry?: () => void;
}) {
  const { t } = useTranslation();
  return (
    <GuideCard title={t("session.guide.title")}>
      {notice ? <Refusal>{notice}</Refusal> : null}
      {lead ? <Text size="sm">{lead}</Text> : null}
      <Text size="sm">{t("session.guide.run")}</Text>
      <Code block>guildbotics open</Code>
      <Text size="sm">{t("session.guide.remote")}</Text>
      <Code block>sh scripts/hub-forward.sh join --hub &lt;Hub&gt;</Code>
      {onRetry ? (
        <Group>
          <Button variant="default" onClick={onRetry}>
            {t("common.retry")}
          </Button>
        </Group>
      ) : null}
      {error === undefined ? null : <ErrorMessage message={t("session.entryFailed")} />}
    </GuideCard>
  );
}

/** The server stopped answering: what is on the screen stays until it answers again. */
export function UnreachableNotice({
  retrying,
  onRetry,
}: {
  retrying: boolean;
  onRetry: () => void;
}) {
  const { t } = useTranslation();
  return (
    <Modal
      opened
      onClose={() => undefined}
      withCloseButton={false}
      closeOnClickOutside={false}
      closeOnEscape={false}
      centered
      title={t("session.unreachable.title")}
    >
      <Stack gap="md">
        <ErrorMessage message={t("session.unreachable.body")} />
        <Group justify="flex-end">
          <Button variant="filled" loading={retrying} onClick={onRetry}>
            {t("common.retry")}
          </Button>
        </Group>
      </Stack>
    </Modal>
  );
}
