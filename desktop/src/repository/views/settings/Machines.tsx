import { TextInput, Button, Card, Checkbox, Code, Group, Stack, Text } from "@mantine/core";
import { useMutation, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { request } from "../../../api/client";
import { Header } from "../../../ui/Header";
import { useT } from "../../i18n";
import { CopyButton, ErrorMessage, Loading, Time } from "../../components/common";
import { useConfirmation } from "../../components/Confirmation";

const roles = ["owner", "member", "runner", "backup"] as const;
export type Role = (typeof roles)[number];
type Machine = {
  id: string;
  name: string;
  roles: Role[] | null;
  last_seen: string;
  /** The CI runner the machine joins as, when it has the runner role. */
  runner?: string;
  backup_state?: {
    Since: string;
    Light: string;
    Full: string;
    Failed: string;
    Reason: "" | "stream" | "write" | "create" | "late";
    Destination: { Path: string; Light: number; Full: number };
  };
  paused_at?: string;
};
type Pending = Machine & { code: string };
type Schedule = { Minutes: number; Daily: string };
export type MachinesView = {
  schedule: Schedule;
  machines: Machine[];
  pending: Pending[];
  fingerprint: string;
  host: string;
  port: string;
  /** The Hub's own machine and the runner it runs. */
  hub: { name: string; runner: string };
};
type Change = {
  schedule?: Schedule;
  action: "schedule" | "approve" | "reject" | "disconnect" | "resume";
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

function BackupStatus({ machine }: { machine: Machine }) {
  const t = useT();
  const b = machine.backup_state;
  if (!b) return null;
  const light = b.Light.startsWith("0001") ? null : b.Light;
  const full = b.Full.startsWith("0001") ? null : b.Full;
  const d = b.Destination;
  return (
    <Stack gap={4}>
      {d.Path && (
        <Text size="sm" style={{ overflowWrap: "anywhere" }}>
          {t("machines.destination")} <Code>{d.Path}</Code>
        </Text>
      )}
      {(["light", "full"] as const).map((kind) => (
        <Text key={kind} size="sm">
          {t(`machines.${kind}`)}{" "}
          {(kind === "light" ? light : full) ? (
            <Time value={kind === "light" ? light : full} />
          ) : (
            "—"
          )}{" "}
          {d.Path && t("machines.keep", { count: kind === "light" ? d.Light : d.Full })}
        </Text>
      ))}
      {b.Reason && b.Reason !== "late" ? (
        <Text size="sm" role="alert" c="var(--color-danger-text)">
          {t(`machines.${b.Reason}`)} <Time value={b.Failed} />
        </Text>
      ) : (
        b.Reason === "late" && (
          <Text role="alert" size="sm" c="var(--color-danger-text)">
            {t("machines.late")}
          </Text>
        )
      )}
    </Stack>
  );
}
export function Machines() {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const view = useQuery({
    queryKey: ["machines"],
    queryFn: () => request<MachinesView>("/machines"),
    refetchInterval: 3000,
  });
  const save = useMutation({
    mutationFn: (body: Change) => request<MachinesView>("/machines", { method: "POST", body }),
    onSuccess: async () => {
      await view.refetch();
    },
  });
  if (view.isPending) return <Loading />;
  if (view.isError) return <ErrorMessage error={view.error} />;
  const { host, port, fingerprint, pending, machines, schedule } = view.data;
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
        <Header order={4} title={t("machines.schedule")} />
        <form
          key={schedule.Minutes + schedule.Daily}
          onSubmit={(event) => {
            event.preventDefault();
            const data = new FormData(event.currentTarget);
            save.mutate({
              action: "schedule",
              id: "",
              schedule: { Minutes: Number(data.get("minutes")), Daily: String(data.get("daily")) },
            });
          }}
        >
          <Group align="end" gap="sm">
            <TextInput
              required
              type="number"
              name="minutes"
              label={t("machines.minutes")}
              min={1}
              max={1440}
              defaultValue={schedule.Minutes}
            />
            <TextInput
              required
              type="time"
              name="daily"
              label={t("machines.daily")}
              defaultValue={schedule.Daily}
            />
            <Button type="submit" loading={save.isPending}>
              {t("machines.save")}
            </Button>
          </Group>
        </form>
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
                    {t("machines.taken")} <Time value={m.paused_at} />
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
              <BackupStatus machine={m} />
            </Stack>
          </Card>
        ))}
      </Stack>
    </Card>
  );
}
