import { Link } from "@tanstack/react-router";
import { type MessageDescriptor, defineMessage, defineMessages, useIntl } from "react-intl";
import type { components } from "@/api";
import { $api, bodiless } from "@/client";
import { ActionButton, Failed, Meta, Section, useRefresh } from "@/components/app";
import { MayI } from "@/mayi";
import { useSession } from "@/session";

// What the organisation pays this server's host for its members, which Stripe charges.
// Not a customer's subscription, which is the organisation's own record of a contract.

type Seats = components["schemas"]["Seats"];

const m = defineMessages({
  seats: { defaultMessage: "Seats", id: "gg+RkT", description: "Heading of the settings section about paying for members past the free ones" },
  addCardFirst: {
    defaultMessage: "Past the free members, the first invoice is charged as you start, so add a card first.",
    id: "2Ykzf6",
    description: "In the Seats section, under the buttons to add a card and start paying",
  },
  addCard: { defaultMessage: "Add a card", id: "wHuyCZ", description: "Button: opens Stripe's page to put a card on file for the seats" },
  changeCard: { defaultMessage: "Change the card", id: "04o7SA", description: "Button: opens Stripe's page to change the card the seats are charged to" },
  start: { defaultMessage: "Start paying for seats", id: "w5bCii", description: "Button: subscribes the organisation to paid seats through Stripe" },
  manage: { defaultMessage: "Manage billing", id: "RAVDHH", description: "Button: opens Stripe's page of invoices, the card and cancelling" },
  pay: { defaultMessage: "Pay what is owed", id: "wAXNiz", description: "Link to Stripe's page to pay the oldest invoice the seats owe" },
  noCard: {
    defaultMessage: "No card on file: add one so your next invoice can be paid.",
    id: "9zsBDc",
    description: "Shown to owners while the organisation pays for seats past the free ones and has no card for Stripe to charge",
  },
  noPlan: {
    defaultMessage: "The subscription for seats has ended, so nothing here can be changed until an owner starts paying again.",
    id: "RaTcNT",
    description: "Shown to owners when the organisation is past its free members and its subscription is no longer billed",
  },
  inSettings: {
    defaultMessage: "Seats in Settings",
    id: "DENczy",
    description: "Link from the notice about paying for seats to the Seats section of Settings",
  },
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
  overFree: defineMessage<{ members: number; free: number }>({
    defaultMessage: "{members, plural, one {# member} other {# members}}, past the {free} free: start paying for seats so that more can join.",
    id: "rFG6OB",
    description: "Shown to owners of an organisation with more members than are free that doesn't pay for seats",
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
  owed: defineMessage<{ date: string }>({
    defaultMessage: "An invoice has been owed since {date}.",
    id: "8g86Bs",
    description: "In the Seats section: the oldest invoice for seats still unpaid fell due that day",
  }),
  grace: defineMessage<{ date: string }>({
    defaultMessage: "Behind on paying for seats: from {date}, nothing here can be changed until it is paid.",
    id: "zvRLDs",
    description: "Shown to owners when an invoice for seats is overdue. {date} is when the organisation becomes read-only",
  }),
  readOnly: defineMessage({
    defaultMessage: "Read only: behind on paying for seats, so nothing here can be changed, and no seats added, until an owner pays.",
    id: "Knr1Wb",
    description: "Shown to owners when the organisation is too far behind on paying for seats to change anything",
  }),
  taken: defineMessage<{ free: number }>({
    defaultMessage: "{free, plural, one {The # free seat is} other {All # free seats are}} taken: start paying for seats, below, to add someone.",
    id: "MCtB3t",
    description: "In place of the form to add someone to the team, when the organisation has as many members as are free",
  }),
  locked: defineMessage({
    defaultMessage: "Locked: too far behind on paying for seats to be opened, and nothing more is billed meanwhile. An owner can pay, or take its data out.",
    id: "o+yYao",
    description: "Shown to owners when the organisation is so far behind on paying that nothing in it can be opened",
  }),
};

// notices are what a standing that stops something says of itself, by its stage.
const notices: Record<string, MessageDescriptor> = { locked: v.locked, read_only: v.readOnly, no_plan: m.noPlan };

// Behind is why something isn't offered while the organisation is behind on its seats.
export function Behind({ stage }: { stage: string }) {
  const say = useIntl().formatMessage;
  const notice: MessageDescriptor = notices[stage] ?? v.readOnly;
  return <p className="text-sm">{say(notice)}</p>;
}

// SeatsTaken is why no one can be added until the organisation pays for more seats.
export function SeatsTaken({ free }: { free: number }) {
  const say = useIntl().formatMessage;
  return <p className="text-sm">{say(v.taken, { free })}</p>;
}

type Notice = { message: MessageDescriptor; values?: Record<string, string | number> };

// useNotice is the one thing an owner most needs to hear about the seats, if anything.
function useNotice(s: Seats | undefined): Notice | undefined {
  const intl = useIntl();
  if (!s?.charged) return undefined;
  const day = (at: string) => intl.formatDate(at, { day: "numeric", month: "long", year: "numeric" });
  const message = notices[s.standing.stage];
  if (message) return { message };
  if (s.standing.stage === "grace" && s.standing.next) return { message: v.grace, values: { date: day(s.standing.next) } };
  if (!s.paying && s.members > s.free) return { message: v.overFree, values: { members: s.members, free: s.free } };
  if (s.paying && s.subscription && s.subscription.quantity > s.free && !s.has_card) return { message: m.noCard };
  return undefined;
}

// SeatsBanner is the notice above every page, for an owner, with the way to Settings.
export function SeatsBanner() {
  const say = useIntl().formatMessage;
  const { org } = useSession();
  const seats = $api.useQuery("get", "/o/{org}/api/v1/seats", { params: { path: { org } } });
  const notice = useNotice(seats.data);
  if (!notice) return null;
  return (
    <p role="status" className="panel mb-6 flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-3 text-sm">
      <span>{say(notice.message, notice.values)}</span>
      <Link to="/o/$org/settings" params={{ org }} className="font-semibold underline">
        {say(m.inSettings)}
      </Link>
    </p>
  );
}

const goTo = (page: { url: string }) => window.location.assign(page.url);

export function Seats() {
  const intl = useIntl();
  const say = intl.formatMessage;
  const { org } = useSession();
  const refresh = useRefresh();
  // Fresh: an owner back from Stripe's pages sees what they did there.
  const seats = $api.useQuery("get", "/o/{org}/api/v1/seats", { params: { path: { org }, query: { fresh: true } } });
  const start = $api.useMutation("post", "/o/{org}/api/v1/seats/subscription", { onSuccess: refresh });
  const card = $api.useMutation("post", "/o/{org}/api/v1/seats/card", { onSuccess: goTo });
  const billing = $api.useMutation("post", "/o/{org}/api/v1/seats/billing", { onSuccess: goTo });
  const s = seats.data;
  const notice = useNotice(s);
  // Held back until the server says it charges, so a server that doesn't never shows it.
  if (!s?.charged) return null;
  const sub = s.paying ? s.subscription : undefined;
  const day = (at: string) => intl.formatDate(at, { day: "numeric", month: "long", year: "numeric" });
  const busy = start.isPending || card.isPending || billing.isPending;
  const path = { params: { path: { org } }, headers: bodiless };
  const cardButton = (
    <ActionButton quiet size="sm" disabled={busy} onClick={() => card.mutate(path)}>
      {say(s.has_card ? m.changeCard : m.addCard)}
    </ActionButton>
  );
  return (
    <Section title={say(m.seats)} hint={say(v.seatsHint, { free: s.free })}>
      {notice && <p className="text-sm font-semibold">{say(notice.message, notice.values)}</p>}
      <p className="text-sm">{say(v.members, { members: s.members })}</p>
      {!sub && (
        <>
          {s.members <= s.free && <p className="text-sm">{say(v.notPaying, { free: s.free })}</p>}
          <div className="flex flex-wrap items-center gap-3">
            {cardButton}
            <MayI do="seats.start">
              <ActionButton size="sm" disabled={busy} onClick={() => start.mutate(path)}>
                {say(m.start)}
              </ActionButton>
            </MayI>
          </div>
          <Meta>{say(m.addCardFirst)}</Meta>
        </>
      )}
      {sub && (
        <>
          <p className="text-sm">{say(v.paying, { quantity: sub.quantity })}</p>
          {sub.period_end && <Meta>{say(sub.cancel_at_period_end ? v.ends : v.renews, { date: day(sub.period_end) })}</Meta>}
          {s.unpaid_since && <p className="text-sm">{say(v.owed, { date: day(s.unpaid_since) })}</p>}
          <div className="flex flex-wrap items-center gap-3">
            {sub.pay_url && (
              <a className="text-sm font-semibold underline" href={sub.pay_url}>
                {say(m.pay)}
              </a>
            )}
            {cardButton}
            <ActionButton quiet size="sm" disabled={busy} onClick={() => billing.mutate(path)}>
              {say(m.manage)}
            </ActionButton>
          </div>
        </>
      )}
      <Failed errors={[start.error, card.error, billing.error]} />
    </Section>
  );
}
