import { Group, Text } from "@mantine/core";
import type { PullRequest } from "../../api/types";
import { ReviewAvatar, reviewStateText } from "../../components/PeoplePicker";
import { useT } from "../../i18n";
import { PersonDescription, usePersonLabel } from "../../components/common";

const MAX_AVATARS = 4;

/** Keep review marks visible and let each avatar explain the person and state. */
export function ReviewersCell({ pull }: { pull: PullRequest }) {
  const t = useT();
  const personLabel = usePersonLabel();
  const states = pull.review_states;
  const visible = states.length > MAX_AVATARS ? states.slice(0, MAX_AVATARS - 1) : states;
  const remaining = states.length - visible.length;
  return states.length ? (
    <Group component="span" wrap="nowrap" gap={8} pr={4} pb={3}>
      {visible.map((state) => (
        <ReviewAvatar key={state.member} name={state.member} mode="icon" state={state} size={24} />
      ))}
      {remaining > 0 && (
        <PersonDescription
          label={states
            .slice(visible.length)
            .map((state) => `${personLabel(state.member, true)} · ${reviewStateText(state, t)}`)
            .join(", ")}
        >
          <Text span size="xs" c="dimmed" truncate>
            {t("people.moreReviewers", { count: remaining })}
          </Text>
        </PersonDescription>
      )}
    </Group>
  ) : (
    <span
      role="img"
      aria-label={t("people.reviewersSummary", { names: t("member.reviewersNobody") })}
    >
      —
    </span>
  );
}
