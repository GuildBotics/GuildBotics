import {
  Badge,
  Button,
  Card,
  Group,
  Modal,
  NumberInput,
  Select,
  Stack,
  Switch,
  Tabs,
  TagsInput,
  Text,
  TextInput,
} from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FolderGit2, Plus } from "lucide-react";
import { useState } from "react";
import { isApiError } from "../../../api/client";
import * as api from "../../api/endpoints";
import type { Repository } from "../../api/types";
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
import { UpstreamTab } from "./UpstreamTab";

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
    <Card p="lg">
      <Header
        order={3}
        description={t("settings.repositoriesWorkspace", { workspace })}
        title={
          <Group gap="xs">
            {t("settings.repositories")}
            <Badge color="neutral" variant="light" size="sm">
              {items.length}
            </Badge>
          </Group>
        }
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
      {repos.isPending ? (
        <Loading />
      ) : repos.isError ? (
        <ErrorMessage error={repos.error} />
      ) : items.length === 0 ? (
        <Text size="sm" c="dimmed">
          {t("settings.noRepos")}
        </Text>
      ) : (
        <Stack gap={6} role="list" aria-label={t("settings.repositories")}>
          {items.map((r) => (
            <div key={r.path} role="listitem">
              <div className="setting-row">
                <FolderGit2 size={18} color="var(--color-text-subtle)" />
                <strong className="setting-row-name" style={{ overflowWrap: "anywhere" }}>
                  {r.path}
                </strong>
                {r.archived && <StateBadge>{t("settings.archived")}</StateBadge>}
                <Button
                  size="xs"
                  variant="default"
                  onClick={() => setEditing(editing === r.path ? null : r.path)}
                  aria-expanded={editing === r.path}
                >
                  {t("common.edit")}
                </Button>
              </div>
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
        </Stack>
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
            leftSection={<Text size="sm" c="dimmed">{`${workspace}/`}</Text>}
            leftSectionWidth={workspace.length * 8 + 24}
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

type RepoForm = {
  revision: number;
  default_branch: string;
  protected_branches: string[];
  /** `""` while the field is empty, which cannot be saved. */
  required_approvals: string | number;
  auto_land: boolean;
  hold_while_failing: boolean;
  /** `""` while the field is empty, which cannot be saved. */
  review_rounds: string | number;
  ci_network: boolean;
  responder: string | null;
  labels: string[];
};

const seed = (r: Repository): RepoForm => ({
  revision: r.revision,
  default_branch: r.default_branch,
  protected_branches: r.protected_branches,
  required_approvals: r.required_approvals,
  auto_land: r.auto_land,
  hold_while_failing: r.hold_while_failing,
  review_rounds: r.review_rounds,
  ci_network: r.ci_network,
  responder: r.responder.chosen ? r.responder.member : null,
  labels: r.labels,
});

/** A repository's editor: its basics, its upstream, its CI, and its ticket labels, as tabs. */
function RepoEditor({ repo, tab }: { repo: Repository; tab: "basic" | "ci" }) {
  const members = useMembers();
  const t = useT();
  const client = useQueryClient();
  // The form keeps the revision it was filled from, so a stale save is refused (409).
  const [form, setForm] = useState<RepoForm>(() => seed(repo));
  const save = useMutation({
    mutationFn: () =>
      api.repos.update(repo.path, {
        ...form,
        default_branch: form.default_branch.trim(),
        required_approvals: Number(form.required_approvals),
        review_rounds: Number(form.review_rounds),
      }),
    onSuccess: (r) => setForm(seed(r)),
    onSettled: () => {
      void client.invalidateQueries({ queryKey: keys.repos() });
      void client.invalidateQueries({ queryKey: keys.repo(repo.path) });
      void client.invalidateQueries({ queryKey: keys.ci() });
    },
  });
  const stale = form.revision !== repo.revision;
  if (repo.archived) {
    return (
      <Card p="md" mt="sm" mb="sm" withBorder>
        <ArchiveControl repo={repo} />
      </Card>
    );
  }
  const footer = (
    <Stack gap="xs" mt="md">
      {save.isError &&
        (isApiError(save.error, "conflict") ? (
          <Refusal>{t("settings.conflict")}</Refusal>
        ) : (
          <ErrorMessage error={save.error} />
        ))}
      {stale && (
        <Group gap="xs">
          <Text size="sm">{t("settings.changedElsewhere")}</Text>
          <Button size="compact-sm" variant="default" onClick={() => setForm(seed(repo))}>
            {t("settings.loadLatest")}
          </Button>
        </Group>
      )}
      {save.isSuccess && !stale && <Notice>{t("settings.saved")}</Notice>}
      <Group>
        <Button
          variant="filled"
          onClick={() => save.mutate()}
          disabled={save.isPending || form.required_approvals === "" || form.review_rounds === ""}
        >
          {t("common.save")}
        </Button>
      </Group>
    </Stack>
  );
  return (
    <Card p="md" mt="sm" mb="sm" withBorder>
      <Tabs defaultValue={tab}>
        <Tabs.List>
          <Tabs.Tab value="basic">{t("settings.tabBasic")}</Tabs.Tab>
          <Tabs.Tab value="upstream">{t("upstream.title")}</Tabs.Tab>
          <Tabs.Tab value="ci">{t("settings.tabCi")}</Tabs.Tab>
          <Tabs.Tab value="labels">{t("ticket.labels")}</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panel value="basic" pt="md">
          <Stack gap="md">
            <Stack gap={4}>
              <Text size="sm" fw={500}>
                {t("repo.cloneUrl")}
              </Text>
              <Group gap="xs" wrap="nowrap">
                <code>{repo.clone_url}</code>
                <CopyButton value={repo.clone_url} label={t("repo.copyCloneUrl")} />
              </Group>
            </Stack>
            <TextInput
              label={t("repo.defaultBranch")}
              description={repo.upstream ? t("upstream.defaultBranchFollows") : undefined}
              value={form.default_branch}
              readOnly={repo.upstream !== null}
              onChange={(e) => setForm({ ...form, default_branch: e.currentTarget.value })}
            />
            <TagsInput
              label={t("repo.protectedBranches")}
              description={t("settings.protectedHelp")}
              value={form.protected_branches}
              onChange={(v) => setForm({ ...form, protected_branches: v })}
              placeholder={t("settings.addBranch")}
              clearable
            />
          </Stack>
          {footer}
          <Stack gap={0} mt="xl">
            <Header order={4} title={t("settings.archive")} />
            <ArchiveControl repo={repo} />
          </Stack>
        </Tabs.Panel>
        <Tabs.Panel value="upstream" pt="md">
          <UpstreamTab repo={repo} />
        </Tabs.Panel>
        <Tabs.Panel value="ci" pt="md">
          <Stack gap="md">
            <Select
              label={t("settings.responder")}
              description={t("settings.responderHelp")}
              data={[
                { value: "", label: t("settings.responderAuto") },
                ...(members.data?.items ?? [])
                  .filter((m) => m.kind === "agent")
                  .map((m) => ({ value: m.name, label: m.name })),
              ]}
              value={form.responder ?? ""}
              onChange={(value) => setForm({ ...form, responder: value || null })}
              allowDeselect={false}
            />
            <Switch
              label={t("settings.ciNetwork")}
              description={t("settings.ciNetworkHelp")}
              checked={form.ci_network}
              onChange={(e) => setForm({ ...form, ci_network: e.currentTarget.checked })}
            />
            <NumberInput
              label={t("repo.requiredApprovals")}
              description={t(
                repo.upstream ? "settings.approvalsHelpUpstream" : "settings.approvalsHelp",
              )}
              value={form.required_approvals}
              onChange={(v) => setForm({ ...form, required_approvals: v })}
              min={0}
              allowNegative={false}
              allowDecimal={false}
            />
            <Switch
              label={t("settings.autoLand")}
              description={
                repo.upstream
                  ? t("settings.autoLandHelpUpstream", { host: repo.upstream.host })
                  : t("settings.autoLandHelp")
              }
              checked={form.auto_land}
              onChange={(e) => setForm({ ...form, auto_land: e.currentTarget.checked })}
            />
            <Switch
              label={t("settings.holdWhileFailing")}
              description={
                repo.upstream
                  ? t("settings.holdWhileFailingHelpUpstream", { host: repo.upstream.host })
                  : t("settings.holdWhileFailingHelp")
              }
              checked={form.hold_while_failing}
              onChange={(e) => setForm({ ...form, hold_while_failing: e.currentTarget.checked })}
            />
            <NumberInput
              label={t("settings.reviewRounds")}
              description={t("settings.reviewRoundsHelp")}
              value={form.review_rounds}
              onChange={(v) => setForm({ ...form, review_rounds: v })}
              min={1}
              max={20}
              allowNegative={false}
              allowDecimal={false}
            />
          </Stack>
          {footer}
        </Tabs.Panel>
        <Tabs.Panel value="labels" pt="md">
          <TagsInput
            label={t("repo.labels")}
            description={t("settings.labelsHelp")}
            value={form.labels}
            onChange={(v) => setForm({ ...form, labels: v })}
            placeholder={t("settings.addLabel")}
            clearable
          />
          {footer}
        </Tabs.Panel>
      </Tabs>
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
          size="xs"
          variant="default"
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
