import { Anchor, Group, Stack, Text } from "@mantine/core";
import { useTranslation } from "react-i18next";

import type { EnvironmentToolStatus } from "../api/client";
import { cliAgentNameFromConfig, cliToolSelected, useMemberIntelligenceConfig } from "../cliAgent";
import { StateBadge } from "../repository/components/common";
import { WorkspaceLink } from "../ui/workspaceLinks";
import { agentToolLoginId } from "./AgentEnvironmentCard";

/** Whose instruction the member's schedules and patrols are, and what they send where. */
export function PatrolTool({
  personId,
  tools,
}: {
  personId?: string;
  tools: EnvironmentToolStatus[];
}) {
  const { t } = useTranslation();
  const name = cliAgentNameFromConfig(useMemberIntelligenceConfig(personId, true).data);
  const tool = tools.find((candidate) => candidate.name === name);
  const method = tool?.terms?.methods.find((candidate) => candidate.supported);
  if (!tool || !method) return null;
  const { uses, outdated } = tool.selection;
  const selected =
    cliToolSelected(tool) && uses.includes("scheduled") && !outdated.includes("scheduled");
  return (
    <Stack gap="xs">
      <Text size="sm">
        {t("setup.members.patrol.tool", {
          tool: tool.label,
          method: method.name,
          billing: method.billing,
        })}
      </Text>
      <Group gap="xs">
        <StateBadge tone={selected ? "neutral" : "warning"}>
          {t(`setup.members.patrol.${selected ? "toolSelected" : "toolNotSelected"}`, {
            tool: tool.label,
          })}
        </StateBadge>
        <Anchor
          component={WorkspaceLink}
          to={`/setup?section=environment&focus=${encodeURIComponent(agentToolLoginId(tool.name))}`}
          size="sm"
        >
          {t("setup.intelligence.environment.terms")}
        </Anchor>
      </Group>
    </Stack>
  );
}
