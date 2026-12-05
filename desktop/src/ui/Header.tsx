import { Box, Group, Text, Title, type TitleProps } from "@mantine/core";
import type { ReactNode } from "react";

export function Heading(props: TitleProps) {
  return <Title {...props} />;
}

/**
 * Header for a page or settings panel, with its controls kept at the right edge.
 * `lead` stands left of the title and meta, such as the author of the item a page shows.
 */
export function Header({
  back,
  lead,
  title,
  meta,
  description,
  action,
  badge,
  order = 2,
  grow = false,
}: {
  back?: ReactNode;
  lead?: ReactNode;
  title: ReactNode;
  meta?: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
  badge?: ReactNode;
  order?: 2 | 3 | 4 | 5;
  grow?: boolean;
}) {
  const page = order === 2;
  const heading =
    page && typeof title !== "string" ? title : <Heading order={order}>{title}</Heading>;
  const body = (
    <>
      {grow ? (
        <Group gap="xxs">
          {heading}
          {badge}
        </Group>
      ) : (
        heading
      )}
      {description && (
        <Text size="xs" c="dimmed">
          {description}
        </Text>
      )}
      {meta && <div className="page-meta">{meta}</div>}
    </>
  );
  return (
    <Group
      justify="space-between"
      align="flex-start"
      wrap="nowrap"
      mb={page || grow ? undefined : "sm"}
    >
      <Box miw={page || grow ? 0 : undefined} flex={grow ? 1 : undefined}>
        {back && <div className="page-crumb">{back}</div>}
        {lead ? (
          <Group gap="sm" align="flex-start" wrap="nowrap">
            <div className="page-lead">{lead}</div>
            <Box miw={0}>{body}</Box>
          </Group>
        ) : (
          body
        )}
      </Box>
      {action &&
        (page || grow ? (
          <div style={{ marginTop: back ? 26 : undefined, flexShrink: 0 }}>{action}</div>
        ) : (
          action
        ))}
    </Group>
  );
}
