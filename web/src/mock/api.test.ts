import { expect, test } from "vitest";
import { answer } from "./api";

// The types stop these being written; the spec stops them if they are cast past them.
test("an answer the spec doesn't allow is refused when it is made", () => {
  expect(() => answer("get", "/o/{org}/api/v1/nav", 200, { sales: "yes" } as never)).toThrow(/wouldn't answer this 200/);
  expect(() => answer("get", "/o/{org}/api/v1/nav", 418, {} as never)).toThrow(/doesn't answer 418/);
});
