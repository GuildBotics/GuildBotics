import { Anchor, Button, Group, List, Modal, Stack, Text, Title } from "@mantine/core";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import type { CliTermsNote, CliTermsRoute, EnvironmentToolStatus } from "../api/client";
import { StateBadge, type Tone } from "../repository/components/common";

const STATUS_TONES: Record<CliTermsRoute["status"], Tone> = {
  confirmed: "success",
  conditional: "warning",
  contract: "info",
  uncertain: "warning",
  prohibited: "danger",
};

function Note({ note }: { note: CliTermsNote }) {
  return (
    <div>
      <Text size="sm" fw={600}>
        {note.heading}
      </Text>
      <Text size="sm">{note.text}</Text>
    </div>
  );
}

/** What to know before choosing a tool, and the grounds for it on request. */
export function CliTerms({ tool }: { tool: EnvironmentToolStatus }) {
  const { t } = useTranslation();
  const [opened, setOpened] = useState(false);
  const terms = tool.terms;
  if (!terms) return null;
  const title = t("setup.intelligence.environment.termsTitle", { tool: tool.label });
  return (
    <Stack gap="xs" align="flex-start" justify="space-between">
      <Text size="xs" c="dimmed">
        {terms.summary}
      </Text>
      <Button
        size="compact-xs"
        variant="default"
        aria-label={title}
        onClick={() => setOpened(true)}
      >
        {t("setup.intelligence.environment.terms")}
      </Button>
      <Modal
        opened={opened}
        onClose={() => setOpened(false)}
        title={title}
        size="xl"
        closeButtonProps={{ "aria-label": t("setup.intelligence.environment.termsClose") }}
      >
        <Stack>
          <Text size="sm">{terms.summary}</Text>
          <Text size="sm">{terms.position}</Text>
          {terms.facts.map((fact) => (
            <Note key={fact.heading} note={fact} />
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
                <Note key={note.heading} note={note} />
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
          <Note note={terms.recheck} />
          <Text size="xs" c="dimmed">
            {terms.checked}
          </Text>
        </Stack>
      </Modal>
    </Stack>
  );
}
