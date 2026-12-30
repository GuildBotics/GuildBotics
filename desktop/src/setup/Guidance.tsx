import { Stack, Text } from "@mantine/core";

import { MarkdownView } from "../ui/MarkdownView";

/** The review date separates the provider's terms and scope from the advice. */
export function Guidance({
  basic,
  checked,
  details,
}: {
  basic: string;
  checked: string;
  details: string;
}) {
  return (
    <Stack gap="sm" style={{ overflowWrap: "anywhere" }}>
      <MarkdownView source={basic} />
      <Text size="xs" c="dimmed">
        {checked}
      </Text>
      <MarkdownView source={details} />
    </Stack>
  );
}
