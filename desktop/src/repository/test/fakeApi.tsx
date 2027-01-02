import i18n from "../../i18n";

import { act, render } from "@testing-library/react";
import { EntryPage } from "../../session/EntryPage";
import { theme } from "../../ui/theme";
import { App } from "../../App";
import { BrowserRouter } from "react-router";
import { QueryClientProvider } from "@tanstack/react-query";
import { TestMantineProvider } from "../../test/TestMantineProvider";
import { installChangeSource, TestChangeSource } from "../../test/changeSource";
import type { ChangeEvent } from "../api/types";
import { createQueryClient } from "../query/hooks";

export { fakeApi, json, apiError, type Recorded } from "../../test/http";

export const ME = {
  name: "owner",
  display_name: "Owner",
  kind: "owner",
  accounts: [],
  reviewers: [],
};
export const SESSION = { me: ME, csrf: "csrf-123" };

export function renderApp(path: string, language: "en" | "ja" = "en") {
  void i18n.changeLanguage(language);
  window.history.replaceState(null, "", path);
  const client = createQueryClient();
  // Exercise the real retry policy without waiting for its 1s/2s backoff.
  const defaults = client.getDefaultOptions();
  client.setDefaultOptions({ ...defaults, queries: { ...defaults.queries, retryDelay: 0 } });
  const utils = render(
    <TestMantineProvider theme={theme}>
      <QueryClientProvider client={client}>
        <BrowserRouter>
          <EntryPage>
            <App />
          </EntryPage>
        </BrowserRouter>
      </QueryClientProvider>
    </TestMantineProvider>,
  );
  return { ...utils, client };
}

/** Render one tab and deliver server changes through its EventSource. */
export function renderAppWithEvents(...args: Parameters<typeof renderApp>) {
  installChangeSource();
  renderApp(...args);
  return (event: ChangeEvent) => act(() => TestChangeSource.current!.change(event));
}
