import { Disclosure } from "../ui/Disclosure";
import { Box, Button, Group, Modal, Stack, Text } from "@mantine/core";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { getRegisteredWorkspaces, request, unregisterWorkspace } from "../api/client";
import { ErrorMessage, Loading, StateBadge } from "../repository/components/common";
import { Header } from "../ui/Header";

export function RegisteredWorkspaces({ disabled }: { disabled: boolean }) {
  const { t } = useTranslation();
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [removing, setRemoving] = useState<string | null>(null);
  const locations = useQuery({
    queryKey: ["registered-workspaces"],
    queryFn: getRegisteredWorkspaces,
    enabled: open,
    retry: false,
  });
  const details = useQuery({
    queryKey: ["registered-details"],
    queryFn: () =>
      request<
        Record<string, { name: string; available: boolean; protected: "identity" | "active" | "" }>
      >("/device/workspaces/details"),
    enabled: open,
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
    <Disclosure
      onToggle={(e) => setOpen(e.currentTarget.open)}
      heading={t("setup.storage.advanced")}
    >
      <section aria-label={title}>
        <Header order={4} title={title} description={t("setup.registeredWorkspaces.body")} />
        {details.isError && <ErrorMessage error={details.error} retry={details.refetch} />}
        {locations.isPending ? (
          <Loading />
        ) : locations.isError ? (
          <ErrorMessage error={locations.error} retry={locations.refetch} />
        ) : locations.data.length === 0 ? (
          <div className="empty-row">{t("setup.registeredWorkspaces.empty")}</div>
        ) : (
          <Box role="list" aria-label={title} className="list">
            {locations.data.map((path) => {
              const info = details.isError ? undefined : details.data?.[path];
              const identity = info?.protected === "identity";
              return (
                <Group key={path} role="listitem" className="list-row" display="flex" wrap="nowrap">
                  <Stack gap={4} style={{ flex: 1, minWidth: 0, overflowWrap: "anywhere" }}>
                    <Text size="sm">{path}</Text>
                    <Text size="xs">
                      {info
                        ? identity
                          ? t("setup.storage.identity")
                          : info.name || t("setup.storage.unlinked")
                        : details.isPending
                          ? null
                          : t("setup.storage.unknown")}
                      {info && !info.available && " · " + t("setup.storage.missing")}
                    </Text>
                  </Stack>
                  {info?.protected === "active" && (
                    <StateBadge>{t("setup.registeredWorkspaces.active")}</StateBadge>
                  )}
                  {!identity && (
                    <Button
                      size="compact-xs"
                      variant="default"
                      color="danger"
                      disabled={disabled || remove.isPending || !info || !!info.protected}
                      onClick={() => {
                        remove.reset();
                        setRemoving(path);
                      }}
                      aria-label={t("setup.registeredWorkspaces.removePath", { path })}
                    >
                      {t("setup.registeredWorkspaces.remove")}
                    </Button>
                  )}
                </Group>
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
              <Button
                variant="default"
                disabled={remove.isPending}
                onClick={() => setRemoving(null)}
              >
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
    </Disclosure>
  );
}
