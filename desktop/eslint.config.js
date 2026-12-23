import css from "@eslint/css";
import js from "@eslint/js";
import reactHooks from "eslint-plugin-react-hooks";
import reactRefresh from "eslint-plugin-react-refresh";
import globals from "globals";
import tseslint from "typescript-eslint";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { colorTokens } from "./color-tokens.js";

const desktop = path.dirname(fileURLToPath(import.meta.url));
const src = path.join(desktop, "src");
// `src/ui/` holds the shared parts every screen builds on, so it may import only
// itself, the API client and the test helpers -- never a screen's own code.
const uiImports = [path.join(src, "ui"), path.join(src, "api"), path.join(src, "test")];

// Judge an import by the file it resolves to, not by how its specifier is
// spelled: `./../repository/x` and `../api/../repository/x` name the same file
// as `../repository/x`, and `../AlertBand` stays in ui from a ui subdirectory.
const uiLayer = {
  rules: {
    "lower-layers-only": {
      meta: {
        type: "problem",
        messages: {
          screenCode:
            "src/ui/ is the shared layer: move what it needs into src/ui/ or src/api/, or pass it in from the screen.",
        },
      },
      create(context) {
        const check = (source) => {
          // A backtick specifier without `${}` names a file as a quoted one does.
          const specifier =
            source?.type === "TemplateLiteral" && source.expressions.length === 0
              ? source.quasis[0].value.cooked
              : source?.value;
          if (typeof specifier !== "string") return;
          let target;
          if (specifier.startsWith(".")) {
            target = path.resolve(path.dirname(context.filename), specifier);
          } else if (specifier.startsWith("/")) {
            // Vite resolves a leading slash from the project root.
            target = path.join(desktop, specifier);
          } else {
            return;
          }
          const within = (dir) => (target + path.sep).startsWith(dir + path.sep);
          if (within(src) && !uiImports.some(within)) {
            context.report({ node: source, messageId: "screenCode" });
          }
        };
        return {
          ImportDeclaration: (node) => check(node.source),
          ExportNamedDeclaration: (node) => check(node.source),
          ExportAllDeclaration: (node) => check(node.source),
          ImportExpression: (node) => check(node.source),
          // `typeof import("../x")`, as in `vi.mock` factories, depends on the file too.
          TSImportType: (node) => check(node.source),
        };
      },
    },
  },
};

const layout = {
  rules: {
    "shared-disclosure": {
      meta: {
        type: "problem",
        messages: { override: "Use the shared components in ui/Disclosure." },
      },
      create(context) {
        const accordions = new Set(["Accordion"]);
        const icons = new Map();
        const report = (node) => context.report({ node, messageId: "override" });
        function icon(node) {
          const name = node.type === "JSXElement" ? node.openingElement.name.name : node.name;
          return icons.get(name) ?? name;
        }
        function triangle(node) {
          const value = node.type === "TemplateElement" ? node.value.cooked : node.value;
          if (typeof value === "string" && /[▶▷▸▹►▻▼▽▾▿▲△▴◀◁◂]/u.test(value)) report(node);
        }
        return {
          ImportSpecifier(node) {
            if (node.parent.source.value === "@mantine/core" && node.imported.name === "Accordion")
              accordions.add(node.local.name);
            if (node.parent.source.value === "lucide-react")
              icons.set(node.local.name, node.imported.name);
          },
          JSXOpeningElement(node) {
            let name = node.name;
            while (name.type === "JSXMemberExpression") {
              if (name.property.name === "Accordion") return report(node);
              name = name.object;
            }
            if (accordions.has(name.name) || ["details", "summary"].includes(name.name))
              report(node);
            for (const attr of node.attributes) {
              if (attr.name?.name !== "component") continue;
              const value = attr.value?.expression ?? attr.value;
              if (["details", "summary"].includes(value?.value)) report(attr);
            }
          },
          ConditionalExpression(node) {
            const pair = [icon(node.consequent), icon(node.alternate)];
            if (pair.includes("ChevronRight") && pair.includes("ChevronDown")) report(node);
          },
          Literal: triangle,
          JSXText: triangle,
          TemplateElement: triangle,
        };
      },
    },
    "shared-settings-heading": {
      meta: {
        type: "problem",
        messages: {
          sticky: "Use the shared .setting-editor-header for sticky settings headings.",
          offset:
            "Keep shared settings headings at the scrollport edge with calc(-1 * var(--workspace-top-padding)).",
        },
      },
      create(context) {
        const { sourceCode } = context;
        return {
          Declaration(node) {
            if (!["position", "top", "inset-block-start"].includes(node.property)) return;
            const rule = sourceCode.getParent(sourceCode.getParent(node));
            if (rule?.type !== "Rule") return;
            const value = sourceCode.getText(node.value);
            for (const part of sourceCode.getText(rule.prelude).split(",")) {
              const selector = part.trim();
              if (!/\.([\w-]+-)?settings?-[\w-]*(header|heading)$/.test(selector)) continue;
              if (node.property === "position") {
                if (
                  value === "sticky" &&
                  ![".setting-editor-header", ".intelligence-settings-heading"].includes(selector)
                )
                  return context.report({ node, messageId: "sticky" });
              } else if (
                /\.(setting-editor-header|intelligence-settings-heading)$/.test(selector) &&
                value.replace(/\s/g, "") !== "calc(-1*var(--workspace-top-padding))"
              ) {
                return context.report({ node, messageId: "offset" });
              }
            }
          },
        };
      },
    },
  },
};

export default tseslint.config(
  {
    ignores: [
      "dist",
      "node_modules",
      "coverage",
      "eslint.config.js",
      "color-tokens.js",
      "vite.config.ts",
    ],
  },
  {
    files: ["**/*.{js,mjs,cjs,ts,tsx}"],
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
  },
  {
    files: ["src/**/*.{ts,tsx}"],
    languageOptions: {
      ecmaVersion: 2020,
      globals: globals.browser,
    },
    plugins: {
      "react-hooks": reactHooks,
      "react-refresh": reactRefresh,
    },
    rules: {
      ...reactHooks.configs.recommended.rules,
    },
  },
  {
    files: ["src/**/*.{ts,tsx,css}"],
    plugins: { "color-tokens": colorTokens },
    rules: { "color-tokens/use-semantic-color": "error" },
  },
  {
    files: ["src/**/*.css"],
    plugins: { css },
    language: "css/css",
    languageOptions: {
      // The parser's container grammar drops the flag for nested style rules.
      customSyntax: {
        atrule: {
          container: {
            parse: {
              prelude() {
                return this.createSingleNodeList(
                  this.Raw(this.consumeUntilLeftCurlyBracketOrSemicolon, true),
                );
              },
              block(isDeclaration, options) {
                return this.Block(isDeclaration, options);
              },
            },
          },
        },
      },
    },
  },
  {
    files: ["src/tracePresentation.ts"],
    rules: {
      "no-restricted-imports": [
        "error",
        {
          paths: [
            {
              name: "./api/client",
              importNames: ["TraceRecord"],
              message:
                "Diagnostics presentation must consume TracePresentation, not raw TraceRecord payloads.",
            },
          ],
        },
      ],
    },
  },
  {
    // Component tests render under `src/test/TestMantineProvider`, which is the
    // one place that decides what Mantine does under test -- above all, that
    // transitions carry no timers. A test that reaches for Mantine's own
    // provider brings those timers back, and the suite then fails in whichever
    // file happens to be running when one of them fires.
    files: ["src/**/*.test.tsx"],
    rules: {
      "no-restricted-imports": [
        "error",
        {
          paths: [
            {
              name: "@mantine/core",
              importNames: ["MantineProvider"],
              message:
                "Render component tests under TestMantineProvider from src/test/TestMantineProvider.",
            },
          ],
        },
      ],
    },
  },
  {
    files: ["src/**/*.{ts,tsx}"],
    ignores: ["src/ui/Disclosure.tsx"],
    plugins: { layout },
    rules: { "layout/shared-disclosure": "error" },
  },
  {
    files: ["src/**/*.css"],
    plugins: { layout },
    rules: { "layout/shared-settings-heading": "error" },
  },
  {
    files: ["src/ui/**/*.{ts,tsx}"],
    plugins: { "ui-layer": uiLayer },
    rules: { "ui-layer/lower-layers-only": "error" },
  },
  {
    // The Playwright E2E harness runs in Node (launcher script + specs that touch
    // the filesystem), so give those files Node globals instead of browser ones.
    files: ["e2e/**/*.{ts,mjs}", "playwright.config.ts"],
    languageOptions: {
      ecmaVersion: 2022,
      sourceType: "module",
      globals: { ...globals.node, fetch: "readonly" },
    },
  },
);
