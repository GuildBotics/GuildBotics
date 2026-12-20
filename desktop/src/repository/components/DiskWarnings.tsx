import { Group, Text } from "@mantine/core";
import { WorkspaceLink } from "../../ui/workspaceLinks";
import { TriangleAlert } from "lucide-react";
import { machineRows, useMachines } from "../machines";
import type { CiRunner, DiskSample } from "../api/types";
import { useT } from "../i18n";
import { useDiagnostics, useRunnerLabel } from "../query/hooks";

const GiB = 2 ** 30;
export function diskTone(d: DiskSample) {
  return d.available < 96 * GiB ? "danger" : d.available < 128 * GiB ? "warning" : undefined;
}
export function freeGiB(d: DiskSample) {
  return Math.floor((d.available / GiB) * 10) / 10;
}
export function DiskWarnings({ runners, repo }: { runners: CiRunner[]; repo?: string }) {
  const active = repo ? runners.filter((r) => r.disk_wait?.includes(repo)) : runners;
  return active.length ? <DiskBand active={active} waiting={!!repo} /> : null;
}
function DiskBand({ active, waiting }: { active: CiRunner[]; waiting: boolean }) {
  const t = useT();
  const label = useRunnerLabel();
  const machines = useMachines(30000);
  const names = new Map(
    machines.data
      ? machineRows(machines.data, active, label).map((row) => [row.runner?.name, row.name])
      : [],
  );
  return (
    <Group
      gap="sm"
      role="alert"
      aria-label={t(waiting ? "machineStatus.diskWait" : "machineStatus.diskTitle")}
      className="disk-warning-band"
    >
      {waiting && <Text size="sm">{t("machineStatus.diskWait")}</Text>}
      {active.map((r) => {
        const disk = r.machine?.disk;
        return (
          <Text key={r.name} size="xs">
            <TriangleAlert size={14} aria-hidden="true" />{" "}
            <WorkspaceLink to={"/machines#runner-" + encodeURIComponent(r.name)}>
              {names.get(r.name) ?? label(r.name)}
            </WorkspaceLink>{" "}
            {disk
              ? t(r.disk_paused ? "machineStatus.pauseDetail" : "machineStatus.low", {
                  free: freeGiB(disk),
                })
              : t("machineStatus.unknownPause")}
          </Text>
        );
      })}
    </Group>
  );
}
export function DiskWait({ repo }: { repo: string }) {
  const diagnostics = useDiagnostics();
  return <DiskWarnings runners={diagnostics.data?.runner?.runners ?? []} repo={repo} />;
}
