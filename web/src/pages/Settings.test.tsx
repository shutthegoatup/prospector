import { fireEvent, screen, waitFor } from "@testing-library/react";
import { expect, test } from "vitest";
import type { components } from "@/api";
import { access, no, noAnswer } from "@/mock/access";
import { answer, server } from "@/mock/api";
import { inside } from "@/mock/inside";
import { Team } from "@/pages/Settings";

type Seats = components["schemas"]["Seats"];

const me: components["schemas"]["Me"] = {
  user_id: 7,
  email: "grace@larkmoor.example",
  name: "Grace Hopper",
  role: "owner",
  caller_name: "",
  signature: "",
  has_password: true,
  language: "",
};
const seats: Seats = { charged: true, members: 5, free: 5, paying: true, has_billing: true, has_card: true, standing: { stage: "active", blocks: [] } };

function draw(s: Partial<Seats> = {}) {
  server.use(
    answer("get", "/o/{org}/api/v1/members", 200, { items: [{ user_id: 8, email: "alan@larkmoor.example", name: "Alan Turing", role: "owner", areas: [] }] }),
    answer("get", "/o/{org}/api/v1/seats", 200, { ...seats, ...s }),
  );
  inside(<Team me={me} orgName="Alpha" />);
}

const form = () => screen.queryByLabelText("Email");
const settled = () => screen.findByText("Alan Turing");

function invite() {
  fireEvent.change(form()!, { target: { value: "edsger@eindhoven.example" } });
  fireEvent.submit(form()!.closest("form")!);
}

test("an owner adds someone, and the checks are asked again, so the form goes with the last free seat", async () => {
  const quota = { quota: { name: "members", used: 5, hardLimit: 5 } };
  server.use(access());
  draw({ members: 4 });
  await waitFor(() => expect(form()).toBeTruthy());
  server.use(answer("post", "/o/{org}/api/v1/members", 201, { message: "Their first password is hunter2." }), access({ "members.invite": no("quota", quota) }));
  invite();
  await screen.findByText("All 5 free seats are taken: start paying for seats, below, to add someone.");
  expect(form()).toBeNull();
  expect(screen.getByText("Their first password is hunter2.")).toBeTruthy();
});

test("a refusal by the API the page didn't expect has the checks asked again", async () => {
  server.use(access());
  draw();
  await waitFor(() => expect(form()).toBeTruthy());
  server.use(
    answer("post", "/o/{org}/api/v1/members", 403, {
      type: "https://shutthegoatup.com/mayi/problems/standing",
      title: "Billing standing does not allow this",
      status: 403,
      detail: "It can only be read.",
      standing: { stage: "read_only" },
    }),
    access({ "members.invite": no("standing", { standing: { stage: "read_only" } }) }),
  );
  invite();
  await screen.findByText(/^Read only: behind on paying for seats/);
  expect(form()).toBeNull();
  expect(screen.getByRole("alert").textContent).toBe("It can only be read.");
});

test("a member past the free seats is offered only while what is paid for can change", async () => {
  server.use(access({ "seats.add": no("standing", { standing: { stage: "read_only" } }) }));
  draw();
  await screen.findByText(/^Read only: behind on paying for seats/);
  expect(form()).toBeNull();
});

test("one of the free seats is offered whatever is paid for", async () => {
  server.use(access({ "seats.add": no("standing", { standing: { stage: "read_only" } }) }));
  draw({ members: 3 });
  await waitFor(() => expect(form()).toBeTruthy());
});

test("a member who isn't an owner is offered none of it, and told nothing of paying", async () => {
  server.use(access({ "members.invite": no("rbac"), "members.change": no("rbac"), "members.remove": no("rbac") }));
  draw();
  await settled();
  expect(form()).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
  expect(screen.queryByText(/seats/)).toBeNull();
});

test("what has no answer isn't offered", async () => {
  const asked: Parameters<typeof access>[1] = [];
  server.use(access({ "members.invite": noAnswer, "members.change": noAnswer, "members.remove": noAnswer }, asked));
  draw();
  await settled();
  await waitFor(() => expect(asked.length).toBeGreaterThan(0));
  expect(form()).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
});

test("while locked an owner still takes people out, and changes nothing else", async () => {
  const locked = no("standing", { standing: { stage: "locked" } });
  server.use(access({ "members.invite": locked, "members.change": locked, "seats.add": locked }));
  draw();
  expect(await screen.findByRole("button", { name: "Remove" })).toBeTruthy();
  expect(screen.getAllByRole("button")).toHaveLength(1);
  expect(screen.getByText(/^Locked: too far behind/)).toBeTruthy();
});
