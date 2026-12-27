import type { CliSelection, CliTerms } from "../api/client";

/** Chosen on the Hub for everything. */
export const selectedTool: CliSelection = {
  uses: ["login", "own", "scheduled", "read"],
  machines: ["hub-runner"],
  outdated: [],
};

/** Terms with one offered and one withheld use, and a page nobody could read. */
export function cliTerms(overrides: Partial<CliTerms> = {}): CliTerms {
  return {
    provider: "Provider",
    judgment: "terms-1",
    method: "plan",
    needs_hub: true,
    summary: "Uses your own plan.",
    position: "You contract with the provider.",
    checked: "Checked on 2026-12-26 with version 1.0.0.",
    facts: [
      {
        heading: "Contract and charges",
        text: "Your plan is used.",
        sources: [{ label: "Prices", url: "https://example.com/prices", unread: false }],
      },
      { heading: "How to decline or stop", text: "Do not log in." },
    ],
    methods_heading: "Ways to sign in",
    methods: [
      { id: "plan", name: "Plan login", billing: "Plan", supported: true, state: "Used" },
      { id: "key", name: "API key", billing: "Pay as you go", supported: false, state: "Not used" },
    ],
    routes_heading: "Terms for each use",
    routes: [
      {
        use: "install",
        id: "tool-dist",
        name: "Download",
        about: "The build downloads the tool.",
        status: "confirmed",
        status_text: "Permission confirmed",
        offer: "offered",
        offer_text: "Offered",
        notes: [{ heading: "Why", text: "The license permits it." }],
        sources: [{ label: "License", url: "https://example.com/license", unread: false }],
      },
      {
        use: "login",
        id: "tool-login",
        name: "Login kept by the Hub",
        about: "The Hub keeps the login.",
        status: "prohibited",
        status_text: "Prohibited by the terms",
        offer: "withheld",
        offer_text: "Hold off for now",
        notes: [{ heading: "Why", text: "The terms do not allow it." }],
        sources: [{ label: "Plans", url: "https://example.com/plans", unread: true }],
      },
    ],
    recheck: { heading: "Checked again when these change", text: "the version" },
    unread: "could not be retrieved, so not checked",
    ...overrides,
  };
}
