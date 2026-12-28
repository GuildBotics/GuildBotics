import { Anchor, Group, Stack, Text } from "@mantine/core";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { Disclosure } from "../ui/Disclosure";
import { MarkdownView } from "../ui/MarkdownView";

type Link = { label: string; url: string };

function Links({ links }: { links: Link[] }) {
  return (
    <Group gap="xs">
      {links.map((link) => (
        <Anchor
          key={link.label}
          href={link.url}
          target="_blank"
          rel="noopener noreferrer"
          size="sm"
        >
          {link.label}
        </Anchor>
      ))}
    </Group>
  );
}

/** What a person reads of a service before choosing it: at once, and on request. */
export function Guidance({
  basic,
  details,
  checked,
  links = [],
  children,
}: {
  basic: string;
  details?: string;
  checked?: string;
  links?: Link[];
  children?: ReactNode;
}) {
  const { t } = useTranslation();
  const below = links.length > 0 && <Links links={links} />;
  return (
    <Stack gap="sm">
      <MarkdownView source={basic} />
      {details ? (
        <Disclosure heading={t("setup.guidanceMore")}>
          <Stack gap="sm" pt="sm">
            <MarkdownView source={details} />
            {checked && (
              <Text size="xs" c="dimmed">
                {checked}
              </Text>
            )}
            {below}
            {children}
          </Stack>
        </Disclosure>
      ) : (
        below
      )}
    </Stack>
  );
}
