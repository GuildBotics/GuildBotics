import { Button, Card, Checkbox, Code, Group, Stack, Text } from "@mantine/core";
import { useMutation, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { request } from "../../../api/client";
import { Header } from "../../../ui/Header";
import { useT } from "../../i18n";
import { CopyButton, ErrorMessage, Loading, Time } from "../../components/common";
import { useConfirmation } from "../../components/Confirmation";

const roles = ["owner", "member", "runner"] as const;
type Role = (typeof roles)[number];
type Machine = {
  id: string;
  name: string;
  roles: Role[] | null;
  last_seen: string;
  paused_at?: string;
};
type Pending = Machine & { code: string };
type View = {
  machines: Machine[];
  pending: Pending[];
  fingerprint: string;
  host: string;
  port: string;
};
type Change = {
  action: "approve" | "reject" | "disconnect" | "resume";
  id: string;
  roles?: Role[];
};

function Approval({
  item,
  save,
  busy,
}: {
  item: Pending;
  save: (c: Change) => void;
  busy: boolean;
}) {
  const t = useT();
  const [selected, setSelected] = useState<Role[]>(item.roles ?? []);
  return (
    <Card withBorder>
      <Stack gap="sm">
        <Group>
          <Text fw={600}>{item.name}</Text>
          <Code>{item.code}</Code>
        </Group>
        {roles.map((role) => (
          <Checkbox
            key={role}
            label={t(`machines.${role}`)}
            description={t(`machines.${role}Help`)}
            checked={selected.includes(role)}
            disabled={busy}
            onChange={(e) =>
              setSelected(
                e.currentTarget.checked ? [...selected, role] : selected.filter((v) => v !== role),
              )
            }
          />
        ))}
        {selected.includes("owner") && selected.includes("member") && (
          <Text size="sm" c="var(--color-danger-text)" role="alert">
            {t("machines.warning")}
          </Text>
        )}
        <Group>
          <Button
            disabled={busy || !selected.length}
            onClick={() => save({ action: "approve", id: item.code, roles: selected })}
          >
            {t("machines.approve")}
          </Button>
          <Button
            variant="default"
            disabled={busy}
            onClick={() => save({ action: "reject", id: item.code })}
          >
            {t("machines.reject")}
          </Button>
        </Group>
      </Stack>
    </Card>
  );
}

export function Machines() {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const view = useQuery({
    queryKey: ["machines"],
    queryFn: () => request<View>("/machines"),
    refetchInterval: 3000,
  });
  const save = useMutation({
    mutationFn: (body: Change) => request<View>("/machines", { method: "POST", body }),
    onSuccess: async () => {
      await view.refetch();
    },
  });
  if (view.isPending) return <Loading />;
  if (view.isError) return <ErrorMessage error={view.error} />;
  const { host, port, fingerprint, pending, machines } = view.data;
  return (
    <Card p="lg">
      <Stack gap="md">
        {dialog}
        <Header order={3} title={t("machines.title")} description={t("machines.check")} />
        <Text size="sm">
          {t("machines.fingerprint")} <Code>{fingerprint || "—"}</Code>
        </Text>
        {["sh scripts/hub-forward.sh", "powershell -File scripts/hub-forward.ps1"].map((script) => {
          const command = script.startsWith("sh ")
            ? `${script} join --hub ${host} --port ${port}`
            : `${script} -Action join -Hub ${host} -Port ${port}`;
          return (
            <Group key={script} gap="xs">
              <Code>{command}</Code>
              <CopyButton value={command} />
            </Group>
          );
        })}
        {save.isError && <ErrorMessage error={save.error} />}
        <Header order={4} title={t("machines.pending")} />
        {!pending.length && (
          <Text size="sm" c="dimmed">
            {t("machines.none")}
          </Text>
        )}
        {pending.map((item) => (
          <Approval key={item.id} item={item} save={save.mutate} busy={save.isPending} />
        ))}
        <Header order={4} title={t("machines.registered")} />
        {!machines.length && (
          <Text size="sm" c="dimmed">
            {t("machines.none")}
          </Text>
        )}
        {machines.map((m) => (
          <Card key={m.id} withBorder>
            <Stack gap="xs">
              {m.paused_at && (
                <Stack gap={4}>
                  <Text fw={600}>
                    {t("machines.backup")} <Time value={m.paused_at} />
                  </Text>
                  <Text size="sm">{t("machines.paused")}</Text>
                </Stack>
              )}
              <Group justify="space-between">
                <Stack gap={4}>
                  <Text fw={600}>{m.name}</Text>
                  <Text size="sm">{m.roles?.map((role) => t(`machines.${role}`)).join(" / ")}</Text>
                  <Text size="sm">
                    {t("machines.seen")} <Time value={m.last_seen} />
                  </Text>
                </Stack>
                <Group>
                  {m.paused_at && (
                    <Button
                      disabled={save.isPending}
                      onClick={() => save.mutate({ action: "resume", id: m.id })}
                    >
                      {t("machines.resume")}
                    </Button>
                  )}
                  <Button
                    disabled={save.isPending}
                    variant="default"
                    color="danger"
                    onClick={() =>
                      ask({
                        danger: true,
                        label: t("machines.disconnect"),
                        message: t("machines.confirm", { name: m.name }),
                        onConfirm: () => save.mutate({ action: "disconnect", id: m.id }),
                      })
                    }
                  >
                    {t("machines.disconnect")}
                  </Button>
                </Group>
              </Group>
            </Stack>
          </Card>
        ))}
      </Stack>
    </Card>
  );
}
