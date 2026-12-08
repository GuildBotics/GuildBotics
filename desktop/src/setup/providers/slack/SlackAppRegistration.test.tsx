import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import i18n from "../../../i18n";
import "../../../i18n";
import { TestMantineProvider } from "../../../test/TestMantineProvider";
import type { SlackAppRegistrationStatus } from "./api";
import { fakeApi, json } from "../../../test/http";
import { SlackAppRegistrationPanel } from "./SlackAppRegistration";

const endpoint = "/-/guildbotics/api/config/providers/slack/app-registrations";
const route = "POST " + endpoint;
let responses: Parameters<typeof fakeApi>[0];
let api: ReturnType<typeof fakeApi>;

const t = i18n.getFixedT("en");

const registration: SlackAppRegistrationStatus = {
  registration_url: "https://api.slack.com/apps?new_app=1&manifest_json=%7B%7D",
  app_directory_url: "https://api.slack.com/apps",
};

function renderPanel(defaultAppName = "alice", memberKey = "edit:alice") {
  const { rerender } = render(
    <TestMantineProvider>
      <SlackAppRegistrationPanel defaultAppName={defaultAppName} memberKey={memberKey} />
    </TestMantineProvider>,
  );
  return (nextAppName: string, nextMemberKey: string) =>
    rerender(
      <TestMantineProvider>
        <SlackAppRegistrationPanel defaultAppName={nextAppName} memberKey={nextMemberKey} />
      </TestMantineProvider>,
    );
}

function registerButton() {
  return screen.getByRole("button", { name: t("setup.members.slackAppRegistration.register") });
}

beforeEach(() => {
  responses = { [route]: json(200, registration) };
  api = fakeApi(responses);
  vi.spyOn(window, "open").mockReturnValue(null);
});

describe("SlackAppRegistrationPanel", () => {
  it("prefills the member ID and registers with it", async () => {
    const user = userEvent.setup();
    renderPanel();

    expect(
      screen.getByRole("textbox", { name: t("setup.members.slackAppRegistration.appName") }),
    ).toHaveValue("alice");

    await user.click(registerButton());

    await waitFor(() =>
      expect(api.calls("POST", endpoint).map(({ body }) => body)).toContainEqual({
        app_name: "alice",
      }),
    );
    await waitFor(() =>
      expect(window.open).toHaveBeenCalledWith(
        registration.registration_url,
        "_blank",
        "noopener,noreferrer",
      ),
    );
  });

  it("uses the edited app name instead of the prefilled member ID", async () => {
    const user = userEvent.setup();
    renderPanel();

    const field = screen.getByRole("textbox", {
      name: t("setup.members.slackAppRegistration.appName"),
    });
    await user.clear(field);
    await user.type(field, "  Alice Bot  ");
    await user.click(registerButton());

    await waitFor(() =>
      expect(api.calls("POST", endpoint).map(({ body }) => body)).toContainEqual({
        app_name: "Alice Bot",
      }),
    );
  });

  it("keeps an emptied app name empty instead of falling back to the member ID", async () => {
    const user = userEvent.setup();
    renderPanel();

    await user.clear(
      screen.getByRole("textbox", { name: t("setup.members.slackAppRegistration.appName") }),
    );

    expect(registerButton()).toBeDisabled();
    expect(api.calls("POST", endpoint)).toHaveLength(0);
  });

  it("shows the remaining manual steps only after the app was started", async () => {
    const user = userEvent.setup();
    renderPanel();

    expect(
      screen.queryByText(t("setup.members.slackAppRegistration.stepsTitle")),
    ).not.toBeInTheDocument();

    await user.click(registerButton());

    expect(
      await screen.findByText(t("setup.members.slackAppRegistration.stepsTitle")),
    ).toBeInTheDocument();
    for (const step of ["create", "reinstall", "copyBot", "copyAppToken", "paste"]) {
      expect(
        screen.getByText(t(`setup.members.slackAppRegistration.steps.${step}`)),
      ).toBeInTheDocument();
    }
    expect(
      screen.getByText(t("setup.members.slackAppRegistration.signedOutHint")),
    ).toBeInTheDocument();
  });

  it("links the creation page and the app list from the backend URLs", async () => {
    const user = userEvent.setup();
    renderPanel();

    await user.click(registerButton());
    await screen.findByText(t("setup.members.slackAppRegistration.stepsTitle"));

    for (const [name, url] of [
      [t("setup.members.slackAppRegistration.reopen"), registration.registration_url],
      [t("setup.members.slackAppRegistration.openAppList"), registration.app_directory_url],
    ]) {
      const link = screen.getByRole("link", { name });
      expect(link).toHaveAttribute("href", url);
      expect(link).toHaveAttribute("target", "_blank");
    }
  });

  it("translates the invalid app name error code", async () => {
    responses[route] = json(400, {
      code: "invalid_slack_app_name",
      message: "Slack App name must be 1-35 characters.",
    });
    const user = userEvent.setup();
    renderPanel();

    await user.click(registerButton());

    expect(
      await screen.findByText(t("setup.members.slackAppRegistration.errors.invalidAppName")),
    ).toBeInTheDocument();
    expect(window.open).not.toHaveBeenCalled();
    expect(
      screen.queryByText(t("setup.members.slackAppRegistration.stepsTitle")),
    ).not.toBeInTheDocument();
  });

  it("shows an unexpected backend error message as-is", async () => {
    responses[route] = json(500, { code: "service_error", message: "backend is down" });
    const user = userEvent.setup();
    renderPanel();

    await user.click(registerButton());

    expect(await screen.findByText("backend is down")).toBeInTheDocument();
  });

  it("drops the previous member's edited name and started registration", async () => {
    const user = userEvent.setup();
    const switchMember = renderPanel();

    const field = () =>
      screen.getByRole("textbox", { name: t("setup.members.slackAppRegistration.appName") });
    await user.clear(field());
    await user.type(field(), "custom-app");
    await user.click(registerButton());
    await screen.findByText(t("setup.members.slackAppRegistration.stepsTitle"));

    switchMember("bob", "edit:bob");

    expect(field()).toHaveValue("bob");
    // The step guide's links point at the previous member's manifest.
    expect(
      screen.queryByText(t("setup.members.slackAppRegistration.stepsTitle")),
    ).not.toBeInTheDocument();
  });

  it("blocks a hand-edited name that exceeds the length limit", async () => {
    const user = userEvent.setup();
    renderPanel();

    const field = screen.getByRole("textbox", {
      name: t("setup.members.slackAppRegistration.appName"),
    });
    await user.clear(field);
    await user.type(field, "x".repeat(36));

    expect(
      screen.getByText(t("setup.members.slackAppRegistration.errors.invalidAppName")),
    ).toBeInTheDocument();
    expect(registerButton()).toBeDisabled();
    expect(api.calls("POST", endpoint)).toHaveLength(0);
  });

  it("disables registration when there is no name to use", () => {
    renderPanel("");

    expect(registerButton()).toBeDisabled();
  });
});
