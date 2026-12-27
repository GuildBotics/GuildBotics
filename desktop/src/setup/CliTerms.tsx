import { Anchor, Button, Checkbox, Group, List, Modal, Stack, Text, Title } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import {
  type AgentEnvironmentStatusResponse,
  buildAgentEnvironment,
  type CliTerms as Terms,
  type CliTermsNote,
  type CliTermsRoute,
  type CliTermsSource,
  type EnvironmentToolStatus,
  getAgentEnvironmentStatus,
  selectCliAgent,
} from "../api/client";
import { cliToolOffers, environmentBuildable, HUB_MACHINE } from "../cliAgent";
import { ErrorMessage, StateBadge, type Tone } from "../repository/components/common";
import { machineRows, useMachines } from "../repository/machines";
import { useCiSettings, useRunnerLabel } from "../repository/query/hooks";
import { useServerMachineLabel } from "../serverMachine";

const STATUS_TONES: Record<CliTermsRoute["status"], Tone> = {
  confirmed: "success",
  conditional: "warning",
  contract: "info",
  uncertain: "warning",
  prohibited: "danger",
};

const MACHINES_REFRESH_MS = 30000;

function Sources({ sources, unread }: { sources: CliTermsSource[]; unread: string }) {
  return (
    <List size="xs">
      {sources.map((source) => (
        <List.Item key={source.label}>
          <Anchor href={source.url} target="_blank" rel="noopener noreferrer" size="xs">
            {source.label}
          </Anchor>
          {source.unread && ` (${unread})`}
        </List.Item>
      ))}
    </List>
  );
}

function Note({ note, unread }: { note: CliTermsNote; unread: string }) {
  return (
    <div>
      <Text size="sm" fw={600}>
        {note.heading}
      </Text>
      <Text size="sm">{note.text}</Text>
      {note.sources && <Sources sources={note.sources} unread={unread} />}
    </div>
  );
}

/** The machines a tool can be downloaded to: the Hub, every runner, and those already chosen. */
function useToolMachines(chosen: string[]): Array<{ value: string; label: string }> {
  const label = useRunnerLabel();
  const hub = useServerMachineLabel();
  const machines = useMachines(MACHINES_REFRESH_MS);
  const ci = useCiSettings();
  const rows = machines.data
    ? machineRows(machines.data, ci.data?.runner.runners ?? [], label)
    : [];
  const names = new Map([[HUB_MACHINE, hub]]);
  for (const row of rows) {
    const runner = row.runner?.name ?? row.machine?.runner;
    if (runner && !row.hub) names.set(runner, row.name);
  }
  for (const runner of chosen) if (!names.has(runner)) names.set(runner, label(runner));
  return [...names].map(([value, name]) => ({ value, label: name }));
}

/** The choice under the terms above it, saved as a whole. */
function useSelection(tool: EnvironmentToolStatus, terms: Terms, onSaved: () => void) {
  const queryClient = useQueryClient();
  const [uses, setUses] = useState(tool.selection.uses);
  const [machines, setMachines] = useState(tool.selection.machines);
  const save = useMutation({
    mutationFn: () =>
      selectCliAgent(tool.name, {
        judgment: terms.judgment,
        method: terms.method,
        uses: uses.filter((use) => cliToolOffers(terms, use)),
        machines: cliToolOffers(terms, "install") ? machines : [],
      }),
    onSuccess: async () => {
      onSaved();
      const show = (status: AgentEnvironmentStatusResponse) =>
        queryClient.setQueryData(["agent-environment-status"], status);
      const status = await getAgentEnvironmentStatus();
      show(status);
      if (environmentBuildable(status)) show(await buildAgentEnvironment());
      await queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
    },
    // The terms may have changed meanwhile: show the ones to choose under now.
    onError: () => queryClient.invalidateQueries({ queryKey: ["agent-environment-status"] }),
  });
  return { uses, setUses, machines, setMachines, save };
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
  const { uses, setUses, machines, setMachines, save } = useSelection(tool, terms, onClose);
  const toolMachines = useToolMachines(tool.selection.machines);
  const choice = (route: CliTermsRoute) => {
    if (route.offer === "withheld") return null;
    if (route.use === "install") {
      return (
        <Checkbox.Group
          label={t("setup.intelligence.environment.selectMachines")}
          value={machines}
          onChange={(chosen) =>
            setMachines(terms.needs_hub && !chosen.includes(HUB_MACHINE) ? [] : chosen)
          }
        >
          <Stack gap="xs" mt="xs">
            {toolMachines.map((machine) => (
              <Checkbox
                key={machine.value}
                {...machine}
                disabled={
                  save.isPending ||
                  (terms.needs_hub &&
                    machine.value !== HUB_MACHINE &&
                    !machines.includes(HUB_MACHINE))
                }
              />
            ))}
          </Stack>
        </Checkbox.Group>
      );
    }
    return (
      <Checkbox
        label={t("setup.intelligence.environment.selectUse", { use: route.name })}
        checked={uses.includes(route.use)}
        disabled={save.isPending}
        onChange={(event) =>
          setUses(
            event.currentTarget.checked
              ? [...uses, route.use]
              : uses.filter((use) => use !== route.use),
          )
        }
      />
    );
  };
  return (
    <Modal
      opened
      onClose={onClose}
      title={title}
      size="xl"
      closeButtonProps={{ "aria-label": t("setup.intelligence.environment.termsClose") }}
    >
      <Stack>
        <Text size="sm">
          {terms.provider}: {terms.summary}
        </Text>
        <Text size="sm">{terms.position}</Text>
        {terms.facts.map((fact) => (
          <Note key={fact.heading} note={fact} unread={terms.unread} />
        ))}
        <Title order={5}>{terms.methods_heading}</Title>
        <List size="sm" spacing="xs">
          {terms.methods.map((method) => (
            <List.Item key={method.id}>
              <Group gap="xs">
                <Text size="sm">{method.name}</Text>
                <StateBadge tone={method.supported ? "success" : "neutral"}>
                  {method.state}
                </StateBadge>
              </Group>
              <Text size="xs" c="dimmed">
                {method.billing}
              </Text>
            </List.Item>
          ))}
        </List>
        <Title order={5}>{terms.routes_heading}</Title>
        {terms.routes.map((route) => (
          <Stack key={route.use} gap="xs" component="section" aria-label={route.name}>
            <Group gap="xs">
              <Title order={6}>{route.name}</Title>
              <StateBadge tone={STATUS_TONES[route.status]}>{route.status_text}</StateBadge>
              <StateBadge tone={route.offer === "withheld" ? "warning" : "neutral"}>
                {route.offer_text}
              </StateBadge>
            </Group>
            <Text size="xs" c="dimmed">
              {route.about}
            </Text>
            {route.notes.map((note) => (
              <Note key={note.heading} note={note} unread={terms.unread} />
            ))}
            <Sources sources={route.sources} unread={terms.unread} />
            {choice(route)}
          </Stack>
        ))}
        <Note note={terms.recheck} unread={terms.unread} />
        <Text size="xs" c="dimmed">
          {terms.checked}
        </Text>
        <Stack gap="xs" align="flex-start">
          <Text size="sm">
            {t(
              `setup.intelligence.environment.${terms.needs_hub ? "selectHelpHub" : "selectHelpOwn"}`,
            )}
          </Text>
          <Button loading={save.isPending} onClick={() => save.mutate()}>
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
  const { uses, machines, outdated } = tool.selection;
  const names = (chosen: string[]) =>
    terms.routes
      .filter((route) => chosen.includes(route.use))
      .map((route) => route.name)
      .join(t("setup.intelligence.environment.separator"));
  return (
    <Stack gap="xs" align="flex-start" justify="space-between">
      <Text size="xs" c="dimmed">
        {terms.summary}
      </Text>
      <Text size="xs">
        {uses.length + machines.length > 0
          ? t("setup.intelligence.environment.selection", {
              uses: names(uses) || t("setup.intelligence.environment.selectionNothing"),
              machines:
                machines
                  .map((machine) => (machine === HUB_MACHINE ? hub : label(machine)))
                  .join(t("setup.intelligence.environment.separator")) ||
                t("setup.intelligence.environment.selectionNothing"),
            })
          : t("setup.intelligence.environment.selectionNone")}
      </Text>
      {outdated.length > 0 && (
        <StateBadge tone="warning">
          {t("setup.intelligence.environment.selectionOutdated", { uses: names(outdated) })}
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
