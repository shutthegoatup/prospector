import { Ajv } from "ajv";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { parse } from "yaml";
import type { paths } from "@/api";
import openapi from "../../../api/openapi.yaml?raw";

// The API as the front end's tests meet it: canned answers and no logic. Each answer is
// checked against api/openapi.yaml when it is made, so a test can't lean on something
// the server never says. What needs the server's logic is an end-to-end test.
export const server = setupServer();

const spec = parse(openapi);
const ajv = new Ajv({ strict: false, validateSchema: false, validateFormats: false, allErrors: true });
ajv.addSchema(spec, "spec");

// What the API answers with a body: a result, or a Problem (RFC 9457).
const media = ["application/json", "application/problem+json"] as const;

type Method = "get" | "post" | "put" | "patch" | "delete";
type Json<R> = R extends { content: { "application/json": infer B } } ? B : R extends { content: { "application/problem+json": infer B } } ? B : never;
type Body<P extends keyof paths, M extends keyof paths[P], S extends number> = paths[P][M] extends { responses: infer R }
  ? S extends keyof R
    ? Json<R[S]>
    : never
  : never;

const pointer = (path: string) => path.replaceAll("~", "~0").replaceAll("/", "~1");

// answer is a handler for one operation of the spec, as path and method name it there.
export function answer<P extends keyof paths, M extends Method & keyof paths[P], S extends number>(method: M, path: P, status: S, body: Body<P, M, S>) {
  let at = `/paths/${pointer(path)}/${method}/responses/${status}`;
  let declared = spec.paths[path]?.[method]?.responses?.[status];
  if (typeof declared?.$ref === "string") {
    at = declared.$ref.slice(1);
    declared = spec.components.responses[declared.$ref.split("/").at(-1)];
  }
  if (!declared) throw new Error(`${method} ${path} doesn't answer ${status} in api/openapi.yaml`);
  const type = media.find((t) => declared.content?.[t]);
  if (!type) throw new Error(`${method} ${path} answers ${status} with no JSON body`);
  const schema = `spec#${at}/content/${pointer(type)}/schema`;
  const valid = ajv.getSchema(schema);
  if (!valid) throw new Error(`${schema} isn't in api/openapi.yaml`);
  if (!valid(body)) throw new Error(`${method} ${path} wouldn't answer this ${status}: ${ajv.errorsText(valid.errors)}`);
  return http[method](path.replaceAll(/\{(\w+)\}/g, ":$1"), () => HttpResponse.json(body as object, { status, headers: { "Content-Type": type } }));
}
