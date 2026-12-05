import { MemberMenu, MemberMenuItem } from "../../ui/MemberMenu";
// Choosing people with an avatar menu, as GuildBotics' MemberSelector does:
// a ticket's one assignee, a pull request's reviewers with their state, and
// the reviewers a member's pull requests ask.

import { Avatar, Menu } from "@mantine/core";
import { Check, Hourglass, MessageSquare, UserPlus, X } from "lucide-react";
import type { ReactNode } from "react";
import type { MemberKind, ReviewState } from "../api/types";
import { useT, type Translate } from "../i18n";
import { MemberAvatar, Person as PersonLabel, usePersonLabel } from "./common";

export interface Person {
  name: string;
  kind?: MemberKind;
}

/** A menu item's check: the current choice is ticked, the others keep its room. */
export const CheckSlot = ({ on }: { on: boolean }) =>
  on ? <Check size={14} /> : <span style={{ width: 14, display: "inline-block" }} />;

function NoOne({ size }: { size: number }) {
  return (
    <Avatar size={size} radius="xl" className="avatar-none" variant="transparent" color="gray">
      <UserPlus size={Math.round(size / 2)} />
    </Avatar>
  );
}

/** One assignee: the avatar (or an empty one) opens the members; choosing one replaces it. */
export function AssigneePicker({
  current,
  people,
  onChoose,
  disabled,
}: {
  current: string | null;
  people: Person[];
  onChoose: (name: string | null) => void;
  disabled?: boolean;
}) {
  const t = useT();
  const who = people.find((p) => p.name === current) ?? (current ? { name: current } : null);
  const personLabel = usePersonLabel();
  const label = t("people.assigneeTrigger", {
    name: who ? personLabel(who.name) : t("people.nobody"),
  });
  return (
    <MemberMenu
      className="people-trigger"
      label={label}
      title={label}
      disabled={disabled}
      position="bottom-end"
      avatar={who ? <PersonLabel name={who.name} kind={who.kind} size={28} /> : <NoOne size={28} />}
    >
      <PeopleItems current={current} people={people} onChoose={onChoose} />
    </MemberMenu>
  );
}

/** Menu items choosing one person or nobody; for a menu of its own or a section of another. */
export function PeopleItems({
  current,
  people,
  onChoose,
}: {
  current: string | null;
  people: Person[];
  onChoose: (name: string | null) => void;
}) {
  const t = useT();
  return (
    <>
      {people.map((p) => (
        <MemberMenuItem
          key={p.name}
          avatar={<CheckSlot on={p.name === current} />}
          onChoose={() => onChoose(p.name)}
          name={<PersonLabel name={p.name} kind={p.kind} size={20} />}
        />
      ))}
      <Menu.Divider />
      <MemberMenuItem
        avatar={<Lead on={current === null} avatar={<NoOne size={20} />} />}
        onChoose={() => onChoose(null)}
        name={t("people.nobody")}
      />
    </>
  );
}

const Lead = ({ on, avatar }: { on: boolean; avatar: ReactNode }) => (
  <span style={{ display: "inline-flex", alignItems: "center", gap: 10 }} aria-hidden>
    <CheckSlot on={on} />
    {avatar}
  </span>
);

/** The same avatar and state mark in the picker and the pull request list. */
export function ReviewAvatar({
  name,
  kind,
  state,
  size = 28,
  mode,
}: Person & { state?: ReviewState; size?: number; mode: "trigger" | "icon" | "named" }) {
  const t = useT();
  const badge = state && <Mark state={state} />;
  return mode === "trigger" ? (
    <span className="review-mark-anchor" aria-hidden>
      <MemberAvatar name={name} kind={kind} size={size} decorative />
      {badge}
    </span>
  ) : (
    <PersonLabel
      name={name}
      kind={kind}
      size={size}
      iconOnly={mode === "icon"}
      description={state && reviewStateText(state, t)}
      badge={badge}
    />
  );
}

function Mark({ state }: { state: ReviewState }) {
  if (state.requested)
    return (
      <span className="review-mark pending">
        <Hourglass size={9} strokeWidth={3} aria-hidden />
      </span>
    );
  if (!state.verdict) return null;
  const icon =
    state.verdict === "approve" ? (
      <Check size={9} strokeWidth={3.5} />
    ) : state.verdict === "request_changes" ? (
      <X size={9} strokeWidth={3.5} />
    ) : (
      <MessageSquare size={8} strokeWidth={3.5} />
    );
  return (
    <span className={`review-mark ${state.verdict}${state.outdated ? " stale" : ""}`}>{icon}</span>
  );
}

function stateKey(
  state: ReviewState,
): "requested" | "requestedAgain" | "approve" | "request_changes" | "comment" {
  if (state.requested) return state.verdict ? "requestedAgain" : "requested";
  return state.verdict ?? "requested";
}

export function reviewStateText(state: ReviewState, t: Translate): string {
  return (
    t(`people.review.${stateKey(state)}`) +
    (state.outdated && !state.requested ? t("people.review.stale") : "")
  );
}

/**
 * Several people: the avatars of those `shown` (each with its review `state`) and an
 * empty one open the menu, where choosing a person toggles them (the menu
 * stays open). `except` is not offered. The menu opens from the trigger's
 * `position` edge, which stays put as avatars come and go.
 */
export function PeopleToggle({
  people,
  except,
  shown,
  on,
  state,
  note,
  label,
  help,
  onToggle,
  disabled,
  position = "bottom-end",
}: {
  people: Person[];
  except: string;
  shown: string[];
  on: (name: string) => boolean;
  state?: (name: string) => ReviewState | undefined;
  note?: (name: string) => string | null;
  label: string;
  help: string;
  onToggle: (name: string, on: boolean) => void;
  disabled?: boolean;
  position?: "bottom-start" | "bottom-end";
}) {
  const kindOf = (name: string) => people.find((p) => p.name === name)?.kind;
  return (
    <MemberMenu
      className="people-trigger"
      label={label}
      title={label}
      disabled={disabled}
      position={position}
      closeOnItemClick={false}
      avatar={
        <>
          {shown.map((name) => (
            <ReviewAvatar
              key={name}
              name={name}
              kind={kindOf(name)}
              state={state?.(name)}
              mode="trigger"
            />
          ))}
          <NoOne size={28} />
        </>
      }
    >
      {people
        .filter((p) => p.name !== except)
        .map((p) => {
          const checked = on(p.name);
          const text = note?.(p.name);
          return (
            <MemberMenuItem
              key={p.name}
              checked={checked}
              avatar={<CheckSlot on={checked} />}
              note={text}
              onChoose={() => onToggle(p.name, !checked)}
              name={<ReviewAvatar {...p} size={20} state={state?.(p.name)} mode="named" />}
            />
          );
        })}
      <Menu.Divider />
      <Menu.Label>{help}</Menu.Label>
    </MemberMenu>
  );
}

/**
 * Reviewers: everyone requested or who reviewed, each avatar marked with the
 * state the server gives. The menu requests or withdraws a review (several at
 * once); the author is not offered.
 */
export function ReviewersPicker({
  people,
  states,
  author,
  onToggle,
  disabled,
}: {
  people: Person[];
  states: ReviewState[];
  author: string;
  onToggle: (name: string, request: boolean) => void;
  disabled?: boolean;
}) {
  const t = useT();
  const personLabel = usePersonLabel();
  const text = (s: ReviewState) => reviewStateText(s, t);
  const state = (name: string) => states.find((s) => s.member === name);
  return (
    <PeopleToggle
      people={people}
      except={author}
      shown={states.map((s) => s.member)}
      on={(name) => !!state(name)?.requested}
      state={state}
      note={(name) => {
        const s = state(name);
        return s ? text(s) : null;
      }}
      label={t("people.reviewersTrigger", {
        names:
          states.map((s) => `${personLabel(s.member, true)} · ${text(s)}`).join(", ") ||
          t("member.reviewersNobody"),
      })}
      help={t("people.reviewersHelp", { author: personLabel(author) })}
      onToggle={onToggle}
      disabled={disabled}
    />
  );
}
