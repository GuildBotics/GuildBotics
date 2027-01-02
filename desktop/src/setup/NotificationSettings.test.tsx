import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import type { ProjectConfigUpdateRequest, ProjectServices } from "../api/client";
import { SESSION } from "../repository/test/fakeApi";
import { fill } from "../test/fill";
import { apiError, json } from "../test/http";
import {
  CODE_HOST_AND_SLACK,
  configStatus,
  configWriteResponse,
  http,
  mockSetupPageApi,
  paths,
  projectConfig,
  readTerms,
  renderSetupPage,
  requests,
  routes,
  t,
  writes,
} from "../test/setupPage";

const webhook = {
  read: "GET /api/v1/admin/webhook",
  set: "PUT /api/v1/admin/webhook",
  remove: "DELETE /api/v1/admin/webhook",
};
const UNSET = { set: false, host: null, problem: null };
const SET = { set: true, host: "hooks.example.test", problem: null };
const SECRET = "https://hooks.example.test/services/T0/hook-71c2";
const NONE = t("setup.integrations.none");
const TERMS = "Slack terms";

mockSetupPageApi();

type User = ReturnType<typeof userEvent.setup>;
type Card = ReturnType<typeof within>;

/** Opens Integrations as the owner, and returns its two cards. */
async function open(saved: object = UNSET, services: ProjectServices = {}) {
  routes["GET /api/v1/session"] = json(200, SESSION);
  routes[paths.project] = json(200, projectConfig({ services }));
  routes[webhook.read] = json(200, saved);
  routes[webhook.set] = json(200, SET);
  routes[webhook.remove] = json(200, UNSET);
  const user = userEvent.setup();
  renderSetupPage("/setup?section=integrations", false, true, "demo");
  const chat = within(await screen.findByRole("region", { name: "Chat" }));
  const notifications = within(await screen.findByRole("region", { name: "Notifications" }));
  await notifications.findByRole("combobox");
  await waitFor(() => expect(service(chat)).toBeEnabled());
  return { user, chat, notifications };
}

const service = (card: Card) => card.getByRole("combobox", { name: "Service" });
const save = (card: Card) => card.getByRole("button", { name: "Save" });
const termsOf = (card: Card) => card.queryByRole("button", { name: "Show terms: " + TERMS });
async function choose(user: User, card: Card, name: string) {
  await user.click(service(card));
  await user.click(await screen.findByRole("option", { name }));
}
const expectNoTerms = () => expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

describe("integrations", () => {
  it("offers the chat and the notifications, which have no menu item of their own", async () => {
    const { chat, notifications } = await open();
    expect(screen.getByRole("heading", { level: 2, name: "Integrations" })).toBeVisible();
    const menu = within(screen.getByRole("navigation", { name: "Settings sections" }));
    expect(menu.getByRole("link", { name: "Integrations" })).toBeVisible();
    expect(menu.queryByRole("link", { name: "Notifications" })).not.toBeInTheDocument();
    for (const card of [chat, notifications]) {
      expect(service(card)).toHaveValue(NONE);
      expect(termsOf(card)).not.toBeInTheDocument();
    }
  });

  it.each([
    ["before the initial settings are created", false, "owner"],
    ["to anyone but the owner", true, "agent"],
  ])("does not offer the notifications %s", async (_, project_file_exists, kind) => {
    routes["GET /api/v1/session"] = json(200, { ...SESSION, me: { ...SESSION.me, kind } });
    routes[paths.config] = json(200, configStatus({ project_file_exists }));
    renderSetupPage("/setup?section=integrations", false, true, "demo");
    expect(await screen.findByRole("region", { name: "Chat" })).toBeVisible();
    await waitFor(() => expect(http.calls("GET", "/api/v1/session")).toHaveLength(1));
    await screen.findByRole("link", { name: "Repositories" });
    expect(screen.queryByRole("region", { name: "Notifications" })).not.toBeInTheDocument();
    expect(requests(webhook.read)).toHaveLength(0);
  });

  it("links to the members once Slack is saved for the chat", async () => {
    const { user, chat } = await open();
    await choose(user, chat, "Slack");
    await readTerms(user, TERMS);
    expect(chat.queryByRole("link", { name: "member" })).not.toBeInTheDocument();
    routes[paths.saveProject] = ({ body }) => {
      const { services } = body as ProjectConfigUpdateRequest;
      routes[paths.project] = json(200, projectConfig({ services }));
      return json(200, configWriteResponse());
    };
    await user.click(save(chat));
    expect(await chat.findByRole("link", { name: "member" })).toHaveAttribute(
      "href",
      "/workspaces/demo/setup?section=members",
    );
  });

  it("sets the webhook, shows only its host, and removes it", async () => {
    const { user, notifications } = await open();
    await choose(user, notifications, "Slack");
    await readTerms(user, TERMS);
    const url = () => notifications.getByLabelText("Webhook URL");
    await user.click(save(notifications));
    expect(url()).toHaveAccessibleDescription(/Enter the webhook URL\./);
    expect(requests(webhook.set)).toHaveLength(0);

    routes[webhook.set] = json(200, { ...SET, problem: "the webhook answered 500" });
    await fill(user, url(), SECRET);
    await user.click(save(notifications));
    expect(await notifications.findByText("Set (hooks.example.test)")).toBeVisible();
    expect(writes(webhook.set)).toEqual([{ url: SECRET }]);
    expect(notifications.getByText(/The last notification could not be sent/)).toBeVisible();
    expect(notifications.queryByText(/answered 500/)).not.toBeInTheDocument();
    // The URL is gone from the page once saved.
    expect(url()).toHaveValue("");
    expect(document.body.innerHTML).not.toContain("hook-71c2");

    // Left blank, the URL stays.
    await user.click(save(notifications));
    expect(await notifications.findByText(t("setup.save.saved"))).toBeVisible();
    expect(requests(webhook.set)).toHaveLength(1);

    expect(save(notifications)).toHaveAttribute("data-variant", "filled");
    await choose(user, notifications, NONE);
    expect(notifications.getByText("Saving removes the webhook URL.")).toBeVisible();
    expect(save(notifications)).toHaveAttribute("data-variant", "default");
    expect(requests(webhook.remove)).toHaveLength(0);
    await user.click(save(notifications));
    await waitFor(() => expect(requests(webhook.remove)).toHaveLength(1));
    expect(await notifications.findByText(t("setup.save.saved"))).toBeVisible();
    expect(service(notifications)).toHaveValue(NONE);
    expect(save(notifications)).toHaveAttribute("data-variant", "filled");
  });

  it("keeps what was entered when saving or removing fails", async () => {
    const { user, notifications } = await open(SET);
    routes[webhook.set] = apiError(400, "invalid", "refused");
    routes[webhook.remove] = apiError(503, "unavailable", "refused");
    await fill(user, notifications.getByLabelText("Webhook URL"), SECRET);
    await user.click(save(notifications));
    expect(await notifications.findByText(/Could not save the webhook/)).toBeVisible();
    expect(notifications.getByLabelText("Webhook URL")).toHaveValue(SECRET);

    await choose(user, notifications, NONE);
    await user.click(save(notifications));
    expect(await notifications.findByText(/Could not remove the webhook/)).toBeVisible();
    expect(service(notifications)).toHaveValue(NONE);
  });

  it("does not remove a webhook whose settings could not be read", async () => {
    const { user, notifications } = await open({ ...UNSET, problem: "The vault is unavailable." });
    expect(service(notifications)).toHaveValue("");
    expect(notifications.getByText("The webhook settings could not be read.")).toBeVisible();
    await user.click(save(notifications));
    expect(requests(webhook.remove)).toHaveLength(0);
    expect(requests(webhook.set)).toHaveLength(0);

    // Chosen on purpose, it is removed, and the card says so.
    await choose(user, notifications, NONE);
    expect(notifications.getByText("Saving removes the webhook URL.")).toBeVisible();
    expect(save(notifications)).toHaveAttribute("data-variant", "default");
    await user.click(save(notifications));
    await waitFor(() => expect(requests(webhook.remove)).toHaveLength(1));
  });

  it("saves one card without saving or dropping what was entered in the other", async () => {
    const { user, chat, notifications } = await open(SET, CODE_HOST_AND_SLACK);
    await choose(user, chat, NONE);
    await fill(user, notifications.getByLabelText("Webhook URL"), SECRET);
    await user.click(save(notifications));
    await notifications.findByText(t("setup.save.saved"));
    expect(requests(paths.saveProject)).toHaveLength(0);
    expect(service(chat)).toHaveValue(NONE);

    await fill(user, notifications.getByLabelText("Webhook URL"), SECRET);
    await user.click(save(chat));
    await chat.findByText(t("setup.save.saved"));
    expect(requests(paths.saveProject)).toHaveLength(1);
    expect(requests(webhook.set)).toHaveLength(1);
    expect(notifications.getByLabelText("Webhook URL")).toHaveValue(SECRET);
  });

  it("tells of stored conversations for the chat only, also after the notifications' terms", async () => {
    const { user, chat, notifications } = await open();
    await choose(user, notifications, "Slack");
    const sent = await readTerms(user, TERMS);
    expect(termsOf(chat)).not.toBeInTheDocument();
    await choose(user, chat, "Slack");
    const received = await readTerms(user, TERMS);
    expect(sent.links).toEqual(received.links);
    for (const part of ["Stored conversations", "What is sent to AI providers"]) {
      expect(received.text).toContain(part);
      expect(sent.text).not.toContain(part);
    }
    // The button opens the same terms as the card opened by itself.
    await user.click(termsOf(notifications)!);
    expect((await readTerms(user, TERMS)).text).toBe(sent.text);
  });

  it("does not open the notifications' terms after the chat's", async () => {
    const { user, chat, notifications } = await open();
    await choose(user, chat, "Slack");
    await readTerms(user, TERMS);
    await choose(user, chat, NONE);
    await choose(user, notifications, "Slack");
    expectNoTerms();
    expect(termsOf(notifications)).toBeVisible();
  });

  it.each([
    ["the chat uses Slack", UNSET, CODE_HOST_AND_SLACK],
    ["they use Slack already", SET, {}],
  ])("does not open the notifications' terms when %s", async (_, saved, services) => {
    const { user, notifications } = await open(saved, services);
    if (saved.set) await choose(user, notifications, NONE);
    await choose(user, notifications, "Slack");
    expectNoTerms();
  });
});
