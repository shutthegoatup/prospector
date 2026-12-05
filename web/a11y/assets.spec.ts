import { expect, test, type Page, type Response } from "@playwright/test";
import { readdirSync } from "node:fs";

import { org } from "./world.ts";

test.use({ storageState: "web/a11y/.signed-in.json" });

// The app's script and each page's chunk, as a browser fetches them opening a page.
async function scripts(tab: Page, page: string) {
  const fetched = new Map<string, string>();
  const seen = (res: Response) => {
    const path = new URL(res.url()).pathname;
    if (/^\/assets\/app\/(main-|chunks\/).*\.js$/.test(path)) fetched.set(path, res.headers()["cache-control"] ?? "");
  };
  tab.on("response", seen);
  await tab.goto(`/o/${org.slug}/${page}`);
  await tab.waitForLoadState("networkidle");
  tab.off("response", seen);
  return fetched;
}

// Named for its content, a script is kept for good; named otherwise, every visit would
// fetch it again, or a browser would keep running an old one.
test("the app's scripts are named for their content and kept for good", async ({ page: tab }) => {
  const today = await scripts(tab, "today");
  const companies = await scripts(tab, "companies");
  expect([...today.keys()].some((p) => p.startsWith("/assets/app/main-"))).toBe(true);
  expect(
    [...companies.keys()].some((p) => !today.has(p)),
    "each page is a chunk of its own",
  ).toBe(true);
  for (const [path, cache] of [...today, ...companies]) {
    expect(path).toMatch(/-[A-Za-z0-9_-]{8}\.js$/);
    expect(cache, path).toContain("immutable");
  }
});

// The server keeps every chunk for good, so every one must be named for its content,
// not only those the pages above happen to load.
test("every chunk the build wrote is named for its content", () => {
  const chunks = readdirSync(new URL("../dist/app/chunks", import.meta.url)).filter((f) => f.endsWith(".js"));
  expect(chunks.length, "each page is a chunk of its own").toBeGreaterThanOrEqual(10);
  for (const chunk of chunks) expect(chunk).toMatch(/-[A-Za-z0-9_-]{8}\.js$/);
});
