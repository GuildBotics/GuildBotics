import { describe, expect, it } from "vitest";
import type { Card, TicketRef } from "../api/types";
import { linkEdit, parentEdit, unlinkEdit } from "../views/relations/edits";
import { card } from "./fixtures";

const ref = (c: Card): TicketRef => ({
  url: c.url,
  repository: c.repository,
  key: c.key,
  title: c.title,
  state: c.state,
});

const url = (key: string) => `${window.location.origin}/workspaces/acme/repos/demo/tickets/${key}`;

describe("relations edits", () => {
  const parent = card("1", "ready");
  const other = card("2", "ready");
  const orphan = card("3", "ready");
  const child = card("4", "ready", { parent: ref(parent) });

  it("makes the dragged card a child of the target", () => {
    expect(parentEdit(orphan, other)).toEqual({
      changes: [{ repo: "acme/demo", key: "3", patch: { parent: url("2") } }],
    });
  });

  it("moves a child to another parent", () => {
    expect(parentEdit(child, other)).toEqual({
      changes: [{ repo: "acme/demo", key: "4", patch: { parent: url("2") } }],
    });
  });

  it("takes a child out of its parent when dropped on the background", () => {
    expect(parentEdit(child, null)).toEqual({
      changes: [{ repo: "acme/demo", key: "4", patch: { parent: null } }],
    });
  });

  it("changes nothing on itself, on its current parent, or on the background without a parent", () => {
    expect(parentEdit(orphan, orphan)).toBeNull();
    expect(parentEdit(child, parent)).toBeNull();
    expect(parentEdit(orphan, null)).toBeNull();
    // The same number in another repository is another ticket.
    expect(
      parentEdit(child, card("1", "ready", { repository: "acme/web" }))?.changes[0],
    ).toMatchObject({
      patch: { parent: `${window.location.origin}/workspaces/acme/repos/web/tickets/1` },
    });
  });

  it("makes the ticket a line is drawn to wait for the one it starts from", () => {
    expect(linkEdit(parent, other)).toEqual({
      changes: [{ repo: "acme/demo", key: "2", patch: { add_blocked_by: [url("1")] } }],
    });
  });

  it("draws no line onto itself or onto a ticket already waiting", () => {
    expect(linkEdit(parent, parent)).toBeNull();
    expect(linkEdit(parent, card("2", "ready", { blocked_by: [ref(parent)] }))).toBeNull();
  });

  it("removes a dependency", () => {
    expect(unlinkEdit(parent, other)).toEqual({
      changes: [{ repo: "acme/demo", key: "2", patch: { remove_blocked_by: [url("1")] } }],
    });
  });
});
