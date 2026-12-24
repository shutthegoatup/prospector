import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { RawIntlProvider } from "react-intl";
import { expect, test } from "vitest";
import type { components } from "@/api";
import { Seats } from "@/components/app/seats";
import { intl } from "@/i18n";
import { answer, server } from "@/mock/api";
import { SessionContext } from "@/session";

type Seats = components["schemas"]["Seats"];

const free: Seats = { charged: true, members: 5, free: 5, paying: false, has_billing: false, has_card: false, read_only: false };

function draw() {
  const { container } = render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RawIntlProvider value={intl}>
        <SessionContext.Provider value={{ org: "alpha", sales: true, support: true, owner: true }}>
          <Seats />
        </SessionContext.Provider>
      </RawIntlProvider>
    </QueryClientProvider>,
  );
  return container;
}

test("nothing of the seats shows while the server is asked whether it charges", () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, free));
  expect(draw().textContent).toBe("");
});

test("a server that doesn't charge for seats shows nothing of them", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...free, charged: false }));
  const container = draw();
  await new Promise((done) => setTimeout(done, 50));
  expect(container.textContent).toBe("");
});

test("an owner starts paying for seats, and sees what Stripe charges for", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, free));
  draw();
  await screen.findByText("Not paying for seats, so up to 5 members can join.");
  server.use(
    answer("post", "/o/{org}/api/v1/seats/subscription", 201, {
      ...free,
      paying: true,
      has_billing: true,
      has_card: true,
      subscription: { status: "active", quantity: 5, cancel_at_period_end: false, period_end: "2027-01-24T00:00:00Z" },
    }),
    answer("get", "/o/{org}/api/v1/seats", 200, {
      ...free,
      paying: true,
      has_billing: true,
      has_card: true,
      subscription: { status: "active", quantity: 5, cancel_at_period_end: false, period_end: "2027-01-24T00:00:00Z" },
    }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Start paying for seats" }));
  await screen.findByText("Paying for 5 members, the free ones among them.");
  expect(screen.getByText("Renews on 24 January 2027.")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Change the card" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Manage billing" })).toBeTruthy();
});

test("a subscription waiting on its first invoice links to it", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/seats", 200, {
      ...free,
      members: 7,
      has_billing: true,
      subscription: { status: "incomplete", quantity: 7, cancel_at_period_end: false, pay_url: "https://invoice.stripe.example/in_1" },
    }),
  );
  draw();
  await screen.findByText("Waiting on the first invoice: no one else can join until it is paid.");
  expect(screen.getByRole("link", { name: "Pay the first invoice" }).getAttribute("href")).toBe("https://invoice.stripe.example/in_1");
});

test("a refusal from Stripe is said", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/seats", 200, free),
    answer("post", "/o/{org}/api/v1/seats/card", 502, { type: "about:blank", title: "Bad Gateway", status: 502, detail: "Stripe refused that" }),
  );
  draw();
  fireEvent.click(await screen.findByRole("button", { name: "Add a card" }));
  expect((await screen.findByRole("alert")).textContent).toBe("Stripe refused that");
});

test("an organisation over its free members whose seats aren't paid for is told it can only be read", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/seats", 200, {
      ...free,
      members: 7,
      has_billing: true,
      has_card: true,
      read_only: true,
      subscription: { status: "unpaid", quantity: 7, cancel_at_period_end: false },
    }),
  );
  draw();
  await screen.findByText(/^Read only: the seats past the free ones aren't paid for/);
  expect(screen.getByRole("button", { name: "Manage billing" })).toBeTruthy();
});

test("the card button says whether there is a card to change", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/seats", 200, {
      ...free,
      has_billing: true,
      subscription: { status: "active", quantity: 5, cancel_at_period_end: false },
    }),
  );
  draw();
  expect(await screen.findByRole("button", { name: "Add a card" })).toBeTruthy();
});
