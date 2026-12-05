import { expect, test } from "vitest";
import pages from "../pages.json";
import { router } from "./router";

test("every page the server answers with the app is routed", () => {
  const routed = Object.keys(router.routesByPath);
  for (const page of [...pages, "tasks/$id", "companies/$id"]) expect(routed).toContain(`/o/$org/${page}`);
});
