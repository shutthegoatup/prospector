import { AxeBuilder } from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";

import { servedWords } from "./served.ts";
import { member, org, reader, seed } from "./world.ts";

// The checks the specs share: axe on a page as drawn, and en-XA's check for words that
// never went through react-intl.

// WCAG 2.2 A and AA, and axe's best practices (landmarks, headings, unique regions).
const rules = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22a", "wcag22aa", "best-practice"];

export async function accessible(tab: Page) {
  // Colours are read as drawn, so wait for whatever is fading in; a pulse never ends.
  await tab.evaluate(() =>
    Promise.all(
      document
        .getAnimations()
        .filter((a) => a.effect?.getTiming().iterations !== Infinity)
        .map((a) => a.finished),
    ),
  );
  const { violations } = await new AxeBuilder({ page: tab }).withTags(rules).analyze();
  await test.info().attach("violations", { body: JSON.stringify(violations, null, 2), contentType: "application/json" });
  expect(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);
}

// Dates come from Intl, which has no data of its own for a pseudo-locale, so en-XA's
// months, weekdays and AM and PM are English: they say nothing about what react-intl was given.
const dateWords = (options: Intl.DateTimeFormatOptions, count: number, at: (i: number) => Date) =>
  Array.from({ length: count }, (_, i) => new Intl.DateTimeFormat("en-XA", { ...options, timeZone: "UTC" }).format(at(i)));
const months = [
  ...dateWords({ month: "short" }, 12, (i) => new Date(Date.UTC(2026, i, 1))),
  ...dateWords({ month: "long" }, 12, (i) => new Date(Date.UTC(2026, i, 1))),
  ...dateWords({ weekday: "short" }, 7, (i) => new Date(Date.UTC(2026, 10, 22 + i))),
  ...dateWords({ weekday: "long" }, 7, (i) => new Date(Date.UTC(2026, 10, 22 + i))),
  "AM",
  "PM",
];

// What a page may show as it is: the data the test put there, the name, and Intl's months.
const strings = (v: unknown): string[] => (typeof v === "string" ? [v, ...v.split("\n")] : v && typeof v === "object" ? Object.values(v).flatMap(strings) : []);
// What a LinkedIn profile's address looks like, as Add's empty field shows it.
const addresses = ["https://www.linkedin.com/in/…"];
// Names of products, and of languages as each names itself (Intl.DisplayNames), are names.
const products = [
  "Hunter",
  "Prospeo",
  "Claude Code",
  "Anthropic (Claude)",
  "OpenAI-compatible",
  "Okta",
  "Entra ID",
  "Google Workspace",
  "OpenID Connect",
  "SearXNG",
  "LinkedIn",
  "GitHub",
];
const locales = JSON.parse(readFileSync(new URL("../locales.json", import.meta.url), "utf8")) as { source: string; translated: string[]; pseudo: string[] };
const languages = [locales.source, ...locales.translated, ...locales.pseudo].map((l) => new Intl.DisplayNames([l], { type: "language" }).of(l) ?? l);

export const allowed = [
  "Prospector",
  // The front page's example agent.
  "research-agent",
  ...products,
  ...languages,
  ...addresses,
  member.name,
  member.email,
  ...[member.name, reader.name, ...seed.people.map((p) => p.name)].map((n) => n.split(" ")[0]!),
  reader.name,
  reader.email,
  org.name,
  ...servedWords,
  ...months,
  ...strings(seed),
];

// The organisation's own wording (its note template, pitch and the rest, defaults
// included) is the member's to write, so a page showing it shows data.
export async function orgWords(tab: Page) {
  const get = async (path: string) => (await tab.request.get(`/o/${org.slug}/api/v1/${path}`)).json();
  const settings = await get("settings");
  // What an agent's last check found is that check's own words, and the names of the API's
  // scopes and an agent's tools are identifiers.
  const agents = (await get("agents")) as { items: { problem: string }[] };
  const connect = (await get("connect")) as { scopes: { name: string }[]; tools: { name: string }[] };
  const keys = (await get("keys")) as { items: { name: string }[] };
  const words = [
    ...strings(settings),
    ...agents.items.map((a) => a.problem),
    ...connect.scopes.map((x) => x.name),
    ...connect.tools.map((x) => x.name),
    ...keys.items.map((k) => k.name),
  ];
  for (const w of words) if (w && !allowed.includes(w)) allowed.push(w);
}

// Identifiers and addresses a sentence mentions are left as they are in every language:
// URLs, hosts, email addresses, an API call, scope names like settings:write, tool names
// like add_fact, and the keys the organisation's own text is read by ({first}, them:, (must)).
const identifiers = [
  /\S+:\/\/\S+/g,
  /\S+@\S+\.\S+/g,
  /\b[\w-]+(?:\.[\w-]+)*\.(?:example|com)\b(?:\/\S*)?/g,
  /\b(?:GET|POST|PUT|PATCH|DELETE) \S+/g,
  /\b[a-z]+(?:[:_][a-z]+)+\b/g,
  // A SHA-256's first characters, as a document's fingerprint is shown.
  /\b[0-9a-f]{12}…/g,
  // A key's first characters, which tell keys apart.
  /\bpk_[\w-]+/g,
  /\{\w+\}/g,
  /\((?:must)\)/g,
  /\b(?:them|us):/g,
];

// said is everything a person sees or hears inside the first element matching scope:
// text, screen-reader-only text included and hidden text not, the attributes read out
// or shown, and the tab's title when the whole page is checked.
export async function said(tab: Page, scope: string): Promise<string[]> {
  return tab.evaluate((within) => {
    const root = document.querySelector(within);
    if (!root) throw new Error(`nothing matches ${within}`);
    const out: string[] = within === "body" ? [document.title] : [];
    // oxlint-disable-next-line unicorn/consistent-function-scoping -- it runs in the page, so it can't be hoisted out of it
    // Text marked as in another language (WCAG 3.1.2), such as a prompt for an agent, is meant to be.
    const page = document.documentElement.lang;
    const shown = (el: Element) =>
      !el.closest("[aria-hidden=true]") && (el.closest("[lang]")?.getAttribute("lang") ?? page) === page && el.checkVisibility({ visibilityProperty: true });
    // Code, keys and sample output are machine text, not words to translate.
    const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let n = walk.nextNode(); n; n = walk.nextNode()) {
      const el = n.parentElement;
      if (el && !el.closest("script, style, code, kbd, samp") && (el.closest("option") || shown(el)) && n.textContent?.trim()) out.push(n.textContent.trim());
    }
    for (const el of [root, ...root.querySelectorAll("*")]) {
      if (!shown(el)) continue;
      for (const a of ["aria-label", "title", "placeholder", "alt"]) {
        const v = el.getAttribute(a)?.trim();
        if (v) out.push(v);
      }
    }
    return out;
  }, scope);
}

// english are the strings in which plain letters are left once the allowed words are taken out.
export function english(seen: string[]) {
  // Longest first, so a name isn't cut into by a shorter one inside it. filter has made a
  // copy, and this tsconfig's lib has no toSorted.
  // oxlint-disable-next-line unicorn/no-array-sort
  const words = allowed.filter((w) => w.trim()).sort((a, b) => b.length - a.length);
  // A template of the organisation's (a note, a pitch) is shown filled in: its
  // placeholders, such as {first}, stand for whatever went in them.
  const filled = words.filter((w) => /\{\w+\}/.test(w)).map((w) => new RegExp(w.replace(/[.*+?^$()|[\]\\]/g, "\\$&").replace(/\\?\{\w+\\?\}/g, ".*?"), "g"));
  return seen.filter((s) => {
    // Whole allowed strings first, as an identifier taken out could break one.
    const left = words.reduce(
      (rest, w) => rest.replaceAll(w, ""),
      filled.reduce((rest, t) => rest.replace(t, ""), s),
    );
    return /[A-Za-z]{2,}/.test(identifiers.reduce((rest, t) => rest.replace(t, ""), left));
  });
}

export async function inPseudo(tab: Page, scope: string) {
  const all = await said(tab, scope);
  expect(
    all.some((s) => s.includes("[")),
    `nothing in en-XA was seen in ${scope}: ${JSON.stringify(all)}`,
  ).toBe(true);
  expect(english(all), `left in English in ${scope}`).toEqual([]);
}
