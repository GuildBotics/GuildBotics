import type { CliSelection, CliTerms } from "../api/client";

/** Chosen on the Hub, which keeps its login. */
export const selectedTool: CliSelection = {
  login: true,
  machines: ["hub-runner"],
  downloads: true,
  outdated: false,
};

/** Terms with one offered and one withheld use, and a page nobody could read. */
export function cliTerms(overrides: Partial<CliTerms> = {}): CliTerms {
  return {
    judgment: "terms-1",
    method: "plan",
    method_name: "Plan login",
    method_billing: "Plan",
    needs_hub: true,
    title: "Uses your own plan.",
    common: "Each tool comes from its provider.",
    basic: "**Charges** Your plan is used. See the [prices](https://example.com/prices).",
    details: "**Data** The provider keeps it.",
    checked: "Version 1.0.0 | Terms checked on 2026-12-26",
    links: [{ label: "Terms of use", url: "https://example.com/terms" }],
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
    unread: "could not be retrieved, so not checked",
    ...overrides,
  };
}
