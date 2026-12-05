import { useCallback, useState } from "react";
import { defineMessage, defineMessages, useIntl } from "react-intl";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { $api, fetchClient } from "@/client";
import { Failed, Meta, PageHead } from "@/components/app";
import { statusNames } from "@/components/app/agreement-status";
import { SignForm, type Signed } from "@/components/app/signing";
import { Loading, Text } from "@/components/app/skeleton";
import { useSession } from "@/session";

// A member signing their own place on an agreement, signed in: the same document and
// form an outside signer sees, through the organisation's API, which only the member
// the place is for may use, and never with a key.

const m = defineMessages({
  title: { defaultMessage: "Sign an agreement", id: "i/T0/u", description: "Title of the page a member signs an agreement on" },
  notYours: {
    defaultMessage: "You aren't one of this agreement's signers.",
    id: "6lxtYI",
    description: "On the signing page, to a member who has no place on the agreement",
  },
  notYourTurn: {
    defaultMessage: "It isn't your turn to sign yet: you're emailed when it is.",
    id: "iXOpD6",
    description: "On the signing page, to a member whose turn to sign hasn't come",
  },
  done: {
    defaultMessage: "Nothing to sign here now. Where it stands is on the company's page.",
    id: "O6EDXk",
    description: "On the signing page of an agreement the member has signed, or that ended",
  },
  back: { defaultMessage: "To the company", id: "bkV332", description: "Link from the signing page back to the agreement's company" },
});

const v = {
  status: defineMessage<{ company: string; status: string }>({
    defaultMessage: "{company} · {status}",
    id: "f9JBqH",
    description: "Under the title of the page a member signs on. {company} is the agreement's company, {status} where it stands",
  }),
};

export function SignPage() {
  const say = useIntl().formatMessage;
  const { org } = useSession();
  const { id } = useParams({ from: "/o/$org/agreements/$id/sign" });
  const navigate = useNavigate();
  const path = { params: { path: { org, id } } };
  const agreement = $api.useQuery("get", "/o/{org}/api/v1/agreements/{id}", path);
  const fields = $api.useQuery("get", "/o/{org}/api/v1/agreements/{id}/fields", { params: { path: { org, id }, query: { limit: 200 } } });
  const recipients = $api.useQuery("get", "/o/{org}/api/v1/agreements/{id}/recipients", { params: { path: { org, id }, query: { limit: 200 } } });
  const sign = $api.useMutation("post", "/o/{org}/api/v1/agreements/{id}/sign");
  const decline = $api.useMutation("post", "/o/{org}/api/v1/agreements/{id}/decline");
  const [error, setError] = useState("");
  const load = useCallback(
    async () => (await fetchClient.GET("/o/{org}/api/v1/agreements/{id}/document", { params: { path: { org, id } }, parseAs: "arrayBuffer" })).data,
    [org, id],
  );

  const a = agreement.data;
  const done = () => a && navigate({ to: "/o/$org/companies/$id", params: { org, id: a.company_id } });
  const failed = (e: { detail?: string }) => setError(e.detail ?? "");
  const head = (
    <PageHead title={say(m.title)}>
      <Meta>
        <Text value={a && say(v.status, { company: a.company, status: say(statusNames[a.status]) })} w="28ch" />
      </Meta>
    </PageHead>
  );
  if (agreement.error) {
    return (
      <>
        {head}
        <Failed errors={[agreement.error]} />
      </>
    );
  }
  if (!a || !fields.data || !recipients.data) {
    return (
      <Loading busy>
        {head}
        <Failed errors={[fields.error, recipients.error]} />
      </Loading>
    );
  }
  const me = recipients.data.items.find((r) => r.id === a.my_recipient);
  const back = (
    <Link to="/o/$org/companies/$id" params={{ org, id: a.company_id }} className="font-mono text-xs text-mark underline">
      {say(m.back)}
    </Link>
  );
  if (!me) {
    return (
      <>
        {head}
        <Meta>{say(m.notYours)}</Meta>
        {back}
      </>
    );
  }
  if (!a.my_turn) {
    return (
      <>
        {head}
        <Meta>{say(me.status === "waiting" && a.status === "sent" ? m.notYourTurn : m.done)}</Meta>
        {back}
      </>
    );
  }
  const places = fields.data.items
    .filter((f) => f.recipient_id === me.id)
    .map(({ id: fieldId, page, kind, label, x, y, w, h }) => ({ id: fieldId, page, kind, label: label ?? "", x, y, w, h }));
  // As wide as the document's pages, so the message and the form line up with them; the
  // heading stays as wide as while it loads.
  return (
    <>
      {head}
      <div className="flex max-w-3xl flex-col gap-4">
        {a.message && <blockquote className="whitespace-pre-wrap rounded-lg bg-muted px-3 py-2 text-sm">{a.message}</blockquote>}
        <SignForm
          places={places}
          load={load}
          sentName={me.name}
          consent={a.consent}
          busy={sign.isPending || decline.isPending}
          error={error}
          onSign={(x: Signed) => sign.mutate({ ...path, body: { typed_name: x.typed, consent: true, values: x.values } }, { onSuccess: done, onError: failed })}
          onDecline={(reason) => decline.mutate({ ...path, body: { reason } }, { onSuccess: done, onError: failed })}
        />
      </div>
    </>
  );
}
