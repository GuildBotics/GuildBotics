import { Group, Text } from "@mantine/core";
import type { PullRequest } from "../../api/types";
import { ReviewAvatar, reviewStateText } from "../../components/PeoplePicker";
import { useT } from "../../i18n";
import { useMemberKinds } from "../../query/hooks";

const MAX_AVATARS = 4;

/** Display-only: the pull request row containing these avatars owns navigation. */
export function ReviewersCell({ pull }: { pull: PullRequest }) {
  const t = useT();
  const kindOf = useMemberKinds();
  const states = pull.review_states;
  const visible = states.length > MAX_AVATARS ? states.slice(0, MAX_AVATARS - 1) : states;
  const remaining = states.length - visible.length;
  const label = t("people.reviewersSummary", {
    names:
      states.map((state) => `${state.member} (${reviewStateText(state, t)})`).join(", ") ||
      t("member.reviewersNobody"),
  });
  return (
    <span role="img" aria-label={label} title={label} style={{ display: "block" }}>
      {states.length ? (
        <Group component="span" aria-hidden wrap="nowrap" gap={8} pr={4} pb={3}>
          {visible.map((state) => (
            <ReviewAvatar
              key={state.member}
              name={state.member}
              kind={kindOf(state.member)}
              state={state}
              size={24}
            />
          ))}
          {remaining > 0 && (
            <Text span size="xs" c="dimmed" truncate>
              {t("people.moreReviewers", { count: remaining })}
            </Text>
          )}
        </Group>
      ) : (
        <span aria-hidden>—</span>
      )}
    </span>
  );
}
