import { Disclosure } from "../ui/Disclosure";
import {
  ActionIcon,
  Menu,
  Button,
  Card,
  Group,
  Modal,
  Stack,
  Text,
  TextInput,
} from "@mantine/core";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { getSelectedWorkspaceStatus, request, type ConfigStatus } from "../api/client";
import { ErrorMessage, StateBadge } from "../repository/components/common";
import { Ellipsis } from "lucide-react";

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
  const [to, setTo] = useState<string | null>(null);
  const [confirm, setConfirm] = useState(false);
  const move = useMutation({
    mutationFn: () =>
      request("/workspace/storage", { method: "POST", body: { action: "move", name, from, to } }),
    onSuccess: () => window.location.reload(),
  });
  return (
    <Card p="lg">
      <Disclosure heading={t("setup.storage.advanced")}>
        <Stack mt="md">
          <Group wrap="nowrap">
            <Stack gap={4} style={{ flex: 1, minWidth: 0 }}>
              <Text size="sm" fw={500}>
                {t("setup.storage.location")}
              </Text>
              <Text size="sm" style={{ overflowWrap: "anywhere" }}>
                {from}
              </Text>
            </Stack>
            {to === null && (
              <Button variant="default" onClick={() => setTo(from)}>
                {t("setup.storage.change")}
              </Button>
            )}
          </Group>
          {to !== null && (
            <>
              <TextInput
                autoFocus
                label={t("setup.storage.destination")}
                value={to}
                onChange={(e) => setTo(e.currentTarget.value)}
              />
              <Group justify="flex-end">
                <Button variant="default" onClick={() => setTo(null)}>
                  {t("setup.registeredWorkspaces.cancel")}
                </Button>
                <Button
                  variant="default"
                  disabled={!to.trim() || to === from}
                  onClick={() => {
                    move.reset();
                    setConfirm(true);
                  }}
                >
                  {t("setup.storage.submit")}
                </Button>
              </Group>
            </>
          )}
        </Stack>
      </Disclosure>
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
              {t("setup.storage.submit")}
            </Button>
          </Group>
        </Stack>
      </Modal>
    </Card>
  );
}

export function ManageStorage({
  names,
  create,
  close,
}: {
  names: string[];
  create: () => void;
  close: () => void;
}) {
  const { t } = useTranslation();
  const selected = useQuery({
    queryKey: ["selected-workspace-config"],
    queryFn: getSelectedWorkspaceStatus,
  });
  const remove = useMutation({
    mutationFn: async (name: string) => {
      const status = await request<ConfigStatus>("/config/status", { workspace: { name } });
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
        workspace: { name },
        body: { action: "delete", name, from: status.workspace ?? "" },
      });
      window.location.assign("/");
    },
  });
  return (
    <Modal opened size="lg" onClose={close} title={t("setup.storage.manage")}>
      <Stack>
        {selected.error && <ErrorMessage error={selected.error} retry={selected.refetch} />}
        <div className="list" role="list">
          {names.map((name) => (
            <Group className="list-row" display="flex" role="listitem" key={name} wrap="nowrap">
              <Text size="sm" style={{ flex: 1, overflowWrap: "anywhere" }}>
                {name}
              </Text>
              {selected.data?.workspace_name === name && (
                <StateBadge>{t("setup.registeredWorkspaces.active")}</StateBadge>
              )}
              <Menu position="bottom-end">
                <Menu.Target>
                  <ActionIcon
                    variant="subtle"
                    aria-label={t("setup.storage.actions", { name })}
                    disabled={remove.isPending}
                  >
                    <Ellipsis size={16} />
                  </ActionIcon>
                </Menu.Target>
                <Menu.Dropdown>
                  <Menu.Item color="danger" onClick={() => remove.mutate(name)}>
                    {t("setup.storage.delete", { name })}
                  </Menu.Item>
                </Menu.Dropdown>
              </Menu>
            </Group>
          ))}
        </div>
        {remove.error && <ErrorMessage error={remove.error} />}
        <Button variant="default" style={{ alignSelf: "flex-start" }} onClick={create}>
          {t("setup.storage.create")}
        </Button>
      </Stack>
    </Modal>
  );
}
