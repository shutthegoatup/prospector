import { expect, test as setup } from "@playwright/test";
import createClient from "openapi-fetch";

import type { paths } from "../src/api";
import { base, member, org, reader, seed } from "./world.ts";

function ok<T>({ data, error, response }: { data?: T; error?: unknown; response: Response }): T {
  expect(error, `${response.url} answered ${response.status}: ${JSON.stringify(error)}`).toBeUndefined();
  return data as T;
}

// pdf is a document of blank pages, as the Go tests make theirs: enough to place fields
// on, draw and seal.
function pdf(pages: number) {
  let out = "%PDF-1.7\n";
  const offsets: number[] = [];
  const obj = (body: string) => {
    offsets.push(out.length);
    out += `${offsets.length} 0 obj\n${body}\nendobj\n`;
  };
  obj("<< /Type /Catalog /Pages 2 0 R >>");
  obj(`<< /Type /Pages /Kids [${Array.from({ length: pages }, (_, i) => `${3 + i} 0 R`).join(" ")}] /Count ${pages} >>`);
  for (let i = 0; i < pages; i++) obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] >>");
  const xref = out.length;
  out += `xref\n0 ${offsets.length + 1}\n0000000000 65535 f \n` + offsets.map((o) => `${String(o).padStart(10, "0")} 00000 n \n`).join("");
  out += `trailer\n<< /Size ${offsets.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return Buffer.from(out, "latin1");
}

setup("a member who only reads", async ({ request }) => {
  const signedIn = await request.post("/api/v1/session", { data: { email: reader.email, password: reader.password } });
  expect(signedIn.status()).toBe(200);
  await request.storageState({ path: "web/a11y/.reader.json" });
});

// Signs in, then gives the organisation something on every page, through the API as the
// app itself would.
setup("an organisation with something on every page", async ({ request }) => {
  const signedIn = await request.post("/api/v1/session", { data: { email: member.email, password: member.password } });
  expect(signedIn.status()).toBe(200);
  const state = await request.storageState({ path: "web/a11y/.signed-in.json" });
  const cookie = state.cookies.map((c) => `${c.name}=${c.value}`).join("; ");
  const api = createClient<paths>({ baseUrl: base, headers: { "Content-Type": "application/json", cookie } });
  const params = { path: { org: org.slug } };

  const contacts = [];
  for (const body of seed.people) {
    contacts.push(ok(await api.POST("/o/{org}/api/v1/people", { params, body })).id);
  }
  const companies = ok(await api.GET("/o/{org}/api/v1/companies", { params })).items;
  const company = companies.find((c) => c.name === seed.people[0]!.company)!.id;

  ok(await api.POST("/o/{org}/api/v1/campaigns", { params, body: seed.campaign }));
  ok(await api.POST("/o/{org}/api/v1/tasks", { params, body: seed.task }));
  ok(await api.POST("/o/{org}/api/v1/subscriptions", { params, body: { company, ...seed.subscription } }));
  ok(await api.PATCH("/o/{org}/api/v1/settings", { params, body: { onboarding_steps: seed.onboardingSteps } }));
  ok(await api.POST("/o/{org}/api/v1/onboardings", { params, body: { company } }));
  ok(await api.POST("/o/{org}/api/v1/agents", { params, body: seed.agent }));
  ok(await api.POST("/o/{org}/api/v1/agreements", { params, body: { company, ...seed.agreement } }));

  // An endpoint the organisation's events go to, through a key that reads.
  const crm = ok(await api.POST("/o/{org}/api/v1/keys", { params, body: { name: "crm-sync", scopes: ["read"] } }));
  ok(
    await api.POST("/o/{org}/api/v1/webhooks", {
      params,
      body: { url: "https://hooks.harbourline.example/in", key: crm.key.id, events: ["company.added", "contact.marked"] },
    }),
  );

  // Today with a company Robin is working and one a dialler's key is: both kinds of claimed card.
  const due = ok(await api.GET("/o/{org}/api/v1/today", { params })).items.filter((c) => c.company_id && c.step !== "next");
  const [robins, diallers] = [due[0]!, due.find((c) => c.company_id !== due[0]!.company_id)!];
  expect(diallers, "two companies due on Today to claim").toBeDefined();
  ok(await api.POST("/o/{org}/api/v1/claims", { params, body: { contact_id: robins.id } }));
  const dialler = ok(await api.POST("/o/{org}/api/v1/keys", { params, body: { name: seed.claimer.name, scopes: ["outcomes:write"] } }));
  const claimed = await request.post(`/o/${org.slug}/api/v1/claims`, {
    headers: { Authorization: `Bearer ${dialler.secret}` },
    data: { contact_id: diallers.id },
  });
  expect(claimed.status(), await claimed.text()).toBe(200);
  // Its claim outlives it; a used key would put its random prefix on the Agents page.
  ok(await api.DELETE("/o/{org}/api/v1/keys/{id}", { params: { path: { org: org.slug, id: dialler.key.id } } }));

  // Two agreements sent for signature through the organisation's own mail server, the
  // sink serve.ts runs and set: the first to Ada Brook and then Robin, the second to Robin first.
  for (const [sent, memberFirst] of [
    [seed.sent, false],
    [seed.memberFirst, true],
  ] as const) {
    const a = ok(await api.POST("/o/{org}/api/v1/agreements", { params, body: { company, name: sent.name } }));
    const at = { params: { path: { org: org.slug, id: a.id } } };
    const uploaded = await request.put(`/o/${org.slug}/api/v1/agreements/${a.id}/document?name=${seed.sent.file}`, {
      data: pdf(2),
      headers: { "Content-Type": "application/pdf" },
    });
    expect(uploaded.status(), await uploaded.text()).toBe(200);
    const overview = ok(await api.GET("/o/{org}/api/v1/agreements/{id}", at));
    const ada = overview.people.find((p) => p.email === seed.people[0]!.email)!.id;
    const robin = overview.members.find((p) => p.email === member.email)!.id;
    const signers: { contact?: number; member?: number }[] = memberFirst ? [{ member: robin }, { contact: ada }] : [{ contact: ada }, { member: robin }];
    const ids: number[] = [];
    for (const who of signers) ids.push(ok(await api.POST("/o/{org}/api/v1/agreements/{id}/recipients", { ...at, body: { role: "signer", ...who } })).id);
    ok(
      await api.PUT("/o/{org}/api/v1/agreements/{id}/fields", {
        ...at,
        body: { items: ids.map((id, i) => ({ recipient_id: id, page: 1, kind: "signature" as const, x: 0.1, y: 0.1 + 0.2 * i, w: 0.3, h: 0.05 })) },
      }),
    );
    ok(await api.POST("/o/{org}/api/v1/agreements/{id}/send", { ...at, body: { message: sent.message } }));
  }

  // Postmark connected, and an address it has reported as bouncing for good.
  const hook = ok(await api.POST("/o/{org}/api/v1/mail-server/bounce-hook", { params }));
  const bounced = await request.post("/hooks/postmark", {
    headers: { Authorization: `Basic ${btoa(`${hook.username}:${hook.password}`)}` },
    data: { RecordType: "Bounce", Type: "HardBounce", Email: "ines@harbourline.example" },
  });
  expect(bounced.status(), await bounced.text()).toBe(204);
});
