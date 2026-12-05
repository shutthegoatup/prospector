import createFetchClient from "openapi-fetch";
import type { components, paths } from "./signer-api";

// The signing API (api/signer), for someone outside the organisation: everything after
// opening their link goes by the cookie it opened. POSTs say they're JSON, bodiless ones
// included, as the server asks of every browser.
export const signerClient = createFetchClient<paths>({ baseUrl: location.origin, headers: { "Content-Type": "application/json" } });

export type Signing = components["schemas"]["Signing"];
export type Place = components["schemas"]["SigningField"];
export type SignerProblem = components["schemas"]["Problem"];
