import { MemberMenu, MemberMenuItem } from "./ui/MemberMenu";
import { MemberAvatar, shownName } from "./repository/components/common";

import { memberAvatarUrl, type TeamSummary } from "./api/client";

type SelectableMember = Pick<TeamSummary["members"][number], "person_id" | "name" | "person_type">;

type MemberSelectorProps = {
  ariaLabel: string;
  className?: string;
  member: SelectableMember | null;
  members: SelectableMember[];
  onChange: (personId: string) => void;
};

/** Compact avatar menu for choosing the member that performs an action. */
export function MemberSelector({
  ariaLabel,
  className,
  member,
  members,
  onChange,
}: MemberSelectorProps) {
  return (
    <MemberMenu
      label={ariaLabel}
      className={className}
      disabled={!members.length}
      position="bottom-start"
      avatar={
        <MemberAvatar
          name={member?.name ?? ""}
          avatarUrl={member ? memberAvatarUrl(member.person_id) : null}
          kind={member?.person_type === "agent" ? "agent" : undefined}
          size={28}
        />
      }
    >
      {members.map((candidate) => (
        <MemberMenuItem
          key={candidate.person_id}
          avatar={
            <MemberAvatar
              name={candidate.name}
              avatarUrl={memberAvatarUrl(candidate.person_id)}
              kind={candidate.person_type === "agent" ? "agent" : undefined}
              size={20}
              decorative
            />
          }
          name={shownName(candidate.name)}
          onChoose={() => onChange(candidate.person_id)}
        />
      ))}
    </MemberMenu>
  );
}
