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
import { useState } from "react";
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
import { Header } from "../../../ui/Header";
import { PeopleToggle } from "../../components/PeoplePicker";
import { useT } from "../../i18n";
import { useMemberTokens, usePeople } from "../../query/hooks";
import { keys } from "../../query/keys";

/** What the code host keeps of a member, each change saved as it is made. */
export function MemberAccount({ member }: { member: Member }) {
  const t = useT();
  return (
    <Stack gap="lg">
      <Text size="sm" c="var(--color-text-subtle)">
        {t("member.savedAtOnce")}
      </Text>
      <div>
        <Header order={4} title={t("member.reviewers")} />
        <Reviewers member={member} />
      </div>
      <div>
        <Header
          order={4}
          title={t("account.title")}
          description={t(member.kind === "owner" ? "account.explainOwner" : "account.explainAgent")}
        />
        <Stack gap="md">
          {PROVIDERS.map((p) => (
            <AccountRow key={p.name} member={member} provider={p.name} label={p.label} />
          ))}
        </Stack>
      </div>
      <div>
        <Header order={4} title={t("token.title")} />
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
        <StateBadge key={p.name} tone="success">
          {p.label} {account.login}
        </StateBadge>
      )
    );
  });
}

/** The code host's members the workspace's team does not have. */
export function OtherAccounts({ members }: { members: Member[] }) {
  const t = useT();
  const [editing, setEditing] = useState<string | null>(null);
  return (
    <div>
      <Header order={4} title={t("member.others")} description={t("member.othersHelp")} />
      <Stack gap={6} role="list" aria-label={t("member.others")}>
        {members.map((m) => (
          <div key={m.name} role="listitem">
            <div className="setting-row">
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
              <Button
                size="xs"
                variant="default"
                onClick={() => setEditing(editing === m.name ? null : m.name)}
                aria-expanded={editing === m.name}
              >
                {t("common.edit")}
              </Button>
            </div>
            {editing === m.name && (
              <Card p="md" mt="sm" mb="sm" withBorder>
                <MemberAccount member={m} />
              </Card>
            )}
          </div>
        ))}
      </Stack>
    </div>
  );
}

/** Who is asked to review every pull request the member opens: one at a time, as on a pull request. */
function Reviewers({ member }: { member: Member }) {
  const t = useT();
  const people = usePeople();
  const client = useQueryClient();
  const toggle = useMutation({
    mutationFn: ({ name, on }: { name: string; on: boolean }) =>
      api.members.setReviewer(member.name, name, on),
    onSettled: () => void client.invalidateQueries({ queryKey: keys.members(), exact: true }),
  });
  const personLabel = usePersonLabel();
  const names = member.reviewers.map((name) => personLabel(name, true)).join(", ");
  const label = personLabel(member.name);
  return (
    <Stack gap="sm">
      <Text size="sm" c="var(--color-text-subtle)">
        {t("member.reviewersExplain", { name: label })}
      </Text>
      <Group gap="sm">
        <PeopleToggle
          people={people}
          except={member.name}
          shown={member.reviewers}
          on={(name) => member.reviewers.includes(name)}
          label={t("member.reviewersTrigger", {
            name: label,
            names: names || t("member.reviewersNobody"),
          })}
          help={t("member.reviewersHelp", { name: label })}
          onToggle={(name, on) => toggle.mutate({ name, on })}
          disabled={toggle.isPending}
          position="bottom-start"
        />
        {!names && (
          <Text size="sm" c="dimmed">
            {t("member.reviewersNone")}
          </Text>
        )}
      </Group>
      {toggle.isError && <ErrorMessage error={toggle.error} />}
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

function AccountRow({
  member,
  provider,
  label,
}: {
  member: Member;
  provider: string;
  label: string;
}) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const client = useQueryClient();
  const account = member.accounts.find((a) => a.provider === provider);
  // The secrets live only in this form until they are sent; they are never shown again.
  const empty: AccountForm = {
    kind: account?.kind ?? "token",
    token: "",
    app_id: "",
    installation_id: "",
    private_key: "",
  };
  const [form, setForm] = useState(empty);
  const credential = credentialOf(form);
  const settle = () => void client.invalidateQueries({ queryKey: keys.members() });
  const set = useMutation({
    mutationFn: (c: AccountCredential) => api.members.setAccount(member.name, provider, c),
    onSuccess: () => setForm((f) => ({ ...empty, kind: f.kind })),
    onSettled: settle,
  });
  const remove = useMutation({
    mutationFn: () => api.members.deleteAccount(member.name, provider),
    onSettled: settle,
  });
  const field = (k: keyof AccountForm) => (e: { currentTarget: { value: string } }) =>
    setForm({ ...form, [k]: e.currentTarget.value });
  return (
    <Stack gap="xs">
      {dialog}
      <Group gap="xs">
        <Text fw={600} size="sm">
          {label}
        </Text>
        {account ? (
          <>
            <StateBadge tone="success">{account.login}</StateBadge>
            <StateBadge>{t(`account.kind.${account.kind}`, { host: label })}</StateBadge>
            <Text span size="xs" c="dimmed">
              {t("account.setAt")} <Time value={account.set_at} />
            </Text>
            <Button
              size="compact-xs"
              variant="default"
              color="danger"
              disabled={remove.isPending}
              onClick={() =>
                ask({
                  label: t("account.remove"),
                  message: t("account.confirmRemove", { host: label, login: account.login }),
                  onConfirm: () => remove.mutate(),
                  danger: true,
                })
              }
            >
              {t("account.remove")}
            </Button>
          </>
        ) : (
          <StateBadge>{t("account.none")}</StateBadge>
        )}
      </Group>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (credential) set.mutate(credential);
        }}
      >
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
                onChange={(f) =>
                  void f?.text().then((private_key) => setForm((cur) => ({ ...cur, private_key })))
                }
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
            </>
          )}
          <Group justify="flex-end">
            <Button type="submit" variant="default" disabled={set.isPending || !credential}>
              {t("account.save")}
            </Button>
          </Group>
        </Stack>
      </form>
      {(set.isError || remove.isError) && <ErrorMessage error={set.error ?? remove.error} />}
    </Stack>
  );
}

/** A member's tokens (a runner's on Settings → CI): issued once, listed, revoked. */
export function Tokens({ name }: { name: string }) {
  const t = useT();
  const { ask, dialog } = useConfirmation();
  const client = useQueryClient();
  const tokens = useMemberTokens(name);
  const [label, setLabel] = useState("");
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
      {issued && (
        <Card
          p="sm"
          role="alert"
          style={{
            borderColor: "var(--color-warning-border)",
            background: "var(--color-warning-bg)",
          }}
        >
          <Stack gap="xs">
            <Text size="sm" c="var(--color-warning-text)">
              {t("token.showOnce")}
            </Text>
            <Group gap="xs" wrap="nowrap">
              <code className="secret">{issued.token}</code>
              <CopyButton value={issued.token} />
              <Button size="compact-sm" variant="default" ml="auto" onClick={() => setIssued(null)}>
                {t("token.done")}
              </Button>
            </Group>
          </Stack>
        </Card>
      )}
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
            <div className="setting-row" key={tk.id}>
              <Text span size="sm" className="setting-row-name">
                <strong>{tk.label || tk.id}</strong>{" "}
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
                    message: t("token.confirmRevoke", { label: tk.label || tk.id }),
                    onConfirm: () => revoke.mutate(tk.id),
                    danger: true,
                  })
                }
              >
                {t("token.revoke")}
              </Button>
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
      {(issue.isError || revoke.isError) && <ErrorMessage error={issue.error ?? revoke.error} />}
    </Stack>
  );
}
