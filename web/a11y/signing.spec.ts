import { expect, test, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";

import { accessible, inPseudo, orgWords } from "./checks.ts";
import type { Mail } from "./smtp-sink.ts";
import { mailbox, seed } from "./world.ts";

// Ada Brook signing the agreement setup.ts sent her, from the link and the code the
// organisation's mail server (serve.ts's sink) took: each state of the signer's page,
// checked by axe and, in en-XA, for words never translated. Robin signs after her and
// never does, so once she has signed her page says she's waiting on him.

const ada = seed.people[0]!.email;

function mail(): Mail[] {
  return readFileSync(mailbox, "utf8")
    .split("\n")
    .filter((line) => line.trim())
    .map((line) => JSON.parse(line) as Mail);
}

// latest is the newest mail to Ada that passes keep, waited for: the signing worker sends
// links every few seconds.
async function latest(keep: (m: Mail, at: number) => boolean) {
  let found: Mail | undefined;
  await expect
    .poll(
      () => {
        found = mail()
          .filter((m, at) => m.to.includes(ada) && keep(m, at))
          .at(-1);
        return found !== undefined;
      },
      { timeout: 30_000 },
    )
    .toBe(true);
  return found!;
}

// both checks the page as it stands in the organisation's language, then in en-XA.
async function both(tab: Page, address: string) {
  await tab.goto(`${address}?lang=`);
  await tab.waitForLoadState("networkidle");
  await accessible(tab);
  await tab.goto(`${address}?lang=en-XA`);
  await tab.waitForLoadState("networkidle");
  await inPseudo(tab, "body");
  await tab.goto(`${address}?lang=`);
  await tab.waitForLoadState("networkidle");
}

// One test, its states as steps: the signer's session lives in the browser it was
// proven in, and every test gets a browser of its own.
test.describe("a signer outside the organisation", () => {
  // Signed in only so en-XA's check knows the organisation's own words; the signer's page
  // reads none of the members' session.
  test.use({ storageState: "web/a11y/.signed-in.json" });

  test("opens the link, enters the code and signs", async ({ page: tab }) => {
    test.slow();
    await orgWords(tab);
    const linked = /\/s\/[A-Za-z0-9_-]{20,}/;
    const address = (await latest((m) => m.body.includes(seed.sent.name) && linked.test(m.body))).body.match(linked)![0];

    await test.step("opening the link", async () => {
      await both(tab, address);
      await expect(tab.locator('input[autocomplete="one-time-code"]')).toHaveCount(0);
    });

    await test.step("entering the code", async () => {
      const before = mail().length;
      await tab.locator("main").getByRole("button").first().click();
      const box = tab.locator('input[autocomplete="one-time-code"]');
      await expect(box).toBeVisible();
      await accessible(tab);
      const code = (await latest((m, at) => /\d{6}$/.test(m.subject) && at >= before)).subject.slice(-6);
      await box.fill(code);
      await box.press("Enter");
      await expect(tab.getByRole("checkbox").first()).toBeVisible();
      // The document and the form, now the code is given: the session keeps it.
      await both(tab, address);
    });

    await test.step("once signed", async () => {
      // Typing their name is the signature: the box starts empty.
      await tab.locator('input[autocomplete="name"]').fill(seed.people[0]!.name);
      await tab.getByRole("checkbox").last().check();
      await tab.getByRole("button", { name: "Sign", exact: true }).click();
      await expect(tab.getByRole("checkbox")).toHaveCount(0);
      await both(tab, address);
    });
  });
});
