import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { RawIntlProvider } from "react-intl";
import { expect, test } from "vitest";
import type { components } from "@/api";
import { intl } from "@/i18n";
import { answer, server } from "@/mock/api";
import { OperatorPage } from "@/pages/Operator";

type OperatorOrg = components["schemas"]["OperatorOrg"];

const alpha: OperatorOrg = {
  id: 1,
  slug: "alpha",
  name: "Alpha Widgets",
  members: 7,
  free: 5,
  has_card: false,
  has_billing: true,
  paying: true,
  unpaid_since: "2027-01-02T00:00:00Z",
  standing: { stage: "read_only", blocks: ["writes", "change"], next: "2027-03-03T00:00:00Z" },
  terms: { default: true, read_only_days: 30, locked_days: 60 },
  waivers: [],
};

function draw() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RawIntlProvider value={intl}>
        <OperatorPage />
      </RawIntlProvider>
    </QueryClientProvider>,
  );
}

async function card() {
  return within(await screen.findByRole("region", { name: "Alpha Widgets's terms, waivers and what it owes" }));
}

// sent keeps what the page posted to path, answering with the organisation as it then is.
function sending(method: "put" | "post" | "delete", path: string, status: number, now: OperatorOrg) {
  const sent: unknown[] = [];
  server.use(
    http[method](path, async ({ request }) => {
      sent.push(method === "delete" ? null : await request.json());
      return HttpResponse.json(now, { status });
    }),
  );
  return sent;
}

test("every organisation is shown with where it stands and what it owes", async () => {
  server.use(answer("get", "/api/v1/operator/orgs", 200, { items: [alpha] }));
  draw();
  const c = await card();
  expect(c.getByText("Read only")).toBeTruthy();
  expect(c.getByText("7 members, 5 free")).toBeTruthy();
  expect(c.getByText("Owing since 2 January 2027")).toBeTruthy();
  expect(c.getByText("Next stage on 3 March 2027")).toBeTruthy();
  expect(c.getByText("No card on file")).toBeTruthy();
  expect(c.getByText(/^The server's default terms\. Read-only after 30 days, locked after 60 days/)).toBeTruthy();
});

test("a server with no organisations says so", async () => {
  server.use(answer("get", "/api/v1/operator/orgs", 200, { items: [] }));
  draw();
  await screen.findByText("No organisations yet.");
});

test("someone who doesn't run the server is told so", async () => {
  server.use(
    answer("get", "/api/v1/operator/orgs", 403, { type: "about:blank", title: "Forbidden", status: 403, detail: "only whoever runs this server can do that" }),
  );
  draw();
  expect((await screen.findByRole("alert")).textContent).toBe("only whoever runs this server can do that");
});

test("an operator gives an organisation its own terms", async () => {
  server.use(answer("get", "/api/v1/operator/orgs", 200, { items: [alpha] }));
  const sent = sending("put", "/api/v1/operator/orgs/1/terms", 200, { ...alpha, terms: { default: false, read_only_days: 90, locked_days: 120 } });
  draw();
  const c = await card();
  fireEvent.change(c.getByLabelText("Days to read-only"), { target: { value: "90" } });
  fireEvent.change(c.getByLabelText("Days to locked"), { target: { value: "120" } });
  fireEvent.click(c.getByRole("button", { name: "Save terms" }));
  await expect.poll(() => sent).toEqual([{ read_only_days: 90, locked_days: 120 }]);
});

test("an operator grants a waiver and ends it", async () => {
  const waived: OperatorOrg = {
    ...alpha,
    standing: { stage: "read_only", blocks: [] },
    waivers: [
      {
        id: 4,
        lifts: ["writes", "entitlement", "change", "billing"],
        until: "2027-02-01T00:00:00Z",
        granted_by: "ops@host.example",
        reason: "renewal agreed",
        created_at: "2027-01-20T00:00:00Z",
      },
    ],
  };
  server.use(answer("get", "/api/v1/operator/orgs", 200, { items: [alpha] }));
  const granted = sending("post", "/api/v1/operator/orgs/1/waivers", 201, waived);
  draw();
  let c = await card();
  fireEvent.change(c.getByLabelText("Lifts"), { target: { value: "lock" } });
  fireEvent.change(c.getByLabelText("Until"), { target: { value: "2027-02-01" } });
  fireEvent.change(c.getByLabelText("Reason"), { target: { value: " renewal agreed " } });
  server.use(answer("get", "/api/v1/operator/orgs", 200, { items: [waived] }));
  fireEvent.click(c.getByRole("button", { name: "Grant a waiver" }));
  await expect.poll(() => granted.length).toBe(1);
  expect(granted[0]).toMatchObject({ lifts: ["entitlement", "billing"], reason: "renewal agreed" });

  const ended = sending("delete", "/api/v1/operator/orgs/1/waivers/4", 200, alpha);
  c = await card();
  await c.findByText("Lifts Everything: it can be changed, opened and billed until 1 February 2027, granted by ops@host.example: renewal agreed");
  expect(c.getByText(/· waived/)).toBeTruthy();
  fireEvent.click(c.getByRole("button", { name: "End now" }));
  await expect.poll(() => ended.length).toBe(1);
});

test("a waiver lifting some of the blocks says which", async () => {
  const waiver = { until: "2027-02-01T00:00:00Z", granted_by: "ops@host.example", reason: "agreed", created_at: "2027-01-20T00:00:00Z" };
  server.use(
    answer("get", "/api/v1/operator/orgs", 200, {
      items: [
        {
          ...alpha,
          waivers: [
            { ...waiver, id: 5, lifts: ["entitlement", "billing"] },
            { ...waiver, id: 6, lifts: ["writes", "change"] },
          ],
        },
      ],
    }),
  );
  draw();
  const c = await card();
  await c.findByText("Lifts The lock only: it can be opened and is billed, but not changed until 1 February 2027, granted by ops@host.example: agreed");
  expect(c.getByText("Lifts writes and more seats until 1 February 2027, granted by ops@host.example: agreed")).toBeTruthy();
});

test("an operator records an invoice paid outside Stripe", async () => {
  server.use(
    answer("get", "/api/v1/operator/orgs", 200, { items: [alpha] }),
    answer("get", "/api/v1/operator/orgs/{id}/invoices", 200, {
      items: [{ id: "in_1", status: "open", amount: 1000, currency: "gbp", due: "2027-01-02T00:00:00Z", hosted_url: "https://invoice.stripe.example/in_1" }],
    }),
  );
  const paid = sending("post", "/api/v1/operator/orgs/1/invoices/in_1/paid", 200, {
    ...alpha,
    unpaid_since: undefined,
    standing: { stage: "active", blocks: [] },
  });
  draw();
  const c = await card();
  fireEvent.click(c.getByRole("button", { name: "Ask Stripe what it owes" }));
  await c.findByText("in_1: £10.00, due 2 January 2027");
  fireEvent.change(c.getByLabelText("Reference"), { target: { value: "transfer 42" } });
  fireEvent.click(c.getByRole("button", { name: "Record as paid" }));
  await expect.poll(() => paid).toEqual([{ reference: "transfer 42" }]);
});
