import { type FormEvent, type ReactNode, useEffect, useState } from "react";
import { defineMessage, defineMessages, useIntl } from "react-intl";
import type { components } from "@/api";
import { $api, bodiless } from "@/client";
import { ActionButton, Eyebrow, Failed, Meta, Pill, Section, stop, type Tone, useRefresh } from "@/components/app";
import { Input } from "@/components/ui/input";

// The page for whoever runs the server: every organisation's standing for paying for its
// seats, and what they can change of it. The server refuses each call to anyone else.

type OperatorOrg = components["schemas"]["OperatorOrg"];
type Block = components["schemas"]["SeatWaiver"]["lifts"][number];

const m = defineMessages({
  title: { defaultMessage: "Running this server", id: "Bt8KSK", description: "Heading of the operator page, for whoever runs the Prospector server" },
  tab: { defaultMessage: "Running this server · Prospector", id: "l0UqzY", description: "The browser tab's title on the operator page" },
  hint: {
    defaultMessage: "Each organisation's standing for paying for its seats, worked out now from its terms, what it owes and its waivers.",
    id: "5MtNaB",
    description: "Under the operator page's heading",
  },
  none: { defaultMessage: "No organisations yet.", id: "7pywkW", description: "On the operator page when the server has no organisations" },
  more: { defaultMessage: "More organisations", id: "dh8ulD", description: "Button: loads the next page of organisations on the operator page" },
  noCard: { defaultMessage: "No card on file", id: "MRVUbY", description: "On the operator page: Stripe has no card to charge for this organisation" },
  card: { defaultMessage: "Card on file", id: "GX6iFO", description: "On the operator page: Stripe has a card to charge for this organisation" },
  terms: { defaultMessage: "Terms", id: "sxwt7D", description: "Heading of the part of an organisation's card about its terms for paying" },
  defaultTerms: { defaultMessage: "The server's default terms.", id: "J2m8Tm", description: "On the operator page: the organisation has no terms of its own" },
  ownTerms: { defaultMessage: "Its own terms.", id: "Qu6SPg", description: "On the operator page: the organisation has terms of its own" },
  readOnlyDays: {
    defaultMessage: "Days to read-only",
    id: "3jk/9A",
    description: "Label: days after an invoice falls due before the organisation can only be read",
  },
  lockedDays: { defaultMessage: "Days to locked", id: "mHXCXJ", description: "Label: days after an invoice falls due before the organisation can't be opened" },
  neverHint: { defaultMessage: "0 is never.", id: "bd/E9K", description: "Under the terms' fields on the operator page" },
  saveTerms: { defaultMessage: "Save terms", id: "ksUpU2", description: "Button: saves an organisation's own terms" },
  clearTerms: { defaultMessage: "Back to the default", id: "4yhn52", description: "Button: puts an organisation back on the server's default terms" },
  waivers: { defaultMessage: "Waivers", id: "CV9SAn", description: "Heading of the part of an organisation's card about waivers of its terms" },
  noWaivers: { defaultMessage: "No waivers in force.", id: "45+pKI", description: "On the operator page: the organisation has no waivers" },
  end: { defaultMessage: "End now", id: "BWfi4i", description: "Button: ends a waiver before its day" },
  until: { defaultMessage: "Until", id: "kdbh5O", description: "Label: the day a new waiver stops" },
  reason: { defaultMessage: "Reason", id: "N3lGnk", description: "Label: why a waiver is granted" },
  lifts: { defaultMessage: "Lifts", id: "30GCMX", description: "Label: what a new waiver lifts" },
  liftsAll: {
    defaultMessage: "Everything: it can be changed, opened and billed",
    id: "BNxm82",
    description: "Option: a waiver that lifts read-only and the lock",
  },
  liftsLock: {
    defaultMessage: "The lock only: it can be opened and is billed, but not changed",
    id: "JESHYs",
    description: "Option: a waiver that lifts only the lock, so the organisation can be read and Stripe collects again",
  },
  grant: { defaultMessage: "Grant a waiver", id: "KUNgFu", description: "Button: grants a waiver of an organisation's terms" },
  owed: { defaultMessage: "What it owes", id: "6c2/ld", description: "Heading of the part of an organisation's card about its unpaid invoices" },
  ask: { defaultMessage: "Ask Stripe what it owes", id: "4Zq2VT", description: "Button: lists an organisation's unpaid invoices from Stripe" },
  nothingOwed: { defaultMessage: "Stripe says nothing is owed.", id: "yrOmlq", description: "On the operator page: the organisation has no unpaid invoices" },
  reference: {
    defaultMessage: "Reference",
    id: "NX4rnI",
    description: "Label: a transfer's or cheque's reference, when recording an invoice paid outside Stripe",
  },
  recordPaid: { defaultMessage: "Record as paid", id: "W9aNT1", description: "Button: records an invoice as paid outside Stripe" },
  stageActive: { defaultMessage: "Active", id: "HPKY8V", description: "An organisation's standing on the operator page: nothing is held back" },
  stageGrace: {
    defaultMessage: "Behind on paying",
    id: "qju6Kf",
    description: "An organisation's standing on the operator page: owing, nothing held back yet",
  },
  stageReadOnly: { defaultMessage: "Read only", id: "rtIRbR", description: "An organisation's standing on the operator page: nothing can be changed" },
  stageLocked: { defaultMessage: "Locked", id: "xSetBB", description: "An organisation's standing on the operator page: nothing can be opened" },
  stageNoPlan: {
    defaultMessage: "No plan",
    id: "kr2S4x",
    description: "An organisation's standing on the operator page: past its free seats with no subscription Stripe bills",
  },
});

const v = {
  members: defineMessage<{ members: number; free: number }>({
    defaultMessage: "{members, plural, one {# member} other {# members}}, {free} free",
    id: "HrtYH2",
    description: "On the operator page: how many members an organisation has, and how many are free",
  }),
  next: defineMessage<{ date: string }>({
    defaultMessage: "Next stage on {date}",
    id: "1xDr9B",
    description: "On the operator page: when the organisation's standing next changes if nothing is paid",
  }),
  unpaid: defineMessage<{ date: string }>({
    defaultMessage: "Owing since {date}",
    id: "LTHu9w",
    description: "On the operator page: when the oldest invoice the organisation still owes fell due",
  }),
  termsAre: defineMessage<{ readOnly: number; locked: number }>({
    defaultMessage: "Read-only after {readOnly} days, locked after {locked} days; 0 is never.",
    id: "VlorYQ",
    description: "On the operator page: an organisation's terms",
  }),
  waiver: defineMessage<{ lifts: string; date: string; by: string; reason: string }>({
    defaultMessage: "Lifts {lifts} until {date}, granted by {by}: {reason}",
    id: "EVhAfg",
    description: "One waiver on the operator page. {lifts} is what it lifts, {by} who granted it",
  }),
  invoice: defineMessage<{ id: string; amount: string; date: string }>({
    defaultMessage: "{id}: {amount}, due {date}",
    id: "d/RxaA",
    description: "One unpaid invoice on the operator page",
  }),
  orgTitle: defineMessage<{ name: string; slug: string }>({
    defaultMessage: "{name} ({slug})",
    id: "wnbH6F",
    description: "Heading of one organisation's card on the operator page. {slug} is its short name in addresses",
  }),
  stageWaived: defineMessage<{ stage: string }>({
    defaultMessage: "{stage} · waived",
    id: "f1r0MK",
    description: "An organisation's standing on the operator page when a waiver lifts what it would block",
  }),
  orgLabel: defineMessage<{ name: string }>({
    defaultMessage: "{name}'s terms, waivers and what it owes",
    id: "lfwNPa",
    description: "The accessible name of one organisation's card on the operator page",
  }),
};

const blocks = defineMessages({
  writes: { defaultMessage: "writes", id: "mTOytr", description: "What a waiver lifts, in a list: the block on changing anything" },
  entitlement: { defaultMessage: "opening it", id: "JXD41p", description: "What a waiver lifts, in a list: the block on opening the organisation at all" },
  change: { defaultMessage: "more seats", id: "bmtGQk", description: "What a waiver lifts, in a list: the block on paying for more seats" },
  billing: { defaultMessage: "billing", id: "UkOh0K", description: "What a waiver lifts, in a list: the pause on Stripe collecting" },
}) satisfies Record<Block, unknown>;

const stages: Record<string, { label: (typeof m)[keyof typeof m]; tone: Tone }> = {
  active: { label: m.stageActive, tone: "ok" },
  grace: { label: m.stageGrace, tone: "warn" },
  read_only: { label: m.stageReadOnly, tone: "stop" },
  locked: { label: m.stageLocked, tone: "stop" },
  no_plan: { label: m.stageNoPlan, tone: "stop" },
};

const day = (intl: ReturnType<typeof useIntl>, at: string) => intl.formatDate(at, { day: "numeric", month: "long", year: "numeric" });

export function OperatorPage() {
  const intl = useIntl();
  const say = intl.formatMessage;
  const [cursor, setCursor] = useState<string | undefined>();
  const list = $api.useQuery("get", "/api/v1/operator/orgs", { params: { query: { cursor } } });
  useEffect(() => {
    document.title = say(m.tab);
  }, [say]);
  const orgs = list.data?.items ?? [];
  return (
    <main id="content" className="mx-auto flex max-w-4xl flex-col gap-5 px-4 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-heading text-4xl font-bold tracking-tight">
          {say(m.title)}
          <span className="text-coral">{stop}</span>
        </h1>
        <Meta>{say(m.hint)}</Meta>
      </header>
      <Failed errors={[list.error]} />
      {list.data && orgs.length === 0 && <p className="text-sm">{say(m.none)}</p>}
      {orgs.map((o) => (
        <Org key={o.id} o={o} />
      ))}
      {list.data?.next_cursor && (
        <ActionButton quiet size="sm" className="self-start" onClick={() => setCursor(list.data?.next_cursor)}>
          {say(m.more)}
        </ActionButton>
      )}
    </main>
  );
}

function Org({ o }: { o: OperatorOrg }) {
  const intl = useIntl();
  const say = intl.formatMessage;
  const stage = stages[o.standing.stage] ?? { label: m.stageActive, tone: "ok" as const };
  const waived = o.waivers.length > 0 && o.standing.blocks.length === 0 && o.standing.stage !== "active" && o.standing.stage !== "grace";
  return (
    <section aria-label={say(v.orgLabel, { name: o.name })}>
      <Section title={say(v.orgTitle, { name: o.name, slug: o.slug })}>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
          <Pill tone={stage.tone}>{waived ? say(v.stageWaived, { stage: say(stage.label) }) : say(stage.label)}</Pill>
          <span>{say(v.members, { members: o.members, free: o.free })}</span>
          {o.unpaid_since && <span>{say(v.unpaid, { date: day(intl, o.unpaid_since) })}</span>}
          {o.standing.next && <span>{say(v.next, { date: day(intl, o.standing.next) })}</span>}
          {o.paying && <span>{say(o.has_card ? m.card : m.noCard)}</span>}
        </div>
        <Terms o={o} />
        <Waivers o={o} />
        {o.has_billing && <Owed o={o} />}
      </Section>
    </section>
  );
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-2 border-t border-border pt-3">
      <h2 className="text-sm font-semibold">{title}</h2>
      {children}
    </div>
  );
}

function Labelled({ label, children }: { label: string; children: ReactNode }) {
  return (
    <label className="flex flex-col gap-1">
      <Eyebrow>{label}</Eyebrow>
      {children}
    </label>
  );
}

const path = (o: OperatorOrg) => ({ params: { path: { id: o.id } } });

function Terms({ o }: { o: OperatorOrg }) {
  const say = useIntl().formatMessage;
  const refresh = useRefresh();
  const set = $api.useMutation("put", "/api/v1/operator/orgs/{id}/terms", { onSuccess: refresh });
  const clear = $api.useMutation("delete", "/api/v1/operator/orgs/{id}/terms", { onSuccess: refresh });
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    set.mutate({ ...path(o), body: { read_only_days: Number(f.get("read_only_days")), locked_days: Number(f.get("locked_days")) } });
  };
  return (
    <Part title={say(m.terms)}>
      <p className="text-sm">
        {say(o.terms.default ? m.defaultTerms : m.ownTerms)} {say(v.termsAre, { readOnly: o.terms.read_only_days, locked: o.terms.locked_days })}
      </p>
      <form onSubmit={submit} className="flex flex-wrap items-end gap-3">
        <Labelled label={say(m.readOnlyDays)}>
          <Input name="read_only_days" type="number" min={0} max={3650} required defaultValue={o.terms.read_only_days} className="w-32" />
        </Labelled>
        <Labelled label={say(m.lockedDays)}>
          <Input name="locked_days" type="number" min={0} max={3650} required defaultValue={o.terms.locked_days} className="w-32" />
        </Labelled>
        <ActionButton type="submit" size="sm" disabled={set.isPending}>
          {say(m.saveTerms)}
        </ActionButton>
        {!o.terms.default && (
          <ActionButton type="button" quiet size="sm" disabled={clear.isPending} onClick={() => clear.mutate({ ...path(o), headers: bodiless })}>
            {say(m.clearTerms)}
          </ActionButton>
        )}
      </form>
      <Meta>{say(m.neverHint)}</Meta>
      <Failed errors={[set.error, clear.error]} />
    </Part>
  );
}

function Waivers({ o }: { o: OperatorOrg }) {
  const intl = useIntl();
  const say = intl.formatMessage;
  const refresh = useRefresh();
  const grant = $api.useMutation("post", "/api/v1/operator/orgs/{id}/waivers", { onSuccess: refresh });
  const end = $api.useMutation("delete", "/api/v1/operator/orgs/{id}/waivers/{waiver}", { onSuccess: refresh });
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const until = new Date(`${String(f.get("until"))}T23:59:59`).toISOString();
    const lifts: Block[] = f.get("lifts") === "lock" ? ["entitlement", "billing"] : ["writes", "entitlement", "change", "billing"];
    grant.mutate({ ...path(o), body: { lifts, until, reason: String(f.get("reason") ?? "").trim() } });
  };
  const liftsSaid = (lifts: Block[]) => {
    if (lifts.length === 4) return say(m.liftsAll);
    if (lifts.length === 2 && lifts.includes("entitlement") && lifts.includes("billing")) return say(m.liftsLock);
    return intl.formatList(lifts.map((b) => say(blocks[b])));
  };
  return (
    <Part title={say(m.waivers)}>
      {o.waivers.length === 0 && <p className="text-sm">{say(m.noWaivers)}</p>}
      <ul className="flex flex-col gap-2">
        {o.waivers.map((w) => (
          <li key={w.id} className="flex flex-wrap items-center gap-3 text-sm">
            <span>{say(v.waiver, { lifts: liftsSaid(w.lifts), date: day(intl, w.until), by: w.granted_by, reason: w.reason })}</span>
            <ActionButton
              quiet
              size="sm"
              disabled={end.isPending}
              onClick={() => end.mutate({ params: { path: { id: o.id, waiver: w.id } }, headers: bodiless })}
            >
              {say(m.end)}
            </ActionButton>
          </li>
        ))}
      </ul>
      <form onSubmit={submit} className="flex flex-wrap items-end gap-3">
        <Labelled label={say(m.lifts)}>
          <select name="lifts" defaultValue="all" className="h-10 rounded-lg border border-input bg-muted px-3 text-sm">
            <option value="all">{say(m.liftsAll)}</option>
            <option value="lock">{say(m.liftsLock)}</option>
          </select>
        </Labelled>
        <Labelled label={say(m.until)}>
          <Input name="until" type="date" required className="w-44" />
        </Labelled>
        <Labelled label={say(m.reason)}>
          <Input name="reason" required maxLength={500} className="w-64" />
        </Labelled>
        <ActionButton type="submit" size="sm" disabled={grant.isPending}>
          {say(m.grant)}
        </ActionButton>
      </form>
      <Failed errors={[grant.error, end.error]} />
    </Part>
  );
}

function Owed({ o }: { o: OperatorOrg }) {
  const intl = useIntl();
  const say = intl.formatMessage;
  const [asked, setAsked] = useState(false);
  const invoices = $api.useQuery("get", "/api/v1/operator/orgs/{id}/invoices", path(o), { enabled: asked });
  const refresh = useRefresh();
  const record = $api.useMutation("post", "/api/v1/operator/orgs/{id}/invoices/{invoice}/paid", { onSuccess: refresh });
  const submit = (invoice: string) => (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const reference = String(new FormData(e.currentTarget).get("reference") ?? "").trim();
    record.mutate({ params: { path: { id: o.id, invoice } }, body: { reference } });
  };
  const items = invoices.data?.items;
  return (
    <Part title={say(m.owed)}>
      {!asked && (
        <ActionButton quiet size="sm" className="self-start" onClick={() => setAsked(true)}>
          {say(m.ask)}
        </ActionButton>
      )}
      {items && items.length === 0 && <p className="text-sm">{say(m.nothingOwed)}</p>}
      {items?.map((inv) => (
        <form key={inv.id} onSubmit={submit(inv.id)} className="flex flex-wrap items-end gap-3 text-sm">
          <span className="pb-2.5">
            {say(v.invoice, {
              id: inv.id,
              amount: intl.formatNumber(inv.amount / 100, { style: "currency", currency: inv.currency.toUpperCase() }),
              date: inv.due ? day(intl, inv.due) : "",
            })}
          </span>
          <Labelled label={say(m.reference)}>
            <Input name="reference" required maxLength={200} className="w-56" />
          </Labelled>
          <ActionButton type="submit" size="sm" disabled={record.isPending}>
            {say(m.recordPaid)}
          </ActionButton>
        </form>
      ))}
      <Failed errors={[invoices.error, record.error]} />
    </Part>
  );
}
