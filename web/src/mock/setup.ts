import { cleanup } from "@testing-library/react";
import { afterAll, afterEach } from "vitest";
import { server } from "./api";

// Listening before any test file is imported: the client keeps the fetch it was made
// with, so MSW has to be in place first. A request no test answered fails the test.
server.listen({ onUnhandledFrame: "error" });
afterEach(() => {
  cleanup();
  server.resetHandlers();
});
afterAll(() => server.close());
