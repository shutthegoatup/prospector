import { expect, test, type Page, type Route } from "@playwright/test";
import { readFileSync } from "node:fs";

import { english, inPseudo, orgWords, said } from "./checks.ts";
import { serve, served } from "./served.ts";
import { base, member, org, reader, seed } from "./world.ts";

// In en-XA every word the app says is accented and bracketed, so plain letters left on a
// page are words that never went through react-intl. A page is checked once its file is
// off .oxlintrc.json's list of those still to be translated (or kept English, as /api is).
const untranslated = new Set<string>(
  (JSON.parse(readFileSync(new URL("../../.oxlintrc.json", import.meta.url), "utf8")) as { overrides: { files: string[] }[] }).overrides.flatMap((o) =>
    o.files.map((f) => f.replace(/^web\//, "")),
  ),
);
const translated = (file: string) => !untranslated.has(file);

test.beforeEach(async ({ context }) => {
  await context.addCookies([{ name: "lang", value: "en-XA", url: base }]);
});

test("the check sees English", async ({ page: tab }) => {
  await tab.goto("/login");
  await expect(tab.locator("form")).toBeVisible();
  await tab.evaluate(() => {
    const main = document.querySelector("main")!;
    main.append("Plain words");
    main.querySelector("input")?.setAttribute("placeholder", "Plain placeholder");
    main.setAttribute("aria-label", "Plain label");
  });
  expect(new Set(english(await said(tab, "body")))).toEqual(new Set(["Plain label", "Plain placeholder", "Plain words"]));
});

// A key's first characters are base64url, so they can start with a dash.
test("a key's first characters are not English", () => {
  expect(english(["[ƞḗḗṽḗḗř ŭŭşḗḗḓ · ķḗḗẏ pk_-NWY… · ḿȧȧḓḗḗ ƀẏ Robin Ash]", "pk_Ab-Cd_9…"])).toEqual([]);
});

test.describe("signed out", () => {
  test.skip(!translated("src/pages/SignIn.tsx"), "SignIn.tsx is still to be translated");
  for (const [name, path] of [
    ["sign-in", "/login"],
    ["a forgotten password", "/forgot"],
    ["single sign-on", "/login/sso"],
    ["a reset link that has gone", "/reset/not-a-token"],
  ] as const) {
    test(name, async ({ page: tab }) => {
      await tab.goto(path);
      await tab.waitForLoadState("networkidle");
      await inPseudo(tab, "body");
    });
  }

  test("a wrong password", async ({ page: tab }) => {
    await tab.goto("/login");
    await tab.getByRole("textbox").first().fill(member.email);
    await tab.locator("input[type=password]").fill("not the password at all");
    await tab.locator("form button[type=submit]").click();
    await expect(tab.getByRole("alert")).toBeVisible();
    await inPseudo(tab, "body");
  });

  test("signing in after choosing a password", async ({ page: tab }) => {
    await tab.goto("/login?reset=1");
    await tab.waitForLoadState("networkidle");
    await inPseudo(tab, "body");
  });

  test("a reset link asked for", async ({ page: tab }) => {
    await tab.goto("/forgot");
    await tab.locator("input[type=email]").fill("nobody@prospector.example");
    await tab.locator("form button[type=submit]").click();
    await expect(tab.getByRole("status")).toBeVisible();
    await inPseudo(tab, "body");
  });

  test("single sign-on that covers no one", async ({ page: tab }) => {
    await tab.goto("/login/sso?email=nobody%40prospector.example");
    await expect(tab.getByRole("alert")).toBeVisible();
    await inPseudo(tab, "body");
  });
});

// The front page is built in each language; its form is drawn by its own script, in the
// page's. Its prices are marked English, and the API reference is all English like the spec.
test("the front page, with its form", async ({ page: tab }) => {
  test.skip(!translated("src/site/Landing.tsx"), "Landing.tsx is still to be translated");
  await tab.goto("/");
  await expect(tab.locator("#enquiry form")).toBeVisible();
  await inPseudo(tab, "body");
});

test.describe("served", () => {
  test.skip(!translated("src/pages/Served.tsx"), "Served.tsx is still to be translated");
  for (const [name, payload] of served) {
    test(name, async ({ page: tab }) => {
      await serve(tab, payload);
      await inPseudo(tab, "body");
    });
  }
});

// What the layout reads before it draws a page: the organisation, and what may be done in it.
const opens = (route: Route) => /\/api\/v1\/(nav|access\/evaluations)$/.test(route.request().url());

test.describe("signed in", () => {
  test.use({ storageState: "web/a11y/.signed-in.json" });
  test.skip(!translated("src/components/app/layout.tsx"), "layout.tsx is still to be translated");
  const at = `/o/${org.slug}/today`;

  test("the sidebar", async ({ page: tab }) => {
    await tab.goto(at);
    await expect(tab.getByRole("navigation").first()).toBeVisible();
    await tab.waitForLoadState("networkidle");
    await inPseudo(tab, "aside");
  });

  test("the sidebar, with the organisation switcher open", async ({ page: tab }) => {
    await tab.goto(at);
    await tab.locator("aside summary").click();
    await inPseudo(tab, "aside");
  });

  test("the sidebar while it loads", async ({ page: tab }) => {
    await tab.route(`**/o/${org.slug}/api/v1/**`, (route) => (opens(route) ? undefined : route.fallback()));
    await tab.goto(at);
    await expect(tab.getByRole("status").first()).not.toHaveText("");
    await inPseudo(tab, "body");
  });

  test("an organisation that isn't there", async ({ page: tab }) => {
    await tab.goto("/o/nowhere/today");
    await tab.waitForLoadState("networkidle");
    await inPseudo(tab, "body");
  });

  test("an organisation that can't be read", async ({ page: tab }) => {
    await tab.route(`**/o/${org.slug}/api/v1/nav`, (route) =>
      route.fulfill({ status: 429, contentType: "application/problem+json", json: { type: "/api/problems/throttled", title: "", status: 429 } }),
    );
    await tab.goto(at);
    await expect(tab.getByRole("alert")).toBeVisible();
    await inPseudo(tab, "main");
  });
});

test.describe("signed in, only reading", () => {
  test.use({ storageState: "web/a11y/.reader.json" });
  test.skip(!translated("src/components/app/layout.tsx"), "layout.tsx is still to be translated");

  test("the sidebar", async ({ page: tab }) => {
    await tab.goto(`/o/${org.slug}/companies`);
    await expect(tab.locator("aside").getByText(reader.name)).toBeVisible();
    await inPseudo(tab, "aside");
  });
});

// The pages inside an organisation, each checked in main once its file is translated:
// loaded, as someone who only reads it, while its data loads, and when its data fails.
// files are every file the page draws with that is still to be translated in some group.
const appPages: { name: string; files: string[]; path: (tab: Page) => Promise<string> }[] = [
  { name: "today", files: ["src/pages/Today.tsx"], path: async () => "today" },
  { name: "companies", files: ["src/pages/Companies.tsx"], path: async () => "companies" },
  {
    name: "a company",
    files: ["src/pages/Company.tsx", "src/components/app/subscription.tsx", "src/pages/Onboarding.tsx"],
    path: async (tab) => `companies/${await first(tab, "companies")}`,
  },
  { name: "add", files: ["src/pages/Add.tsx"], path: async () => "add" },
  { name: "the bookmarklet's window", files: ["src/pages/Add.tsx"], path: async () => "add?popup=1" },
  { name: "research", files: ["src/pages/Research.tsx"], path: async () => "research" },
  { name: "conversations", files: ["src/pages/Conversations.tsx"], path: async () => "conversations" },
  { name: "enquiries", files: ["src/pages/Enquiries.tsx"], path: async () => "enquiries" },
  { name: "onboarding", files: ["src/pages/Onboarding.tsx"], path: async () => "onboarding" },
  { name: "subscriptions", files: ["src/pages/Subscriptions.tsx", "src/components/app/subscription.tsx"], path: async () => "subscriptions" },
  { name: "campaigns", files: ["src/pages/Campaigns.tsx"], path: async () => "campaigns" },
  { name: "agents", files: ["src/pages/Agents.tsx"], path: async () => "agents" },
  { name: "tasks", files: ["src/pages/Tasks.tsx"], path: async () => "tasks" },
  { name: "a task", files: ["src/pages/Task.tsx"], path: async (tab) => `tasks/${await first(tab, "tasks")}` },
  { name: "settings", files: ["src/pages/Settings.tsx"], path: async () => "settings" },
  {
    name: "an agreement's preparation",
    files: ["src/pages/Prepare.tsx"],
    path: async (tab) => `agreements/${await first(tab, "agreements")}/prepare`,
  },
  {
    name: "a sent agreement's preparation",
    files: ["src/pages/Prepare.tsx"],
    path: async (tab) => `agreements/${await named(tab, seed.memberFirst.name)}/prepare`,
  },
  {
    name: "signing an agreement, signed in",
    files: ["src/pages/Sign.tsx", "src/components/app/signing.tsx", "src/components/app/document.tsx"],
    path: async (tab) => `agreements/${await named(tab, seed.memberFirst.name)}/sign`,
  },
];

// The agreement setup.ts sent with a name, to open its pages.
async function named(tab: Page, name: string) {
  const { items } = (await (await tab.request.get(`/o/${org.slug}/api/v1/agreements?limit=50`)).json()) as { items: { id: number; name: string }[] };
  const found = items.find((a) => a.name === name);
  expect(found, `no agreement called ${name}`).toBeDefined();
  return found!.id;
}

async function first(tab: Page, list: string) {
  const { items } = (await (await tab.request.get(`/o/${org.slug}/api/v1/${list}`)).json()) as { items: { id: number }[] };
  return items[0]!.id;
}

const scope = (path: string) => (path.includes("popup=1") ? "body" : "main");
const throttled = (route: Route) =>
  route.fulfill({ status: 429, contentType: "application/problem+json", json: { type: "/api/problems/throttled", title: "", status: 429 } });

for (const { name, files, path } of appPages) {
  test.describe(name, () => {
    const left = files.filter((f) => !translated(f));
    test.skip(left.length > 0, `${left.join(", ")} still to be translated`);

    test.describe("as an owner", () => {
      test.use({ storageState: "web/a11y/.signed-in.json" });

      test("loaded", async ({ page: tab }) => {
        await orgWords(tab);
        const at = await path(tab);
        await tab.goto(`/o/${org.slug}/${at}`);
        await tab.waitForLoadState("networkidle");
        await inPseudo(tab, scope(at));
      });

      test("while it loads", async ({ page: tab }) => {
        const at = await path(tab);
        await tab.route(`**/o/${org.slug}/api/v1/**`, (route) => (opens(route) ? route.fallback() : undefined));
        await tab.goto(`/o/${org.slug}/${at}`);
        await expect(tab.getByRole("status").first()).not.toHaveText("");
        await inPseudo(tab, "body");
      });

      test("when its data fails", async ({ page: tab }) => {
        const at = await path(tab);
        await tab.route(`**/o/${org.slug}/api/v1/**`, (route) => (opens(route) ? route.fallback() : throttled(route)));
        await tab.goto(`/o/${org.slug}/${at}`);
        await expect(tab.getByRole("alert").first()).toBeVisible();
        await inPseudo(tab, scope(at));
      });
    });

    test.describe("as someone who only reads it", () => {
      test.use({ storageState: "web/a11y/.reader.json" });

      test("loaded", async ({ page: tab }) => {
        await orgWords(tab);
        const at = await path(tab);
        await tab.goto(`/o/${org.slug}/${at}`);
        await tab.waitForLoadState("networkidle");
        await inPseudo(tab, scope(at));
      });
    });
  });
}
