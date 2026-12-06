import js from "@eslint/js";
import reactHooks from "eslint-plugin-react-hooks";
import reactRefresh from "eslint-plugin-react-refresh";
import globals from "globals";
import tseslint from "typescript-eslint";

// Component tests render under `src/test/TestMantineProvider`, which is the
// one place that decides what Mantine does under test -- above all, that
// transitions carry no timers. A test that reaches for Mantine's own
// provider brings those timers back, and the suite then fails in whichever
// file happens to be running when one of them fires.
const testMantineProvider = {
  name: "@mantine/core",
  importNames: ["MantineProvider"],
  message: "Render component tests under TestMantineProvider from src/test/TestMantineProvider.",
};

// `src/ui/` holds the shared parts every screen builds on, so it may import only
// itself, the API client and the test helpers -- never a screen's own code.
const uiLowerLayersOnly = {
  regex: "^\\.\\./(?!(api|test)/)",
  message:
    "src/ui/ is the shared layer: move what it needs into src/ui/ or src/api/, or pass it in from the screen.",
};

export default tseslint.config(
  {
    ignores: [
      "dist",
      "node_modules",
      "coverage",
      "eslint.config.js",
      "vite.config.ts",
    ],
  },
  js.configs.recommended,
  ...tseslint.configs.recommended,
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
    files: ["src/**/*.test.tsx"],
    rules: {
      "no-restricted-imports": ["error", { paths: [testMantineProvider] }],
    },
  },
  {
    files: ["src/ui/**/*.{ts,tsx}"],
    rules: {
      "no-restricted-imports": ["error", { patterns: [uiLowerLayersOnly] }],
    },
  },
  {
    // A later block replaces the rule's options, so ui tests restate both.
    files: ["src/ui/**/*.test.tsx"],
    rules: {
      "no-restricted-imports": [
        "error",
        { paths: [testMantineProvider], patterns: [uiLowerLayersOnly] },
      ],
    },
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
