import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from "react";
import { defineMessage, defineMessages, FormattedMessage, useIntl } from "react-intl";
import { ActionButton } from "@/components/app";
import { Problem } from "@/components/app/signed-out";
import { SignForm, type Signed } from "@/components/app/signing";
import { Input } from "@/components/ui/input";
import { intl } from "@/i18n";
import { OutsidePage, Said, SigningOpening, Title } from "@/pages/Served";
import { signerClient as api, type SignerProblem, type Signing } from "@/signer";

// The page someone outside an organisation signs on, from a link mailed to them. It has
// none of the members' app: it reads and writes only through the signing API
// (api/signer), by the cookie its link opens.

const m = defineMessages({
  tab: { defaultMessage: "Sign an agreement", id: "16Litc", description: "Browser tab title of the page a signer signs on" },
  deadTitle: { defaultMessage: "This link doesn't open anything", id: "dNiDVT", description: "Heading when a signer's link no longer works" },
  deadWhat: {
    defaultMessage: "If you still need to sign, ask whoever sent it to send you the link again.",
    id: "p2wpyp",
    description: "When a signer's link no longer works: what to do",
  },
  failed: {
    defaultMessage: "That didn't work. Reload the page and try again.",
    id: "m29ZIf",
    description: "When a signer's request failed with nothing from the server to say why",
  },
  confirm: { defaultMessage: "First, confirm it's you", id: "6bGnR4", description: "Heading of the step where a signer asks for an emailed code" },
  sendCode: { defaultMessage: "Email me a code", id: "chYK1T", description: "Button that emails a signer a code" },
  codeLabel: { defaultMessage: "Code", id: "UIEYks", description: "Label of the field a signer types their emailed code into" },
  carryOn: { defaultMessage: "Continue", id: "G9z2Rw", description: "Button that checks the code a signer typed" },
  newCode: { defaultMessage: "Send a new code", id: "VLCjgT", description: "Button to ask for another emailed code" },
  onlyThem: {
    defaultMessage: "Only the address this was sent to can sign. Not you? Ignore the email.",
    id: "RUCkxB",
    description: "Under the code step on a signer's page",
  },
  recorded: {
    defaultMessage: "You don't need an account. Each step you take is recorded for the certificate of signing: the time, your IP address and your browser.",
    id: "4JpkOr",
    description: "At the foot of a signer's page, before they give their code",
  },
  signTitle: { defaultMessage: "Sign the agreement", id: "u0kUpl", description: "Heading of the page where a signer signs" },
  waitingTitle: { defaultMessage: "It isn't your turn yet", id: "9HPB8P", description: "Heading when others sign an agreement before this signer" },
  waitingWhat: {
    defaultMessage: "Others sign first. You'll get an email when it's your turn.",
    id: "7gVu+e",
    description: "When others sign an agreement before this signer",
  },
  signedTitle: { defaultMessage: "You've signed", id: "P40Fw1", description: "Heading once a signer has signed" },
  signedWhat: {
    defaultMessage: "When everyone has signed, you'll get an email with the sealed copy and its certificate.",
    id: "qOKCct",
    description: "Once a signer has signed and others haven't yet",
  },
  sealingWhat: {
    defaultMessage: "Everyone has signed, and it is being sealed now. You'll get an email with the signed copy.",
    id: "auVH3Z",
    description: "Once everyone has signed, while the agreement is sealed",
  },
  completedTitle: { defaultMessage: "Signed by everyone", id: "ZwQYoh", description: "Heading once an agreement is signed by everyone and sealed" },
  download: { defaultMessage: "Download the signed copy", id: "8fQTcP", description: "Link to download a signed and sealed agreement" },
  declinedTitle: { defaultMessage: "This agreement was declined", id: "w1l83O", description: "Heading when a signer declined an agreement" },
  expiredTitle: {
    defaultMessage: "The time to sign this has run out",
    id: "Nt/RCj",
    description: "Heading when an agreement can no longer be signed because its time ran out",
  },
  withdrawnTitle: { defaultMessage: "This agreement was withdrawn", id: "robldb", description: "Heading when the organisation withdrew an agreement" },
  copyTitle: { defaultMessage: "You'll get a copy", id: "TarLmX", description: "Heading for someone who only gets a copy of an agreement" },
  copyWhat: {
    defaultMessage: "Once everyone has signed, the sealed copy comes to you by email.",
    id: "WptHIf",
    description: "For someone who only gets a copy of an agreement",
  },
  signed: { defaultMessage: "signed", id: "jujWfd", description: "Beside a signer who has signed" },
  notYet: { defaultMessage: "not yet", id: "l22uiO", description: "Beside a signer who hasn't signed yet" },
});

const askedYou = defineMessage<{ org: string; agreement: string }>({
  defaultMessage: "{org} asked you to sign {agreement}",
  id: "DMNmlg",
  description: "Heading of a signer's page before they give their code",
});

const fromOrg = defineMessage<{ agreement: string; org: string }>({
  defaultMessage: "{agreement} · from {org}",
  id: "3KeTK7",
  description: "Beside the heading of the page a signer signs on",
});

const declinedWhat = defineMessage<{ org: string }>({
  defaultMessage: "It can't be signed now. {org} has been told.",
  id: "VK6gCi",
  description: "When an agreement was declined",
});

const expiredWhat = defineMessage<{ org: string }>({
  defaultMessage: "Ask {org} to send it again.",
  id: "zPh587",
  description: "When the time to sign an agreement ran out",
});

const withdrawnWhat = defineMessage<{ org: string }>({
  defaultMessage: "{org} withdrew it. There is nothing for you to sign.",
  id: "6P0Sy5",
  description: "When the organisation withdrew an agreement",
});

const sealedWhat = defineMessage<{ agreement: string }>({
  defaultMessage: "{agreement} has been signed and sealed. The certificate of signing is its last page.",
  id: "asNTp6",
  description: "Once an agreement is signed by everyone and sealed",
});

const placed = defineMessage<{ position: number; name: string }>({
  defaultMessage: "{position} · {name}",
  id: "k++03I",
  description: "One signer in the list of who signs, after their place in the order; signers sharing a place sign together",
});

const you = defineMessage<{ position: number; name: string }>({
  defaultMessage: "{position} · {name} (you)",
  id: "HQafrQ",
  description: "The signer's own line in the list of who signs, after their place in the order",
});

const bold = (chunks: ReactNode[]) => <b className="text-foreground">{chunks}</b>;

// gone is a problem that means the link or session opens nothing more.
function gone(p: SignerProblem | undefined) {
  return p?.type === "/api/problems/link_used" || p?.type === "/api/problems/signer_out";
}

export function SignerPage({ token }: { token?: string }) {
  const say = useIntl().formatMessage;
  const [s, setS] = useState<Signing | undefined>();
  const [dead, setDead] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [sentTo, setSentTo] = useState("");
  const [code, setCode] = useState("");
  const said = (p: SignerProblem | undefined) => p?.detail ?? say(m.failed);

  // The link is opened once, from the address the page was served at.
  useEffect(() => {
    (async () => {
      const r = token ? await api.POST("/s/api/v1/open", { body: { link: token } }) : await api.GET("/s/api/v1/signing");
      // The link opened this browser's session; the address keeps nothing of it.
      if (token) history.replaceState(null, "", "/s/");
      if (r.data) setS(r.data);
      else if (gone(r.error)) setDead(true);
      else setError(r.error?.detail ?? intl.formatMessage(m.failed));
    })().catch(() => setError(intl.formatMessage(m.failed)));
  }, [token]);

  const load = useCallback(async () => (await api.GET("/s/api/v1/document", { parseAs: "arrayBuffer" })).data, []);

  const act = async (f: () => Promise<{ data?: Signing; error?: SignerProblem }>) => {
    setBusy(true);
    setError("");
    try {
      const r = await f();
      if (r.data) setS(r.data);
      else if (gone(r.error)) setDead(true);
      else setError(said(r.error));
    } catch {
      setError(say(m.failed));
    }
    setBusy(false);
  };

  if (dead)
    return (
      <OutsidePage title={say(m.tab)}>
        <Title>{say(m.deadTitle)}</Title>
        <Said>{say(m.deadWhat)}</Said>
      </OutsidePage>
    );
  if (!s)
    return error ? (
      <OutsidePage title={say(m.tab)}>
        <Problem>{error}</Problem>
      </OutsidePage>
    ) : (
      <SigningOpening />
    );

  if (!s.proven) {
    const ask = async () => {
      setBusy(true);
      setError("");
      try {
        const r = await api.POST("/s/api/v1/code");
        if (r.data) setSentTo(r.data.sent_to);
        else if (gone(r.error)) setDead(true);
        else setError(said(r.error));
      } catch {
        setError(say(m.failed));
      }
      setBusy(false);
    };
    const check = (e: FormEvent) => {
      e.preventDefault();
      void act(() => api.POST("/s/api/v1/code/check", { body: { code } }));
    };
    return (
      <OutsidePage title={say(m.tab)}>
        <Title>{say(askedYou, { org: s.org, agreement: s.agreement })}</Title>
        <section className="panel flex flex-col gap-3 p-4">
          <span className="font-mono text-[11px] uppercase tracking-wider text-muted-foreground">{say(m.confirm)}</span>
          {!sentTo ? (
            <>
              <Said>
                <FormattedMessage
                  defaultMessage="We'll email a 6-digit code to <b>{to}</b>, the address this was sent to. The document opens once you enter it."
                  id="MCAXlm"
                  description="Before a signer asks for a code. {to} is their address, partly hidden"
                  values={{ to: s.sent_to, b: bold }}
                />
              </Said>
              <ActionButton type="button" disabled={busy} className="self-start" onClick={ask}>
                {say(m.sendCode)}
              </ActionButton>
            </>
          ) : (
            <form className="flex flex-col gap-3" onSubmit={check}>
              <Said>
                <FormattedMessage
                  defaultMessage="We've emailed a code to <b>{to}</b>. It lasts ten minutes."
                  id="DSsXQ0"
                  description="After a code was emailed to a signer. {to} is their address, partly hidden"
                  values={{ to: sentTo, b: bold }}
                />
              </Said>
              <label className="flex flex-col gap-1">
                <span className="font-mono text-[11px] uppercase tracking-wider text-muted-foreground">{say(m.codeLabel)}</span>
                <Input
                  value={code}
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  maxLength={6}
                  onChange={(e) => setCode(e.currentTarget.value.replace(/\D/g, ""))}
                  className="h-12 w-40 rounded-lg bg-muted px-3 font-mono text-2xl tracking-[0.3em]"
                />
              </label>
              <div className="flex flex-wrap gap-3">
                <ActionButton type="submit" disabled={busy || code.length !== 6}>
                  {say(m.carryOn)}
                </ActionButton>
                <ActionButton type="button" quiet size="sm" disabled={busy} onClick={ask}>
                  {say(m.newCode)}
                </ActionButton>
              </div>
            </form>
          )}
          <Problem>{error}</Problem>
          <p className="font-mono text-xs text-muted-foreground">{say(m.onlyThem)}</p>
        </section>
        <p className="border-t border-dashed border-border pt-3 font-mono text-xs text-muted-foreground">{say(m.recorded)}</p>
      </OutsidePage>
    );
  }

  const signers = (
    <ul className="panel overflow-hidden">
      {s.signers.map((x, i) => (
        <li key={i} className="flex justify-between gap-3 border-b border-border px-4 py-3 text-sm last:border-0">
          <b>{say(x.you ? you : placed, { position: x.position, name: x.name })}</b>
          <span className={"font-mono text-xs " + (x.signed ? "text-[var(--ok)]" : "text-muted-foreground")}>{say(x.signed ? m.signed : m.notYet)}</span>
        </li>
      ))}
    </ul>
  );

  switch (s.state) {
    case "sign":
      return (
        <OutsidePage title={say(m.tab)}>
          <header className="flex flex-wrap items-baseline justify-between gap-3">
            <Title>{say(m.signTitle)}</Title>
            <span className="font-mono text-xs text-muted-foreground">{say(fromOrg, { agreement: s.agreement, org: s.org })}</span>
          </header>
          {s.message && <blockquote className="whitespace-pre-wrap rounded-lg bg-muted px-3 py-2 text-sm">{s.message}</blockquote>}
          <SignForm
            places={s.fields}
            load={load}
            sentName={s.name ?? ""}
            consent={s.consent}
            busy={busy}
            error={error}
            onSign={(x: Signed) => void act(() => api.POST("/s/api/v1/sign", { body: { typed_name: x.typed, consent: true, values: x.values } }))}
            onDecline={(reason) => void act(() => api.POST("/s/api/v1/decline", { body: { reason } }))}
          />
        </OutsidePage>
      );
    case "waiting":
      return (
        <OutsidePage title={say(m.tab)}>
          <Title>{say(m.waitingTitle)}</Title>
          <Said>{say(m.waitingWhat)}</Said>
          {signers}
        </OutsidePage>
      );
    case "signed":
    case "sealing":
      return (
        <OutsidePage title={say(m.tab)}>
          <Title>{say(m.signedTitle)}</Title>
          <Said>{say(s.state === "sealing" ? m.sealingWhat : m.signedWhat)}</Said>
          {signers}
        </OutsidePage>
      );
    case "completed":
      return (
        <OutsidePage title={say(m.tab)}>
          <Title>{say(m.completedTitle)}</Title>
          <Said>{say(sealedWhat, { agreement: s.agreement })}</Said>
          <ActionButton asChild className="self-start">
            <a href="/s/api/v1/sealed">{say(m.download)}</a>
          </ActionButton>
          {signers}
        </OutsidePage>
      );
    case "declined":
      return (
        <OutsidePage title={say(m.tab)}>
          <Title>{say(m.declinedTitle)}</Title>
          <Said>{say(declinedWhat, { org: s.org })}</Said>
        </OutsidePage>
      );
    case "expired":
      return (
        <OutsidePage title={say(m.tab)}>
          <Title>{say(m.expiredTitle)}</Title>
          <Said>{say(expiredWhat, { org: s.org })}</Said>
        </OutsidePage>
      );
    case "copy":
      return (
        <OutsidePage title={say(m.tab)}>
          <Title>{say(m.copyTitle)}</Title>
          <Said>{say(m.copyWhat)}</Said>
          {signers}
        </OutsidePage>
      );
  }
  return (
    <OutsidePage title={say(m.tab)}>
      <Title>{say(m.withdrawnTitle)}</Title>
      <Said>{say(withdrawnWhat, { org: s.org })}</Said>
    </OutsidePage>
  );
}
