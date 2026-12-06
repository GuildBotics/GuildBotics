import type { CommitVerification } from "../api/types";
import type { Tone } from "../components/common";
import type { Translate } from "../i18n";

export const VERIFICATION_SHA_LENGTH = 8;

export const verificationTone: Record<NonNullable<CommitVerification["mark"]>, Tone> = {
  verified: "neutral",
  verifying: "warning",
  failed: "danger",
  waiting: "warning",
};

export function releaseTiming(t: Translate, { mark, covered_by }: CommitVerification) {
  if (covered_by) {
    return t("release.fromVerification", { sha: covered_by.sha.slice(0, VERIFICATION_SHA_LENGTH) });
  }
  switch (mark) {
    case "verifying":
      return t("release.afterVerification");
    case "failed":
      return t("release.requiresVerification");
    case "waiting":
      return t("release.afterNextVerification");
    default:
      return null;
  }
}
