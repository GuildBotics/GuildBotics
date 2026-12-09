import { Select, type SelectProps } from "@mantine/core";
import type { Member } from "../../api/types";
import { MemberAvatar, Person, shownName } from "../../components/common";

export function MemberSelect({
  members,
  choice,
  ...props
}: Omit<SelectProps, "data" | "renderOption"> & {
  members: Member[];
  choice: { value: string; label: string };
}) {
  const selected = members.find((member) => member.name === props.value);
  return (
    <Select
      {...props}
      data={[
        choice,
        ...members.map((member) => ({
          value: member.name,
          label: shownName(member.name, member.display_name),
        })),
      ]}
      leftSection={
        selected && <MemberAvatar name={selected.name} kind={selected.kind} size={18} decorative />
      }
      leftSectionPointerEvents="none"
      renderOption={({ option }) =>
        option.value === choice.value ? option.label : <Person name={option.value} />
      }
    />
  );
}
