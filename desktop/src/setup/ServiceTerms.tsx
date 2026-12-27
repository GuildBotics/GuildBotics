import { Anchor, Group, List, Stack, Text } from "@mantine/core";
import { useTranslation } from "react-i18next";

import { InfoCallout } from "../ui/formParts";

/** What a person should know of an outside service while choosing it. */
function ServiceTerms({
  title,
  facts,
  note,
  links = [],
}: {
  title: string;
  facts: string[];
  note?: string;
  links?: Array<{ label: string; url: string }>;
}) {
  return (
    <InfoCallout title={title}>
      <Stack gap="xs">
        <List size="sm">
          {facts.map((fact) => (
            <List.Item key={fact}>{fact}</List.Item>
          ))}
        </List>
        {note && <Text size="sm">{note}</Text>}
        {links.length > 0 && (
          <Group gap="md">
            {links.map((link) => (
              <Anchor
                key={link.url}
                href={link.url}
                target="_blank"
                rel="noopener noreferrer"
                size="sm"
              >
                {link.label}
              </Anchor>
            ))}
          </Group>
        )}
      </Stack>
    </InfoCallout>
  );
}

export function GeminiTerms() {
  const { t } = useTranslation();
  return (
    <ServiceTerms
      title={t("setup.serviceTerms.gemini.title")}
      facts={[
        t("setup.serviceTerms.gemini.audience"),
        t("setup.serviceTerms.gemini.unpaid"),
        t("setup.serviceTerms.gemini.europe"),
      ]}
      links={[
        {
          label: t("setup.serviceTerms.gemini.terms"),
          url: "https://ai.google.dev/gemini-api/terms",
        },
        {
          label: t("setup.serviceTerms.gemini.regions"),
          url: "https://ai.google.dev/gemini-api/docs/available-regions",
        },
      ]}
    />
  );
}

export function JevTerms() {
  const { t } = useTranslation();
  return (
    <ServiceTerms
      title={t("setup.serviceTerms.jev.title")}
      facts={[
        t("setup.serviceTerms.jev.sent"),
        t("setup.serviceTerms.jev.region"),
        t("setup.serviceTerms.jev.contract"),
      ]}
      links={[
        { label: t("setup.serviceTerms.jev.terms"), url: "https://typesafe.ai/legal/mca" },
        { label: t("setup.serviceTerms.jev.models"), url: "https://docs.typesafe.ai/models" },
      ]}
    />
  );
}

export function SlackTerms() {
  const { t } = useTranslation();
  return (
    <ServiceTerms
      title={t("setup.serviceTerms.slack.title")}
      facts={[t("setup.serviceTerms.slack.kept"), t("setup.serviceTerms.slack.sent")]}
      note={t("setup.serviceTerms.slack.organization")}
    />
  );
}
