import { Disclosure } from "../../ui/Disclosure";
import { useTranslation } from "react-i18next";
// Small shared presentational components, built from Mantine as GuildBotics
// Desktop's are.

import {
  ActionIcon,
  Alert,
  Anchor,
  Avatar,
  Badge,
  Button,
  Card,
  CopyButton as MantineCopy,
  Group,
  Menu,
  Text,
  Tooltip,
} from "@mantine/core";
import { Anvil, Check, Copy, SmilePlus } from "lucide-react";
import { useCallback, useState, type ReactNode } from "react";
import { ApiError, isApiError } from "../../api/client";
import {
  REACTIONS,
  type Comment,
  type MemberKind,
  type Reaction,
  type ReactionEntry,
} from "../api/types";
import { useT, type Translate } from "../i18n";
import { useMemberAvatar, useMemberLookup, useSession } from "../query/hooks";
import { Link, ServiceLink, useFragmentTarget } from "../router/Router";
import { href } from "../router/routes";
import { Markdown } from "./Markdown";
import { MarkdownField } from "./MarkdownField";

/** What a secret field shows while one is saved (the secret itself is never shown), as in GuildBotics Desktop. */
export const MASKED_SECRET = "••••••••••••";

export function Loading() {
  const t = useT();
  return (
    <Text size="sm" c="dimmed" role="status">
      {t("common.loading")}
    </Text>
  );
}

/** Shows an API error; a 404 of an optional endpoint reads "not available yet". */
export function ErrorMessage({
  error,
  optional,
  retry,
  message,
  title,
}:
  | { error: unknown; retry?: () => void; optional?: boolean; message?: never; title?: string }
  | {
      message: string;
      error?: never;
      optional?: never;
      retry?: never;
      title?: string;
    }) {
  const t = useT();
  if (optional && (isApiError(error, undefined, 404) || isApiError(error, undefined, 501))) {
    return (
      <Text size="sm" c="dimmed">
        {t("common.notAvailableYet")}
      </Text>
    );
  }
  return (
    <Refusal title={title}>
      {message ?? errorText(error, t)}
      {retry && (
        <Button ml="xs" size="compact-sm" variant="default" onClick={() => retry()}>
          {t("common.retry")}
        </Button>
      )}
    </Refusal>
  );
}

/** Shared guidance, including the places that embed an error in a notice. */
export function errorText(error: unknown, t: Translate): string {
  if (isApiError(error, "session_changed")) return t("common.sessionChanged");
  if (isApiError(error, "network")) return t("common.networkError");
  if (isApiError(error, "repo_archived")) return t("common.repoArchived");
  if (error instanceof ApiError) {
    const { code } = error;
    if (
      code === "retry_runner_ineligible" ||
      code === "retry_runner_excluded" ||
      code === "runner_builtin" ||
      code === "runner_online" ||
      code === "runner_holds_attempts"
    ) {
      return t(`ci.error.${code}`);
    }
    if (
      code === "promotion_blocked" ||
      code === "release_point_first" ||
      code === "release_not_newer" ||
      code === "release_not_verified" ||
      code === "release_verification_changed" ||
      code === "release_tag_exists" ||
      code === "release_pipeline_invalid"
    ) {
      return t(`release.error.${code}`);
    }
  }
  const message = error instanceof Error ? error.message : String(error);
  return isApiError(error, undefined, 403) ? `${t("common.forbidden")} ${message}` : message;
}

/** A refusal or failure the user should read: an alert in GuildBotics' danger tone. */
export function Refusal({ children, title }: { children: ReactNode; title?: string }) {
  return (
    <Alert color="danger" role="alert" p="xs" title={title}>
      <Text component="div" size="sm">
        {children}
      </Text>
    </Alert>
  );
}

/** Raw output of a failed check, folded until it is needed. */
export function DiagnosticOutput({ detail }: { detail: string | null }) {
  const t = useT();
  if (!detail) return null;
  return (
    <Disclosure
      className="disclosure-muted"
      style={{ overflowWrap: "anywhere" }}
      heading={t("ci.settings.diagnosticOutput")}
    >
      <code>{detail}</code>
    </Disclosure>
  );
}

/** A short confirmation (saved, created). */
export function Notice({ children }: { children: ReactNode }) {
  return (
    <Text size="sm" c="var(--color-success-text)" role="status">
      {children}
    </Text>
  );
}

/** As much of a moment as tells it apart now: the time, yesterday, the day of a year, or the years. */
function briefly(d: Date, lang: string) {
  const now = new Date();
  const isDaysAgo = (days: number) =>
    d.toDateString() ===
    new Date(now.getFullYear(), now.getMonth(), now.getDate() - days).toDateString();
  if (isDaysAgo(0)) return d.toLocaleTimeString(lang, { hour: "numeric", minute: "2-digit" });
  if (isDaysAgo(1)) return new Intl.RelativeTimeFormat(lang, { numeric: "auto" }).format(-1, "day");
  const anniversary = new Date(now.getFullYear(), d.getMonth(), d.getDate());
  const years = now.getFullYear() - d.getFullYear() - (anniversary > now ? 1 : 0);
  return years > 0
    ? new Intl.RelativeTimeFormat(lang).format(-years, "year")
    : d.toLocaleDateString(lang, { month: "numeric", day: "numeric" });
}

/**
 * A moment in the reader's language; `date` shows only its day, and `brief` only what tells it
 * apart now, for a narrow column of a list that shows the whole elsewhere.
 */
export function Time({
  value,
  date,
  timeOnly,
  brief,
}: {
  value: string | null | undefined;
  date?: boolean;
  timeOnly?: boolean;
  brief?: boolean;
}) {
  const { i18n } = useTranslation();
  const lang = i18n.language;
  if (!value) return null;
  const d = new Date(value);
  const shown = date
    ? d.toLocaleDateString(lang, { year: "numeric", month: "2-digit", day: "2-digit" })
    : timeOnly
      ? d.toLocaleTimeString(lang)
      : brief
        ? briefly(d, lang)
        : d.toLocaleString(lang);
  return (
    <time dateTime={value} title={value}>
      {Number.isNaN(d.getTime()) ? value : shown}
    </time>
  );
}

/** Shows a commit ID and links to its commit page when available. */
export function Sha({
  repo,
  url,
  value,
  full = false,
  shortLength = 10,
  label,
}: ({ repo: string; url?: never } | { repo?: never; url?: string | null }) & {
  value: string;
  full?: boolean;
  shortLength?: number;
  label?: string;
}) {
  if (!value) return <code>—</code>;
  const short = value.slice(0, shortLength);
  const hash = (
    <code className="sha" title={value}>
      {full ? value : short}
    </code>
  );
  if (repo !== undefined) {
    return (
      <Link to={href.commit(repo, value)} aria-label={label ? `${short} ${label}` : undefined}>
        {hash}
      </Link>
    );
  }
  return url ? (
    <Anchor component={ServiceLink} url={url}>
      {hash}
    </Anchor>
  ) : (
    hash
  );
}

export function CopyButton({ value, label }: { value: string; label?: string }) {
  const t = useT();
  return (
    <MantineCopy value={value} timeout={2000}>
      {({ copied, copy }) => (
        <Tooltip label={copied ? t("common.copied") : (label ?? t("common.copy"))} withArrow>
          <ActionIcon
            color="neutral"
            size="sm"
            onClick={copy}
            aria-label={label ?? t("common.copy")}
          >
            {copied ? <Check size={14} /> : <Copy size={14} />}
          </ActionIcon>
        </Tooltip>
      )}
    </MantineCopy>
  );
}

/** GuildBotics' badge tones (styles.css re-skins Mantine's badges by color). */
export type Tone = "success" | "danger" | "warning" | "info" | "neutral";

export function StateBadge({
  children,
  tone = "neutral",
  title,
  leftSection,
}: {
  children: ReactNode;
  tone?: Tone;
  title?: string;
  leftSection?: ReactNode;
}) {
  return (
    <Badge color={tone} variant="light" size="sm" title={title} leftSection={leftSection}>
      {children}
    </Badge>
  );
}

/** A compact reference and its state, presented as one link. */
export function ReferenceBadge({
  url,
  icon,
  reference,
  state,
  tone,
}: {
  url: string;
  icon?: ReactNode;
  reference: string;
  state?: string;
  tone?: Tone;
}) {
  const label = state ? `${reference} ${state}` : reference;
  const badge = (
    <StateBadge leftSection={icon} tone={tone} title={label}>
      {label}
    </StateBadge>
  );
  return url ? (
    <ServiceLink url={url} className="reference-badge">
      {badge}
    </ServiceLink>
  ) : (
    badge
  );
}

/** The service's own actor, stored as `branvil`, that writes repair tickets and code host comments. */
const isSystemActor = (name: string) => name.toLowerCase() === "branvil";

/** The name shown for a member: the service's own actor is shown as GuildBotics. */
export const shownName = (name: string, displayName?: string) =>
  isSystemActor(name) ? "GuildBotics" : displayName?.trim() || name;

function personDescription(name: string, displayName?: string) {
  const label = shownName(name, displayName);
  return isSystemActor(name) || label === name ? label : `${label} (${name})`;
}

export function usePersonLabel() {
  const memberOf = useMemberLookup();
  return useCallback(
    (name: string, describe = false) => {
      const displayName = memberOf(name)?.display_name;
      return describe ? personDescription(name, displayName) : shownName(name, displayName);
    },
    [memberOf],
  );
}

/** A member's avatar: their initial, teal for agents as GuildBotics shows members. */
type MemberAvatarProps = {
  name: string;
  kind?: MemberKind;
  size?: number;
  avatarUrl?: string | null;
  decorative?: boolean;
};

export function MemberAvatar(props: MemberAvatarProps) {
  return props.avatarUrl === undefined ? (
    <RepositoryMemberAvatar {...props} />
  ) : (
    <MemberAvatarImage {...props} />
  );
}

function RepositoryMemberAvatar(props: MemberAvatarProps) {
  const src = useMemberAvatar(props.name);
  return <MemberAvatarImage {...props} avatarUrl={src} />;
}

function MemberAvatarImage({ name, kind, size = 22, avatarUrl, decorative }: MemberAvatarProps) {
  // The initial stands in while the picture loads, or when there is none.
  return (
    <Avatar
      component="span"
      src={avatarUrl}
      size={size}
      radius="xl"
      color={kind === "agent" ? "brand" : "neutral"}
      variant="light"
      aria-hidden={decorative || undefined}
      alt={decorative ? "" : shownName(name)}
    >
      {isSystemActor(name) ? (
        <Anvil size={Math.round(size * 0.7)} role="img" aria-label={shownName(name)} />
      ) : (
        name.slice(0, 1).toUpperCase()
      )}
    </Avatar>
  );
}

/** A focusable description that can also be opened within a tappable row. */
export function PersonDescription({ label, children }: { label: string; children: ReactNode }) {
  const [pressed, setPressed] = useState(false);
  return (
    <Tooltip
      label={label}
      multiline
      maw="min(28rem, calc(100vw - 2rem))"
      events={{ hover: true, focus: true, touch: true }}
      opened={pressed || undefined}
    >
      <span
        className="person-description"
        role="img"
        aria-label={label}
        tabIndex={0}
        onBlur={() => setPressed(false)}
        onClick={(event) => {
          event.preventDefault();
          event.stopPropagation();
          event.currentTarget.focus();
          setPressed(!pressed);
        }}
        onKeyDown={(event) => {
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            event.stopPropagation();
            setPressed(!pressed);
          } else if (event.key === "Escape") {
            setPressed(false);
          }
        }}
      >
        {children}
      </span>
    </Tooltip>
  );
}

type PersonProps = Omit<MemberAvatarProps, "decorative"> & {
  displayName?: string;
  iconOnly?: boolean;
  description?: string;
  className?: string;
  badge?: ReactNode;
};

/**
 * A person, given by account name: shown by display name, by account name only
 * when there is none, and the service's own actor as GuildBotics. `iconOnly`
 * shows just the avatar where the person supplements the row; its description
 * then gives "display name (account name)".
 */
export function Person(props: PersonProps) {
  return props.avatarUrl === undefined ? (
    <RepositoryPerson {...props} />
  ) : (
    <PersonContent {...props} />
  );
}

function RepositoryPerson(props: PersonProps) {
  const member = useMemberLookup()(props.name);
  return (
    <PersonContent
      {...props}
      displayName={member?.display_name}
      kind={props.kind ?? member?.kind}
      avatarUrl={member?.avatar_url ?? null}
    />
  );
}

function PersonContent({
  name,
  displayName,
  kind,
  size,
  avatarUrl,
  iconOnly,
  description,
  className,
  badge,
}: PersonProps) {
  const label = shownName(name, displayName);
  const avatar = (
    <span className={badge ? "person-avatar review-mark-anchor" : "person-avatar"} aria-hidden>
      <MemberAvatarImage name={name} kind={kind} size={size} avatarUrl={avatarUrl} decorative />
      {badge}
    </span>
  );
  return iconOnly ? (
    <PersonDescription
      label={
        description
          ? `${personDescription(name, displayName)} · ${description}`
          : personDescription(name, displayName)
      }
    >
      {avatar}
    </PersonDescription>
  ) : (
    <span className={`list-line-group${className ? ` ${className}` : ""}`}>
      {avatar}
      <span className="list-line" title={label}>
        {label}
      </span>
    </span>
  );
}

export function CommitAuthor({
  author,
  author_member,
  iconOnly,
}: {
  author: string;
  author_member?: string | null;
  iconOnly?: boolean;
}) {
  return (
    <Person
      name={author_member ?? author}
      avatarUrl={author_member ? undefined : null}
      iconOnly={iconOnly}
    />
  );
}

/** Each reaction's display emoji; acknowledgement is distinct from agreement. */
const REACTION_EMOJI: Record<Reaction, string> = {
  ack: "✅",
  agree: "👍",
  celebrate: "🎉",
  support: "❤️",
};

/** Gives (`on`) or takes back the signed-in member's reaction. */
export type OnReact = (reaction: Reaction, on: boolean) => void;

/**
 * A comment's reactions: the ones given, as emoji with their counts, and a menu
 * to add one. As on GitHub, the member's own reactions are highlighted and
 * clicking one (or choosing it again in the menu) takes it back.
 */
export function Reactions({
  reactions,
  onReact,
}: {
  reactions: ReactionEntry[];
  onReact: OnReact;
}) {
  const t = useT();
  const me = useSession().data?.me.name.toLowerCase();
  const whoGave = (r: Reaction) => reactions.filter((x) => x.reaction === r).map((x) => x.author);
  const mine = (r: Reaction) => whoGave(r).some((a) => a.toLowerCase() === me);
  const given = REACTIONS.filter((r) => whoGave(r).length > 0);
  return (
    <Group gap={6} mt={10} role="group" aria-label={t("reaction.group")}>
      {given.map((r) => {
        const who = whoGave(r);
        return (
          <Tooltip key={r} label={`${t(`reaction.${r}`)}: ${who.join(", ")}`} withArrow>
            <Button
              size="compact-xs"
              variant="default"
              aria-label={`${t(`reaction.${r}`)} (${who.length})`}
              aria-pressed={mine(r)}
              leftSection={mine(r) ? <Check size={12} aria-hidden /> : undefined}
              onClick={() => onReact(r, !mine(r))}
            >
              {REACTION_EMOJI[r]} {who.length}
            </Button>
          </Tooltip>
        );
      })}
      {/* Without the opening animation, which would slide an emoji under the resting
          mouse and pop its tooltip. */}
      <Menu position="bottom-start" withinPortal transitionProps={{ duration: 0 }}>
        <Menu.Target>
          <Tooltip label={t("reaction.add")} withArrow>
            <ActionIcon color="neutral" size="sm" aria-label={t("reaction.add")}>
              <SmilePlus size={14} />
            </ActionIcon>
          </Tooltip>
        </Menu.Target>
        <Menu.Dropdown>
          <Group gap={0} wrap="nowrap">
            {REACTIONS.map((r) => (
              <Tooltip key={r} label={t(`reaction.${r}`)} withArrow>
                <Menu.Item
                  w="auto"
                  fz="sm"
                  px={8}
                  aria-label={t(`reaction.${r}`)}
                  data-active={mine(r) || undefined}
                  onClick={() => onReact(r, !mine(r))}
                >
                  {REACTION_EMOJI[r]}
                </Menu.Item>
              </Tooltip>
            ))}
          </Group>
        </Menu.Dropdown>
      </Menu>
    </Group>
  );
}

/** The header strip of a post or comment: who wrote it and when, then any extras. */
export function PostHead({
  author,
  kind,
  at,
  url,
  children,
}: {
  author: string;
  kind?: MemberKind;
  at: string;
  url?: string;
  children?: ReactNode;
}) {
  const t = useT();
  return (
    <div className="post-head">
      <Person name={author} kind={kind} />
      <Text span size="xs" c="dimmed">
        {url ? (
          <Link to={url} title={t("comment.link")}>
            <Time value={at} />
          </Link>
        ) : (
          <Time value={at} />
        )}
      </Text>
      {url && (
        <CopyButton
          value={new URL(url, window.location.origin).href}
          label={t("comment.copyUrl")}
        />
      )}
      {children}
    </div>
  );
}

/** A page's main text (a ticket's or pull request's body) under its author's header strip. */
export function Post({ head, children }: { head: ReactNode; children: ReactNode }) {
  return (
    <Card className="post" p={0}>
      {head}
      <div className="post-body">{children}</div>
    </Card>
  );
}

/** A comment; one with `meta.routing == "suppress"` is a status notice. */
export function CommentView({
  repo,
  comment,
  url,
  kind,
  onReact,
  actions,
  children,
}: {
  repo: string;
  comment: Comment;
  url: string;
  kind?: MemberKind;
  onReact: OnReact;
  actions?: ReactNode;
  children?: ReactNode;
}) {
  const t = useT();
  const notice = comment.meta?.["routing"] === "suppress";
  const target = useFragmentTarget(comment.id);
  return (
    <article
      {...target}
      className="comment"
      id={comment.id}
      aria-label={notice ? t("comment.notice") : undefined}
    >
      <PostHead author={comment.author} kind={kind} at={comment.created_at} url={url}>
        {notice && <StateBadge tone="info">{t("comment.notice")}</StateBadge>}
        {actions}
      </PostHead>
      <div className="post-body">
        {children ?? <Markdown repo={repo} source={comment.body} />}
        <Reactions reactions={comment.reactions ?? []} onReact={onReact} />
      </div>
    </article>
  );
}

/**
 * A Markdown textarea and its buttons; it clears itself when a submit
 * succeeds. `actions` are other buttons (resolve a thread) placed before the
 * submit, `trailing` ones (a review's verdicts) after it. `attachTo` (a
 * repository) lets it attach files.
 */
export function ComposeForm({
  label,
  submitLabel,
  onSubmit,
  pending,
  error,
  feedback,
  hint,
  actions,
  trailing,
  submitVariant = "filled",
  attachTo,
}: {
  label: string;
  submitLabel: string;
  onSubmit: (body: string) => Promise<unknown>;
  pending: boolean;
  error?: unknown;
  feedback?: ReactNode;
  hint?: ReactNode;
  actions?: (body: string, clear: () => void) => ReactNode;
  trailing?: (body: string, clear: () => void) => ReactNode;
  submitVariant?: "filled" | "default";
  attachTo?: string;
}) {
  const [body, setBody] = useState("");
  const [uploading, setUploading] = useState(false);
  const clear = () => setBody("");
  return (
    <form
      className="compose"
      onSubmit={(e) => {
        e.preventDefault();
        if (!body.trim() || uploading) return;
        void onSubmit(body).then(clear, () => undefined);
      }}
    >
      <MarkdownField
        aria-label={label}
        placeholder={label}
        value={body}
        onChange={setBody}
        rows={3}
        attachTo={attachTo}
        onUploading={setUploading}
      />
      <Group justify="flex-end" gap="xs" mt="xs">
        {hint && (
          <Text size="xs" c="dimmed" mr="auto">
            {hint}
          </Text>
        )}
        {error ? <ErrorMessage error={error} /> : null}
        {feedback}
        {actions?.(body, clear)}
        <Button
          type="submit"
          variant={submitVariant}
          disabled={pending || uploading || !body.trim()}
        >
          {submitLabel}
        </Button>
        {trailing?.(body, clear)}
      </Group>
    </form>
  );
}

/** Whole seconds in minutes and seconds ("3m 12s"). */
export function useDuration() {
  const t = useT();
  return (secs: number) => {
    const s = Math.max(0, Math.floor(secs));
    return s < 60
      ? t("ci.seconds", { seconds: s })
      : t("ci.minutesSeconds", {
          minutes: Math.floor(s / 60),
          seconds: String(s % 60).padStart(2, "0"),
        });
  };
}
