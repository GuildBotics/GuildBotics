import type { ClientRequest } from "node:http";
import { availableParallelism } from "node:os";
import path from "node:path";

import react from "@vitejs/plugin-react";
import type { HttpProxy } from "vite";
import { defineConfig } from "vitest/config";

import { licenses } from "./licenses.ts";
import conditions from "../records/licenses/conditions.json" with { type: "json" };

// The backend `vite dev` stands in front of: the pages come from Vite (with
// HMR). The API requests and the shared event stream go to the backend.
const BACKEND = `http://127.0.0.1:${process.env.GUILDBOTICS_SERVER_PORT ?? 7878}`;

export default defineConfig({
  // Include only the service review dates in the client.
  define: {
    __TERMS_CHECKED__: JSON.stringify({
      openai: conditions.topics["openai-api"].checked,
      anthropic: conditions.topics["anthropic-api"].checked,
      gemini: conditions.topics.gemini.checked,
      jev: conditions.topics.jev.checked,
      slack: conditions.topics["slack-flow"].checked,
    }),
  },
  plugins: [react(), licenses(path.join(import.meta.dirname, "licenses"))],
  clearScreen: false,
  build: {
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    rolldownOptions: {
      output: {
        // A single group whose `name` decides per module: returning `null`
        // leaves the module to Rolldown's automatic splitting, and every
        // distinct name it returns becomes its own chunk.
        codeSplitting: { groups: [{ name: vendorChunkName }] },
      },
    },
  },
  server: {
    host: "127.0.0.1",
    port: 1420,
    strictPort: true,
    proxy: {
      "/api": { target: BACKEND, changeOrigin: true, configure: asBackendOrigin },
      "/git": { target: BACKEND, changeOrigin: true, configure: asBackendOrigin },
      "/-/guildbotics/api": {
        target: BACKEND,
        changeOrigin: true,
        ws: true,
        configure: asBackendOrigin,
      },
    },
  },
  test: {
    // desktop-quality has a dedicated 4-vCPU VM. Use fewer workers when the
    // environment exposes fewer CPUs, as in smaller development VMs.
    maxWorkers: Math.min(4, availableParallelism()),
    environment: "jsdom",
    // Screens show local dates: tests read the same ones on any machine, in a
    // zone away from UTC so that taking one for the other fails.
    env: { TZ: "Asia/Tokyo" },
    reporters: ["default", "./test-timing.ts", "junit"],
    outputFile: { junit: "./test-results/junit.xml" },
    globals: true,
    unstubGlobals: true,
    restoreMocks: true,
    setupFiles: "./src/test/setup.ts",
    // Reset implementations and unused one-shot responses before every test.
    mockReset: true,
    // Keep this above the findBy* wait in src/test/setup.ts so a slow render
    // fails with the name of the element it waited for.
    testTimeout: 20_000,
    // Vitest owns the `src/**` unit/component tests only. The Playwright
    // real-browser journeys under `e2e/**` must never be collected by Vitest.
    exclude: ["node_modules", "dist", ".idea", ".git", ".cache", "e2e/**"],
  },
});

/**
 * The backend accepts a request carrying `Origin` only from its own origin, and
 * the pages here come from the dev server's: the proxy speaks as the backend.
 */
function asBackendOrigin(proxy: HttpProxy.ProxyServer) {
  const rewrite = (request: ClientRequest) => {
    if (request.getHeader("origin")) {
      request.setHeader("origin", BACKEND);
    }
  };
  proxy.on("proxyReq", rewrite);
  proxy.on("proxyReqWs", rewrite);
}

function vendorChunkName(id: string): string | null {
  if (!id.includes("node_modules")) {
    return null;
  }
  const packageName = getPackageName(id);
  if (!packageName) {
    return "vendor";
  }
  if (packageName.startsWith("@mantine/")) {
    return "vendor-mantine";
  }
  if (["react", "react-dom", "scheduler"].includes(packageName)) {
    return "vendor-react";
  }
  if (packageName.startsWith("@tanstack/")) {
    return "vendor-query";
  }
  if (packageName === "i18next" || packageName === "react-i18next") {
    return "vendor-i18n";
  }
  if (packageName === "lucide-react") {
    return "vendor-icons";
  }
  return null;
}

function getPackageName(id: string): string | null {
  const nodeModulesPath = id.split("node_modules/").pop();
  if (!nodeModulesPath) {
    return null;
  }
  const [scopeOrName, name] = nodeModulesPath.split("/");
  return scopeOrName.startsWith("@") && name ? `${scopeOrName}/${name}` : scopeOrName;
}
