import { Header } from "../ui/Header";
import { type ReactNode } from "react";
import { Card, PasswordInput, Stack, Text } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { getDecisionOptions } from "../api/client";
import { InferenceFailureNotice, useInferenceFailures } from "./InferenceFailureNotice";
import { Refusal } from "../repository/components/common";
import { InfoCallout } from "../ui/formParts";
import { MASKED_SECRET_PLACEHOLDER } from "./secretInput";
import { type ServiceTerms, ServiceTermsButton } from "./ServiceTerms";

export function DecisionSettings({
  personId,
  engine,
  apiKey,
  onApiKeyChange,
  terms,
  children,
}: {
  personId?: string;
  engine?: "llm" | "cli" | "jev";
  apiKey: string;
  onApiKeyChange: (value: string) => void;
  terms: ServiceTerms;
  children?: ReactNode;
}) {
  const { t } = useTranslation();
  const options = useQuery({
    queryKey: ["decision-options"],
    queryFn: getDecisionOptions,
    enabled: engine === "jev",
  });
  const failures = useInferenceFailures(engine === "jev");
  return (
    <Card withBorder p="lg" id="decision-settings">
      <Stack gap="sm">
        <Header order={4} title={t("decision.title")} />
        <Text size="sm">{t("decision.assignmentHint")}</Text>
        <Text size="sm">{t(personId ? "decision.member" : "decision.team")}</Text>
        {!engine && <InfoCallout>{t("decision.unconfigured")}</InfoCallout>}
        {children}
        {engine === "jev" && (
          <>
            <ServiceTermsButton services={["jev"]} terms={terms} />
            {options.isError && <Refusal>{t("decision.failed")}</Refusal>}
            {options.data?.credential_present === false && (
              <Text size="sm">{t("decision.keyMissing")}</Text>
            )}
            <InferenceFailureNotice failure={failures.data?.jev ?? undefined} />
            <PasswordInput
              label={t("decision.key")}
              description={t("decision.keySaveHint")}
              placeholder={options.data?.credential_present ? MASKED_SECRET_PLACEHOLDER : undefined}
              value={apiKey}
              onChange={(event) => onApiKeyChange(event.currentTarget.value)}
              autoComplete="off"
              w="100%"
            />
          </>
        )}
        <Text size="xs" c="dimmed">
          {t("decision.fallback")}
        </Text>
      </Stack>
    </Card>
  );
}
