import { SettingsList, SettingsRow, useUnsavedChanges } from "./SettingsList";
import {
  FileInput,
  Box,
  Button,
  Card,
  Group,
  Modal,
  NumberInput,
  Stack,
  Switch,
  Tabs,
  TagsInput,
  Text,
  TextInput,
} from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FolderGit2, Plus } from "lucide-react";
import { useId, useState } from "react";
import { isApiError } from "../../../api/client";
import * as api from "../../api/endpoints";
import { PROVIDERS, type Repository } from "../../api/types";
import {
  CopyButton,
  ErrorMessage,
  Loading,
  Notice,
  Refusal,
  StateBadge,
} from "../../components/common";
import { useConfirmation } from "../../components/Confirmation";
import { Header } from "../../../ui/Header";
import { useT } from "../../i18n";
import { useMembers, useRepos } from "../../query/hooks";
import { keys } from "../../query/keys";
import { MemberSelect } from "./MemberSelect";
import { UpstreamTab, seedUpstream, type UpstreamForm } from "./UpstreamTab";

/** The shown workspace: its board's repositories, each with its editor; `open` names one whose editor starts open on its CI tab. */
export function WorkspaceSettings({
  workspace,
  open = null,
}: {
  workspace: string;
  open?: string | null;
}) {
  const t = useT();
  const repos = useRepos();
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<string | null>(open);
  const items = (repos.data?.items ?? []).filter((r) => r.path.startsWith(`${workspace}/`));
  return (
    <Card p="lg" style={{ overflow: "visible" }}>
      <Box mb="sm">
        <Header
          order={3}
          description={t("settings.repositoriesWorkspace", { workspace })}
          grow
          title={t("settings.repositories")}
          badge={<StateBadge>{items.length}</StateBadge>}
          action={
            <Button
              size="xs"
              variant="default"
              leftSection={<Plus size={14} />}
              onClick={() => setAdding(true)}
            >
              {t("repo.create")}
            </Button>
          }
        />
      </Box>
      {repos.isPending ? (
        <Loading />
      ) : repos.isError ? (
        <ErrorMessage error={repos.error} />
      ) : items.length === 0 ? (
        <div className="empty-row">{t("settings.noRepos")}</div>
      ) : (
        <SettingsList gap={6} aria-label={t("settings.repositories")}>
          {items.map((r) => (
            <div key={r.path} role="listitem">
              <SettingsRow
                className="setting-row repository-setting-row"
                name={r.path}
                open={editing === r.path}
                onToggle={() => setEditing(editing === r.path ? null : r.path)}
              >
                <FolderGit2 size={18} color="var(--color-text-subtle)" />
                <Text size="sm" className="setting-row-name setting-row-summary" title={r.path}>
                  {r.path}
                </Text>
                {r.archived && <StateBadge>{t("settings.archived")}</StateBadge>}
              </SettingsRow>
              {editing === r.path && (
                // Remounted on (un)archiving, so the form starts from the new revision.
                <RepoEditor
                  key={String(r.archived)}
                  repo={r}
                  tab={r.path === open ? "ci" : "basic"}
                />
              )}
            </div>
          ))}
        </SettingsList>
      )}
      <NewRepoModal workspace={workspace} opened={adding} onClose={() => setAdding(false)} />
    </Card>
  );
}

function NewRepoModal({
  workspace,
  opened,
  onClose,
}: {
  workspace: string;
  opened: boolean;
  onClose: () => void;
}) {
  const t = useT();
  const client = useQueryClient();
  const [form, setForm] = useState({ name: "", branch: "main", labels: [] as string[] });
  const create = useMutation({
    mutationFn: () =>
      api.repos.create({
        path: `${workspace}/${form.name.trim()}`,
        default_branch: form.branch.trim(),
        labels: form.labels,
      }),
    onSuccess: () => close(),
    onSettled: () => void client.invalidateQueries({ queryKey: keys.repos() }),
  });
  function close() {
    setForm({ name: "", branch: "main", labels: [] });
    create.reset();
    onClose();
  }
  return (
    <Modal
      opened={opened}
      onClose={close}
      title={t("repo.create")}
      closeButtonProps={{ "aria-label": t("common.close") }}
      centered
    >
      <form
        aria-label={t("repo.create")}
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <Stack gap="md">
          <TextInput
            label={t("settings.repoName")}
            description={t("settings.repositoriesWorkspace", { workspace })}
            styles={{ description: { overflowWrap: "anywhere" } }}
            value={form.name}
            onChange={(e) => setForm({ ...form, name: e.currentTarget.value })}
            placeholder="demo"
            required
            data-autofocus
          />
          <TextInput
            label={t("repo.defaultBranch")}
            value={form.branch}
            onChange={(e) => setForm({ ...form, branch: e.currentTarget.value })}
            required
          />
          <TagsInput
            label={t("repo.labels")}
            description={t("settings.tagsHelp")}
            value={form.labels}
            onChange={(labels) => setForm({ ...form, labels })}
            clearable
          />
          {create.isError && <ErrorMessage error={create.error} />}
          <Group justify="flex-end">
            <Button variant="default" onClick={close}>
              {t("common.cancel")}
            </Button>
            <Button
              variant="filled"
              type="submit"
              disabled={create.isPending || !form.name.trim() || !form.branch.trim()}
            >
              {t("repo.createSubmit")}
            </Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  );
}

const seed = (repo: Repository) => ({
  basic: { default_branch: repo.default_branch, protected_branches: repo.protected_branches },
  preview: {
    enabled: !!repo.publish_previews,
    app_id: "",
    installation_id: "",
    file: null as File | null,
  },
  plan: {
    enabled: !!repo.release_plan?.schedule.length,
    times: repo.release_plan?.schedule.join(", ") ?? "",
    zone: repo.release_plan?.time_zone ?? "UTC",
  },
  ci: {
    required_approvals: repo.required_approvals as string | number,
    auto_land: repo.auto_land,
    hold_while_failing: repo.hold_while_failing,
    review_rounds: repo.review_rounds as string | number,
    ci_network: repo.ci_network,
    responder: repo.responder.chosen ? repo.responder.member : null,
  },
  labels: repo.labels,
  upstream: seedUpstream(repo),
});

/** A repository's four tabs share one draft and one Save. */
function RepoEditor({ repo, tab }: { repo: Repository; tab: "basic" | "ci" }) {
  if (repo.archived) {
    return (
      <Card p="md" mt="sm" mb="sm" withBorder>
        <ArchiveControl repo={repo} />
      </Card>
    );
  }
  return <EditableRepo repo={repo} tab={tab} />;
}

function EditableRepo({ repo, tab }: { repo: Repository; tab: "basic" | "ci" }) {
  const members = useMembers();
  const t = useT();
  const client = useQueryClient();
  const formId = useId();
  const [baseline, setBaseline] = useState(repo);
  const [form, setForm] = useState(() => seed(repo));
  const saved = seed(baseline);
  const upstreamRepository = form.upstream.repository.trim();
  const preview = form.preview;
  const replacing = !!(preview.file || preview.app_id || preview.installation_id);
  const previewDirty = preview.enabled !== saved.preview.enabled || (preview.enabled && replacing);
  const previewValid =
    !preview.enabled ||
    (!!baseline.upstream &&
      !dirtyDestination() &&
      ((baseline.preview_registered && !replacing) ||
        !!(preview.file && preview.app_id.trim() && preview.installation_id.trim())));
  function dirtyDestination() {
    return upstreamRepository !== baseline.upstream?.repository;
  }
  const planDirty = JSON.stringify(form.plan) !== JSON.stringify(saved.plan);
  const times =
    form.plan.enabled && form.plan.times.trim()
      ? form.plan.times.split(",").map((slot) => slot.trim())
      : [];
  const dirty = {
    basic: JSON.stringify(form.basic) !== JSON.stringify(saved.basic),
    ci: previewDirty || planDirty || JSON.stringify(form.ci) !== JSON.stringify(saved.ci),
    labels: JSON.stringify(form.labels) !== JSON.stringify(saved.labels),
    upstream:
      (baseline.upstream !== null || upstreamRepository !== "") &&
      JSON.stringify(form.upstream) !== JSON.stringify(saved.upstream),
  };
  const repoDirty = dirty.basic || dirty.ci || dirty.labels;
  useUnsavedChanges(repoDirty || dirty.upstream || replacing);
  const shown = repo.revision >= baseline.revision ? repo : baseline;
  const stale = shown.revision !== baseline.revision;
  function refreshSettings() {
    void client.invalidateQueries({ queryKey: keys.repos() });
    void client.invalidateQueries({ queryKey: keys.repo(repo.path) });
  }
  const save = useMutation({
    mutationFn: async () => {
      let revision = baseline.revision;
      if (repoDirty) {
        const applied = await api.repos.update(repo.path, {
          revision,
          ...(dirty.basic && { ...form.basic, default_branch: form.basic.default_branch.trim() }),
          ...(dirty.ci && {
            ...form.ci,
            ...(previewDirty && { publish_previews: preview.enabled }),
            ...(preview.enabled &&
              preview.file && {
                preview_app: {
                  app_id: preview.app_id.trim(),
                  installation_id: preview.installation_id.trim(),
                  private_key: await preview.file.text(),
                },
              }),
            ...(planDirty && {
              release_plan: { schedule: times, time_zone: form.plan.zone.trim() },
            }),
            required_approvals: Number(form.ci.required_approvals),
            review_rounds: Number(form.ci.review_rounds),
          }),
          ...(dirty.labels && { labels: form.labels }),
        });
        revision = applied.revision;
        setBaseline(applied);
        // Preserve the upstream draft if its separate write fails.
        setForm({ ...seed(applied), upstream: form.upstream });
      }
      if (dirty.upstream) {
        const applied = await api.repos.setUpstream(repo.path, {
          ...form.upstream,
          repository: upstreamRepository,
          revision,
        });
        setBaseline(applied);
        setForm(seed(applied));
      }
    },
    onSettled: () => {
      refreshSettings();
      void client.invalidateQueries({ queryKey: keys.releases(repo.path) });
      void client.invalidateQueries({ queryKey: keys.ci() });
    },
  });
  const remove = useMutation({
    mutationFn: () => api.repos.deleteUpstream(repo.path, baseline.revision),
    onSuccess: (applied) => {
      setBaseline(applied);
      setForm((current) => ({ ...current, upstream: seedUpstream(applied) }));
    },
    onSettled: refreshSettings,
  });
  const host =
    PROVIDERS.find((provider) => provider.name === form.upstream.provider)?.label ??
    form.upstream.provider;
  const pending = save.isPending || remove.isPending;
  const timesError =
    times.length > 24
      ? t("release.tooManyTimes")
      : times.some((slot) => !/^(?:[01]\d|2[0-3]|\*):[0-5]\d$/.test(slot))
        ? t("release.invalidTime")
        : null;
  const canSave =
    previewValid &&
    (!form.plan.enabled || times.length > 0) &&
    !timesError &&
    !pending &&
    !stale &&
    (repoDirty || dirty.upstream) &&
    Boolean(form.basic.default_branch.trim()) &&
    form.ci.required_approvals !== "" &&
    form.ci.review_rounds !== "" &&
    (!dirty.upstream || Boolean(upstreamRepository));

  function edit(change: Partial<typeof form>) {
    save.reset();
    setForm({ ...form, ...change });
  }
  function updateUpstream(upstream: UpstreamForm) {
    edit({ upstream });
  }
  function tabLabel(value: keyof typeof dirty, title: string) {
    return (
      <Tabs.Tab
        value={value}
        aria-label={dirty[value] ? t("settings.unsavedTab", { tab: title }) : undefined}
        rightSection={
          dirty[value] && <StateBadge tone="warning">{t("settings.unsaved")}</StateBadge>
        }
      >
        {title}
      </Tabs.Tab>
    );
  }

  return (
    <Card
      p="md"
      mt="sm"
      mb="sm"
      withBorder
      component="section"
      aria-label={repo.path}
      style={{ overflow: "visible" }}
    >
      <Stack className="setting-editor-header" gap="xxs">
        <Header
          order={4}
          grow
          title={repo.path}
          description={t("settings.saveRepositoryScope")}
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
        {save.isError &&
          (isApiError(save.error, "repo_settings_changed") || isApiError(save.error, "conflict") ? (
            <Refusal>{t("settings.repositorySaveConflict")}</Refusal>
          ) : isApiError(save.error, "no_account") ? (
            <Refusal>{t("upstream.noAccount", { host })}</Refusal>
          ) : isApiError(save.error, "upstream_diverged") ? (
            <Refusal>
              {t("upstream.stoppedReason", { branch: form.basic.default_branch, host })}
            </Refusal>
          ) : dirty.upstream && !repoDirty ? (
            <ErrorMessage message={t("upstream.saveFailed")} />
          ) : (
            <ErrorMessage error={save.error} />
          ))}
        {stale && (
          <Group gap="xxs">
            <Text size="sm">{t("settings.changedElsewhere")}</Text>
            <Button
              size="compact-sm"
              variant="default"
              disabled={pending}
              onClick={() => {
                save.reset();
                remove.reset();
                setBaseline(shown);
                setForm(seed(shown));
              }}
            >
              {t("settings.loadLatest")}
            </Button>
          </Group>
        )}
        {save.isSuccess && !stale && <Notice>{t("settings.saved")}</Notice>}
      </Stack>
      <form
        id={formId}
        onSubmit={(event) => {
          event.preventDefault();
          if (canSave) save.mutate();
        }}
      >
        <Box component="fieldset" disabled={pending} p={0} m={0} bd={0} miw={0}>
          <Tabs defaultValue={tab}>
            <Tabs.List>
              {tabLabel("basic", t("settings.tabBasic"))}
              {tabLabel("upstream", t("upstream.title"))}
              {tabLabel("ci", t("settings.tabCi"))}
              {tabLabel("labels", t("ticket.labels"))}
            </Tabs.List>
            <Tabs.Panel value="basic" pt="md">
              <Stack gap="md">
                <Stack gap={4}>
                  <Text size="sm">{t("repo.cloneUrl")}</Text>
                  <Group gap="xs" wrap="nowrap">
                    <code style={{ overflowWrap: "anywhere", minWidth: 0 }}>{repo.clone_url}</code>
                    <CopyButton value={repo.clone_url} label={t("repo.copyCloneUrl")} />
                  </Group>
                </Stack>
                <TextInput
                  label={t("repo.defaultBranch")}
                  description={shown.upstream ? t("upstream.defaultBranchFollows") : undefined}
                  value={form.basic.default_branch}
                  readOnly={shown.upstream !== null}
                  onChange={(e) =>
                    edit({ basic: { ...form.basic, default_branch: e.currentTarget.value } })
                  }
                />
                <TagsInput
                  label={t("repo.protectedBranches")}
                  description={t("settings.protectedHelp")}
                  value={form.basic.protected_branches}
                  onChange={(v) => edit({ basic: { ...form.basic, protected_branches: v } })}
                  placeholder={t("settings.addBranch")}
                  clearable
                />
              </Stack>
              <Stack gap={0} mt="xl">
                <Header order={4} title={t("settings.archive")} />
                <ArchiveControl repo={shown} />
              </Stack>
            </Tabs.Panel>
            <Tabs.Panel value="upstream" pt="md">
              <UpstreamTab
                key={shown.upstream?.url}
                repo={shown}
                form={form.upstream}
                onChange={updateUpstream}
                onRemove={() => {
                  save.reset();
                  remove.mutate();
                }}
                removeError={remove.error}
                removeDisabled={pending || stale}
                onRefresh={refreshSettings}
              />
            </Tabs.Panel>
            <Tabs.Panel value="ci" pt="md">
              <Stack gap="md">
                {members.isError ? (
                  <ErrorMessage error={members.error} retry={members.refetch} />
                ) : (
                  <MemberSelect
                    label={t("settings.responder")}
                    description={t("settings.responderHelp")}
                    members={(members.data?.items ?? []).filter(
                      (member) => member.kind === "agent",
                    )}
                    choice={{ value: "", label: t("settings.responderAuto") }}
                    value={form.ci.responder ?? ""}
                    onChange={(value) => edit({ ci: { ...form.ci, responder: value || null } })}
                    allowDeselect={false}
                  />
                )}
                <Switch
                  label={t("settings.ciNetwork")}
                  description={t("settings.ciNetworkHelp")}
                  checked={form.ci.ci_network}
                  onChange={(e) =>
                    edit({ ci: { ...form.ci, ci_network: e.currentTarget.checked } })
                  }
                />
                <NumberInput
                  label={t("repo.requiredApprovals")}
                  description={t(
                    shown.upstream ? "settings.approvalsHelpUpstream" : "settings.approvalsHelp",
                  )}
                  value={form.ci.required_approvals}
                  onChange={(v) => edit({ ci: { ...form.ci, required_approvals: v } })}
                  min={0}
                  allowNegative={false}
                  allowDecimal={false}
                />
                <Stack gap="xs">
                  <Switch
                    label={t("release.rule")}
                    checked={form.plan.enabled}
                    onChange={(e) =>
                      edit({ plan: { ...form.plan, enabled: e.currentTarget.checked } })
                    }
                  />
                  {form.plan.enabled && (
                    <TextInput
                      label={t("release.times")}
                      error={timesError}
                      description={t("release.timesHelp")}
                      placeholder="09:00, 18:30, *:45"
                      value={form.plan.times}
                      onChange={(e) =>
                        edit({ plan: { ...form.plan, times: e.currentTarget.value } })
                      }
                    />
                  )}
                  <TextInput
                    label={t("release.zone")}
                    description={t("release.zoneHelp")}
                    placeholder="UTC"
                    value={form.plan.zone}
                    onChange={(e) => edit({ plan: { ...form.plan, zone: e.currentTarget.value } })}
                  />
                </Stack>
                <Stack gap="xs">
                  <Switch
                    label={t("preview.enable")}
                    description={t(baseline.upstream ? "preview.help" : "preview.upstream")}
                    disabled={!baseline.upstream}
                    checked={preview.enabled}
                    onChange={(e) =>
                      edit({ preview: { ...preview, enabled: e.currentTarget.checked } })
                    }
                  />
                  {preview.enabled && baseline.upstream && (
                    <>
                      <Text size="sm">GitHub · {baseline.upstream.repository}</Text>
                      {baseline.preview_registered && (
                        <>
                          <Text size="sm">{t("preview.registered")}</Text>
                          <Text size="xs" c="dimmed">
                            {t("preview.replace")}
                          </Text>
                        </>
                      )}
                      <Group grow gap="sm">
                        {(["app_id", "installation_id"] as const).map((key) => (
                          <TextInput
                            key={key}
                            label={t(key === "app_id" ? "account.appId" : "account.installationId")}
                            value={preview[key]}
                            onChange={(e) =>
                              edit({ preview: { ...preview, [key]: e.currentTarget.value } })
                            }
                          />
                        ))}
                      </Group>
                      <FileInput
                        label={t("account.privateKey")}
                        accept=".pem"
                        value={preview.file}
                        onChange={(file) => edit({ preview: { ...preview, file } })}
                      />
                    </>
                  )}
                </Stack>
                <Switch
                  label={t("settings.autoLand")}
                  description={
                    shown.upstream
                      ? t("settings.autoLandHelpUpstream", { host: shown.upstream.host })
                      : t("settings.autoLandHelp")
                  }
                  checked={form.ci.auto_land}
                  onChange={(e) => edit({ ci: { ...form.ci, auto_land: e.currentTarget.checked } })}
                />
                <Switch
                  label={t("settings.holdWhileFailing")}
                  description={
                    shown.upstream
                      ? t("settings.holdWhileFailingHelpUpstream", { host: shown.upstream.host })
                      : t("settings.holdWhileFailingHelp")
                  }
                  checked={form.ci.hold_while_failing}
                  onChange={(e) =>
                    edit({ ci: { ...form.ci, hold_while_failing: e.currentTarget.checked } })
                  }
                />
                <NumberInput
                  label={t("settings.reviewRounds")}
                  description={t("settings.reviewRoundsHelp")}
                  value={form.ci.review_rounds}
                  onChange={(v) => edit({ ci: { ...form.ci, review_rounds: v } })}
                  min={1}
                  max={20}
                  allowNegative={false}
                  allowDecimal={false}
                />
              </Stack>
            </Tabs.Panel>
            <Tabs.Panel value="labels" pt="md">
              <TagsInput
                label={t("repo.labels")}
                description={t("settings.labelsHelp")}
                value={form.labels}
                onChange={(v) => edit({ labels: v })}
                placeholder={t("settings.addLabel")}
                clearable
              />
            </Tabs.Panel>
          </Tabs>
        </Box>
      </form>
    </Card>
  );
}

/**
 * Archives the repository (read-only, out of every choice and roll-up; its
 * URLs still open) or unarchives it.
 */
function ArchiveControl({ repo }: { repo: Repository }) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const client = useQueryClient();
  const change = useMutation({
    mutationFn: (update: { revision: number; archived: boolean }) =>
      api.repos.update(repo.path, update),
    onSettled: () => {
      void client.invalidateQueries({ queryKey: keys.repos() });
      void client.invalidateQueries({ queryKey: keys.repo(repo.path) });
      void client.invalidateQueries({ queryKey: ["board"] });
    },
  });
  const archive = () =>
    ask({
      label: t("settings.archive"),
      message: t("settings.archiveConfirm", { repository: repo.path }),
      onConfirm: () => change.mutate({ revision: repo.revision, archived: true }),
    });
  return (
    <Stack gap="xs">
      {dialog}
      <Text size="sm" c="dimmed">
        {t(repo.archived ? "settings.archivedHelp" : "settings.archiveHelp")}
      </Text>
      <Group>
        <Button
          type="button"
          size="xs"
          variant="default"
          color={repo.archived ? undefined : "danger"}
          loading={change.isPending}
          onClick={() =>
            repo.archived ? change.mutate({ revision: repo.revision, archived: false }) : archive()
          }
        >
          {t(repo.archived ? "settings.unarchive" : "settings.archive")}
        </Button>
      </Group>
      {change.isError &&
        (isApiError(change.error, "conflict") ? (
          <Refusal>{t("settings.conflict")}</Refusal>
        ) : (
          <ErrorMessage error={change.error} />
        ))}
    </Stack>
  );
}
