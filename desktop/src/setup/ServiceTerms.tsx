import { Anchor, Group, List, Stack, Text } from "@mantine/core";
import { useTranslation } from "react-i18next";

import { InfoCallout } from "../ui/formParts";

/** What a person should know of an outside service while choosing it. */
function ServiceTerms({
  title,
  facts,
  checks,
  links,
}: {
  title: string;
  facts: string[];
  checks?: { heading: string; items: string[] };
  links: Array<{ label: string; url: string }>;
}) {
  const list = (items: string[]) => (
    <List size="sm">
      {items.map((item) => (
        <List.Item key={item}>{item}</List.Item>
      ))}
    </List>
  );
  return (
    <InfoCallout title={title}>
      <Stack gap="xs">
        {list(facts)}
        {checks && (
          <>
            <Text size="sm">{checks.heading}</Text>
            {list(checks.items)}
          </>
        )}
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
      </Stack>
    </InfoCallout>
  );
}

function AnthropicTerms() {
  const { t } = useTranslation();
  return (
    <ServiceTerms
      title={t("setup.serviceTerms.anthropic.title")}
      facts={[t("setup.serviceTerms.anthropic.check"), t("setup.serviceTerms.anthropic.notify")]}
      links={[
        {
          label: t("setup.serviceTerms.anthropic.terms"),
          url: "https://www.anthropic.com/legal/commercial-terms",
        },
      ]}
    />
  );
}

function GeminiTerms() {
  const { t } = useTranslation();
  return (
    <ServiceTerms
      title={t("setup.serviceTerms.gemini.title")}
      facts={[
        t("setup.serviceTerms.gemini.audience"),
        t("setup.serviceTerms.gemini.minors"),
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

const LLM_TERMS = { anthropic: AnthropicTerms, gemini: GeminiTerms };

/** The terms of the LLM providers in use, each once. */
export function LlmTerms({ uses }: { uses: (provider: string) => boolean }) {
  return Object.entries(LLM_TERMS).map(
    ([provider, Terms]) => uses(provider) && <Terms key={provider} />,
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
        t("setup.serviceTerms.jev.age"),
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
      facts={[
        t("setup.serviceTerms.slack.kept"),
        t("setup.serviceTerms.slack.sent"),
        t("setup.serviceTerms.slack.age"),
      ]}
      checks={{
        heading: t("setup.serviceTerms.slack.checks"),
        items: [
          t("setup.serviceTerms.slack.approval"),
          t("setup.serviceTerms.slack.provider"),
          t("setup.serviceTerms.slack.protection"),
          t("setup.serviceTerms.slack.deletion"),
        ],
      }}
      links={[
        {
          label: t("setup.serviceTerms.slack.policy"),
          url: "https://docs.slack.dev/developer-policy/",
        },
      ]}
    />
  );
}
