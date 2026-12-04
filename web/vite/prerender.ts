// Once every environment is built, writes the public site's pages into web/dist with the
// ssr environment's render.js: the front page in each language (site.<locale>.html) and
// the /api reference (api.html), which is in English like the spec it is built from.
// Search engines, link previews and readers without script get the whole page; the
// front page's script only adds its enquiry form.
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import type { Plugin } from "vite";

const web = fileURLToPath(new URL("..", import.meta.url));

type Render = {
  landing: (locale: string, messages: Record<string, unknown>) => { title: string; description: string; html: string };
  pricing: string;
  apiReference: () => string;
};
type Locales = { source: string; translated: string[]; pseudo: string[] };

const head = (title: string, description: string, styles: string[]) =>
  [
    `<meta charset="utf-8" />`,
    `<meta name="viewport" content="width=device-width, initial-scale=1" />`,
    `<meta name="color-scheme" content="light" />`,
    `<meta name="theme-color" content="#ffc233" />`,
    `<title>${title}</title>`,
    `<meta name="description" content="${description}" />`,
    `<link rel="icon" type="image/svg+xml" href="/assets/img/mark.svg" />`,
    ...["fonts", ...styles].map((css) => `<link rel="stylesheet" href="/assets/css/${css}.css" />`),
  ].join("\n    ");

const page = (lang: string, headHTML: string, bodyClass: string, root: string) => `<!DOCTYPE html>
<html lang="${lang}">
  <head>
    ${headHTML}
  </head>
  <body class="${bodyClass}">
    ${root}
  </body>
</html>
`;

const site = "overflow-x-clip bg-background font-sans text-[17px] leading-[1.6] text-foreground antialiased";
const attr = (text: string) => text.replaceAll("&", "&amp;").replaceAll('"', "&quot;").replaceAll("<", "&lt;");

async function render(renderer: string, outDir: string) {
  const { apiReference, landing, pricing } = (await import(pathToFileURL(renderer).href)) as Render;
  const locales = JSON.parse(await readFile(join(web, "locales.json"), "utf8")) as Locales;

  // Every language's front page is at /, so a search engine is told where each is
  // (?lang= picks it), at the server's own address, which it puts in for the stand-in.
  const origin = "https://prospector.invalid";
  const alternates = [
    ...[locales.source, ...locales.translated].map((l) => `<link rel="alternate" hreflang="${l}" href="${origin}/?lang=${l}" />`),
    `<link rel="alternate" hreflang="x-default" href="${origin}/" />`,
  ].join("\n    ");

  for (const locale of [locales.source, ...locales.translated, ...locales.pseudo]) {
    const messages =
      locale === locales.source ? {} : (JSON.parse(await readFile(join(web, `src/lang/site/${locale}.json`), "utf8")) as Record<string, unknown>);
    const front = landing(locale, messages);
    // The prices are hosted terms, and stay English: only the English description says them.
    await writeFile(
      join(outDir, `site.${locale}.html`),
      page(
        locale,
        head(attr(front.title), attr(locale === locales.source ? `${front.description} ${pricing}` : front.description), ["output"]) +
          `\n    ${alternates}\n    <script type="module" src="/assets/app/site.js"></script>`,
        site,
        `<div id="site">${front.html}</div>`,
      ),
    );
  }

  await writeFile(
    join(outDir, "api.html"),
    page(
      "en",
      head(
        "Prospector API · The contract",
        "Everything Prospector does, as an HTTP API for people and robots alike: agents, runs and more, with the OpenAPI spec to build against.",
        ["output"],
      ),
      site,
      apiReference(),
    ),
  );
}

// The ssr environment builds `entry`; its pages land beside the client's build.
export function prerender(entry: string): Plugin {
  return {
    name: "prospector:prerender",
    buildApp: {
      order: "post",
      async handler(builder) {
        const { ssr, client } = builder.environments;
        if (!ssr?.isBuilt || !client?.isBuilt) throw new Error("prerender needs the client and ssr environments built first");
        await render(join(ssr.config.build.outDir, entry), client.config.build.outDir);
      },
    },
  };
}
