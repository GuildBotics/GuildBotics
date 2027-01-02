import { Card, PasswordInput, Select, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import * as api from "../repository/api/endpoints";
import type { Webhook } from "../repository/api/types";
import { ErrorMessage, Loading, MASKED_SECRET } from "../repository/components/common";
import { useT } from "../repository/i18n";
import { useWebhook } from "../repository/query/hooks";
import { keys } from "../repository/query/keys";
import { PanelHeader } from "./PanelHeader";
import { ServiceTermsButton, useServiceTerms } from "./ServiceTerms";

type Service = "" | "slack";

/** The service in use, or null when the settings could not be read. */
function savedService({ set, problem }: Webhook): Service | null {
  if (set) return "slack";
  return problem ? null : "";
}

/**
 * Where the owner's notifications are also sent, for every workspace. The webhook
 * URL is a secret: entered here, never shown again (only its host).
 */
export function NotificationSettings({
  ready,
  termsKnown,
}: {
  /** Whether the chat's saved service, which `termsKnown` rests on, was read. */
  ready: boolean;
  /** The chat uses Slack or has shown its terms, which hold all of these. */
  termsKnown: boolean;
}) {
  const { t } = useTranslation();
  const repoT = useT();
  const client = useQueryClient();
  const webhook = useWebhook();
  const terms = useServiceTerms({ sendsOnly: true });
  const [chosen, setChosen] = useState<Service>();
  const [url, setUrl] = useState("");
  const [urlMissing, setUrlMissing] = useState(false);
  const { data } = webhook;
  const saved = data && savedService(data);
  const service = chosen ?? saved;
  /** Saving now deletes the URL, also one that could not be read. */
  const removes = service === "" && saved !== "";
  const save = useMutation({
    mutationFn: async (current: Webhook) => {
      if (service === "slack" && url.trim()) return api.admin.setWebhook(url.trim());
      if (removes) return api.admin.deleteWebhook();
      return current;
    },
    onSuccess: (written) => {
      client.setQueryData(keys.webhook(), written);
      terms.settle();
      setChosen(undefined);
      setUrl("");
    },
  });
  const edited = () => {
    save.reset();
    setUrlMissing(false);
  };
  const submit = (current: Webhook) => {
    if (service === "slack" && !current.set && !url.trim()) setUrlMissing(true);
    else save.mutate(current);
  };
  const title = repoT("settings.notifications");
  return (
    <Card component="section" aria-label={title} withBorder radius="md" p="lg">
      {terms.dialog}
      <PanelHeader
        title={title}
        subtitle={repoT("notifications.help")}
        save={
          data && ready
            ? {
                feedback: save.isSuccess ? { key: "setup.save.saved" } : undefined,
                saving: save.isPending,
                // Settings that could not be read stay as they are until a service is chosen.
                disabled: service === null,
                danger: removes,
                onSave: () => submit(data),
              }
            : undefined
        }
      />
      {save.isError && (
        <ErrorMessage
          message={repoT(
            service === "slack" ? "notifications.saveFailed" : "notifications.removeFailed",
          )}
        />
      )}
      <Stack mt="md">
        {data && ready ? (
          <>
            <Select
              label={t("setup.integrations.service")}
              data={[
                { value: "", label: t("setup.integrations.none") },
                { value: "slack", label: "Slack" },
              ]}
              value={service}
              allowDeselect={false}
              disabled={save.isPending}
              onChange={(name) => {
                edited();
                setChosen(name as Service);
                if (name === "slack" && saved === "" && !termsKnown) void terms.choose(name);
              }}
            />
            {service === "slack" && (
              <>
                <ServiceTermsButton services={[service]} terms={terms} />
                <form
                  onSubmit={(event) => {
                    event.preventDefault();
                    submit(data);
                  }}
                >
                  <PasswordInput
                    label={repoT("notifications.url")}
                    description={repoT(
                      data.set ? "notifications.urlHelpSet" : "notifications.urlHelp",
                    )}
                    placeholder={data.set ? MASKED_SECRET : undefined}
                    error={urlMissing && repoT("notifications.urlRequired")}
                    value={url}
                    disabled={save.isPending}
                    onChange={(event) => {
                      edited();
                      setUrl(event.currentTarget.value);
                    }}
                  />
                </form>
                {data.set && (
                  <Text size="sm" style={{ overflowWrap: "anywhere" }}>
                    {repoT("notifications.set", { host: data.host ?? "" })}
                  </Text>
                )}
              </>
            )}
            {removes && (
              <Text size="sm" c="var(--color-warning-text)">
                {repoT("notifications.removes")}
              </Text>
            )}
            {data.problem && (!data.set || service === "slack") && (
              <Text size="sm" c="var(--color-warning-text)">
                {repoT(data.set ? "notifications.problem" : "notifications.unavailable")}
              </Text>
            )}
          </>
        ) : webhook.isError ? (
          <ErrorMessage error={webhook.error} />
        ) : (
          <Loading />
        )}
      </Stack>
    </Card>
  );
}
