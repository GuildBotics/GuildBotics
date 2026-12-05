import {
  ActionIcon,
  Button,
  Modal,
  Popover,
  Group,
  Select,
  Stack,
  Text,
  TextInput,
} from "@mantine/core";
import { useDebouncedValue } from "@mantine/hooks";
import { useQuery } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import {
  evaluateGrant,
  type DocumentGrant,
  type GrantAccess,
  type GrantScope,
  type LocalGrants,
  type EnvironmentAccessStatus,
} from "../api/client";
import { useServerMachineLabel } from "../serverMachine";
import { StateBadge } from "../repository/components/common";
import { useT } from "../repository/i18n";
import { Header } from "../ui/Header";

/** What a row or a new entry may be granted: the two accesses, or closed. */
type Access = GrantAccess | "deny";
const GRANT_ACCESSES: Access[] = ["read", "read_write"];
const DEVICE_ACCESSES: Access[] = ["read", "read_write", "deny"];

/** Keystrokes settle for this long before the device is asked about the text. */
const LOOKUP_DEBOUNCE_MS = 300;

/** The workspace's shared directories under the home. */
export function DocumentsCard({
  documents,
  status,
  initialPath,
  onChange,
}: {
  documents: DocumentGrant[];
  status?: EnvironmentAccessStatus;
  initialPath?: string;
  onChange: (documents: DocumentGrant[]) => void;
}) {
  const { t } = useTranslation();
  const present = (path: string) => status?.documents.find((row) => row.grant === path)?.present;
  // What GuildBotics grants on its own (the exchange directory): listed first
  // in the device's spelling, and neither editable nor addable again.
  const builtin = status?.documents.filter((row) => row.builtin) ?? [];
  return (
    <AccessCard
      key={initialPath}
      id="grants-documents"
      testId="grants:document"
      initialPath={initialPath}
      title={t("setup.intelligence.documents.title")}
      description={t("setup.intelligence.documents.description")}
      empty={t("setup.intelligence.documents.empty")}
      placeholder={t("setup.intelligence.documents.pathPlaceholder")}
      accesses={GRANT_ACCESSES}
      scopeOf={() => "document"}
      taken={(path) =>
        builtin.some((row) => row.grant === path) || documents.some((grant) => grant.path === path)
      }
      onAdd={(path, access) => onChange([...documents, { path, access: access as GrantAccess }])}
      rows={[
        ...builtin.map((row) => ({
          key: `builtin:${row.grant}`,
          name: row.grant,
          state: <StateBadge>{t("setup.intelligence.documents.builtin")}</StateBadge>,
          access: (
            <Text size="sm" c="dimmed" style={{ whiteSpace: "nowrap" }}>
              {accessLabel(t, row.access as Access)}
            </Text>
          ),
        })),
        ...documents.map((grant) => ({
          key: grant.path,
          name: grant.path,
          state: <PresenceBadge present={present(grant.path)} />,
          access: (
            <AccessSelect
              path={grant.path}
              accesses={GRANT_ACCESSES}
              value={grant.access}
              onChange={(access) =>
                onChange(
                  documents.map((g) =>
                    g.path === grant.path ? { ...g, access: access as GrantAccess } : g,
                  ),
                )
              }
            />
          ),
          onRemove: () => onChange(documents.filter((g) => g.path !== grant.path)),
        })),
      ]}
    />
  );
}

/**
 * Every directory this device opens or closes for agents: the paths and
 * denies the user added (one three-way access each, so a deny can become a
 * grant in place), the install locations its PATH leads to (readable unless
 * denied), and what stays closed regardless -- the built-in credential
 * directories and PATH entries that fall inside them.
 *
 * Rows are matched to the setting by the spelling the device reports for
 * them (`grant`), never by re-deriving it here: how a path is written
 * relative to the home differs between OSes.
 */
export function DeviceAccessCard({
  local,
  status,
  initialPath,
  onChange,
}: {
  local: LocalGrants;
  status?: EnvironmentAccessStatus;
  initialPath?: string;
  onChange: (local: LocalGrants) => void;
}) {
  const { t } = useTranslation();
  const machine = useServerMachineLabel();
  const own: { path: string; access: Access }[] = [
    ...local.paths,
    ...local.deny.map((entry) => ({ path: entry, access: "deny" as const })),
  ];
  const setOwn = (target: string, access: Access | null) =>
    onChange({
      paths: [
        ...local.paths.filter((g) => g.path !== target),
        ...(access && access !== "deny" ? [{ path: target, access }] : []),
      ],
      deny: [
        ...local.deny.filter((entry) => entry !== target),
        ...(access === "deny" ? [target] : []),
      ],
    });
  const closed = (status?.denied.filter((d) => d.builtin) ?? []).map((d) => ({
    path: d.path,
    note: t("setup.intelligence.deviceAccess.builtin"),
  }));

  return (
    <AccessCard
      key={initialPath}
      id="grants-device"
      testId="grants:device"
      initialPath={initialPath}
      title={t("setup.intelligence.deviceAccess.title")}
      description={t("setup.intelligence.deviceAccess.description")}
      empty={t("setup.intelligence.deviceAccess.empty")}
      placeholder={t("setup.intelligence.deviceAccess.pathPlaceholder")}
      accesses={DEVICE_ACCESSES}
      scopeOf={(access) => (access === "deny" ? "deny" : "local")}
      taken={(path) => own.some((row) => row.path === path)}
      onAdd={(path, access) => setOwn(path, access)}
      rows={[
        ...own.map((row) => ({
          key: `own:${row.path}`,
          name: row.path,
          state:
            status?.paths.find((g) => g.grant === row.path)?.present === false ? (
              <StateBadge tone="danger">
                {t("setup.intelligence.grants.absentHere", { machine })}
              </StateBadge>
            ) : undefined,
          access: (
            <AccessSelect
              path={row.path}
              accesses={DEVICE_ACCESSES}
              value={row.access}
              onChange={(access) => setOwn(row.path, access)}
            />
          ),
          onRemove: () => setOwn(row.path, null),
        })),
        ...closed.map((row) => ({
          key: `closed:${row.path}`,
          name: row.path,
          state: <StateBadge>{row.note}</StateBadge>,
          access: (
            <Text size="sm" c="dimmed">
              {t("setup.intelligence.deviceAccess.deny")}
            </Text>
          ),
        })),
      ]}
    />
  );
}

type AccessRow = {
  key: string;
  /** The path as saved, naming the row's controls. */
  name: string;
  state?: ReactNode;
  access: ReactNode;
  /** Absent for rows the user cannot remove (derived or built in). */
  onRemove?: () => void;
};

/**
 * Both directory scopes use the same list and path validation dialog.
 */
function AccessCard({
  id,
  testId,
  initialPath = "",
  title,
  description,
  empty,
  placeholder,
  accesses,
  scopeOf,
  taken,
  onAdd,
  rows,
}: {
  /** Anchor for a system alert to scroll to. */
  id: string;
  testId: string;
  /** What the path field starts with: a directory another screen sent here. */
  initialPath?: string;
  title: string;
  description: string;
  empty: string;
  placeholder: string;
  accesses: Access[];
  /** Which judgement a path with this access needs. */
  scopeOf: (access: Access) => GrantScope;
  taken: (path: string) => boolean;
  onAdd: (path: string, access: Access) => void;
  rows: AccessRow[];
}) {
  const { t } = useTranslation();
  const machine = useServerMachineLabel();
  const [adding, setAdding] = useState(Boolean(initialPath));
  const [path, setPath] = useState(initialPath);
  const [access, setAccess] = useState<Access>("read");
  const scope = scopeOf(access);
  const { typed, judged } = useGrantJudgement(scope, path, access);
  const duplicate = taken(path.trim());
  const canAdd = Boolean(typed) && !duplicate && judged?.valid === true;
  const addLabel = t("setup.intelligence.grants.add");
  const repoT = useT();
  const close = () => {
    setAdding(false);
    setPath("");
    setAccess("read");
  };

  return (
    <Stack gap="sm" id={id} data-testid={testId}>
      <Header
        order={4}
        grow
        title={title}
        description={description}
        action={
          <Button
            size="xs"
            variant="default"
            leftSection={<Plus size={14} />}
            onClick={() => setAdding(true)}
          >
            {addLabel}
          </Button>
        }
      />
      <div className="list" role={rows.length ? "list" : undefined} aria-label={title}>
        {rows.length === 0 ? (
          <div className="empty-row">{empty}</div>
        ) : (
          rows.map((row) => (
            <div key={row.key} className="setting-row environment-grant-row" role="listitem">
              <Popover position="bottom-start" width="target">
                <Popover.Target>
                  <Button
                    variant="default"
                    size="compact-xs"
                    className="setting-row-name setting-row-summary"
                    fz="sm"
                    ff="monospace"
                  >
                    {row.name}
                  </Button>
                </Popover.Target>
                <Popover.Dropdown>
                  <Text size="sm" ff="monospace" style={{ overflowWrap: "anywhere" }}>
                    {row.name}
                  </Text>
                </Popover.Dropdown>
              </Popover>
              <div>{row.state}</div>
              <div>{row.access}</div>
              <div>
                {row.onRemove && (
                  <ActionIcon
                    aria-label={t("setup.intelligence.grants.remove", { path: row.name })}
                    color="danger"
                    size="sm"
                    onClick={row.onRemove}
                  >
                    <Trash2 size={14} />
                  </ActionIcon>
                )}
              </div>
            </div>
          ))
        )}
      </div>
      <Modal
        opened={adding}
        onClose={close}
        title={addLabel}
        centered
        closeButtonProps={{ "aria-label": repoT("common.close") }}
      >
        <form
          onSubmit={(event) => {
            event.preventDefault();
            if (canAdd) {
              onAdd(typed, access);
              close();
            }
          }}
        >
          <Stack gap="sm">
            <TextInput
              label={t("setup.intelligence.grants.path")}
              placeholder={placeholder}
              value={path}
              data-autofocus
              onChange={(event) => setPath(event.currentTarget.value)}
              error={
                duplicate
                  ? t("setup.intelligence.grants.duplicate")
                  : judged && !judged.valid
                    ? judged.reason
                    : undefined
              }
            />
            <Select
              label={t("setup.intelligence.grants.access")}
              data={accesses.map((value) => ({ value, label: accessLabel(t, value) }))}
              value={access}
              onChange={(value) => setAccess((value as Access) ?? "read")}
              allowDeselect={false}
            />
            {judged?.valid && !judged.present && scope === "document" && (
              <Text size="xs" c="dimmed">
                {t("setup.intelligence.grants.absentHere", { machine })}
              </Text>
            )}
            <Group justify="flex-end">
              <Button variant="filled" type="submit" size="xs" disabled={!canAdd}>
                {addLabel}
              </Button>
            </Group>
          </Stack>
        </form>
      </Modal>
    </Stack>
  );
}

function accessLabel(t: (key: string) => string, value: Access): string {
  return value === "deny"
    ? t("setup.intelligence.deviceAccess.deny")
    : t(`setup.intelligence.grants.accessLabels.${value}`);
}

function AccessSelect({
  path,
  accesses,
  value,
  onChange,
}: {
  path: string;
  accesses: Access[];
  value: Access;
  onChange: (value: Access) => void;
}) {
  const { t } = useTranslation();
  return (
    <Select
      size="xs"
      aria-label={t("setup.intelligence.grants.accessFor", { path })}
      data={accesses.map((option) => ({ value: option, label: accessLabel(t, option) }))}
      value={value}
      onChange={(next) => next && onChange(next as Access)}
      allowDeselect={false}
      w="100%"
    />
  );
}

/** Ask the device what a typed path would mean, once the typing settles. */
function useGrantJudgement(scope: GrantScope, path: string, access: Access) {
  const [typed] = useDebouncedValue(path.trim(), LOOKUP_DEBOUNCE_MS);
  const settled = typed === path.trim();
  const grantAccess = access === "deny" ? undefined : access;
  const evaluation = useQuery({
    queryKey: ["grant-evaluation", scope, typed, grantAccess ?? ""],
    queryFn: () => evaluateGrant({ scope, path: typed, access: grantAccess }),
    enabled: typed.length > 0,
  });
  // The judgement is about the debounced text; while newer keystrokes are
  // pending it would describe something the field no longer shows.
  return { typed, judged: typed && settled ? evaluation.data : undefined };
}

function PresenceBadge({ present }: { present: boolean | undefined }) {
  const { t } = useTranslation();
  const machine = useServerMachineLabel();
  if (present === undefined) return null;
  return present ? (
    <StateBadge tone="success">
      {t("setup.intelligence.grants.presentHere", { machine })}
    </StateBadge>
  ) : (
    <StateBadge tone="warning">{t("setup.intelligence.grants.absentHere", { machine })}</StateBadge>
  );
}
