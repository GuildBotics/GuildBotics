import fs from "node:fs";
import path from "node:path";

import type { Plugin } from "vite";

// Where the source is, for the licenses that ask to tell it. By version: check
// the release notes and the build file of a new one before adding it.
const SOURCES: Record<string, string> = {
  // Its release notes name ELK 0.9.1 and the later #955. The compiled sources are
  // the same in every commit of ELK from #955 to this one, the last before the release.
  "elkjs 0.9.3": `The source is available under the Eclipse Public License 2.0 at
https://github.com/kieler/elkjs/tree/0.9.3

It is compiled from the following, whose source is available under the license named:
- Eclipse Layout Kernel, Eclipse Public License 2.0
  https://github.com/eclipse-elk/elk/tree/9bc93474e1dc649450e8c97abb45d16b7c88e35b
- Xtend and Xbase libraries 2.28.0, Eclipse Public License 2.0
  https://github.com/eclipse-archived/xtext-lib/tree/v2.28.0
- EMF for GWT 2.12.4, Eclipse Public License 1.0 (https://www.eclipse.org/legal/epl-v10.html)
  https://repo1.maven.org/maven2/com/genmymodel/emf/gwt/`,
};
// Packages with code of others in them that no source map names, found by reading
// them. Another version of one fails the build until it is read again: compare its
// code with its dependencies, devDependencies and the links in its comments. Read
// a new package the same way: nothing tells when it belongs here.
const BUNDLED: Record<string, string[]> = {
  "@floating-ui/react 0.27.20": ["aria-hidden (modified by @floating-ui/react)"],
  "@mermaid-js/parser 2.0.1": ["vscode-uri (unknown version, bundled in @mermaid-js/parser)"],
  "@upsetjs/venn.js 2.0.0": ["fmin 0.0.4 (modified by @upsetjs/venn.js)"],
  "cytoscape 3.34.4": [
    "gl-matrix (unknown version, bundled in cytoscape)",
    "heap (unknown version, bundled in cytoscape)",
    "lodash (unknown version, bundled in cytoscape)",
  ],
  "elkjs 0.9.3": ["guava 31.1", "gwt 2.10.0"],
  "roughjs 4.6.6": [
    "hachure-fill 0.5.2",
    "path-data-parser 0.1.0",
    "points-on-curve 0.2.0",
    "points-on-path 0.2.1",
  ],
};
const COPYLEFT = /\b(EPL|MPL|CDDL|EUPL|[AL]?GPL)|(Mozilla|Eclipse|GNU[\w ]*) Public License/i;
const LICENSE_FILE = /^(licen[sc]e|copying)(?!.*\.[cm]?[jt]s$)/i;
const NOTICE_FILE = /^notice/i;
const COMMENT = /(?<!\w)\/\*[^]*?\*\/|(?:^[ \t]*\/\/.*(?:\r?\n|$))+/gm;
const NOTICE = /[Cc]opyright(:|\s+((\([cC]\)|©)\s*)?[A-Z\d])|\b[Ll]icensed?\b/;
const PACKAGE = /^(.*\/node_modules\/((?:@[^/]+\/)?[^/]+))\//;
// The build's own code that it adds to the chunks, such as the one loading them.
const HELPER = /^\0(vite|rolldown)\//;

interface Package {
  license?: string;
  licenseTexts: string[];
  noticeFiles: string[];
  notices: Set<string>;
}

/**
 * Writes assets/licenses.txt, the notices of every package in the chunks, and
 * fails the build when one has no license text. `texts` has the texts packages
 * do not carry themselves, as <name>.txt with "+" for the "/" of a scope.
 * What a package bundled is found by its source map or BUNDLED.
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
        const title = `${name} ${bundledVersion ?? manifest.version}`;
        let found = packages.get(title);
        if (!found) {
          found = {
            license: manifest.license,
            ...readTexts(path.join(texts, `${name.replace("/", "+")}.txt`), directory),
            notices: new Set(),
          };
          packages.set(title, found);
          if (!found.licenseTexts.length) missing.add(`${title}: no license text`);
          if (isCopyleft(found) && !SOURCES[title]) missing.add(`${title}: no source`);
          if (!BUNDLED[title] && Object.keys(BUNDLED).some((key) => key.startsWith(`${name} `)))
            missing.add(`${title}: not the version read for BUNDLED`);
          for (const bundled of BUNDLED[title] ?? []) {
            const [, nested, version] = /^(\S+) (.*)$/.exec(bundled) ?? [];
            add(nested, resolvePackage(nested, directory), version);
          }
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
        const title = `${name} ${readManifest(directory).version}`;
        const found = add(name, directory);
        addNotices(found, fs.readFileSync(file, "utf8"));
        // Some packages are published with others already bundled in them, which
        // only the source map tells.
        for (const [source, code] of readSources(`${file}.map`)) {
          const nested = PACKAGE.exec(source)?.[2];
          addNotices(
            nested && nested !== name
              ? add(nested, resolvePackage(nested, directory), versionIn(source, name))
              : found,
            code,
          );
          if (!nested && /^\w+:\/\/(?!.*\/webpack\/)/.test(source) && !(title in BUNDLED))
            missing.add(`${source} in ${title}: no package in BUNDLED`);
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

function readTexts(own: string, directory: string) {
  const files = fs.existsSync(directory) ? fs.readdirSync(directory) : [];
  const read = (names: string[]) =>
    names
      .map((name) => fs.readFileSync(path.resolve(directory, name), "utf8").trim())
      // A link to a file that was not published is left as its path, one word.
      .filter((text) => /\s/.test(text));
  const licenseTexts = read(files.filter((file) => LICENSE_FILE.test(file)));
  return {
    licenseTexts: licenseTexts.length || !fs.existsSync(own) ? licenseTexts : read([own]),
    noticeFiles: read(files.filter((file) => NOTICE_FILE.test(file))),
  };
}

/** The directory `name` resolves to from `from`, which may not be there. */
function resolvePackage(name: string, from: string): string {
  const directory = path.join(from, "node_modules", name);
  const parent = path.dirname(from);
  return fs.existsSync(directory) || parent === from ? directory : resolvePackage(name, parent);
}

/** Whether its license asks for the source and leaves no choice of one that does not. */
function isCopyleft({ license, licenseTexts }: Package): boolean {
  if (!license) return COPYLEFT.test(licenseTexts.join("\n"));
  const choices = license.includes(" AND ") ? [license] : license.split(" OR ");
  return choices.every((choice) => COPYLEFT.test(choice));
}

function addNotices({ notices }: Package, code: string) {
  for (const [comment] of code.matchAll(COMMENT)) {
    if (NOTICE.test(comment)) notices.add(comment.trim());
  }
}

/** The path and code of what `map` was made from. */
function readSources(map: string): [string, string][] {
  if (!fs.existsSync(map)) return [];
  const { sources, sourcesContent = [] } = JSON.parse(fs.readFileSync(map, "utf8"));
  return sources.map((source: string, i: number) => [source, sourcesContent[i] ?? ""]);
}

/**
 * The version `bundler` bundled, from a path like
 * .pnpm/<name>@<version>_patch_hash=<hash>_<peers>/node_modules/<name>.
 */
function versionIn(source: string, bundler: string): string {
  const [, version, patch] =
    /\/\.pnpm\/[^/]+?@(\d[^/_]*)(_patch_hash=)?[^/]*\/node_modules\//.exec(source) ?? [];
  if (!version) return `(unknown version, bundled in ${bundler})`;
  return patch ? `${version} (modified by ${bundler})` : version;
}

function format(packages: Map<string, Package>): string {
  const sections = [...packages]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([title, { license, licenseTexts, noticeFiles, notices }]) =>
      [
        license ? `${title}\nLicense: ${license}` : title,
        SOURCES[title],
        ...licenseTexts,
        ...noticeFiles,
        ...(notices.size ? ["Notices in its code:", ...notices] : []),
      ]
        .filter(Boolean)
        .join("\n\n"),
    );
  return ["Third-party software in the GuildBotics screens", ...sections, ""].join(
    `\n\n${"=".repeat(80)}\n\n`,
  );
}
