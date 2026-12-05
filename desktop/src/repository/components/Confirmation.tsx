import { Button, Group, Modal, Stack, Text } from "@mantine/core";
import { useState } from "react";
import { useT } from "../i18n";

type Confirmation = {
  label: string;
  message: string;
  onConfirm: () => void;
  danger?: boolean;
};

export function useConfirmation() {
  const t = useT();
  const [request, ask] = useState<Confirmation | null>(null);
  const close = () => ask(null);
  const dialog = (
    <Modal
      opened={request !== null}
      onClose={close}
      title={request?.label}
      withCloseButton={false}
      centered
    >
      {request && (
        <Stack gap="md">
          <Text size="sm" style={{ whiteSpace: "pre-line", overflowWrap: "anywhere" }}>
            {request.message}
          </Text>
          <Group justify="flex-end" gap="xs">
            <Button variant="default" data-autofocus onClick={close}>
              {t("common.cancel")}
            </Button>
            <Button
              variant={request.danger ? "default" : "filled"}
              color={request.danger ? "danger" : undefined}
              onClick={() => {
                close();
                request.onConfirm();
              }}
            >
              {request.label}
            </Button>
          </Group>
        </Stack>
      )}
    </Modal>
  );
  return { ask, dialog };
}
