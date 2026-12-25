import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { render, screen, within } from "@testing-library/react";
import { RawIntlProvider } from "react-intl";
import { expect, test } from "vitest";
import type { components } from "@/api";
import { AppLayout } from "@/components/app/layout";
import { intl } from "@/i18n";
import { answer, server } from "@/mock/api";

type Nav = components["schemas"]["Nav"];

function nav(over: Partial<Nav>): Nav {
  return {
    user: { name: "Grace Hopper", email: "grace@larkmoor.example" },
    org: { id: 1, slug: "alpha", name: "Alpha", color: "#2f6f5e" },
    orgs: [
      { id: 1, slug: "alpha", name: "Alpha", color: "#2f6f5e", role: "member" },
      { id: 2, slug: "beta", name: "Beta", color: "#8a3b2e", role: "owner" },
    ],
    role: "member",
    areas: [],
    sales: false,
    support: false,
    owner: false,
    work: "member · reads only",
    counts: { today: 0, research: 0, conversations: 0, enquiries: 0, companies: 0 },
    ...over,
  };
}

// The layout around an empty page, at /o/alpha/today, with the nav answered as given.
function draw(answered: ReturnType<typeof answer>) {
  server.use(answered);
  const root = createRootRoute({ component: Outlet });
  const org = createRoute({ getParentRoute: () => root, path: "o/$org", component: AppLayout });
  const blank = (path: string) => createRoute({ getParentRoute: () => org, path, component: () => null });
  const router = createRouter({
    routeTree: root.addChildren([org.addChildren([blank("today"), blank("add")])]),
    history: createMemoryHistory({ initialEntries: ["/o/alpha/today"] }),
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RawIntlProvider value={intl}>
        <RouterProvider router={router} />
      </RawIntlProvider>
    </QueryClientProvider>,
  );
}

// The sidebar once the nav has come.
async function sidebar(n: Nav) {
  draw(answer("get", "/o/{org}/api/v1/nav", 200, n));
  await screen.findByText(n.user!.name);
}

function marked(page: string) {
  const link = screen.getByRole("link", { name: new RegExp(`^${page}`) });
  return within(link).queryByTitle("You can read this page, not change it") !== null;
}

test("a page of an area the member wasn't given is marked as one they only read", async () => {
  await sidebar(nav({ areas: ["support"], support: true, work: "member · support" }));
  for (const page of ["Today", "Research", "Conversations", "Campaigns"]) expect(marked(page), page).toBe(true);
  for (const page of ["Enquiries", "Onboarding", "Subscriptions", "Companies"]) expect(marked(page), page).toBe(false);
});

test("the switcher opens each organisation where its member starts", async () => {
  await sidebar(nav({}));
  // In the switcher's <details>, which jsdom doesn't open.
  expect(screen.getByRole("link", { name: /Beta/, hidden: true }).getAttribute("href")).toBe("/o/beta/");
  expect(screen.getByRole("link", { name: /Alpha/, hidden: true }).getAttribute("href")).toBe("/o/alpha/");
});

const notCharged = { charged: false, members: 1, free: 5, paying: false, has_billing: false, has_card: false, standing: { stage: "active", blocks: [] } };

test("the sidebar shows the logo, in the light palette", async () => {
  server.use(answer("get", "/o/{org}/api/v1/seats", 200, notCharged));
  await sidebar(nav({ owner: true, role: "owner", sales: true, support: true }));
  const logo = screen.getByRole("link", { name: /Prospector/ });
  expect(logo.querySelector("img")?.getAttribute("src")).toBe("/assets/img/mark.svg");
  expect(document.querySelector(".dark")).toBeNull();
});

test("an owner is told above every page when the organisation is behind on paying for seats", async () => {
  server.use(
    answer("get", "/o/{org}/api/v1/seats", 200, {
      ...notCharged,
      charged: true,
      members: 7,
      paying: true,
      has_card: true,
      standing: { stage: "read_only", blocks: ["writes", "change"] },
    }),
  );
  await sidebar(nav({ owner: true, role: "owner" }));
  expect((await screen.findByText(/^Read only: behind on paying for seats/)).closest("[role=status]")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Seats in Settings" }).getAttribute("href")).toBe("/o/alpha/settings");
});

test("an organisation that can't be read says why, as an alert", async () => {
  draw(answer("get", "/o/{org}/api/v1/nav", 500, { type: "about:blank", title: "Internal Server Error", status: 500, detail: "The database didn't answer." }));
  expect((await screen.findByRole("alert")).textContent).toBe("The database didn't answer.");
});
