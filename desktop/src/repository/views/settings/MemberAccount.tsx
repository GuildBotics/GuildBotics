import { SettingsList, SettingsRow, useUnsavedChanges } from "./SettingsList";
import {
  Button,
  Card,
  FileButton,
  Group,
  PasswordInput,
  SegmentedControl,
  Stack,
  Text,
  Textarea,
  TextInput,
} from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import * as api from "../../api/endpoints";
import { PROVIDERS, type AccountCredential, type IssuedToken, type Member } from "../../api/types";
import {
  CopyButton,
  ErrorMessage,
  Loading,
  MASKED_SECRET,
  Person,
  usePersonLabel,
  StateBadge,
  Time,
} from "../../components/common";
import { useConfirmation } from "../../components/Confirmation";
import { Header, Heading } from "../../../ui/Header";
import { InfoCallout } from "../../../ui/formParts";
import { PeopleToggle } from "../../components/PeoplePicker";
import { useT } from "../../i18n";
import { useMemberTokens, usePeople } from "../../query/hooks";
import { keys } from "../../query/keys";

/** Drafts only the operations explicitly chosen in this edit session. */
export function useMemberAccountDraft(member?: Member) {
  const client = useQueryClient();
  const [reviewerChanges, setReviewerChanges] = useState<Record<string, boolean>>({});
  const [accountForms, setAccountForms] = useState<Record<string, AccountForm | null>>({});
  const setAccount = (
    provider: string,
    update: (current?: AccountForm | null) => AccountForm | null | undefined,
  ) =>
    setAccountForms((forms) => {
      const form = update(forms[provider]);
      return form === undefined ? forms : { ...forms, [provider]: form };
    });
  const reviewers = [
    ...(member?.reviewers ?? []).filter((name) => reviewerChanges[name] !== false),
    ...Object.keys(reviewerChanges).filter(
      (name) => reviewerChanges[name] && !member?.reviewers.includes(name),
    ),
  ];

  return {
    dirty:
      Object.keys(reviewerChanges).length > 0 ||
      Object.values(accountForms).some(
        (form) =>
          form === null ||
          Boolean(form.token || form.app_id || form.installation_id || form.private_key),
      ),
    reviewers,
    toggleReviewer(name: string, on: boolean) {
      setReviewerChanges((changes) => {
        const next = { ...changes };
        if (on === member?.reviewers.includes(name)) delete next[name];
        else next[name] = on;
        return next;
      });
    },
    accountForms,
    setAccount,
    incomplete: Object.values(accountForms).some(
      (form) => form && hasCredentialInput(form) && !credentialOf(form),
    ),
    reset() {
      setReviewerChanges({});
      setAccountForms({});
    },
    async save() {
      if (!member || (!Object.keys(reviewerChanges).length && !Object.keys(accountForms).length))
        return;
      try {
        for (const [name, on] of Object.entries(reviewerChanges)) {
          await api.members.setReviewer(member.name, name, on);
          setReviewerChanges((changes) => {
            const remaining = { ...changes };
            delete remaining[name];
            return remaining;
          });
        }
        for (const [provider, form] of Object.entries(accountForms)) {
          if (form === null) {
            await api.members.deleteAccount(member.name, provider);
          } else {
            const credential = credentialOf(form);
            if (!credential) continue;
            await api.members.setAccount(member.name, provider, credential);
          }
          setAccountForms((forms) => {
            const remaining = { ...forms };
            delete remaining[provider];
            return remaining;
          });
        }
      } finally {
        await client.invalidateQueries({ queryKey: keys.members(), exact: true });
      }
    },
  };
}

type AccountDraft = ReturnType<typeof useMemberAccountDraft>;

export function MemberAccount({
  member,
  draft,
  saving,
}: {
  member: Member;
  draft: AccountDraft;
  saving: boolean;
}) {
  const t = useT();
  return (
    <Stack gap="lg">
      <div>
        <Header order={4} title={t("member.reviewers")} />
        <Reviewers member={member} draft={draft} disabled={saving} />
      </div>
      <div>
        <Header
          order={4}
          title={t("account.title")}
          description={t(member.kind === "owner" ? "account.explainOwner" : "account.explainAgent")}
        />
        <Stack gap="md">
          {PROVIDERS.map((p) => (
            <AccountRow
              key={p.name}
              member={member}
              provider={p.name}
              label={p.label}
              draft={draft}
              disabled={saving}
            />
          ))}
        </Stack>
      </div>
      <div>
        <Header order={4} title={t("token.title")} description={t("token.permissions")} />
        <Tokens name={member.name} />
      </div>
    </Stack>
  );
}

/** A member's accounts on upstream hosts, as a list row shows them. */
export function AccountBadges({ member }: { member?: Member }) {
  return PROVIDERS.map((p) => {
    const account = member?.accounts.find((a) => a.provider === p.name);
    return (
      account && (
        <StateBadge key={p.name} title={`${p.label} ${account.login}`}>
          <span className="member-account-provider">{p.label} </span>
          {account.login}
        </StateBadge>
      )
    );
  });
}

/** The code host's members the workspace's team does not have. */
export function OtherAccounts({
  members,
  action,
  children,
}: {
  members: Member[];
  action: (member: Member) => React.ReactNode;
  children: React.ReactNode;
}) {
  const t = useT();
  const [editing, setEditing] = useState<string | null>(null);
  return (
    <div>
      <Header order={4} title={t("member.others")} description={t("member.othersHelp")} />
      <SettingsList gap={6} aria-label={t("member.others")}>
        {members.map((m) => (
          <div key={m.name} role="listitem">
            <SettingsRow
              className="setting-row account-setting-row"
              name={m.display_name || m.name}
              open={editing === m.name}
              onToggle={() => setEditing(editing === m.name ? null : m.name)}
            >
              <Person
                name={m.name}
                displayName={m.display_name}
                kind={m.kind}
                avatarUrl={m.avatar_url ?? null}
                size={26}
                className="setting-row-name"
              />
              <AccountBadges member={m} />
              <StateBadge>{t(`member.kind.${m.kind}`)}</StateBadge>
              {action(m)}
            </SettingsRow>
            {editing === m.name && (
              <Card p="md" mt="sm" mb="sm" withBorder>
                <StandaloneMemberAccount member={m} />
              </Card>
            )}
          </div>
        ))}
        {children}
      </SettingsList>
    </div>
  );
}

function StandaloneMemberAccount({ member }: { member: Member }) {
  const t = useT();
  const draft = useMemberAccountDraft(member);
  useUnsavedChanges(draft.dirty);
  const save = useMutation({ mutationFn: draft.save });
  return (
    <Stack>
      <MemberAccount member={member} draft={draft} saving={save.isPending} />
      <Group justify="flex-end">
        {save.isError && <ErrorMessage title={t("account.saveError")} error={save.error} />}
        <Button loading={save.isPending} disabled={draft.incomplete} onClick={() => save.mutate()}>
          {t("account.save")}
        </Button>
      </Group>
    </Stack>
  );
}

function Reviewers({
  member,
  draft,
  disabled,
}: {
  member: Member;
  draft: AccountDraft;
  disabled: boolean;
}) {
  const t = useT();
  const { members, people } = usePeople();
  const personLabel = usePersonLabel();
  const names = draft.reviewers.map((name) => personLabel(name)).join(", ");
  const label = personLabel(member.name);
  return (
    <Stack gap="sm">
      <Text size="sm" c="var(--color-text-subtle)">
        {t("member.reviewersExplain", { name: label })}
      </Text>
      <Group gap="sm">
        {members.isError ? (
          <ErrorMessage error={members.error} retry={members.refetch} />
        ) : (
          <PeopleToggle
            people={people}
            except={member.name}
            shown={draft.reviewers}
            on={(name) => draft.reviewers.includes(name)}
            label={t("member.reviewersTrigger", {
              name: label,
              names: names || t("member.reviewersNobody"),
            })}
            help={t("member.reviewersHelp", { name: label })}
            onToggle={draft.toggleReviewer}
            disabled={disabled}
            position="bottom-start"
          />
        )}
        {!names && (
          <Text size="sm" c="dimmed">
            {t("member.reviewersNone")}
          </Text>
        )}
      </Group>
    </Stack>
  );
}

type AccountForm = {
  kind: "token" | "app";
  token: string;
  app_id: string;
  installation_id: string;
  private_key: string;
};

/** The credential a filled form sends, or `null` while something is missing. */
function credentialOf(f: AccountForm): AccountCredential | null {
  if (f.kind === "token") return f.token ? { token: f.token } : null;
  const app = {
    app_id: f.app_id.trim(),
    installation_id: f.installation_id.trim(),
    private_key: f.private_key,
  };
  return app.app_id && app.installation_id && app.private_key.trim() ? { app } : null;
}

function hasCredentialInput(f: AccountForm): boolean {
  return f.kind === "token"
    ? Boolean(f.token)
    : Boolean(f.app_id || f.installation_id || f.private_key);
}

function AccountRow({
  member,
  provider,
  label,
  draft,
  disabled,
}: {
  member: Member;
  provider: string;
  label: string;
  draft: AccountDraft;
  disabled: boolean;
}) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const account = member.accounts.find((a) => a.provider === provider);
  const pending = draft.accountForms[provider];
  const [fileError, setFileError] = useState(false);
  const fileRead = useRef(0);
  useEffect(
    () => () => {
      fileRead.current += 1;
    },
    [],
  );
  // Inputs are retained only for the open edit session and cleared after a successful write.
  const form = pending ?? {
    kind: account?.kind ?? "token",
    token: "",
    app_id: "",
    installation_id: "",
    private_key: "",
  };
  const setForm = (next: AccountForm) => draft.setAccount(provider, () => next);
  const field = (k: keyof AccountForm) => (e: { currentTarget: { value: string } }) =>
    setForm({ ...form, [k]: e.currentTarget.value });
  return (
    <Stack gap="xs">
      {dialog}
      <Group gap="xs">
        <Heading order={5}>{label}</Heading>
        {account ? (
          <>
            <StateBadge>{account.login}</StateBadge>
            <StateBadge>{t(`account.kind.${account.kind}`, { host: label })}</StateBadge>
            <Text span size="xs" c="dimmed">
              {t("account.setAt")} <Time value={account.set_at} />
            </Text>
            <Button
              size="compact-xs"
              variant="default"
              color="danger"
              disabled={disabled}
              onClick={() =>
                pending === null
                  ? setForm(form)
                  : ask({
                      label: t("account.remove"),
                      message: t("account.confirmRemove", { host: label, login: account.login }),
                      onConfirm: () => draft.setAccount(provider, () => null),
                      danger: true,
                    })
              }
            >
              {t(pending === null ? "account.undoRemove" : "account.remove")}
            </Button>
          </>
        ) : (
          <StateBadge>{t("account.none")}</StateBadge>
        )}
      </Group>
      {pending === null ? (
        <Text size="sm" c="dimmed">
          {t("account.removeOnSave")}
        </Text>
      ) : (
        <fieldset className="member-fields" disabled={disabled}>
          <Stack gap="xs">
            <SegmentedControl
              aria-label={t("account.form", { host: label })}
              value={form.kind}
              onChange={(v) => setForm({ ...form, kind: v as AccountForm["kind"] })}
              data={(["token", "app"] as const).map((k) => ({
                value: k,
                label: t(`account.kind.${k}`, { host: label }),
              }))}
              style={{ alignSelf: "flex-start" }}
            />
            {form.kind === "token" ? (
              <PasswordInput
                label={t(account ? "account.replaceToken" : "account.token", { host: label })}
                autoComplete="off"
                placeholder={account?.kind === "token" ? MASKED_SECRET : undefined}
                value={form.token}
                onChange={field("token")}
              />
            ) : (
              <>
                <Text size="xs" c="dimmed">
                  {t("account.appHelp", { host: label })}
                </Text>
                <Group grow gap="sm">
                  <TextInput
                    label={t("account.appId")}
                    autoComplete="off"
                    value={form.app_id}
                    onChange={field("app_id")}
                  />
                  <TextInput
                    label={t("account.installationId")}
                    autoComplete="off"
                    value={form.installation_id}
                    onChange={field("installation_id")}
                  />
                </Group>
                <Textarea
                  label={t("account.privateKey")}
                  autoComplete="off"
                  spellCheck={false}
                  rows={4}
                  styles={{ input: { fontFamily: "var(--mantine-font-family-monospace)" } }}
                  placeholder={account?.kind === "app" ? MASKED_SECRET : undefined}
                  value={form.private_key}
                  onChange={field("private_key")}
                />
                <FileButton
                  accept=".pem,application/x-pem-file"
                  inputProps={{ "aria-label": t("account.privateKeyFile") }}
                  onChange={(file) => {
                    if (!file) return;
                    setFileError(false);
                    const read = ++fileRead.current;
                    void file.text().then(
                      (private_key) => {
                        if (read !== fileRead.current) return;
                        draft.setAccount(provider, (pending) => {
                          if (pending === null) return;
                          const latest = pending ?? form;
                          if (latest.kind === "app") return { ...latest, private_key };
                        });
                      },
                      () => {
                        if (read === fileRead.current) setFileError(true);
                      },
                    );
                  }}
                >
                  {(props) => (
                    <Button
                      {...props}
                      size="xs"
                      variant="default"
                      style={{ alignSelf: "flex-start" }}
                    >
                      {t("account.privateKeyFile")}
                    </Button>
                  )}
                </FileButton>
                {fileError && <ErrorMessage message={t("account.privateKeyReadError")} />}
              </>
            )}
            {hasCredentialInput(form) && !credentialOf(form) && (
              <Text size="sm" c="var(--color-danger-text)">
                {t("account.incomplete")}
              </Text>
            )}
          </Stack>
        </fieldset>
      )}
    </Stack>
  );
}

/** A member's tokens: issued once, listed, revoked. */
function Tokens({ name }: { name: string }) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const client = useQueryClient();
  const tokens = useMemberTokens(name);
  const [label, setLabel] = useState("");
  useUnsavedChanges(Boolean(label));
  // The issued token lives only in this component's state and is shown once.
  const [issued, setIssued] = useState<IssuedToken | null>(null);
  const settle = () => void client.invalidateQueries({ queryKey: keys.memberTokens(name) });
  const issue = useMutation({
    mutationFn: () => api.members.issueToken(name, label.trim()),
    onSuccess: (tok) => {
      setIssued(tok);
      setLabel("");
    },
    onSettled: settle,
  });
  const revoke = useMutation({
    mutationFn: (id: string) => api.members.revokeToken(name, id),
    onSettled: settle,
  });

  return (
    <Stack gap="md">
      {dialog}
      {tokens.isPending ? (
        <Loading />
      ) : tokens.isError ? (
        <ErrorMessage error={tokens.error} />
      ) : tokens.data.items.length === 0 ? (
        <Text size="sm" c="dimmed">
          {t("token.none")}
        </Text>
      ) : (
        <Stack gap={6}>
          {tokens.data.items.map((tk) => (
            <div key={tk.id}>
              <div className="setting-row">
                <Text span size="sm" className="setting-row-name" title={tk.id}>
                  {tk.label || t("token.unnamed")}{" "}
                  <Text span size="xs" c="dimmed">
                    {t("token.created")} <Time value={tk.created_at} /> · {t("token.lastUsed")}{" "}
                    {tk.last_used_at ? <Time value={tk.last_used_at} /> : "—"}
                  </Text>
                </Text>
                <Button
                  size="xs"
                  variant="default"
                  color="danger"
                  disabled={revoke.isPending}
                  onClick={() =>
                    ask({
                      label: t("token.revoke"),
                      message: t("token.confirmRevoke", { label: tk.label || t("token.unnamed") }),
                      onConfirm: () => revoke.mutate(tk.id),
                      danger: true,
                    })
                  }
                >
                  {t("token.revoke")}
                </Button>
              </div>
              {revoke.isError && revoke.variables === tk.id && (
                <ErrorMessage title={t("token.revokeError")} error={revoke.error} />
              )}
            </div>
          ))}
        </Stack>
      )}
      <form
        onSubmit={(e) => {
          e.preventDefault();
          issue.mutate();
        }}
      >
        <Group align="flex-end" gap="sm">
          <TextInput
            label={t("token.label")}
            value={label}
            onChange={(e) => setLabel(e.currentTarget.value)}
            style={{ flex: 1 }}
          />
          <Button type="submit" variant="default" disabled={issue.isPending}>
            {t("token.issue")}
          </Button>
        </Group>
      </form>
      {issue.isError && <ErrorMessage title={t("token.issueError")} error={issue.error} />}
      {issued && (
        <div role="status">
          <InfoCallout title={t("token.showOnce")}>
            <Group gap="xs">
              <code className="secret">{issued.token}</code>
              <CopyButton value={issued.token} />
              <Button size="compact-xs" variant="default" ml="auto" onClick={() => setIssued(null)}>
                {t("token.done")}
              </Button>
            </Group>
          </InfoCallout>
        </div>
      )}
    </Stack>
  );
}
