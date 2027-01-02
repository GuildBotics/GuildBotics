import { Button, Group, Stack, Text } from "@mantine/core";
import { useTranslation } from "react-i18next";

import { Notice, Refusal, StateBadge } from "../repository/components/common";
import { Header } from "../ui/Header";

export function PanelHeader({
  title,
  subtitle,
  badge,
  save,
}: {
  title: string;
  subtitle: string;
  badge?: string;
  save?: SectionSave;
}) {
  const { t } = useTranslation();
  return (
    <Stack gap="xxs">
      <Header
        order={3}
        grow
        title={title}
        description={subtitle}
        badge={badge ? <StateBadge>{badge}</StateBadge> : undefined}
        action={
          save && (
            <Button
              variant={save.danger ? "default" : "filled"}
              color={save.danger ? "danger" : undefined}
              loading={save.saving}
              disabled={save.disabled}
              onClick={save.onSave}
              size="xs"
            >
              {t("setup.save.action")}
            </Button>
          )
        }
      />
      {save?.feedback && <SaveResult feedback={save.feedback} />}
    </Stack>
  );
}

export type SaveFeedback = { key: string; detail?: string };

export function SaveResult({ feedback }: { feedback: SaveFeedback }) {
  const { t } = useTranslation();
  if (feedback.key === "setup.save.saved") {
    return (
      <Group justify="flex-end">
        <Notice>{t(feedback.key)}</Notice>
      </Group>
    );
  }
  const detailKeys: Record<string, string> = {
    "setup.staleSave.title": "setup.staleSave.body",
    "setup.busySave.title": "setup.busySave.body",
    "setup.invalidSave.title": "setup.invalidSave.body",
  };
  const detailKey = detailKeys[feedback.key];
  const detail = detailKey ? t(detailKey) : feedback.detail;
  return (
    <Refusal>
      <span>{t(feedback.key)}</span>
      {detail && <Text size="sm">{detail}</Text>}
    </Refusal>
  );
}

type SectionSave = {
  feedback?: SaveFeedback;
  saving: boolean;
  disabled?: boolean;
  /** Saving loses something that is set now. */
  danger?: boolean;
  onSave: () => void;
};
