import { Box, Button, Group, Stack, Text } from "@mantine/core";
import type { TFunction } from "i18next";
import { Check, X } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { Refusal } from "../../../repository/components/common";

import {
  verifySlackTokens,
  type SlackChannelVerification,
  type SlackTokenSource,
  type SlackTokenVerifyResponse,
} from "./api";

// Slack error codes the GUI explains in its own words; anything else is shown
// with the raw code so an unexpected Slack failure is still actionable.
const KNOWN_ERROR_CODES = ["missing", "wrong_token_type", "unreachable", "invalid_auth"];

type Translate = TFunction | ((key: string, options?: Record<string, unknown>) => string);

export function getSlackTokenErrorMessage(code: string, t: Translate): string {
  if (KNOWN_ERROR_CODES.includes(code)) {
    return t(`setup.members.slackTokenVerify.errors.${code}`);
  }
  return t("setup.members.slackTokenVerify.errors.unknown", { code });
}

/** Name the token that was checked, so "OK" on an empty field is never a mystery. */
export function getSlackTokenLabel(
  token: "bot" | "appToken",
  source: SlackTokenSource,
  t: Translate,
): string {
  const suffix = source === "stored" ? "Stored" : "";
  return t(`setup.members.slackTokenVerify.labels.${token}${suffix}`);
}

type Props = {
  botToken: string;
  appToken: string;
  personId?: string;
  channels?: string[];
};

export function SlackTokenVerificationPanel({
  botToken,
  appToken,
  personId = "",
  channels = [],
}: Props) {
  const { t } = useTranslation();
  const [result, setResult] = useState<SlackTokenVerifyResponse | null>(null);
  const [verifying, setVerifying] = useState(false);
  const [failed, setFailed] = useState(false);
  // The verdict expires when any of the inputs it describes changes.
  const inputs = JSON.stringify([botToken, appToken, personId, channels]);
  const [describedInputs, setDescribedInputs] = useState(inputs);
  const currentInputs = useRef(inputs);
  useEffect(() => {
    currentInputs.current = inputs;
  }, [inputs]);

  if (describedInputs !== inputs) {
    setDescribedInputs(inputs);
    setResult(null);
    setFailed(false);
  }

  const handleVerify = async () => {
    setVerifying(true);
    setFailed(false);
    setResult(null);
    try {
      const verification = await verifySlackTokens({
        bot_token: botToken,
        app_token: appToken,
        person_id: personId,
        channels,
      });
      if (currentInputs.current === inputs) {
        setResult(verification);
      }
    } catch {
      if (currentInputs.current === inputs) {
        setFailed(true);
      }
    } finally {
      setVerifying(false);
    }
  };

  const botDetail = (verification: SlackTokenVerifyResponse) => {
    if (!verification.bot_ok) {
      return getSlackTokenErrorMessage(verification.bot_error, t);
    }
    return t(
      verification.workspace
        ? "setup.members.slackTokenVerify.ok.bot"
        : "setup.members.slackTokenVerify.ok.botNoWorkspace",
      {
        displayName: verification.bot_display_name,
        userId: verification.bot_user_id,
        workspace: verification.workspace,
      },
    );
  };

  // No verdict at all (a backend that predates the scope probe) must read as
  // "not checked", never as a failure with an empty reason.
  const hasScopeVerdict = (verification: SlackTokenVerifyResponse) =>
    verification.bot_ok && (verification.scopes_ok || Boolean(verification.scope_error));

  const scopeDetail = (verification: SlackTokenVerifyResponse) => {
    if (verification.scopes_ok) {
      return t("setup.members.slackTokenVerify.ok.scopes");
    }
    if (verification.scope_error !== "missing_scope") {
      return getSlackTokenErrorMessage(verification.scope_error, t);
    }
    return verification.scope_needed
      ? t("setup.members.slackTokenVerify.scopeMissing", { needed: verification.scope_needed })
      : t("setup.members.slackTokenVerify.scopeMissingUnnamed");
  };

  const channelDetail = (channel: SlackChannelVerification) => {
    if (channel.ok) {
      return t("setup.members.slackTokenVerify.ok.channel");
    }
    if (channel.error === "not_in_channel") {
      return t("setup.members.slackTokenVerify.channelNotJoined", {
        botName: result?.bot_display_name ?? "",
      });
    }
    if (channel.error === "not_found") {
      return t("setup.members.slackTokenVerify.channelNotFound");
    }
    return getSlackTokenErrorMessage(channel.error, t);
  };

  return (
    <Stack gap={4} className="slack-token-verification">
      <Group>
        <Button variant="default" loading={verifying} onClick={() => void handleVerify()}>
          {t("setup.members.slackTokenVerify.button")}
        </Button>
      </Group>
      {failed && <Refusal>{t("setup.members.slackTokenVerify.requestFailed")}</Refusal>}
      {result && (
        <Stack gap="xxs" role="status">
          <VerificationResult ok={result.bot_ok}>
            {`${getSlackTokenLabel("bot", result.bot_source, t)}: ${botDetail(result)}`}
          </VerificationResult>
          {hasScopeVerdict(result) && (
            <VerificationResult ok={result.scopes_ok}>
              {`${t("setup.members.slackTokenVerify.labels.scopes")}: ${scopeDetail(result)}`}
            </VerificationResult>
          )}
          <VerificationResult ok={result.app_token_ok}>
            {`${getSlackTokenLabel("appToken", result.app_token_source, t)}: ${
              result.app_token_ok
                ? t("setup.members.slackTokenVerify.ok.appToken")
                : getSlackTokenErrorMessage(result.app_token_error, t)
            }`}
          </VerificationResult>
          {(result.channels ?? []).map((channel) => (
            <VerificationResult key={channel.channel} ok={channel.ok}>
              {`#${channel.channel.replace(/^#/, "")}: ${channelDetail(channel)}`}
            </VerificationResult>
          ))}
        </Stack>
      )}
    </Stack>
  );
}

function VerificationResult({ ok, children }: { ok: boolean; children: ReactNode }) {
  const Icon = ok ? Check : X;
  return (
    <Group gap="xxs" align="flex-start" wrap="nowrap">
      <Box c={ok ? "var(--color-success-text)" : "var(--color-danger-text)"} aria-hidden>
        <Icon size={16} />
      </Box>
      <Text size="sm">{children}</Text>
    </Group>
  );
}
