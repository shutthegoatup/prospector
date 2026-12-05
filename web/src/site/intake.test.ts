import { expect, test } from "vitest";
import { intakeFrom } from "./intake";

const page = JSON.stringify({ intake: "/o/alpha/intake", origin: "https://crm.alpha.example" });

test("the form sends where the server said, on the origin it named", () => {
  expect(intakeFrom(page, "https://crm.alpha.example")).toBe("/o/alpha/intake");
});

test("reached at any other origin, the page shows no form", () => {
  expect(intakeFrom(page, "https://alpha.example")).toBe("");
  expect(intakeFrom(page, "http://crm.alpha.example")).toBe("");
});

test("a page that names nowhere, or says nothing readable, shows no form", () => {
  for (const said of [
    undefined,
    "",
    "null",
    "{",
    JSON.stringify({ origin: "https://crm.alpha.example" }),
    JSON.stringify({ intake: 7, origin: "https://crm.alpha.example" }),
  ]) {
    expect(intakeFrom(said, "https://crm.alpha.example"), String(said)).toBe("");
  }
});
