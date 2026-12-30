// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Vite plugin that writes dist/licenses/web.txt: the licence texts of
// every package whose code or files end up in the bundle.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL(".", import.meta.url));

// Licences that may be combined with AGPL-3.0-only code.
const ALLOWED = ["MIT", "ISC", "BSD-2-Clause", "BSD-3-Clause", "Apache-2.0", "OFL-1.1"];

// Licence choices made for packages offered under more than one.
const CHOSEN = { elkjs: "GPL-3.0-or-later" };

// Packages that reach the bundle without a module of their own: the
// stylesheet framework and the font files.
const ASSETS = [
  "tailwindcss",
  "@fontsource-variable/atkinson-hyperlegible-mono",
  "@fontsource-variable/atkinson-hyperlegible-next",
];

// Packages already compiled into another package's published files.
const INLINED = {
  "@vue-flow/core": [
    "@vueuse/core",
    "@vueuse/shared",
    "d3-color",
    "d3-dispatch",
    "d3-drag",
    "d3-ease",
    "d3-interpolate",
    "d3-selection",
    "d3-timer",
    "d3-transition",
    "d3-zoom",
  ],
};

const ELK_NOTE = `elkjs is offered as "EPL-2.0 OR GPL-3.0-or-later". Refloat uses it under
GPL-3.0-or-later; both texts follow. It is compiled from Java, and its
published file also contains code from:

- Eclipse Layout Kernel, EPL-2.0 OR GPL-3.0-or-later,
  https://github.com/eclipse-elk/elk
- Eclipse Modeling Framework (GWT build), EPL-2.0,
  https://github.com/eclipse-emf/org.eclipse.emf
- Eclipse Xtext, Xbase runtime library, EPL-2.0,
  https://github.com/eclipse-xtext/xtext
- Google Web Toolkit, Apache-2.0, https://github.com/gwtproject/gwt
- Guava, Apache-2.0, https://github.com/google/guava

Its source, with the build that produces the published file, is at
https://github.com/kieler/elkjs under the tag of the version above.`;

function packageOf(id) {
  if (id.startsWith("\0")) return id.slice(1).split("/")[0];
  return id.match(/.*\/node_modules\/((?:@[^/]+\/)?[^/]+)/)?.[1];
}

function describe(name) {
  const dir = `${root}node_modules/${name}/`;
  if (!existsSync(dir)) throw new Error(`notices: ${name} is bundled but not installed as a package`);
  const pkg = JSON.parse(readFileSync(`${dir}package.json`, "utf8"));
  if (!CHOSEN[name] && !ALLOWED.includes(pkg.license)) {
    throw new Error(`notices: ${name} has licence "${pkg.license}": check it against the AGPL, then allow it`);
  }
  const files = readdirSync(dir).filter((f) => /^(licen[cs]e|copying|notice)(\.(md|txt))?$/i.test(f));
  if (files.length === 0) throw new Error(`notices: ${name} ships no licence text`);
  let text = files.map((f) => readFileSync(dir + f, "utf8").trim()).join("\n\n");
  // Vite's file goes on to list its own build-time dependencies.
  if (name === "vite") text = text.split(/^# Licenses of bundled dependencies/m)[0].trim();
  if (name === "elkjs") {
    const read = (f) => readFileSync(`${root}licenses/${f}`, "utf8").trim();
    text = [ELK_NOTE, read("GPL-3.0.txt"), text, read("Apache-2.0.txt")].join("\n\n");
  }
  const repo = typeof pkg.repository === "string" ? pkg.repository : pkg.repository?.url;
  const source = (repo ?? pkg.homepage ?? "").replace(/^git\+/, "").replace(/\.git$/, "");
  return { title: `${name} ${pkg.version} (${CHOSEN[name] ?? pkg.license})\n  ${source}`, text };
}

export function thirdPartyNotices() {
  return {
    name: "third-party-notices",
    apply: "build",
    generateBundle(_options, bundle) {
      const names = new Set(ASSETS);
      for (const out of Object.values(bundle)) {
        if (out.type !== "chunk") continue;
        for (const id of Object.keys(out.modules)) {
          const name = packageOf(id);
          if (!name) continue;
          names.add(name);
          for (const inner of INLINED[name] ?? []) names.add(inner);
        }
      }
      // One section per distinct text, headed by the packages it covers.
      const byText = new Map();
      for (const name of [...names].sort()) {
        const { title, text } = describe(name);
        byText.set(text, [...(byText.get(text) ?? []), title]);
      }
      const rule = "=".repeat(72);
      const sections = [...byText].map(([text, titles]) => `${rule}\n${titles.join("\n")}\n${rule}\n\n${text}\n`);
      const intro = "Packages and fonts bundled in the Refloat web interface.\n";
      this.emitFile({ type: "asset", fileName: "licenses/web.txt", source: [intro, ...sections].join("\n") });
    },
  };
}
