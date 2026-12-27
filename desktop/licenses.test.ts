import fs from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

import { build } from "vite";
import { describe, expect, it, onTestFinished } from "vitest";

import { licenses } from "./licenses";

const manifest = (name: string, license?: string) =>
  JSON.stringify({ name, version: "1.0.0", main: "index.js", license });

/** Builds a page that uses `files` as its packages, and returns the notices. */
async function notices(files: Record<string, string>): Promise<string> {
  const root = fs.realpathSync(fs.mkdtempSync(path.join(tmpdir(), "licenses-")));
  onTestFinished(() => fs.rmSync(root, { recursive: true, force: true }));
  for (const [file, text] of Object.entries({
    "index.html": '<script type="module" src="./main.js"></script>',
    "main.js": 'import { used } from "used"; document.title = used;',
    ...files,
  })) {
    fs.mkdirSync(path.dirname(path.join(root, file)), { recursive: true });
    fs.writeFileSync(path.join(root, file), text);
  }
  await build({
    root,
    configFile: false,
    logLevel: "silent",
    plugins: [licenses(path.join(root, "texts"))],
  });
  return fs.readFileSync(path.join(root, "dist/assets/licenses.txt"), "utf8");
}

describe("the notices of a build", () => {
  it("has the packages in it, those bundled in them, and the notices in their code", async () => {
    const text = await notices({
      "node_modules/used/package.json": manifest("used", "MIT"),
      "node_modules/used/LICENSE": "License of used",
      "node_modules/used/NOTICE": "Notice of used",
      "node_modules/used/index.js":
        'import "bare";\n/* Copyright 2001 Someone Else */\n/* a comment */\nexport const used = location.href;',
      "node_modules/used/index.js.map": JSON.stringify({
        sources: [
          "../../.pnpm/@in+side@2.3.4_patch_hash=0a1b_peer@1.0.0/node_modules/@in/side/index.js",
        ],
        sourcesContent: ["// Copyright 2002 Another One\n"],
      }),
      "texts/@in+side.txt": "License of inside",
      "node_modules/bare/package.json": manifest("bare", "(EPL-2.0 OR MIT)"),
      "node_modules/bare/index.js": "document.title = location.href;",
      "node_modules/bare/NOTICE": "Notice of bare",
      "texts/bare.txt": "License of bare",
      "node_modules/unused/package.json": manifest("unused", "MIT"),
      "node_modules/unused/LICENSE": "License of unused",
    });

    expect(text).toContain("used 1.0.0\nLicense: MIT\n");
    expect(text).toContain("License of used\n\nNotice of used");
    expect(text).toContain("/* Copyright 2001 Someone Else */");
    expect(text).not.toContain("a comment");
    expect(text).toContain("@in/side 2.3.4 (modified by used)\n\nLicense of inside");
    expect(text).toContain("// Copyright 2002 Another One");
    expect(text).toContain("License of bare\n\nNotice of bare");
    // The build adds code of its own.
    expect(text).toMatch(/^vite \d/m);
    expect(text).not.toContain("unused");
  });

  it.each([
    ["MIT", { "node_modules/used/NOTICE": "Attribution only" }, "used 1.0.0: no license text"],
    ["MIT", { "node_modules/used/LICENSE": "../LICENSE" }, "used 1.0.0: no license text"],
    [
      "(MIT OR Apache-2.0) AND MPL-2.0",
      { "node_modules/used/LICENSE": "The texts" },
      "used 1.0.0: no source",
    ],
    [
      undefined,
      { "node_modules/used/LICENSE": "Mozilla Public License 2.0" },
      "used 1.0.0: no source",
    ],
    [
      "MIT",
      {
        "node_modules/used/LICENSE": "The MIT",
        "node_modules/used/index.js": 'import "cytoscape"; export const used = location.href;',
        "node_modules/cytoscape/package.json": manifest("cytoscape", "MIT"),
        "node_modules/cytoscape/LICENSE": "The MIT",
        "node_modules/cytoscape/index.js": "document.title = location.href;",
      },
      "cytoscape 1.0.0: not the version read",
    ],
    [
      "MIT",
      {
        "node_modules/used/LICENSE": "The MIT",
        "node_modules/used/index.js.map": JSON.stringify({ sources: ["webpack://other/a.js"] }),
      },
      "webpack://other/a.js in used 1.0.0: no package",
    ],
  ])("fails when what a package under %s asks for is missing", async (license, files, message) => {
    await expect(
      notices({
        "node_modules/used/package.json": manifest("used", license),
        "node_modules/used/index.js": "export const used = location.href;",
        ...files,
      }),
    ).rejects.toThrow(message);
  });
});
