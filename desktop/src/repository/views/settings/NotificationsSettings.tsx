import { Button, Card, Group, PasswordInput, Stack, Text } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import * as api from "../../api/endpoints";
import type { Webhook } from "../../api/types";
import { ErrorMessage, Loading, MASKED_SECRET, StateBadge } from "../../components/common";
import { Header } from "../../../ui/Header";
import { useT } from "../../i18n";
import { useWebhook } from "../../query/hooks";
import { keys } from "../../query/keys";

/** The webhook told of automatic publishes. Its URL is a secret: entered here, never shown again (only its host). */
export function NotificationsSettings() {
  const t = useT();
  const client = useQueryClient();
  const webhook = useWebhook();
  const formId = useId();
  const [url, setUrl] = useState("");
  const shown = (w: Webhook) => client.setQueryData(keys.webhook(), w);
  const save = useMutation({
    mutationFn: () => api.admin.setWebhook(url.trim()),
    onSuccess: (w) => {
      shown(w);
      setUrl("");
    },
  });
  const remove = useMutation({ mutationFn: () => api.admin.deleteWebhook(), onSuccess: shown });
  const pending = save.isPending || remove.isPending;
  const canSave = webhook.isSuccess && !pending && Boolean(url.trim());
  return (
    <Card p="lg">
      <Stack gap="sm">
        <Header
          order={3}
          grow
          title={t("settings.notifications")}
          description={t("notifications.help")}
          action={
            <Button
              variant="filled"
              size="xs"
              type="submit"
              form={formId}
              loading={save.isPending}
              disabled={!canSave}
            >
              {t("common.save")}
            </Button>
          }
        />
        {save.isError && <ErrorMessage message={t("notifications.saveFailed")} />}
        {webhook.isPending ? (
          <Loading />
        ) : webhook.isError ? (
          <ErrorMessage error={webhook.error} />
        ) : (
          <Stack gap="md">
            <form
              id={formId}
              aria-label={t("notifications.url")}
              onSubmit={(event) => {
                event.preventDefault();
                if (canSave) save.mutate();
              }}
            >
              <PasswordInput
                label={t("notifications.url")}
                description={t("notifications.urlHelp")}
                placeholder={webhook.data.set ? MASKED_SECRET : undefined}
                value={url}
                disabled={pending}
                onChange={(event) => {
                  save.reset();
                  setUrl(event.currentTarget.value);
                }}
              />
            </form>
            <Stack gap="xxs">
              <Group gap="sm">
                <StateBadge tone={webhook.data.set ? "neutral" : "warning"}>
                  {webhook.data.set
                    ? t("notifications.set", { host: webhook.data.host ?? "" })
                    : t("notifications.unset")}
                </StateBadge>
                {webhook.data.set && (
                  <Button
                    size="xs"
                    variant="default"
                    color="danger"
                    onClick={() => remove.mutate()}
                    loading={remove.isPending}
                    disabled={pending}
                  >
                    {t("notifications.remove")}
                  </Button>
                )}
              </Group>
              {webhook.data.problem && (
                <Text size="sm" c="var(--color-warning-text)">
                  {t(webhook.data.set ? "notifications.problem" : "notifications.unavailable")}
                </Text>
              )}
              {remove.isError && <ErrorMessage message={t("notifications.removeFailed")} />}
            </Stack>
          </Stack>
        )}
      </Stack>
    </Card>
  );
}
