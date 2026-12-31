import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import i18n from "../i18n";
import { EntryPage } from "../session/EntryPage";
import { fakeApi, json } from "../test/http";
import { renderWithProviders } from "../test/render";
import { BrowserToolLogin } from "./BrowserToolLogin";

class LoginSocket {
  static OPEN = 1;
  static current: LoginSocket;
  readyState = LoginSocket.OPEN;
  send = vi.fn();
  close = vi.fn();
  onopen?: () => void;
  onmessage?: (event: { data: string | ArrayBuffer }) => void;
  onclose?: () => void;

  constructor(readonly url: string) {
    LoginSocket.current = this;
  }

  receive(data: string | ArrayBuffer) {
    act(() => this.onmessage?.({ data }));
  }
}

const t = i18n.t;

beforeEach(async () => {
  await i18n.changeLanguage("en");
  fakeApi({ "GET /-/guildbotics/api/session": json(200, { csrf: "test-session" }) });
  vi.stubGlobal("WebSocket", LoginSocket);
});

async function openLogin() {
  const user = userEvent.setup();
  const view = renderWithProviders(
    <EntryPage>
      <BrowserToolLogin tool="grok" />
    </EntryPage>,
    { router: "memory" },
  );
  await user.click(
    await screen.findByRole("button", { name: t("setup.intelligence.environment.login") }),
  );
  return { user, view, socket: LoginSocket.current };
}

it("authenticates the private channel and relays a device login", async () => {
  const { user, socket } = await openLogin();
  expect(socket.url).toBe(
    "ws://" + window.location.host + "/-/guildbotics/api/intelligences/cli-agents/grok/login",
  );
  socket.onopen?.();
  expect(socket.send).toHaveBeenNthCalledWith(
    1,
    JSON.stringify({ csrf: "test-session", language: "en" }),
  );

  const prompt = new TextEncoder().encode("\x1b[94mhttps://example.test/authorize\x1b[0m ログイン");
  socket.receive(prompt.slice(0, 4).buffer);
  socket.receive(prompt.slice(4, -2).buffer);
  socket.receive(prompt.slice(-2).buffer);
  expect(screen.getByRole("link", { name: "https://example.test/authorize" })).toHaveAttribute(
    "href",
    "https://example.test/authorize",
  );
  expect(screen.getByText(/ログイン/)).toBeVisible();
  const field = screen.getByLabelText(t("setup.intelligence.environment.loginCode"));
  await user.type(field, "synthetic-answer");
  await user.click(
    screen.getByRole("button", { name: t("setup.intelligence.environment.loginSend") }),
  );
  expect(socket.send).toHaveBeenNthCalledWith(2, "synthetic-answer\n");
  expect(field).toHaveValue("");

  socket.receive('{"saved":true}');
  act(() => socket.onclose?.());
  expect(screen.getByRole("status")).toHaveTextContent(
    t("setup.intelligence.environment.loginSaved"),
  );
});

it("asks for and shows the reason of a refused login in the display language", async () => {
  await i18n.changeLanguage("ja");
  const { socket } = await openLogin();
  socket.onopen?.();
  expect(JSON.parse(socket.send.mock.calls[0][0])).toMatchObject({ language: "ja" });
  socket.receive('{"saved":false,"error":"先に実行環境をビルドしてください。"}');
  expect(screen.getByRole("alert")).toHaveTextContent("先に実行環境をビルドしてください。");
  // Trying again at once would not help, so nothing says to.
  expect(screen.queryByText(t("setup.intelligence.environment.loginError"))).toBeNull();
});

it("reports a lost connection", async () => {
  const { socket } = await openLogin();
  act(() => socket.onclose?.());
  expect(screen.getByRole("alert")).toHaveTextContent(
    t("setup.intelligence.environment.loginError"),
  );
});

it("closes the private channel on cancellation and ignores late output", async () => {
  const { user, socket } = await openLogin();
  await user.keyboard("{Escape}");
  expect(socket.close).toHaveBeenCalledTimes(1);
  socket.onopen?.();
  socket.receive('{"saved":true}');
  expect(socket.send).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
});
