import { Group, Text } from "@mantine/core";
import { ChevronDown } from "lucide-react";
import { MemberMenu, MemberMenuItem } from "./ui/MemberMenu";
import { MemberAvatar, Person } from "./repository/components/common";

import { memberAvatarUrl, type TeamSummary } from "./api/client";

type SelectableMember = Pick<TeamSummary["members"][number], "person_id" | "name" | "person_type">;

type MemberSelectorProps = {
  ariaLabel: string;
  showName?: boolean;
  label?: string;
  className?: string;
  member: SelectableMember | null;
  members: SelectableMember[];
  onChange: (personId: string) => void;
};

/** Compact avatar menu for choosing the member that performs an action. */
export function MemberSelector({
  ariaLabel,
  showName = false,
  label,
  className,
  member,
  members,
  onChange,
}: MemberSelectorProps) {
  const avatar = (
    <MemberAvatar
      name={member?.name ?? ""}
      avatarUrl={member ? memberAvatarUrl(member.person_id) : null}
      kind={member?.person_type === "agent" ? "agent" : undefined}
      size={showName ? 20 : 28}
    />
  );
  return (
    <MemberMenu
      label={ariaLabel}
      className={className}
      disabled={!members.length}
      position="bottom-start"
      named={showName}
      avatar={
        showName ? (
          <Group component="span" gap="xxs" wrap="nowrap">
            {avatar}
            <Text component="span" size="sm" truncate="end">
              {member?.name || label || ariaLabel}
            </Text>
            <ChevronDown size={14} aria-hidden="true" />
          </Group>
        ) : (
          avatar
        )
      }
    >
      {members.map((candidate) => (
        <MemberMenuItem
          key={candidate.person_id}
          name={
            <Person
              name={candidate.person_id}
              displayName={candidate.name}
              avatarUrl={memberAvatarUrl(candidate.person_id)}
              kind={candidate.person_type === "agent" ? "agent" : undefined}
              size={20}
            />
          }
          onChoose={() => onChange(candidate.person_id)}
        />
      ))}
    </MemberMenu>
  );
}
