import createFetchClient from "openapi-fetch";
import createClient from "openapi-react-query";
import type { paths } from "./api";

// Same-origin calls with the session cookie: every page call goes through the spec.
// Signed-in POSTs must say they're JSON, bodiless ones included: the server refuses anything
// else from a browser, which is what stops another site posting a form with the cookie.
// The origin is written out because a Request outside a browser, as in tests, needs it.
export const fetchClient = createFetchClient<paths>({ baseUrl: location.origin, headers: { "Content-Type": "application/json" } });
export const $api = createClient(fetchClient);

// bodiless says a POST with no body is JSON too, which openapi-fetch leaves off otherwise.
export const bodiless = { "Content-Type": "application/json" };
