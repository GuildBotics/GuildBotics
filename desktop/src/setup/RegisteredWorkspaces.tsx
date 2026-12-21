import { Box, Button, Group, Modal, Stack, Text, Tooltip } from "@mantine/core";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  getRegisteredWorkspaces,
  request,
  getSelectedWorkspaceStatus,
  unregisterWorkspace,
} from "../api/client";
import { ErrorMessage, Loading, StateBadge } from "../repository/components/common";
import { Header } from "../ui/Header";

/** The workspaces the Hub keeps registered, each removable unless it is selected. */
export function RegisteredWorkspaces({ disabled }: { disabled: boolean }) {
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
  const details = useQuery({
    queryKey: ["registered-details"],
    queryFn: () =>
      request<Record<string, { name: string; available: boolean }>>("/device/workspaces/details"),
    retry: false,
  });
  const remove = useMutation({
    mutationFn: unregisterWorkspace,
    onSuccess: (paths) => {
      client.setQueryData(["registered-workspaces"], paths);
      setRemoving(null);
      void client.invalidateQueries({ queryKey: ["config"] });
      void client.invalidateQueries({ queryKey: ["registered-details"] });
      void client.invalidateQueries({ queryKey: ["agent-environment-status"] });
    },
  });
  const title = t("setup.registeredWorkspaces.title");
  return (
    <section aria-label={title}>
      <Header order={4} title={title} description={t("setup.registeredWorkspaces.body")} />
      {config.isPending || locations.isPending ? (
        <Loading />
      ) : config.isError ? (
        <ErrorMessage error={config.error} retry={config.refetch} />
      ) : locations.isError ? (
        <ErrorMessage error={locations.error} retry={locations.refetch} />
      ) : locations.data.length === 0 ? (
        <div className="empty-row">{t("setup.registeredWorkspaces.empty")}</div>
      ) : (
        <Box role="list" aria-label={title} className="list">
          {locations.data.map((path) => {
            const active = path === config.data.workspace;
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
                    <Text size="sm" className="setting-row-name setting-row-summary" tabIndex={0}>
                      {path}
                    </Text>
                  </Tooltip>
                  {details.data?.[path] && (
                    <Text size="xs">
                      {details.data[path].name || t("setup.storage.unlinked")}
                      {!details.data[path].available && " · " + t("setup.storage.missing")}
                    </Text>
                  )}
                  {active && <StateBadge>{t("setup.registeredWorkspaces.active")}</StateBadge>}
                  <Button
                    size="compact-xs"
                    variant="default"
                    color="danger"
                    disabled={disabled || remove.isPending || active}
                    onClick={() => {
                      remove.reset();
                      setRemoving(path);
                    }}
                    aria-label={t("setup.registeredWorkspaces.removePath", { path })}
                  >
                    {t("setup.registeredWorkspaces.remove")}
                  </Button>
                </Box>
              </div>
            );
          })}
        </Box>
      )}
      <Modal
        opened={removing !== null}
        onClose={() => !remove.isPending && setRemoving(null)}
        closeOnEscape={!remove.isPending}
        closeOnClickOutside={!remove.isPending}
        title={t("setup.registeredWorkspaces.remove")}
      >
        <Stack>
          <Text style={{ overflowWrap: "anywhere" }}>
            {t("setup.registeredWorkspaces.confirm", { path: removing })}
          </Text>
          {remove.error && <ErrorMessage error={remove.error} />}
          <Group justify="flex-end">
            <Button variant="default" disabled={remove.isPending} onClick={() => setRemoving(null)}>
              {t("setup.registeredWorkspaces.cancel")}
            </Button>
            <Button
              color="danger"
              loading={remove.isPending}
              onClick={() => removing && remove.mutate(removing)}
            >
              {t("setup.registeredWorkspaces.confirmLabel")}
            </Button>
          </Group>
        </Stack>
      </Modal>
    </section>
  );
}
