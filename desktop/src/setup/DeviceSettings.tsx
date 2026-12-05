import { StateBadge } from "../repository/components/common";
import { Alert, Button, Card, Code, CopyButton, Group, Modal, Stack, Text } from "@mantine/core";
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { getConfigStatus, getRegisteredWorkspaces, unregisterWorkspace } from "../api/client";
import { Header } from "../ui/Header";
import { ServerMachineBadge } from "../serverMachine";
import { getGitConfig } from "./providers/branvil/api";

/**
 * Settings that belong to this machine rather than to a workspace, so nothing
 * here waits for one to be selected.
 */
export function DeviceSettings({ gitAvailable = false }: { gitAvailable?: boolean }) {
  const { t } = useTranslation();
  return (
    <Stack gap="md">
      <Header
        order={3}
        grow
        title={t("setup.device.title")}
        badge={<ServerMachineBadge />}
        description={t("setup.device.subtitle")}
      />
      <Card withBorder radius="md" p="md">
        <Stack gap="sm">
          <Header order={4} grow title={t("setup.device.clientTitle")} />
          <Text size="sm">{t("setup.device.clientBody")}</Text>
          <Group>
            <Button
              variant="default"
              component="a"
              href="/-/guildbotics/api/clients/x86_64-pc-windows-gnu/binary"
              download="guildbotics.exe"
            >
              {t("setup.device.clientDownload")}
            </Button>
            <Button
              variant="default"
              component="a"
              href="/-/guildbotics/api/clients/x86_64-unknown-linux-gnu/binary"
              download="guildbotics"
            >
              {t("setup.device.linuxClientDownload")}
            </Button>
          </Group>
        </Stack>
      </Card>
      <RegisteredWorkspacesCard />
      {gitAvailable && <GitConfig />}
    </Stack>
  );
}

function GitConfig() {
  const { t } = useTranslation();
  const config = useQuery({ queryKey: ["git-config"], queryFn: getGitConfig }).data?.git_config;
  if (!config) {
    return null;
  }
  return (
    <Card withBorder radius="md" p="md">
      <Stack gap="sm">
        <Header order={4} grow title={t("setup.device.git.title")} />
        <Text size="xs" c="dimmed">
          {t("setup.device.git.hint")}
        </Text>
        <Code block aria-label={t("setup.device.git.title")}>
          {config}
        </Code>
        <Group>
          <CopyButton value={config}>
            {({ copied, copy }) => (
              <Button size="compact-sm" variant="default" onClick={copy}>
                {t(copied ? "setup.device.git.copied" : "setup.device.git.copy")}
              </Button>
            )}
          </CopyButton>
        </Group>
      </Stack>
    </Card>
  );
}

function RegisteredWorkspacesCard() {
  const { t } = useTranslation();
  const client = useQueryClient();
  const config = useQuery({ queryKey: ["config"], queryFn: getConfigStatus });
  const [removing, setRemoving] = useState<string | null>(null);
  const locations = useQuery({
    queryKey: ["registered-workspaces"],
    queryFn: getRegisteredWorkspaces,
  });
  const remove = useMutation({
    mutationFn: unregisterWorkspace,
    onSuccess: (paths) => {
      client.setQueryData(["registered-workspaces"], paths);
      setRemoving(null);
      void client.invalidateQueries({ queryKey: ["agent-environment-status"] });
    },
  });
  const error = locations.error;
  return (
    <Card withBorder radius="md" p="md">
      <Stack gap="sm">
        <Header order={4} grow title={t("setup.device.registeredWorkspaces.title")} />
        <Text size="sm" c="dimmed">
          {t("setup.device.registeredWorkspaces.body")}
        </Text>
        {error ? <Alert color="danger">{error.message}</Alert> : null}
        {locations.data?.length === 0 ? (
          <Text size="sm">{t("setup.device.registeredWorkspaces.empty")}</Text>
        ) : null}
        {locations.data?.map((path) => (
          <Group key={path} justify="space-between">
            <Code style={{ overflowWrap: "anywhere" }}>{path}</Code>
            {path === config.data?.workspace ? (
              <StateBadge>{t("setup.device.registeredWorkspaces.active")}</StateBadge>
            ) : null}
            <Button
              size="xs"
              variant="default"
              color="danger"
              loading={remove.isPending && remove.variables === path}
              disabled={
                remove.isPending ||
                config.isPending ||
                config.isError ||
                path === config.data?.workspace
              }
              onClick={() => {
                remove.reset();
                setRemoving(path);
              }}
              aria-label={t("setup.device.registeredWorkspaces.remove", { path })}
            >
              {t("setup.device.registeredWorkspaces.removeLabel")}
            </Button>
          </Group>
        ))}
        <Modal
          opened={removing !== null}
          onClose={() => !remove.isPending && setRemoving(null)}
          closeOnEscape={!remove.isPending}
          closeOnClickOutside={!remove.isPending}
          title={t("setup.device.registeredWorkspaces.removeLabel")}
        >
          <Stack>
            <Text>{t("setup.device.registeredWorkspaces.confirm", { path: removing })}</Text>
            {remove.error ? <Alert color="danger">{remove.error.message}</Alert> : null}
            <Group justify="flex-end">
              <Button
                variant="default"
                disabled={remove.isPending}
                onClick={() => setRemoving(null)}
              >
                {t("setup.device.registeredWorkspaces.cancel")}
              </Button>
              <Button
                color="danger"
                loading={remove.isPending}
                onClick={() => removing && remove.mutate(removing)}
              >
                {t("setup.device.registeredWorkspaces.confirmLabel")}
              </Button>
            </Group>
          </Stack>
        </Modal>
      </Stack>
    </Card>
  );
}
