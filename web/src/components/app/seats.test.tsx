import { fireEvent, screen } from "@testing-library/react";
import { expect, test } from "vitest";
import type { components } from "@/api";
import { Seats } from "@/components/app/seats";
import { access, no } from "@/mock/access";
import { answer, server } from "@/mock/api";
import { inside } from "@/mock/inside";

type Seats = components["schemas"]["Seats"];

const free: Seats = {
  charged: true,
  members: 5,
  free: 5,
  paying: false,
  has_billing: false,
  has_card: false,
  standing: { stage: "active", blocks: [] },
};

const paying: Seats = {
  ...free,
  members: 7,
  paying: true,
  has_billing: true,
  has_card: true,
  subscription: { status: "active", quantity: 7, cancel_at_period_end: false, period_end: "2027-01-24T00:00:00Z" },
};

function draw(answers?: Parameters<typeof access>[0]) {
  server.use(access(answers));
  return inside(<Seats />).container;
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
  const started = { ...paying, members: 5, subscription: { ...paying.subscription!, quantity: 5 } };
  server.use(answer("post", "/o/{org}/api/v1/seats/subscription", 201, started), answer("get", "/o/{org}/api/v1/seats", 200, started));
  fireEvent.click(await screen.findByRole("button", { name: "Start paying for seats" }));
  await screen.findByText("Paying for 5 members, the free ones among them.");
  expect(screen.getByText("Renews on 24 January 2027.")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Change the card" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Manage billing" })).toBeTruthy();
});

test("what is owed links to Stripe's page to pay it", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/seats", 200, {
      ...paying,
      unpaid_since: "2027-01-02T00:00:00Z",
      subscription: { ...paying.subscription!, status: "past_due", pay_url: "https://invoice.stripe.example/in_1" },
    }),
  );
  draw();
  await screen.findByText("An invoice has been owed since 2 January 2027.");
  expect(screen.getByRole("link", { name: "Pay what is owed" }).getAttribute("href")).toBe("https://invoice.stripe.example/in_1");
});

test("an organisation behind on paying is told when it stops being changeable", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...paying, standing: { stage: "grace", blocks: [], next: "2027-02-01T00:00:00Z" } }));
  draw();
  await screen.findByText("Behind on paying for seats: from 1 February 2027, nothing here can be changed until it is paid.");
});

test("an organisation too far behind is told it can only be read", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...paying, standing: { stage: "read_only", blocks: ["writes", "change"] } }));
  draw();
  await screen.findByText(/^Read only: behind on paying for seats/);
  expect(screen.getByRole("button", { name: "Manage billing" })).toBeTruthy();
});

test("a locked organisation is told what an owner can still do", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...paying, standing: { stage: "locked", blocks: ["writes", "entitlement", "change", "billing"] } }));
  draw();
  await screen.findByText(/^Locked: too far behind on paying for seats to be opened/);
});

test("paying for seats with no card asks for one", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...paying, has_card: false }));
  draw();
  await screen.findByText("No card on file: add one so your next invoice can be paid.");
  expect(screen.getByRole("button", { name: "Add a card" })).toBeTruthy();
});

test("an organisation past its free members that doesn't pay is asked to start", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...free, members: 8 }));
  draw();
  await screen.findByText("8 members, past the 5 free: start paying for seats so that more can join.");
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

test("while what is paid for can't change, an owner is given the card and not the start", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, { ...free, standing: { stage: "read_only", blocks: ["writes", "change"] } }));
  draw({ "seats.start": no("standing", { standing: { stage: "read_only" } }) });
  await screen.findByRole("button", { name: "Add a card" });
  expect(screen.queryByRole("button", { name: "Start paying for seats" })).toBeNull();
});
