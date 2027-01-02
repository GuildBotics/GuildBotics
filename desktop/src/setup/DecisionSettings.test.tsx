import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { fakeApi, json } from "../test/http";
import i18n from "../i18n";
import { theme } from "../ui/theme";
import { TestMantineProvider } from "../test/TestMantineProvider";
import { DecisionSettings } from "./DecisionSettings";
import { useServiceTerms } from "./ServiceTerms";

const optionsRoute = "/-/guildbotics/api/intelligences/decisions/options";
const failuresRoute = "/-/guildbotics/api/intelligences/inference-failures";

function decisionApi(credentialPresent = false, failures: unknown = { llm: {}, jev: null }) {
  return fakeApi({
    [`GET ${optionsRoute}`]: json(200, { credential_present: credentialPresent }),
    [`GET ${failuresRoute}`]: json(200, failures),
    "GET /-/guildbotics/api/health": json(200, { machine_name: "studio" }),
  });
}

const t = i18n.getFixedT("en");
function Settings(props: Omit<ComponentProps<typeof DecisionSettings>, "terms">) {
  const terms = useServiceTerms();
  return (
    <>
      <DecisionSettings {...props} terms={terms} />
      {terms.dialog}
    </>
  );
}
function mount(engine: "llm" | "cli" | "jev" | null = "llm") {
  const onApiKeyChange = vi.fn();
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <TestMantineProvider theme={theme}>
        <MemoryRouter>
          <Settings
            personId="aiko"
            engine={engine ?? undefined}
            apiKey=""
            onApiKeyChange={onApiKeyChange}
          />
        </MemoryRouter>
      </TestMantineProvider>
    </QueryClientProvider>,
  );
  return { ...view, onApiKeyChange };
}
beforeEach(async () => {
  await i18n.changeLanguage("en");
  decisionApi();
});

it("shows why Jev refused the latest call until a call succeeds", async () => {
  decisionApi(true, {
    llm: { openai: { category: "credit", timestamp: "2026-10-08T10:00:00Z" } },
    jev: {
      category: "authentication",
      timestamp: "2026-10-08T10:00:00Z",
      status_code: 401,
      response: '{"error":"invalid key ***"}',
    },
  });
  mount("jev");
  expect(
    await screen.findByText(
      t("setup.intelligence.inferenceFailure.summary", {
        reason: t("setup.intelligence.inferenceFailure.categories.authentication"),
        time: new Date("2026-10-08T10:00:00Z").toLocaleString("en"),
        machine: "studio",
      }),
    ),
  ).toBeInTheDocument();
  // What the provider answered, as it said it (the backend masked the key).
  expect(
    screen.getByText(
      t("setup.intelligence.inferenceFailure.responseWithStatus", {
        status: 401,
        response: '{"error":"invalid key ***"}',
      }),
    ),
  ).toBeInTheDocument();
  // Another key's refusal is not Jev's.
  expect(
    screen.queryByText(t("setup.intelligence.inferenceFailure.categories.credit"), {
      exact: false,
    }),
  ).not.toBeInTheDocument();
});

const jevTerms = t("setup.serviceTerms.showOf", { title: "Jev terms" });

it("shows credential input for the draft Jev selection without action buttons", async () => {
  decisionApi(true);
  const { onApiKeyChange } = mount("jev");
  expect(await screen.findByPlaceholderText("••••••••••••")).toBeInTheDocument();
  expect(screen.getByLabelText(t("decision.key"))).toHaveValue("");
  expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /save|check/i })).not.toBeInTheDocument();
  await userEvent.type(screen.getByLabelText(t("decision.key")), "x");
  expect(onApiKeyChange).toHaveBeenCalledWith("x");
  expect(screen.getByText(t("decision.keySaveHint"))).toBeInTheDocument();
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: jevTerms }));
  expect(screen.getByRole("dialog", { name: "Jev terms" })).toBeVisible();
  expect(screen.getByRole("link", { name: "TypeSafe Master Customer Agreement" })).toHaveAttribute(
    "href",
    "https://typesafe.ai/legal/mca",
  );
});

it.each(["llm", "cli"] as const)("hides Jev credentials for the draft %s engine", (engine) => {
  const api = decisionApi();
  mount(engine);
  expect(screen.queryByLabelText(t("decision.key"))).not.toBeInTheDocument();
  expect(screen.queryByText(t("decision.keyMissing"))).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: jevTerms })).not.toBeInTheDocument();
  expect(api.calls("GET", optionsRoute)).toHaveLength(0);
});

it("explains the conservative fallback when no engine is configured", () => {
  mount(null);
  expect(screen.getByRole("alert")).toHaveTextContent(t("decision.unconfigured"));
  expect(screen.getByRole("alert")).toHaveStyle({ "--alert-bg": "var(--color-warning-bg)" });
});

it("shows the danger colors when loading judgment credentials fails", async () => {
  fakeApi({
    [`GET ${optionsRoute}`]: json(503, {}),
    [`GET ${failuresRoute}`]: json(200, { llm: {}, jev: null }),
  });
  mount("jev");
  const alert = (await screen.findByText(t("decision.failed"))).closest('[role="alert"]');
  expect(alert).toHaveStyle({ "--alert-bg": "var(--color-danger-bg)" });
});
