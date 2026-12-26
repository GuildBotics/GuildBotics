import fs from "node:fs";
import path from "node:path";

import type { Plugin } from "vite";

// Where the source is, for the licenses that ask to tell it. By version: check
// the release notes and the build file of a new one before adding it.
const SOURCES: Record<string, string> = {
  // Its release has changes made after ELK 0.9.1: this is the last commit before it.
  "elkjs 0.9.3": `The source is available under the Eclipse Public License 2.0 at
https://github.com/kieler/elkjs/tree/0.9.3

It is compiled from the following, whose source is available under the license named:
- Eclipse Layout Kernel, Eclipse Public License 2.0
  https://github.com/eclipse-elk/elk/tree/9bc93474e1dc649450e8c97abb45d16b7c88e35b
- Xtend and Xbase libraries 2.28.0, Eclipse Public License 2.0
  https://github.com/eclipse-archived/xtext-lib/tree/v2.28.0
- EMF for GWT 2.12.4, Eclipse Public License 1.0 (https://www.eclipse.org/legal/epl-v10.html)
  https://repo1.maven.org/maven2/com/genmymodel/emf/gwt/
- Guava 31.1, Apache License 2.0 (its text is under chevrotain)
  https://github.com/google/guava/tree/v31.1
- GWT 2.10.0, Apache License 2.0 (its text is under chevrotain)
  https://github.com/gwtproject/gwt/tree/2.10.0`,
};
const COPYLEFT = /^(EPL|MPL|CDDL|[AL]?GPL)/;
const LICENSE_FILE = /^(licen[sc]e|copying|notice)(?!.*\.[cm]?[jt]s$)/i;
const COMMENT = /\/\*[^]*?\*\/|(?:^[ \t]*\/\/.*(?:\r?\n|$))+/gm;
const NOTICE = /[Cc]opyright(:|\s+(\([cC]\)\s*)?[A-Z\d])|@license|[Ll]icensed under/;
const PACKAGE = /^(.*\/node_modules\/((?:@[^/]+\/)?[^/]+))\//;
// The build's own code that it adds to the chunks, such as the one loading them.
const HELPER = /^\0(vite|rolldown)\//;
// Packages that were bundled before a package bundled them: only these sources are left.
const REBUNDLED: Record<string, string> = { "webpack://LIB/src/": "vscode-uri" };

interface Package {
  license?: string;
  texts: string[];
  notices: Set<string>;
}

/**
 * Writes assets/licenses.txt, the notices of every package in the chunks, and
 * fails the build when one has no license text. `texts` has the texts packages
 * do not carry themselves, as <name>.txt with "+" for the "/" of a scope.
 * Packages used only by an @import of our CSS or by a worker are not seen.
 */
export function licenses(texts: string): Plugin {
  return {
    name: "licenses",
    apply: "build",
    generateBundle(_, bundle) {
      const packages = new Map<string, Package>();
      const missing = new Set<string>();

      const add = (name: string, directory: string, bundledVersion?: string) => {
        const manifest = readManifest(directory);
        const title = [name, bundledVersion ?? manifest.version].filter(Boolean).join(" ");
        let found = packages.get(title);
        if (!found) {
          found = {
            license: manifest.license,
            texts: readTexts(path.join(texts, `${name.replace("/", "+")}.txt`), directory),
            notices: new Set(),
          };
          packages.set(title, found);
          if (!found.texts.length) missing.add(`${title}: no license text`);
          if (COPYLEFT.test(found.license ?? "") && !SOURCES[title])
            missing.add(`${title}: no source for ${found.license}`);
        }
        return found;
      };

      const modules = Object.values(bundle).flatMap((file) =>
        file.type === "chunk" ? file.moduleIds : [],
      );
      for (const id of new Set(modules)) {
        const helper = HELPER.exec(id)?.[1];
        if (helper) add(helper, resolvePackage(helper, import.meta.dirname));
        const file = id.replace(/^\0/, "").split("?")[0];
        const [, directory, name] = PACKAGE.exec(file) ?? [];
        if (!directory || !fs.existsSync(file)) continue;
        addNotices(add(name, directory), fs.readFileSync(file, "utf8"));
        // Some packages are published with others already bundled in them, which
        // only the source map tells.
        for (const [source, code] of readSources(`${file}.map`)) {
          const nested =
            PACKAGE.exec(source)?.[2] ?? REBUNDLED[source.slice(0, source.lastIndexOf("/") + 1)];
          if (nested && nested !== name)
            addNotices(add(nested, resolvePackage(nested, directory), pnpmVersion(source)), code);
          else if (!nested && /^\w+:\/\/(?!.*\/webpack\/)/.test(source))
            missing.add(`${source} in ${name}: no package in REBUNDLED`);
        }
      }

      if (missing.size) {
        this.error(
          `Add the license texts to ${texts}, or what is asked for to licenses.ts:\n${[...missing].join("\n")}`,
        );
      }
      this.emitFile({
        type: "asset",
        fileName: "assets/licenses.txt",
        source: format(packages),
      });
    },
  };
}

function readManifest(directory: string): { version?: string; license?: string } {
  const file = path.join(directory, "package.json");
  return fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")) : {};
}

function readTexts(own: string, directory: string): string[] {
  const files = fs.existsSync(own)
    ? [own]
    : fs.existsSync(directory)
      ? fs
          .readdirSync(directory)
          .filter((file) => LICENSE_FILE.test(file))
          .map((file) => path.join(directory, file))
      : [];
  return files.map((file) => fs.readFileSync(file, "utf8").trim());
}

/** The directory `name` resolves to from `from`, which may not be there. */
function resolvePackage(name: string, from: string): string {
  const directory = path.join(from, "node_modules", name);
  const parent = path.dirname(from);
  return fs.existsSync(directory) || parent === from ? directory : resolvePackage(name, parent);
}

function addNotices({ notices }: Package, code: string) {
  for (const [comment] of code.matchAll(COMMENT)) {
    if (NOTICE.test(comment)) notices.add(comment.trim());
  }
}

/** The path and code of what `map` was made from. */
function readSources(map: string): [string, string][] {
  if (!fs.existsSync(map)) return [];
  const { sources = [], sourcesContent = [] } = JSON.parse(fs.readFileSync(map, "utf8"));
  return sources.map((source: string, i: number) => [source, sourcesContent[i] ?? ""]);
}

/** The version in a path like .pnpm/<name>@<version>_<peers>/node_modules/<name>. */
function pnpmVersion(source: string): string | undefined {
  return /\/\.pnpm\/[^/]+?@(\d[^/_]*)[^/]*\/node_modules\//.exec(source)?.[1];
}

function format(packages: Map<string, Package>): string {
  const sections = [...packages]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([title, { license, texts, notices }]) =>
      [
        license ? `${title}\nLicense: ${license}` : title,
        SOURCES[title],
        ...texts,
        ...(notices.size ? ["Notices in its code:", ...notices] : []),
      ]
        .filter(Boolean)
        .join("\n\n"),
    );
  return ["Third-party software in the GuildBotics screens", ...sections, ""].join(
    `\n\n${"=".repeat(80)}\n\n`,
  );
}
