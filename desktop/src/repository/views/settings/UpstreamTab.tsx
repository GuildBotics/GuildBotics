import { Anchor, Button, Group, Select, Stack, Text, TextInput } from "@mantine/core";
import { useMutation } from "@tanstack/react-query";
import * as api from "../../api/endpoints";
import { PROVIDERS, type Repository } from "../../api/types";
import { ErrorMessage, Person, Refusal, Sha, StateBadge, Time } from "../../components/common";
import { useConfirmation } from "../../components/Confirmation";
import { useT } from "../../i18n";
import { useMembers } from "../../query/hooks";
import { MemberSelect } from "./MemberSelect";

const PICK_AGAIN = "\u0000pick";

export type UpstreamForm = {
  provider: string;
  repository: string;
  /** Absent keeps the reader; null asks the service to pick one again. */
  reader?: string | null;
};

export function seedUpstream(repo: Repository): UpstreamForm {
  return {
    provider: repo.upstream?.provider ?? PROVIDERS[0].name,
    repository: repo.upstream?.repository ?? "",
  };
}

/** The target and reader are part of the repository draft. Refresh and removal act on the saved upstream. */
export function UpstreamTab({
  repo,
  form,
  onChange,
  onRemove,
  removeError,
  removeDisabled,
  onRefresh,
}: {
  repo: Repository;
  form: UpstreamForm;
  onChange: (form: UpstreamForm) => void;
  onRemove: () => void;
  removeError: Error | null;
  removeDisabled: boolean;
  onRefresh: () => void;
}) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const up = repo.upstream;
  const following = up?.following;
  const members = useMembers();
  const check = useMutation({
    mutationFn: () => api.repos.refreshUpstream(repo.path),
    onSettled: onRefresh,
  });

  return (
    <Stack gap="md">
      {dialog}
      <Text size="sm" c="dimmed">
        {t("upstream.explain")}
      </Text>
      <Group align="flex-start" gap="sm">
        <Select
          label={t("upstream.provider")}
          w={140}
          value={form.provider}
          allowDeselect={false}
          onChange={(provider) => provider && onChange({ provider, repository: form.repository })}
          data={PROVIDERS.map((p) => ({ value: p.name, label: p.label }))}
        />
        <TextInput
          label={t("upstream.repository")}
          style={{ flex: "1 1 12rem" }}
          value={form.repository}
          onChange={(e) => onChange({ ...form, repository: e.currentTarget.value })}
          placeholder="owner/name"
        />
      </Group>
      {(up || form.repository.trim()) && (
        <Stack gap="xxs">
          {members.isError ? (
            <ErrorMessage error={members.error} retry={members.refetch} />
          ) : (
            <MemberSelect
              label={t("upstream.readerChange")}
              placeholder={t("upstream.readerChoose")}
              members={(members.data?.items ?? []).filter((member) =>
                member.accounts.some((account) => account.provider === form.provider),
              )}
              choice={{ value: PICK_AGAIN, label: t("upstream.readerPickAgain") }}
              value={form.reader === null ? PICK_AGAIN : (form.reader ?? null)}
              onChange={(value) => {
                const reader = value === PICK_AGAIN ? null : (value ?? undefined);
                onChange({
                  ...form,
                  reader:
                    up?.reader.chosen &&
                    reader === up.reader.member &&
                    form.provider === up.provider
                      ? undefined
                      : reader,
                });
              }}
            />
          )}
          {up &&
            (up.reader.member ? (
              <Group gap="xxs">
                <Text size="xs" c="dimmed">
                  {t("upstream.reader")}
                </Text>
                <Person name={up.reader.member} />
                <Text size="xs" c="dimmed">
                  ({t(up.reader.chosen ? "upstream.readerChosen" : "upstream.readerPicked")})
                </Text>
              </Group>
            ) : (
              <Text size="sm" c="var(--color-danger-text)">
                {t("upstream.noReader")}
              </Text>
            ))}
        </Stack>
      )}
      {up && following ? (
        <>
          <Stack gap="xxs">
            <Group gap="sm" align="center">
              <Anchor
                href={up.url}
                target="_blank"
                rel="noopener noreferrer"
                size="sm"
                style={{ overflowWrap: "anywhere" }}
              >
                {up.host} {up.repository}
              </Anchor>
              <StateBadge
                tone={following.stopped ? "danger" : following.error ? "warning" : "neutral"}
              >
                {following.stopped
                  ? t("upstream.stopped")
                  : following.error
                    ? t("upstream.failing")
                    : t("upstream.following", { branch: repo.default_branch })}
              </StateBadge>
              {following.tip && <Sha repo={repo.path} value={following.tip} />}
              <Text span size="xs" c="dimmed">
                {t("upstream.checked")}{" "}
                {following.checked_at ? <Time value={following.checked_at} /> : "—"}
              </Text>
            </Group>
            <Group>
              <Button
                type="button"
                size="xs"
                variant="default"
                onClick={() => check.mutate()}
                loading={check.isPending}
              >
                {t("upstream.checkNow")}
              </Button>
            </Group>
            {check.isError ? (
              <ErrorMessage message={t("upstream.checkFailed")} />
            ) : following.stopped ? (
              <Refusal>
                {t("upstream.stoppedReason", { branch: repo.default_branch, host: up.host })}
              </Refusal>
            ) : (
              following.error && <Refusal>{t("upstream.checkFailed")}</Refusal>
            )}
          </Stack>
          <Stack gap="xxs" align="flex-start">
            <Button
              type="button"
              size="xs"
              variant="default"
              color="danger"
              onClick={() =>
                ask({
                  label: t("upstream.remove"),
                  message: t("upstream.confirmRemove", { repository: up.repository }),
                  onConfirm: onRemove,
                  danger: true,
                })
              }
              disabled={removeDisabled}
            >
              {t("upstream.remove")}
            </Button>
            {removeError && <ErrorMessage message={t("upstream.removeFailed")} />}
          </Stack>
        </>
      ) : (
        <Text size="sm" c="dimmed">
          {t("upstream.none")}
        </Text>
      )}
    </Stack>
  );
}
