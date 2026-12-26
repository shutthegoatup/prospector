import { expect, test, type Page, type Route } from "@playwright/test";
import { readFileSync } from "node:fs";

import { accessible } from "./checks.ts";
import { serve, served } from "./served.ts";
import { org, seed } from "./world.ts";

const at = (path: string) => `/o/${org.slug}/${path}`;

// The first of a list setup.ts filled, to open its own page.
async function first(tab: Page, list: string) {
  const { items } = (await (await tab.request.get(at(`api/v1/${list}`))).json()) as { items: { id: number }[] };
  expect(items.length, `${list} is empty`).toBeGreaterThan(0);
  return items[0]!.id;
}

// The agreement setup.ts sent with a name, to open its pages.
async function named(tab: Page, name: string) {
  const { items } = (await (await tab.request.get(`/o/${org.slug}/api/v1/agreements?limit=50`)).json()) as { items: { id: number; name: string }[] };
  const found = items.find((a) => a.name === name);
  expect(found, `no agreement called ${name}`).toBeDefined();
  return found!.id;
}

// Every page inside an organisation: those web/pages.json lists, so a new one is checked
// without being added here, and one of each kind of page about a single thing.
const listed = JSON.parse(readFileSync(new URL("../pages.json", import.meta.url), "utf8")) as string[];
const pages: { name: string; path: (tab: Page) => Promise<string> }[] = [
  ...listed.map((p) => ({ name: at(p), path: async () => at(p) })),
  { name: "a company", path: async (tab: Page) => at(`companies/${await first(tab, "companies")}`) },
  { name: "a task", path: async (tab: Page) => at(`tasks/${await first(tab, "tasks")}`) },
  { name: "an agreement's preparation", path: async (tab: Page) => at(`agreements/${await first(tab, "agreements")}/prepare`) },
  { name: "a sent agreement's preparation", path: async (tab: Page) => at(`agreements/${await named(tab, seed.memberFirst.name)}/prepare`) },
  { name: "signing an agreement, signed in", path: async (tab: Page) => at(`agreements/${await named(tab, seed.memberFirst.name)}/sign`) },
];

// What the layout reads before it draws a page: the organisation, and what may be done in it.
const opens = (route: Route) => /\/api\/v1\/(nav|access\/evaluations)$/.test(route.request().url());
const throttled = (route: Route) =>
  route.fulfill({ status: 429, contentType: "application/problem+json", json: { type: "/api/problems/throttled", title: "Too Many Requests", status: 429 } });

test("the server's pages are found", () => {
  expect(listed).toContain("today");
});

test.describe("signed in", () => {
  test.use({ storageState: "web/a11y/.signed-in.json" });

  for (const { name, path } of pages) {
    test(name, async ({ page: tab }) => {
      await tab.goto(await path(tab));
      await tab.waitForLoadState("networkidle");
      await accessible(tab);
    });

    // While its data loads: placeholders, said to be loading, and still for those who
    // asked for less motion.
    test(`${name} while it loads`, async ({ page: tab }) => {
      const address = await path(tab);
      await tab.emulateMedia({ reducedMotion: "reduce" });
      await tab.route(`**${at("api/v1/")}**`, (route) => (opens(route) ? route.fallback() : undefined));
      await tab.goto(address);
      // The layout says so; a page may have a status of its own, such as a form's result.
      await expect(tab.getByRole("status").filter({ hasText: "Loading…" })).toHaveCount(1);
      await expect(tab.locator("main [aria-busy=true]").first()).toBeAttached();
      await accessible(tab);
      expect(await tab.evaluate(() => document.getAnimations().length)).toBe(0);
    });

    test(`${name} when it can't load`, async ({ page: tab }) => {
      const address = await path(tab);
      await tab.route(`**${at("api/v1/")}**`, (route) => (opens(route) ? route.fallback() : throttled(route)));
      await tab.goto(address);
      await expect(tab.getByRole("alert").first()).toBeVisible();
      await expect(tab.getByRole("status").filter({ hasText: "Loading…" })).toHaveCount(0);
      await accessible(tab);
    });
  }

  test("placeholders pulse for those who don't mind motion", async ({ page: tab }) => {
    await tab.route(`**${at("api/v1/")}**`, (route) => (opens(route) ? route.fallback() : undefined));
    await tab.goto(at("companies"));
    await expect(tab.locator("main [aria-busy=true]").first()).toBeAttached();
    expect(await tab.evaluate(() => document.getAnimations().length)).toBeGreaterThan(0);
  });

  test("an organisation that can't be read", async ({ page: tab }) => {
    await tab.route(`**${at("api/v1/nav")}`, throttled);
    await tab.goto(at("today"));
    await expect(tab.getByRole("alert")).toBeVisible();
    await accessible(tab);
  });

  test("a page that can't be told what may be done", async ({ page: tab }) => {
    await tab.route(`**${at("api/v1/access/evaluations")}`, throttled);
    await tab.goto(at("today"));
    await tab.waitForLoadState("networkidle");
    await expect(tab.locator("main h1")).toBeVisible();
    await accessible(tab);
  });

  test("an organisation that isn't there", async ({ page: tab }) => {
    await tab.goto("/o/nowhere/today");
    await accessible(tab);
  });

  // The member signed in runs the server too (PROSPECTOR_OPERATORS in serve.ts).
  test("running the server", async ({ page: tab }) => {
    await tab.goto("/operator");
    await expect(tab.getByRole("region", { name: new RegExp(`^${org.name}`) })).toBeVisible();
    await accessible(tab);
  });

  test("running the server, when it can't load", async ({ page: tab }) => {
    await tab.route("**/api/v1/operator/**", throttled);
    await tab.goto("/operator");
    await expect(tab.getByRole("alert").first()).toBeVisible();
    await accessible(tab);
  });
});

test.describe("signed out", () => {
  for (const [name, path] of [
    ["the front page", "/"],
    ["sign-in", "/login"],
    ["a forgotten password", "/forgot"],
    ["single sign-on", "/login/sso"],
    ["a reset link that has gone", "/reset/not-a-token"],
    ["a customer without a link", "/c"],
    ["an unsubscribe link that has gone", "/u/not-a-token"],
    ["a signer's page at its own address", "/s/not-a-token"],
  ] as const) {
    test(name, async ({ page: tab }) => {
      await tab.goto(path);
      await tab.waitForLoadState("networkidle");
      await accessible(tab);
    });
  }

  test("the API reference", async ({ page: tab }) => {
    // The longest page by far, and axe reads every node of it.
    test.slow();
    await tab.goto("/api");
    await accessible(tab);
  });

  // The pages the server decides, in the shell it sends them in.
  for (const [name, payload] of served) {
    test(name, async ({ page: tab }) => {
      await serve(tab, payload);
      if (payload.page === "customer" && payload.state === "steps") await expect(tab.getByText("Kick-off call")).toBeVisible();
      await accessible(tab);
    });
  }
});
