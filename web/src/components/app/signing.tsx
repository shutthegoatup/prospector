import { useState } from "react";
import { defineMessage, defineMessages, useIntl } from "react-intl";
import { ActionButton } from "@/components/app";
import { Document } from "@/components/app/document";
import { Problem } from "@/components/app/signed-out";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import type { Place } from "@/signer";

// Signing an agreement: the document with the signer's own places marked on it, what
// they fill in, their typed name, and their agreement to sign electronically.

const m = defineMessages({
  signature: {
    defaultMessage: "Your signature",
    id: "pkGcEM",
    description: "In a place on an agreement where the signer's typed name goes, before they type it",
  },
  initials: { defaultMessage: "Your initials", id: "XG6fzg", description: "In a place on an agreement where the signer's initials go" },
  name: { defaultMessage: "Your name", id: "dK7LZL", description: "In a place on an agreement where the signer's name goes, before they type it" },
  date: { defaultMessage: "The date you sign", id: "zWHRAU", description: "In a place on an agreement where the date of signing goes" },
  typeName: {
    defaultMessage: "Type your full name",
    id: "8dgNLd",
    description: "Label of the field where a signer types their name, which is their signature",
  },
  appears: { defaultMessage: "How it will appear", id: "sQ/a0B", description: "Above a preview of a signer's typed name as it will be drawn on the agreement" },
  sign: { defaultMessage: "Sign", id: "7XoRh8", description: "Button that signs an agreement" },
  declineOpen: { defaultMessage: "Decline…", id: "ZXR5we", description: "Button that opens the form to decline to sign an agreement" },
  reason: { defaultMessage: "Why, for whoever sent it (optional)", id: "EC9B0I", description: "Placeholder of the box for a reason to decline to sign" },
  reasonLabel: { defaultMessage: "Your reason for declining", id: "4jCk0i", description: "What a screen reader calls the box for a reason to decline to sign" },
  decline: { defaultMessage: "Decline to sign", id: "PQiQfm", description: "Button that declines to sign an agreement, ending it" },
  declineSure: {
    defaultMessage: "Decline to sign? It ends the agreement, and whoever sent it is told.",
    id: "Bmfgz8",
    description: "Asked before declining to sign an agreement",
  },
  nothingYet: {
    defaultMessage: "Nothing is signed until you press Sign. Declining ends it, and whoever sent it hears why.",
    id: "eOnzql",
    description: "At the foot of the panel a signer signs from",
  },
});

const places = defineMessage<{ n: number; pages: string }>({
  defaultMessage: "You have {n, plural, one {# place} other {# places}} to fill in, on page {pages}. Read every page: the whole document is below.",
  id: "v6K00+",
  description: "Above an agreement's pages, for its signer. {pages} is the page numbers, such as 1, 3",
});

const onPage = defineMessage<{ label: string; page: number }>({
  defaultMessage: "{label} · page {page}",
  id: "5geeom",
  description: "Label of something a signer fills in, with the page it is on",
});

export type Signed = { typed: string; values: { field: number; value: string }[] };

// SignForm is the document, the signer's places on it, and the panel they sign from.
export function SignForm({
  places: mine,
  load,
  sentName,
  consent,
  busy,
  error,
  onSign,
  onDecline,
}: {
  places: Place[];
  load: () => Promise<ArrayBuffer | undefined>;
  sentName: string;
  consent: string;
  busy: boolean;
  error: string;
  onSign: (s: Signed) => void;
  onDecline: (reason: string) => void;
}) {
  const intl = useIntl();
  const say = intl.formatMessage;
  // Empty: typing their name is the signature, so the signer types it. The name it was
  // sent to is only a hint.
  const [typed, setTyped] = useState("");
  const [agreed, setAgreed] = useState(false);
  const [values, setValues] = useState<Record<number, string>>({});
  const [declining, setDeclining] = useState(false);
  const [reason, setReason] = useState("");
  // oxlint-disable-next-line unicorn/no-array-sort -- the array just made, which nothing else holds; toSorted needs ES2023
  const pages = [...new Set(mine.map((p) => p.page))].sort((a, b) => a - b);
  const asked = mine.filter((p) => p.kind === "text" || p.kind === "tick");
  // What a place shows while the signer fills it in; the server draws the real thing.
  const standIn = (p: Place) => {
    switch (p.kind) {
      case "signature":
        return typed || say(m.signature);
      case "name":
        return typed || say(m.name);
      case "initials":
        return say(m.initials);
      case "date":
        return say(m.date);
      case "tick":
        return values[p.id] ? "✓" : "";
    }
    return values[p.id] || p.label;
  };
  return (
    <>
      <p className="text-sm text-muted-foreground">{say(places, { n: mine.length, pages: intl.formatList(pages.map(String), { type: "unit" }) })}</p>
      <Document
        load={load}
        over={(page) =>
          mine
            .filter((p) => p.page === page)
            .map((p) => (
              <div
                key={p.id}
                className="absolute flex items-center overflow-hidden rounded px-1 text-[11px] font-semibold"
                style={{
                  left: `${p.x * 100}%`,
                  top: `${p.y * 100}%`,
                  width: `${p.w * 100}%`,
                  height: `${p.h * 100}%`,
                  border: "2px solid var(--coral)",
                  background: "#ff745214",
                }}
              >
                <span className={p.kind === "signature" || p.kind === "name" ? "font-heading italic" : undefined}>{standIn(p)}</span>
              </div>
            ))
        }
      />
      <section className="panel flex flex-col gap-3 p-4">
        {asked.map((p) =>
          p.kind === "tick" ? (
            <label key={p.id} className="flex items-start gap-2 text-sm">
              <Checkbox className="mt-0.5" checked={!!values[p.id]} onCheckedChange={(on) => setValues({ ...values, [p.id]: on === true ? "yes" : "" })} />
              <span>{say(onPage, { label: p.label, page: p.page })}</span>
            </label>
          ) : (
            <label key={p.id} className="flex flex-col gap-1 text-sm">
              <span className="font-mono text-[11px] uppercase tracking-wider text-muted-foreground">{say(onPage, { label: p.label, page: p.page })}</span>
              <Input
                value={values[p.id] ?? ""}
                maxLength={200}
                required
                onChange={(e) => setValues({ ...values, [p.id]: e.currentTarget.value })}
                className="h-10 rounded-lg bg-muted px-3"
              />
            </label>
          ),
        )}
        <label className="flex flex-col gap-1 text-sm">
          <span className="font-mono text-[11px] uppercase tracking-wider text-muted-foreground">{say(m.typeName)}</span>
          <Input
            value={typed}
            placeholder={sentName}
            maxLength={120}
            autoComplete="name"
            onChange={(e) => setTyped(e.currentTarget.value)}
            className="h-10 rounded-lg bg-muted px-3"
          />
        </label>
        <div className="flex flex-col gap-1">
          <span className="font-mono text-[11px] uppercase tracking-wider text-muted-foreground">{say(m.appears)}</span>
          <span className="min-h-[1lh] max-w-80 border-b border-ink pb-1 font-heading text-3xl italic">{typed}</span>
        </div>
        <label className="flex items-start gap-2 text-sm">
          <Checkbox className="mt-0.5" checked={agreed} onCheckedChange={(on) => setAgreed(on === true)} />
          <span>{consent}</span>
        </label>
        <Problem>{error}</Problem>
        <div className="flex flex-wrap items-center gap-3">
          <ActionButton
            type="button"
            disabled={busy || !agreed || !typed.trim()}
            onClick={() => onSign({ typed, values: Object.entries(values).map(([field, value]) => ({ field: Number(field), value })) })}
          >
            {say(m.sign)}
          </ActionButton>
          <ActionButton type="button" quiet size="sm" aria-expanded={declining} onClick={() => setDeclining(!declining)}>
            {say(m.declineOpen)}
          </ActionButton>
        </div>
        {declining && (
          <div className="flex flex-col gap-2">
            <Textarea
              value={reason}
              maxLength={1000}
              aria-label={say(m.reasonLabel)}
              placeholder={say(m.reason)}
              onChange={(e) => setReason(e.currentTarget.value)}
              className="min-h-20 bg-muted"
            />
            <ActionButton
              type="button"
              quiet
              size="sm"
              disabled={busy}
              className="self-start text-[var(--stop)]"
              onClick={() => window.confirm(say(m.declineSure)) && onDecline(reason)}
            >
              {say(m.decline)}
            </ActionButton>
          </div>
        )}
        <p className="font-mono text-xs text-muted-foreground">{say(m.nothingYet)}</p>
      </section>
    </>
  );
}
