import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";
import { RawIntlProvider } from "react-intl";
import { afterEach } from "vitest";
import { intl } from "@/i18n";
import { MayIProvider, askAs, keepCurrent } from "@/mayi";
import { SessionContext } from "@/session";

let stop = () => {};
afterEach(() => stop());

// inside draws a piece of a page as the layout would in the organisation alpha, asking
// what may be done as person 7.
export function inside(piece: ReactNode) {
  askAs(7);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 1 } } });
  stop = keepCurrent(client);
  return render(
    <QueryClientProvider client={client}>
      <RawIntlProvider value={intl}>
        <MayIProvider resource={{ type: "org", id: "alpha" }} refused={{ rbac: null, standing: null, entitlement: null, quota: null }}>
          <SessionContext.Provider value={{ org: "alpha" }}>{piece}</SessionContext.Provider>
        </MayIProvider>
      </RawIntlProvider>
    </QueryClientProvider>,
  );
}
