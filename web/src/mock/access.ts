import type { Reason, Resource, Subject } from "@shutthegoatup/mayi";
import { http, HttpResponse } from "msw";
import type { components } from "@/api";
import type { Action } from "@/mayi";

type Decision = components["schemas"]["AccessDecisions"]["evaluations"][number];

export const yes: Decision = { decision: true };
export const noAnswer: Decision = { decision: false, context: { error: { status: 500, message: "no answer" } } };
export const no = (reason: Reason, facts: object = {}): Decision => ({ decision: false, context: { reason, ...facts } });

type Asked = { subject: Subject; evaluations: { action: { name: Action }; resource: Resource }[] };

// access answers a page's checks, however many it sends together: as given, and otherwise
// yes. asked collects the requests.
export function access(answers: Partial<Record<Action, Decision>> = {}, asked: Asked[] = []) {
  return http.post("/o/:org/api/v1/access/evaluations", async ({ request }) => {
    const body = (await request.json()) as Asked;
    asked.push(body);
    return HttpResponse.json({ evaluations: body.evaluations.map((e) => answers[e.action.name] ?? yes) });
  });
}
