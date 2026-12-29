import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { request } from "../api/client";
import type { CiRunner } from "./api/types";
import { keys } from "./query/keys";

export const ROLES = ["owner", "member", "runner", "backup"] as const;
export type Role = (typeof ROLES)[number];
export type Machine = {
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
  /** Restored from a backup and not resumed yet: it joins as no runner. */
  paused_at?: string;
};
export type Pending = Machine & { code: string };
export type Schedule = { Minutes: number; Daily: string };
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

/** One machine with the runner on it: the Hub, a registered machine, or a runner of neither. */
export type MachineRow = {
  /** Names the row in the link that opens its settings. */
  key: string;
  name: string;
  hub: boolean;
  roles: Role[];
  machine?: Machine;
  runner?: CiRunner;
};

/** The Hub first, then the registered machines, then the runners no machine joins as. */
export function machineRows(
  { hub, machines }: MachinesView,
  runners: CiRunner[],
  label: (runner: string) => string,
): MachineRow[] {
  const byName = new Map(runners.map((runner) => [runner.name, runner]));
  const named = (runner: string | undefined, fallback: string) =>
    runner && label(runner) !== runner ? label(runner) : fallback;
  const take = (name: string | undefined) => {
    const runner = name ? byName.get(name) : undefined;
    if (runner) byName.delete(runner.name);
    return runner;
  };
  return [
    {
      key: hub.runner,
      name: named(hub.runner, hub.name),
      hub: true,
      roles: [],
      runner: take(hub.runner),
    },
    ...machines.map((machine) => ({
      key: machine.id,
      name: named(machine.runner, machine.name),
      hub: false,
      roles: machine.roles ?? [],
      machine,
      runner: take(machine.runner),
    })),
    ...[...byName.values()].map((runner) => ({
      key: runner.name,
      name: label(runner.name),
      hub: false,
      roles: ["runner" as const],
      runner,
    })),
  ];
}

const MACHINES = ["machines"];

export const useMachines = (refetchInterval: number, enabled = true) =>
  useQuery({
    enabled,
    queryKey: MACHINES,
    queryFn: () => request<MachinesView>("/machines"),
    refetchInterval,
  });

/** A change answers the new view; the runners follow the machines. */
export function useMachineChange() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (body: {
      action: "schedule" | "approve" | "reject" | "disconnect" | "resume";
      id: string;
      schedule?: Schedule;
      roles?: Role[];
    }) => request<MachinesView>("/machines", { method: "POST", body }),
    onSuccess: async (view) => {
      await client.cancelQueries({ queryKey: MACHINES });
      client.setQueryData(MACHINES, view);
      void client.invalidateQueries({ queryKey: keys.ci() });
    },
  });
}
