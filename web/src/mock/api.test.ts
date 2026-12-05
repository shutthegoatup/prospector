import { expect, test } from "vitest";
import { fetchClient } from "@/client";
import { answer, server } from "./api";

// The types stop these being written; the spec stops them if they are cast past them.
test("an answer the spec doesn't allow is refused when it is made", () => {
  expect(() => answer("get", "/o/{org}/api/v1/nav", 200, { sales: "yes" } as never)).toThrow(/wouldn't answer this 200/);
  expect(() => answer("get", "/o/{org}/api/v1/nav", 418, {} as never)).toThrow(/doesn't answer 418/);
  expect(() => answer("get", "/o/{org}/api/v1/nav", 500, { title: 7 } as never)).toThrow(/wouldn't answer this 500/);
});

test("a refusal is answered as a Problem", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/nav", 500, { type: "about:blank", title: "Internal Server Error", status: 500, detail: "The database didn't answer." }),
  );
  const { response, error } = await fetchClient.GET("/o/{org}/api/v1/nav", { params: { path: { org: "alpha" } } });
  expect(response.status).toBe(500);
  expect(response.headers.get("Content-Type")).toBe("application/problem+json");
  expect(error?.detail).toBe("The database didn't answer.");
});
