import { ErrorMessage, Loading, Refusal, StateBadge } from "../repository/components/common";
import {
  Box,
  Button,
  Card,
  Code,
  CopyButton,
  Group,
  Modal,
  Stack,
  Text,
  Tooltip,
} from "@mantine/core";
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import {
  getSelectedWorkspaceStatus,
  getRegisteredWorkspaces,
  unregisterWorkspace,
} from "../api/client";
import { Header } from "../ui/Header";
import { ServerMachineBadge } from "../serverMachine";
import { getGitConfig } from "./providers/branvil/api";

/**
 * Settings that belong to this machine rather than to a workspace, so nothing
 * here waits for one to be selected.
 */
export function DeviceSettings({
  gitAvailable = false,
  switching = false,
  switchError = false,
  onSelect,
}: {
  gitAvailable?: boolean;
  switching?: boolean;
  switchError?: boolean;
  onSelect(path: string): void;
}) {
  const { t } = useTranslation();
  return (
    <Card p="lg">
      <Stack gap="md">
        <Header
          order={3}
          grow
          title={t("setup.device.title")}
          badge={<ServerMachineBadge />}
          description={t("setup.device.subtitle")}
        />
        <Card p="lg">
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
              <Button
                variant="default"
                component="a"
                href="/-/guildbotics/api/clients/aarch64-apple-darwin/binary"
                download="guildbotics"
              >
                {t("setup.device.macClientDownload")}
              </Button>
            </Group>
          </Stack>
        </Card>
        <RegisteredWorkspacesCard
          switching={switching}
          switchError={switchError}
          onSelect={onSelect}
        />
        {gitAvailable && <GitConfig />}
      </Stack>
    </Card>
  );
}

function GitConfig() {
  const { t } = useTranslation();
  const query = useQuery({ queryKey: ["git-config"], queryFn: getGitConfig, retry: false });
  const config = query.data?.git_config;
  return (
    <Card p="lg">
      <Stack gap="sm">
        <Header order={4} grow title={t("setup.device.git.title")} />
        <Text size="xs" c="dimmed">
          {t("setup.device.git.hint")}
        </Text>
        {query.isPending ? (
          <Loading />
        ) : query.isError ? (
          <ErrorMessage error={query.error} />
        ) : config ? (
          <>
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
          </>
        ) : (
          <Text size="sm" c="dimmed">
            {t("setup.device.git.empty")}
          </Text>
        )}
      </Stack>
    </Card>
  );
}

function RegisteredWorkspacesCard({
  switching,
  switchError,
  onSelect,
}: {
  switching: boolean;
  switchError: boolean;
  onSelect(path: string): void;
}) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const config = useQuery({
    queryKey: ["selected-workspace-config"],
    queryFn: getSelectedWorkspaceStatus,
    retry: false,
  });
  const [removing, setRemoving] = useState<string | null>(null);
  const locations = useQuery({
    queryKey: ["registered-workspaces"],
    queryFn: getRegisteredWorkspaces,
    retry: false,
  });
  const remove = useMutation({
    mutationFn: unregisterWorkspace,
    onSuccess: (paths) => {
      client.setQueryData(["registered-workspaces"], paths);
      setRemoving(null);
      void client.invalidateQueries({ queryKey: ["agent-environment-status"] });
    },
  });
  const title = t("setup.device.registeredWorkspaces.title");
  return (
    <Card p="lg" id="registered-workspaces">
      <Stack gap="sm">
        <Header
          order={4}
          grow
          title={title}
          description={t("setup.device.registeredWorkspaces.body")}
        />
        {(switching || config.isPending || locations.isPending) && <Loading />}
        {switchError && <Refusal>{t("setup.workspaceSwitchError")}</Refusal>}
        {config.isError && <ErrorMessage error={config.error} />}
        {locations.isError ? (
          <ErrorMessage error={locations.error} />
        ) : locations.data?.length === 0 ? (
          <Text size="sm" c="dimmed">
            {t("setup.device.registeredWorkspaces.empty")}
          </Text>
        ) : (
          locations.data && (
            <Box role="list" aria-label={title} className="list">
              {locations.data.map((path) => {
                const active = path === config.data?.workspace;
                const disabled =
                  switching || remove.isPending || config.isPending || config.isError || active;
                return (
                  <div key={path} role="listitem" className="list-row">
                    <Box className="setting-row" miw={0}>
                      <Tooltip
                        label={path}
                        multiline
                        maw={420}
                        styles={{ tooltip: { overflowWrap: "anywhere" } }}
                        events={{ hover: true, focus: true, touch: true }}
                      >
                        <Text
                          size="sm"
                          className="setting-row-name setting-row-summary"
                          tabIndex={0}
                        >
                          {path}
                        </Text>
                      </Tooltip>
                      <Group gap="xxs" wrap="nowrap">
                        {active ? (
                          <StateBadge>{t("setup.device.registeredWorkspaces.active")}</StateBadge>
                        ) : (
                          <Button
                            size="compact-xs"
                            variant="default"
                            disabled={disabled}
                            onClick={() => onSelect(path)}
                            aria-label={t("setup.device.registeredWorkspaces.select", { path })}
                          >
                            {t("setup.device.registeredWorkspaces.selectLabel")}
                          </Button>
                        )}
                        <Button
                          size="compact-xs"
                          variant="default"
                          color="danger"
                          disabled={disabled}
                          onClick={() => {
                            remove.reset();
                            setRemoving(path);
                          }}
                          aria-label={t("setup.device.registeredWorkspaces.remove", { path })}
                        >
                          {t("setup.device.registeredWorkspaces.removeAction")}
                        </Button>
                      </Group>
                    </Box>
                  </div>
                );
              })}
            </Box>
          )
        )}
        <Modal
          opened={removing !== null}
          onClose={() => !remove.isPending && setRemoving(null)}
          closeOnEscape={!remove.isPending}
          closeOnClickOutside={!remove.isPending}
          title={t("setup.device.registeredWorkspaces.removeLabel")}
        >
          <Stack>
            <Text style={{ overflowWrap: "anywhere" }}>
              {t("setup.device.registeredWorkspaces.confirm", { path: removing })}
            </Text>
            {remove.error && <ErrorMessage error={remove.error} />}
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
