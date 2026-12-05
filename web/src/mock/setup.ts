import { cleanup } from "@testing-library/react";
import { afterAll, afterEach } from "vitest";
import { server } from "./api";

// A request no test answered fails the test, even where the page under test catches the
// failed fetch and draws its error.
const unanswered: string[] = [];
server.events.on("request:unhandled", ({ request }) => {
  unanswered.push(`${request.method} ${new URL(request.url).pathname}`);
});

// Listening before any test file is imported: the client keeps the fetch it was made
// with, so MSW has to be in place first.
server.listen({ onUnhandledFrame: "error" });
afterEach(() => {
  cleanup();
  server.resetHandlers();
  const asked = unanswered.splice(0);
  if (asked.length > 0) throw new Error(`no test answered ${asked.join(", ")}`);
});
afterAll(() => server.close());
