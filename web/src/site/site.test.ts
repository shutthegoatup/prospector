import { expect, test } from "vitest";
import locales from "../../locales.json";
import shell from "../../index.html?raw";
import type { Doc } from "./ApiReference";
import apidoc from "./apidoc.json";
import { apiReference, landing } from "./render";

// The public pages as web/vite/prerender.ts writes them, in the app's own language.
const doc = apidoc as Doc;
const page = landing(locales.source, {});
const front = page.html;
const reference = apiReference();

// The front page says what a key may do. It names only scopes that exist, and every
// scope that lets a key send mail is on it, so the page can't promise no key sends.
test("the front page tells the truth about keys", () => {
  const scopes = new Set(doc.scopes.map((s) => s.name));
  const named = [...front.matchAll(/<code>([a-z]+(?::[a-z]+)?)<\/code>/g)].map((m) => m[1]!);
  expect(named.length).toBeGreaterThanOrEqual(4);
  for (const name of named) expect(scopes, `the front page names ${name}`).toContain(name);
  for (const sends of ["enquiries:reply", "customers:invite", "campaigns:send"]) expect(named, `a key with ${sends} sends mail`).toContain(sends);
  expect(named).toContain("settings:write");
  for (const said of [page.title, page.description, front]) {
    expect(said).not.toContain("Send anything");
    expect(said).not.toContain("organisation's settings or members");
  }
});

// The hosted plans: free for the first five users, £5 a user after, and a conversation
// for larger teams. Self-hosting has a section of its own, not a plan. Each plan's button
// leads to the enquiry form, so the built page leaves it to the form's script.
test("the front page prices the hosted plans", () => {
  const start = front.indexOf('id="pricing"');
  expect(start).toBeGreaterThanOrEqual(0);
  const pricing = front.slice(start, start + front.slice(start).indexOf("</section>"));
  for (const want of [
    "Free for your first 5 users.",
    "up to 5 users",
    "£</small>0</b>",
    "£</small>5</b>",
    "a user a month",
    "Larger teams",
    "prices exclude VAT",
    'data-plan-cta="Start free"',
    'data-plan-cta="Talk to us"',
  ]) {
    expect(pricing).toContain(want);
  }
  expect(pricing).not.toContain("Self-host");
  expect(front).toContain('id="start"');
  expect(front, "a link to a form the page may not have").not.toContain('href="#contact"');
  // Where the form's script mounts the form and the Contact link; renamed, the form would
  // silently not appear.
  expect(front).toContain('id="enquiry"></div>');
  expect(front).toContain('id="site-links"');
});

// Sections, cards and operations are headings, so they can be navigated as such: built
// from components that draw divs, they would quietly stop being.
test("the site's pages keep their headings", () => {
  expect(front.split("<h3").length - 1).toBeGreaterThanOrEqual(20);
  const ops = reference.split('id="op-').length - 1;
  expect(ops).toBeGreaterThan(0);
  expect(reference.split("<h3").length - 1).toBeGreaterThanOrEqual(ops);
});

test("the reference shows every operation, schema and scope", () => {
  for (const op of doc.groups.flatMap((g) => g.ops)) {
    expect(reference).toContain(`id="${op.anchor}"`);
    expect(reference).toContain(op.path);
  }
  for (const s of doc.schemas) expect(reference).toContain(`id="${s.anchor}"`);
  for (const s of doc.scopes) expect(reference).toContain(`<code>${s.name}</code>`);
});

test("the app's shell is on the light palette", () => {
  expect(shell).toContain('<meta name="color-scheme" content="light"');
  expect(shell).not.toContain('class="dark"');
});
