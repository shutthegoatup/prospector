// Before anything is built, gathers every message the app defines into lang/<source>.json
// (committed, so CI sees a change to it), checks each translation in lang/ against it,
// and compiles them all, pseudo-locales included, into src/lang/, which the app loads one
// at a time, and the public site's share of each into src/lang/site/.
import { execFileSync } from "node:child_process";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";
import { parse, TYPE, type MessageFormatElement } from "@formatjs/icu-messageformat-parser";
import type { Plugin } from "vite";

const web = fileURLToPath(new URL("..", import.meta.url));
const formatjs = (...args: string[]) =>
  execFileSync(fileURLToPath(new URL("../../node_modules/.bin/formatjs", import.meta.url)), args, { cwd: web, stdio: "inherit" });
const read = async <T>(file: string): Promise<T> => JSON.parse(await readFile(`${web}/${file}`, "utf8")) as T;
const write = (file: string, data: string) => writeFile(`${web}/${file}`, data);
const idPattern = "[sha512:contenthash:base64:6]";

type Locales = { source: string; translated: string[]; pseudo: string[] };

// What a message takes: its values, tags and choices, which a translation must keep.
const shape = (message: string) => {
  const out = new Set<string>();
  const walk = (elements: MessageFormatElement[]) => {
    for (const e of elements) {
      if (e.type === TYPE.tag) {
        out.add(`<${e.value}>`);
        walk(e.children);
      } else if ("value" in e && e.type !== TYPE.literal) out.add(`{${e.value}, ${TYPE[e.type]}}`);
      if (e.type === TYPE.select) for (const key of Object.keys(e.options)) out.add(`{${e.value}, select, ${key}}`);
      if ("options" in e) for (const o of Object.values(e.options)) walk(o.value);
    }
  };
  walk(parse(message));
  return [...out].sort().join(" ");
};

async function gather() {
  const locales = await read<Locales>("locales.json");
  const source = `lang/${locales.source}.json`;

  await mkdir(`${web}/lang`, { recursive: true });
  formatjs(
    "extract",
    "src/**/*.{ts,tsx}",
    "--ignore",
    "src/**/*.test.ts",
    "--ignore",
    "src/**/*.d.ts",
    "--ignore",
    "src/components/ui/**",
    "--id-interpolation-pattern",
    idPattern,
    "--out-file",
    source,
    "--throws",
  );

  // A translation is the simple format, { id: text }. One whose message is gone is dropped,
  // so changing the English asks for it again; a message not yet translated reads in
  // English. One that takes other values, tags or choices than the source fails the build.
  const extracted = await read<Record<string, { defaultMessage: string }>>(source);
  const english = Object.fromEntries(Object.entries(extracted).map(([id, m]) => [id, m.defaultMessage]));
  let wrong = 0;
  for (const l of locales.translated) {
    const file = `lang/${l}.json`;
    const said = await read<Record<string, string>>(file);
    const kept = Object.fromEntries(
      Object.entries(said)
        .filter(([id]) => id in english)
        .sort(([a], [b]) => (a < b ? -1 : 1)),
    );
    for (const [id, text] of Object.entries(kept)) {
      let got;
      try {
        got = shape(text);
      } catch (err) {
        got = `unparsable: ${(err as Error).message}`;
      }
      if (got !== shape(english[id]!)) {
        wrong++;
        console.error(`${file} ${id}: ${JSON.stringify(text)} has ${got}, not ${shape(english[id]!)}`);
      }
    }
    if (Object.keys(kept).length !== Object.keys(said).length) await write(file, `${JSON.stringify(kept, null, 2)}\n`);
    const missing = Object.keys(english).length - Object.keys(kept).length;
    if (missing) console.log(`${file}: ${missing} message(s) not yet translated, shown in English`);
  }
  if (wrong) throw new Error(`${wrong} translation(s) don't fit their message`);

  await rm(`${web}/src/lang`, { recursive: true, force: true });
  await mkdir(`${web}/src/lang`);
  for (const l of locales.translated) formatjs("compile", `lang/${l}.json`, "--format", "simple", "--ast", "--out-file", `src/lang/${l}.json`);
  for (const l of locales.pseudo) formatjs("compile", source, "--ast", "--pseudo-locale", l, "--out-file", `src/lang/${l}.json`);

  // The public site loads only its own messages: the front page's form would otherwise
  // fetch the whole app's catalogue.
  const siteIds = `${tmpdir()}/prospector-site-${process.pid}.json`;
  formatjs("extract", "src/site/**/*.tsx", "src/components/app/site.tsx", "--id-interpolation-pattern", idPattern, "--out-file", siteIds);
  const ids = Object.keys(JSON.parse(await readFile(siteIds, "utf8")) as object);
  await rm(siteIds);
  await mkdir(`${web}/src/lang/site`);
  for (const l of [...locales.translated, ...locales.pseudo]) {
    const all = await read<Record<string, unknown>>(`src/lang/${l}.json`);
    await write(`src/lang/site/${l}.json`, JSON.stringify(Object.fromEntries(ids.filter((id) => id in all).map((id) => [id, all[id]]))));
  }
}

export function messages(): Plugin {
  return { name: "prospector:messages", buildApp: { order: "pre", handler: gather } };
}
