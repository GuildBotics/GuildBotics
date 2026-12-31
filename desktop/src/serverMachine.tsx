import { Tooltip } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { Server } from "lucide-react";
import { useTranslation } from "react-i18next";

import { StateBadge } from "./repository/components/common";
import { HUB_MACHINE } from "./cliAgent";
import { useMemberLookup, useSession } from "./repository/query/hooks";
import { getServerMachine } from "./api/client";

export function useServerMachine() {
  return useQuery({ queryKey: ["server-machine"], queryFn: getServerMachine }).data;
}

/** The name of the machine the Hub runs on. */
export function useServerMachineName(): string | undefined {
  const owner = useSession().data?.me.kind === "owner";
  const runner = useMemberLookup(owner)(HUB_MACHINE);
  const host = useServerMachine()?.machine_name;
  return runner?.kind === "runner" && runner.display_name.trim() ? runner.display_name : host;
}

/** The server machine as a text names it: its name, or a word for it until that is known. */
export function useServerMachineLabel(): string {
  const { t } = useTranslation();
  return useServerMachineName() || t("app.serverMachine.fallback");
}

/** A hint for a path field: the path names a file of the server machine. */
export function useServerPathHint(): string {
  const { t } = useTranslation();
  return t("app.serverMachine.pathHint", { machine: useServerMachineLabel() });
}

/** The Hub's machine name, beside a heading about the Hub. */
export function ServerMachineBadge() {
  const { t } = useTranslation();
  const machine = useServerMachineName();
  if (!machine) {
    return null;
  }
  const label = t("app.serverMachine.tooltip", { machine });
  return (
    <Tooltip label={label}>
      <span aria-label={label}>
        <StateBadge leftSection={<Server size={12} />}>{machine}</StateBadge>
      </span>
    </Tooltip>
  );
}
