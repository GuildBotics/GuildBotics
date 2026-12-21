import { Button, Card, Group, Modal, Stack, Text, TextInput } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { request, type ConfigStatus } from "../api/client";
import { ErrorMessage } from "../repository/components/common";
import { RegisteredWorkspaces } from "./RegisteredWorkspaces";

export function InitializeStorage({ name }: { name: string }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const init = useMutation({
    mutationFn: () =>
      request<ConfigStatus>("/workspace/storage", {
        method: "POST",
        body: { name, action: "init" },
      }),
    onSuccess: (data) => client.setQueryData(["config"], data),
  });
  return (
    <Stack>
      {init.error && <ErrorMessage error={init.error} />}
      <Button loading={init.isPending} onClick={() => init.mutate()}>
        {t("setup.storage.init")}
      </Button>
    </Stack>
  );
}

export function Storage({ name, from }: { name: string; from: string }) {
  const { t } = useTranslation();
  const [to, setTo] = useState(from);
  const [confirm, setConfirm] = useState(false);
  const move = useMutation({
    mutationFn: () =>
      request("/workspace/storage", { method: "POST", body: { action: "move", name, from, to } }),
    onSuccess: () => window.location.reload(),
  });
  return (
    <Card p="lg">
      <details>
        <summary>{t("setup.storage.advanced")}</summary>
        <Stack mt="md">
          <TextInput
            label={t("setup.storage.location")}
            description={
              <Text component="span" size="xs" style={{ overflowWrap: "anywhere" }}>
                {from}
              </Text>
            }
            value={to}
            onChange={(e) => setTo(e.currentTarget.value)}
          />
          <Group justify="flex-end">
            <Button
              variant="default"
              disabled={!to.trim() || to === from}
              onClick={() => {
                move.reset();
                setConfirm(true);
              }}
            >
              {t("setup.storage.change")}
            </Button>
          </Group>
        </Stack>
      </details>
      <Modal
        opened={confirm}
        onClose={() => !move.isPending && setConfirm(false)}
        title={t("setup.storage.location")}
      >
        <Stack>
          <Text size="sm" style={{ overflowWrap: "anywhere" }}>
            {t("setup.storage.move", { from, to })}
          </Text>
          {move.error && <ErrorMessage error={move.error} />}
          <Group justify="flex-end">
            <Button variant="default" disabled={move.isPending} onClick={() => setConfirm(false)}>
              {t("setup.registeredWorkspaces.cancel")}
            </Button>
            <Button loading={move.isPending} onClick={() => move.mutate()}>
              {t("setup.storage.change")}
            </Button>
          </Group>
        </Stack>
      </Modal>
    </Card>
  );
}

export function ManageStorage({ name, close }: { name: string; close: () => void }) {
  const { t } = useTranslation();
  const remove = useMutation({
    mutationFn: async () => {
      const status = await request<ConfigStatus>("/config/status");
      if (status.workspace_name && status.workspace_name !== name)
        throw new Error(t("setup.workspaceSwitchError"));
      if (
        !window.confirm(
          t(status.workspace ? "setup.storage.confirm" : "setup.storage.empty", {
            name,
            from: status.workspace,
          }),
        )
      )
        return;
      await request("/workspace/storage", {
        method: "POST",
        body: { action: "delete", name, from: status.workspace ?? "" },
      });
      window.location.assign("/");
    },
  });
  return (
    <Modal opened size="lg" onClose={close} title={t("setup.storage.manage")}>
      <Stack>
        {name && (
          <Button
            color="danger"
            variant="default"
            loading={remove.isPending}
            onClick={() => remove.mutate()}
          >
            {t("setup.storage.delete", { name })}
          </Button>
        )}
        {remove.error && <ErrorMessage error={remove.error} />}
        <RegisteredWorkspaces disabled={remove.isPending} />
      </Stack>
    </Modal>
  );
}
