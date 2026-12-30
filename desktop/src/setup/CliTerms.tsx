import { Anchor, Button, Checkbox, Switch, Group, List, Modal, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import {
  type CliTerms as Terms,
  type CliTermsRoute,
  type EnvironmentToolStatus,
  getAgentEnvironmentStatus,
  selectCliAgent,
} from "../api/client";
import {
  cliToolOffers,
  environmentBuildable,
  HUB_MACHINE,
  startEnvironmentBuild,
} from "../cliAgent";
import { ErrorMessage, StateBadge, type Tone } from "../repository/components/common";
import { useT } from "../repository/i18n";
import { machineRows, useMachines } from "../repository/machines";
import { useCiSettings, useRunnerLabel } from "../repository/query/hooks";
import { useServerMachineLabel } from "../serverMachine";
import { Heading } from "../ui/Header";
import { MarkdownView } from "../ui/MarkdownView";
import { Guidance } from "./Guidance";

const STATUS_TONES: Record<CliTermsRoute["status"], Tone> = {
  confirmed: "success",
  conditional: "warning",
  contract: "info",
  uncertain: "warning",
  prohibited: "danger",
};

const MACHINES_REFRESH_MS = 30000;

/** The judgment of each use with its grounds. Nothing of it is asked. */
function Routes({ terms }: { terms: Terms }) {
  return (
    <>
      <Heading order={5}>{terms.routes_heading}</Heading>
      {terms.routes.map((route) => (
        <Stack key={route.use} gap="xs" component="section" aria-label={route.name}>
          <Group gap="xs">
            <Heading order={6}>{route.name}</Heading>
            <StateBadge tone={STATUS_TONES[route.status]}>{route.status_text}</StateBadge>
            <StateBadge tone={route.offer === "withheld" ? "warning" : "neutral"}>
              {route.offer_text}
            </StateBadge>
          </Group>
          <Text size="xs" c="dimmed">
            {route.about}
          </Text>
          {route.notes.map((note) => (
            <div key={note.heading}>
              <Text size="sm" fw={600}>
                {note.heading}
              </Text>
              <Text size="sm">{note.text}</Text>
            </div>
          ))}
          <List size="xs">
            {route.sources.map((source) => (
              <List.Item key={source.label}>
                <Anchor href={source.url} target="_blank" rel="noopener noreferrer" size="xs">
                  {source.label}
                </Anchor>
                {source.unread && ` (${terms.unread})`}
              </List.Item>
            ))}
          </List>
        </Stack>
      ))}
    </>
  );
}

/** The machines a tool can be downloaded to: the Hub, every runner, and those already chosen. */
function useToolMachines(chosen: string[]) {
  const label = useRunnerLabel();
  const hub = useServerMachineLabel();
  const machines = useMachines(MACHINES_REFRESH_MS);
  const ci = useCiSettings();
  const rows = machines.data
    ? machineRows(machines.data, ci.data?.runner.runners ?? [], label)
    : [];
  const names = new Map([[HUB_MACHINE, hub]]);
  const enabled = new Map<string, boolean>();
  for (const row of rows) {
    const runner = row.runner?.name ?? row.machine?.runner;
    if (runner && !row.hub) names.set(runner, row.name);
    if (row.runner) enabled.set(row.runner.name, row.runner.member_runs_enabled);
  }
  for (const runner of chosen) if (!names.has(runner)) names.set(runner, label(runner));
  return [...names].map(([value, name]) => ({ value, label: name, enabled: enabled.get(value) }));
}

/** The choice under the terms above it, saved as a whole. */
function useSelection(tool: EnvironmentToolStatus, terms: Terms, onSaved: () => void) {
  const queryClient = useQueryClient();
  const [machines, setMachines] = useState(tool.selection.machines);
  const [readers, setReaders] = useState(tool.selection.usage_machines ?? [HUB_MACHINE]);
  const save = useMutation({
    mutationFn: () =>
      selectCliAgent(tool.name, {
        judgment: terms.judgment,
        method: terms.method,
        login: terms.needs_hub && machines.includes(HUB_MACHINE),
        machines: cliToolOffers(terms, "install") ? machines : [],
        usage_machines:
          tool.name === "claude" && cliToolOffers(terms, "install")
            ? machines.filter((m) => readers.includes(m))
            : undefined,
      }),
    onSuccess: async () => {
      queryClient.removeQueries({ queryKey: ["cli-agent-usage", tool.name] });
      onSaved();
      const status = await getAgentEnvironmentStatus();
      queryClient.setQueryData(["agent-environment-status"], status);
      if (environmentBuildable(status)) await startEnvironmentBuild(queryClient);
      await queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
    },
    // The terms may have changed meanwhile: show the ones to choose under now.
    onError: () => queryClient.invalidateQueries({ queryKey: ["agent-environment-status"] }),
  });
  return { machines, setMachines, readers, setReaders, save };
}

function TermsDialog({
  tool,
  terms,
  title,
  onClose,
}: {
  tool: EnvironmentToolStatus;
  terms: Terms;
  title: string;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { machines, setMachines, readers, setReaders, save } = useSelection(tool, terms, onClose);
  const machineText = useT();
  const toolMachines = useToolMachines(tool.selection.machines);
  const hub = machines.includes(HUB_MACHINE);
  // Clearing what was chosen stops the tool.
  const stops = tool.selection.machines.length > 0 && machines.length === 0;
  const help = stops ? "selectHelpStop" : terms.needs_hub ? "selectHelpHub" : "selectHelpOwn";
  return (
    <Modal
      opened
      onClose={onClose}
      title={title}
      size="xl"
      closeButtonProps={{ "aria-label": t("setup.intelligence.environment.termsClose") }}
    >
      <Stack>
        <MarkdownView source={terms.common} />
        <Heading order={5}>{terms.title}</Heading>
        <Guidance
          basic={terms.basic}
          details={terms.details}
          checked={terms.checked}
          links={terms.links}
        >
          <Routes terms={terms} />
        </Guidance>
        {cliToolOffers(terms, "install") && (
          <Checkbox.Group
            label={t("setup.intelligence.environment.selectMachines")}
            description={t("setup.intelligence.environment.selectHint")}
            value={machines}
            onChange={(chosen) =>
              setMachines(terms.needs_hub && !chosen.includes(HUB_MACHINE) ? [] : chosen)
            }
          >
            <Stack gap="xs" mt="xs">
              {toolMachines.map((machine) => (
                <Group key={machine.value} justify="space-between" align="flex-start">
                  <Checkbox
                    flex={1}
                    value={machine.value}
                    label={machine.label}
                    description={
                      terms.needs_hub && machine.value === HUB_MACHINE
                        ? t("setup.intelligence.environment.hubRequired")
                        : machine.enabled === undefined
                          ? undefined
                          : machine.enabled
                            ? machineText("machines.runsOn")
                            : t("setup.intelligence.environment.machineOff", {
                                state: machineText("machines.runsOff"),
                              })
                    }
                    disabled={
                      save.isPending || (terms.needs_hub && machine.value !== HUB_MACHINE && !hub)
                    }
                  />
                  {tool.name === "claude" && (
                    <Switch
                      label={t("setup.intelligence.environment.readUsage")}
                      aria-label={t("setup.intelligence.environment.readUsageOn", {
                        machine: machine.label,
                      })}
                      disabled={save.isPending || !machines.includes(machine.value)}
                      checked={machines.includes(machine.value) && readers.includes(machine.value)}
                      onChange={() =>
                        setReaders((prev) =>
                          prev.includes(machine.value)
                            ? prev.filter((m) => m !== machine.value)
                            : [...prev, machine.value],
                        )
                      }
                    />
                  )}
                </Group>
              ))}
            </Stack>
          </Checkbox.Group>
        )}
        <Stack gap="xs" align="flex-start">
          <MarkdownView source={t(`setup.intelligence.environment.${help}`, { tool: tool.name })} />
          <Button
            style={{ alignSelf: "flex-end" }}
            disabled={!stops && machines.length === 0}
            loading={save.isPending}
            onClick={() => save.mutate()}
          >
            {t("setup.intelligence.environment.selectSave")}
          </Button>
          {save.isError && <ErrorMessage error={save.error} />}
        </Stack>
      </Stack>
    </Modal>
  );
}

/** What the person chose of a tool, and the terms to read before choosing. */
export function CliTerms({ tool }: { tool: EnvironmentToolStatus }) {
  const { t } = useTranslation();
  const [opened, setOpened] = useState(false);
  const label = useRunnerLabel();
  const hub = useServerMachineLabel();
  const terms = tool.terms;
  if (!terms) return null;
  const title = t("setup.intelligence.environment.termsTitle", { tool: tool.label });
  const { machines, outdated } = tool.selection;
  return (
    <Stack gap="xs" align="flex-start" justify="space-between">
      <Text size="xs" c="dimmed">
        {terms.title}
      </Text>
      <Text size="xs">
        {machines.length > 0
          ? t("setup.intelligence.environment.selection", {
              machines: machines
                .map((machine) => (machine === HUB_MACHINE ? hub : label(machine)))
                .join(t("setup.intelligence.environment.separator")),
            })
          : t("setup.intelligence.environment.selectionNone")}
      </Text>
      {outdated && (
        <StateBadge tone="warning">
          {t("setup.intelligence.environment.selectionOutdated")}
        </StateBadge>
      )}
      <Button
        size="compact-xs"
        variant="default"
        aria-label={title}
        onClick={() => setOpened(true)}
      >
        {t("setup.intelligence.environment.terms")}
      </Button>
      {opened && (
        <TermsDialog tool={tool} terms={terms} title={title} onClose={() => setOpened(false)} />
      )}
    </Stack>
  );
}
