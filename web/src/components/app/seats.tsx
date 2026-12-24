import { defineMessage, defineMessages, useIntl } from "react-intl";
import type { components } from "@/api";
import { $api, bodiless } from "@/client";
import { ActionButton, Failed, Meta, Section, useRefresh } from "@/components/app";
import { useSession } from "@/session";

// What the organisation pays this server's host for its members, which Stripe charges.
// Not a customer's subscription, which is the organisation's own record of a contract.

type SeatSubscription = components["schemas"]["SeatSubscription"];

const m = defineMessages({
  seats: { defaultMessage: "Seats", id: "gg+RkT", description: "Heading of the settings section about paying for members past the free ones" },
  addCardFirst: {
    defaultMessage: "Past the free members, the first invoice is charged as you start, so add a card first.",
    id: "2Ykzf6",
    description: "In the Seats section, under the buttons to add a card and start paying",
  },
  addCard: { defaultMessage: "Add a card", id: "wHuyCZ", description: "Button: opens Stripe's page to put a card on file for the seats" },
  changeCard: {
    defaultMessage: "Change the card",
    id: "04o7SA",
    description: "Button: opens Stripe's page to change the card the seats are charged to",
  },
  start: { defaultMessage: "Start paying for seats", id: "w5bCii", description: "Button: subscribes the organisation to paid seats through Stripe" },
  manage: { defaultMessage: "Manage billing", id: "RAVDHH", description: "Button: opens Stripe's page of invoices, the card and cancelling" },
  retrying: {
    defaultMessage: "Stripe couldn't take the last payment and is trying again. Change the card if it has expired.",
    id: "op4CZM",
    description: "In the Seats section, when a renewal's payment failed and Stripe is retrying it",
  },
  firstInvoice: {
    defaultMessage: "Waiting on the first invoice: no one else can join until it is paid.",
    id: "Me76TB",
    description: "In the Seats section, when the subscription has started but its first invoice isn't paid",
  },
  pay: { defaultMessage: "Pay the first invoice", id: "FZDKHV", description: "Link to Stripe's page to pay the seats' first invoice" },
  unpaid: {
    defaultMessage: "The seats aren't paid for, so no one else can join. Pay what is owed under Manage billing.",
    id: "opltMH",
    description: "In the Seats section, when Stripe stopped trying to take a payment, or paused the subscription",
  },
});

const readOnly = defineMessage<{ free: number }>({
  defaultMessage:
    "Read only: the seats past the free ones aren't paid for, so nothing here can be changed until an owner pays, or takes members out until there are {free}.",
  id: "rVE2BI",
  description: "In the Seats section, when the organisation is over its free members and its subscription no longer pays",
});

const v = {
  seatsHint: defineMessage<{ free: number }>({
    defaultMessage:
      "The first {free, plural, one {# member is} other {# members are}} free; each one after is a paid seat, charged by Stripe to a card on file.",
    id: "sAd9bT",
    description: "Under the Seats heading. {free} is how many members are free",
  }),
  members: defineMessage<{ members: number }>({
    defaultMessage: "{members, plural, one {# member} other {# members}} now.",
    id: "BTVb1D",
    description: "In the Seats section: how many members the organisation has",
  }),
  notPaying: defineMessage<{ free: number }>({
    defaultMessage: "Not paying for seats, so up to {free, plural, one {# member} other {# members}} can join.",
    id: "7zrGxE",
    description: "In the Seats section, before the organisation pays. {free} is how many members are free",
  }),
  paying: defineMessage<{ quantity: number }>({
    defaultMessage: "Paying for {quantity, plural, one {# member} other {# members}}, the free ones among them.",
    id: "z4UhgM",
    description: "In the Seats section, while the organisation pays. {quantity} is how many members Stripe charges for",
  }),
  renews: defineMessage<{ date: string }>({
    defaultMessage: "Renews on {date}.",
    id: "L7/3yh",
    description: "In the Seats section: when the paid period renews. {date} is the day",
  }),
  ends: defineMessage<{ date: string }>({
    defaultMessage: "Ends on {date}, as asked. After then, members can join only up to the free ones.",
    id: "IdVKQM",
    description: "In the Seats section: the subscription was cancelled and ends that day",
  }),
};

const goTo = (page: { url: string }) => window.location.assign(page.url);

export function Seats() {
  const say = useIntl().formatMessage;
  const { org } = useSession();
  const refresh = useRefresh();
  const seats = $api.useQuery("get", "/o/{org}/api/v1/seats", { params: { path: { org } } });
  const start = $api.useMutation("post", "/o/{org}/api/v1/seats/subscription", { onSuccess: refresh });
  const card = $api.useMutation("post", "/o/{org}/api/v1/seats/card", { onSuccess: goTo });
  const billing = $api.useMutation("post", "/o/{org}/api/v1/seats/billing", { onSuccess: goTo });
  const s = seats.data;
  // Held back until the server says it charges, so a server that doesn't never shows it.
  if (!s?.charged) return null;
  const sub = s.subscription && !ended(s.subscription) ? s.subscription : undefined;
  const busy = start.isPending || card.isPending || billing.isPending;
  const path = { params: { path: { org } }, headers: bodiless };
  const cardButton = (
    <ActionButton quiet size="sm" disabled={busy} onClick={() => card.mutate(path)}>
      {say(s.has_card ? m.changeCard : m.addCard)}
    </ActionButton>
  );
  return (
    <Section title={say(m.seats)} hint={say(v.seatsHint, { free: s.free })}>
      {s.read_only && <p className="text-sm font-semibold">{say(readOnly, { free: s.free })}</p>}
      <p className="text-sm">{say(v.members, { members: s.members })}</p>
      {!sub && (
        <>
          <p className="text-sm">{say(v.notPaying, { free: s.free })}</p>
          <div className="flex flex-wrap items-center gap-3">
            {cardButton}
            <ActionButton size="sm" disabled={busy} onClick={() => start.mutate(path)}>
              {say(m.start)}
            </ActionButton>
          </div>
          <Meta>{say(m.addCardFirst)}</Meta>
        </>
      )}
      {sub && <Standing sub={sub} />}
      {sub && (
        <div className="flex flex-wrap items-center gap-3">
          {sub.status === "incomplete" && sub.pay_url && (
            <a className="text-sm font-semibold underline" href={sub.pay_url}>
              {say(m.pay)}
            </a>
          )}
          {cardButton}
          <ActionButton quiet size="sm" disabled={busy} onClick={() => billing.mutate(path)}>
            {say(m.manage)}
          </ActionButton>
        </div>
      )}
      <Failed errors={[start.error, card.error, billing.error]} />
    </Section>
  );
}

function ended(sub: SeatSubscription) {
  return sub.status === "canceled" || sub.status === "incomplete_expired";
}

function Standing({ sub }: { sub: SeatSubscription }) {
  const intl = useIntl();
  const say = intl.formatMessage;
  const date = sub.period_end ? intl.formatDate(sub.period_end, { day: "numeric", month: "long", year: "numeric" }) : "";
  switch (sub.status) {
    case "incomplete":
      return <p className="text-sm">{say(m.firstInvoice)}</p>;
    case "unpaid":
    case "paused":
      return <p className="text-sm">{say(m.unpaid)}</p>;
  }
  return (
    <>
      <p className="text-sm">{say(v.paying, { quantity: sub.quantity })}</p>
      {date && <Meta>{say(sub.cancel_at_period_end ? v.ends : v.renews, { date })}</Meta>}
      {sub.status === "past_due" && <p className="text-sm">{say(m.retrying)}</p>}
    </>
  );
}
