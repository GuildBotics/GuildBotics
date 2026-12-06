import { afterEach, beforeEach, describe, expect, it } from "vitest";
import ts from "typescript";

import i18n, { getInitialAppLanguage, normalizeLanguage, setAppLanguage } from "./i18n";

describe("normalizeLanguage", () => {
  it("accepts exact supported language codes", () => {
    expect(normalizeLanguage("en")).toBe("en");
    expect(normalizeLanguage("ja")).toBe("ja");
  });

  it("normalizes locale strings to supported language codes", () => {
    expect(normalizeLanguage("en-US")).toBe("en");
    expect(normalizeLanguage("ja-JP")).toBe("ja");
  });

  it("returns null for unsupported or missing values", () => {
    expect(normalizeLanguage("fr-FR")).toBeNull();
    expect(normalizeLanguage("")).toBeNull();
    expect(normalizeLanguage(undefined)).toBeNull();
  });
});

describe("getInitialAppLanguage", () => {
  const originalDescriptor = Object.getOwnPropertyDescriptor(window.navigator, "language");

  function mockNavigatorLanguage(value: string) {
    Object.defineProperty(window.navigator, "language", {
      configurable: true,
      get: () => value,
    });
  }

  beforeEach(() => {
    localStorage.clear();
    mockNavigatorLanguage("en-US");
  });

  afterEach(() => {
    if (originalDescriptor) {
      Object.defineProperty(window.navigator, "language", originalDescriptor);
    }
    localStorage.clear();
  });

  it("uses a valid stored language", () => {
    localStorage.setItem("guildbotics.appLanguage", "ja");
    expect(getInitialAppLanguage()).toBe("ja");
  });

  it("falls back to navigator language when storage holds an invalid value", () => {
    localStorage.setItem("guildbotics.appLanguage", "fr");
    mockNavigatorLanguage("ja-JP");
    expect(getInitialAppLanguage()).toBe("ja");
  });

  it("falls back to en when both storage and navigator are unsupported", () => {
    localStorage.setItem("guildbotics.appLanguage", "fr");
    mockNavigatorLanguage("fr-FR");
    expect(getInitialAppLanguage()).toBe("en");
  });

  it("uses navigator language when storage is empty", () => {
    mockNavigatorLanguage("ja");
    expect(getInitialAppLanguage()).toBe("ja");
  });
});

describe("app language storage", () => {
  afterEach(async () => {
    localStorage.clear();
    await setAppLanguage("en");
  });

  it("persists the selected application language", async () => {
    localStorage.clear();

    await setAppLanguage("ja");

    expect(localStorage.getItem("guildbotics.appLanguage")).toBe("ja");
    expect(getInitialAppLanguage()).toBe("ja");
    expect(i18n.language).toBe("ja");
  });

  it("updates the desktop, repository and shared resources on the same language change", async () => {
    await setAppLanguage("ja");
    expect(i18n.t("app.nav.setup")).toBe("設定");
    expect(i18n.t("nav.main", { ns: "repository" })).toBe("メイン");
    for (const ns of ["desktop", "repository"]) {
      expect(i18n.t("hub.running", { ns })).toBe("稼働中の Hub");
      expect(i18n.t("hub.versionLabel", { ns, sha: "abc123", subject: "更新" })).toBe(
        "abc123（更新）",
      );
    }
    expect(document.documentElement.lang).toBe("ja");
  });

  it("updates both localStorage and i18next state when switching back", async () => {
    await setAppLanguage("ja");
    await setAppLanguage("en");

    expect(localStorage.getItem("guildbotics.appLanguage")).toBe("en");
    expect(i18n.language).toBe("en");
  });
});

describe("i18n resources", () => {
  it.each([
    [1, "1 usage limit reset", "利用上限のリセット 1 本"],
    [3, "3 usage limit resets", "利用上限のリセット 3 本"],
  ])("translates the available reset count %i in both languages", (count, en, ja) => {
    const key = "memberStatus.resets.count";
    expect(i18n.getFixedT("en")(key, { count })).toBe(en);
    expect(i18n.getFixedT("ja")(key, { count })).toBe(ja);
  });

  it.each([
    ["attributeLabels.chatProvider", "Chat provider", "チャットの提供元"],
    ["attributeLabels.targetUrl", "Target URL", "対象の URL"],
    ["eventTypes.ticket_item", "Ticket", "チケット"],
    ["eventTypes.target_scope_refused", "Write refused", "範囲外への書き込みを拒否"],
  ])("translates the trace label %s in both languages", (key, en, ja) => {
    expect(i18n.getFixedT("en")(`diagnostics.executions.${key}`)).toBe(en);
    expect(i18n.getFixedT("ja")(`diagnostics.executions.${key}`)).toBe(ja);
  });

  it.each([
    [
      "timeline.bar.upstreamCheck",
      { host: "GitHub", job: "clippy" },
      "GitHub check clippy",
      "GitHub のチェック clippy",
    ],
    [
      "timeline.gap.merge",
      { host: "GitHub", duration: "2 min", start: "08:17", end: "08:19" },
      "Waiting for a merge on GitHub for 2 min (08:17-08:19)",
      "GitHub でのマージ待ち 2 min（08:17〜08:19）",
    ],
    [
      "timeline.gap.mergeContinuing",
      { host: "GitHub", duration: "2 min", start: "08:17" },
      "Waiting for a merge on GitHub for 2 min (since 08:17)",
      "GitHub でのマージ待ち 2 min（08:17〜、続いている）",
    ],
  ])("formats the upstream timeline label %s in both languages", (key, values, en, ja) => {
    expect(i18n.getFixedT("en")(key, values)).toBe(en);
    expect(i18n.getFixedT("ja")(key, values)).toBe(ja);
  });

  function collectKeys(node: unknown, prefix = ""): string[] {
    if (node && typeof node === "object" && !Array.isArray(node)) {
      return Object.entries(node as Record<string, unknown>).flatMap(([key, value]) =>
        collectKeys(value, prefix ? `${prefix}.${key}` : key),
      );
    }
    return [prefix];
  }

  it("has identical translation keys between en and ja", () => {
    const en = i18n.getResourceBundle("en", "desktop") as Record<string, unknown>;
    const ja = i18n.getResourceBundle("ja", "desktop") as Record<string, unknown>;

    const enKeys = collectKeys(en).sort();
    const jaKeys = collectKeys(ja).sort();

    const missingInJa = enKeys.filter((key) => !jaKeys.includes(key));
    const missingInEn = jaKeys.filter((key) => !enKeys.includes(key));

    expect(missingInJa).toEqual([]);
    expect(missingInEn).toEqual([]);
  });

  it("defines every literal translation used by the application in both languages", () => {
    const sources = import.meta.glob<string>(["./**/*.ts", "./**/*.tsx"], {
      query: "?raw",
      import: "default",
      eager: true,
    });
    const keys = new Set<string>();
    for (const [path, source] of Object.entries(sources)) {
      if (
        /\.(test|spec)\./.test(path) ||
        path.startsWith("./test/") ||
        path.startsWith("./repository/") ||
        path.startsWith("./ui/")
      )
        continue;
      const tree = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true);
      const visit = (node: ts.Node) => {
        if (ts.isCallExpression(node)) {
          const name = node.expression.getText(tree);
          const key = node.arguments[0];
          if ((name === "t" || name === "i18n.t") && key && ts.isStringLiteral(key)) {
            keys.add(key.text);
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(tree);
    }

    expect(keys.size).toBeGreaterThan(0);
    for (const key of keys) {
      for (const language of ["en", "ja"]) {
        // Plural calls use a base key whose resources end in _one or _other.
        const resource =
          i18n.getResource(language, "desktop", key) ??
          i18n.getResource(language, "shared", key) ??
          i18n.getResource(language, "desktop", `${key}_other`);
        expect(resource, `${language}:${key}`).toBeTypeOf("string");
      }
    }
  });

  it("gives every assistant chat namespace the same leaf keys", () => {
    // AssistantChatPanel resolves its labels as `${namespace}.${leaf}`, so a
    // namespace missing a leaf would render a raw key at runtime.
    const bundle = i18n.getResourceBundle("en", "desktop") as Record<
      string,
      Record<string, unknown>
    >;
    const authoring = collectKeys(bundle.commands.authoring).sort();
    const troubleshooting = collectKeys(bundle.diagnostics.troubleshooting).sort();

    expect(authoring).not.toEqual([]);
    expect(authoring.filter((key) => !troubleshooting.includes(key))).toEqual([]);
  });

  it.each([
    { key: "default", enSource: "Default selection", jaSource: "デフォルト選択" },
    { key: "specified", enSource: "Explicitly configured", jaSource: "明示的に設定" },
  ])(
    "formats the last-turn model and $key source for each language",
    ({ key, enSource, jaSource }) => {
      const en = i18n.getFixedT("en");
      const ja = i18n.getFixedT("ja");
      expect(en(`setup.intelligence.lastTurn.${key}`)).toBe(enSource);
      expect(ja(`setup.intelligence.lastTurn.${key}`)).toBe(jaSource);
      expect(
        en("setup.intelligence.lastTurn.modelWithSource", {
          model: "actual-model",
          source: en(`setup.intelligence.lastTurn.${key}`),
        }),
      ).toBe(`actual-model (${enSource})`);
      expect(
        ja("setup.intelligence.lastTurn.modelWithSource", {
          model: "actual-model",
          source: ja(`setup.intelligence.lastTurn.${key}`),
        }),
      ).toBe(`actual-model（${jaSource}）`);
    },
  );

  it("describes retained last-turn evidence without inferring history or cause", () => {
    const en = i18n.getFixedT("en");
    const ja = i18n.getFixedT("ja");

    expect(en("setup.intelligence.lastTurn.noRecord", { machine: "studio" })).toBe(
      "No run record available on studio",
    );
    expect(en("setup.intelligence.lastTurn.modelNotReported")).toBe("Model name not reported");
    expect(en("setup.intelligence.lastTurn.defaultModelNotReported")).toBe(
      "Default selection (model name not reported)",
    );
    expect(ja("setup.intelligence.lastTurn.noRecord", { machine: "studio" })).toBe(
      "studio に実行記録がありません",
    );
    expect(ja("setup.intelligence.lastTurn.modelNotReported")).toBe(
      "モデル名を取得できませんでした",
    );
    expect(ja("setup.intelligence.lastTurn.defaultModelNotReported")).toBe(
      "デフォルト選択（モデル名を取得できませんでした）",
    );
  });

  it.each([
    { language: "en", unknown: "Unknown" },
    { language: "ja", unknown: "不明" },
  ])("labels known and unknown effort in $language", ({ language, unknown }) => {
    const t = i18n.getFixedT(language);
    expect(t("setup.intelligence.lastTurn.effort", { effort: "high" })).toBe("Effort: high");
    expect(
      t("setup.intelligence.lastTurn.effort", {
        effort: t("setup.intelligence.lastTurn.effortUnknown"),
      }),
    ).toBe(`Effort: ${unknown}`);
  });
});
