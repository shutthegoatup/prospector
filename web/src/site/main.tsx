import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { RawIntlProvider } from "react-intl";
import { intl, speak, type Messages } from "@/i18n";
import { intakeFrom } from "./intake";
import { EnquiryForm } from "./Landing";

// Only the site's share of each catalogue (web/vite/messages.ts), each its own chunk.
const catalogs = import.meta.glob<Messages>("../lang/site/*.json", { import: "default" });

// The front page is built as HTML; this script only brings its enquiry form, and the
// server loads it only where it has somewhere for the form to send.
const site = document.getElementById("site");
const mount = document.getElementById("enquiry");
if (site && mount) {
  const intake = intakeFrom(site.dataset.page, window.location.origin);
  if (intake) {
    // The page was built in its language (web/vite/prerender.ts); the form speaks it too, or
    // English if its messages can't be fetched.
    const lang = document.documentElement.lang;
    const messages = await catalogs[`../lang/site/${lang}.json`]?.().catch(() => undefined);
    if (messages) speak(lang, messages);
    createRoot(mount).render(
      <StrictMode>
        <RawIntlProvider value={intl}>
          <EnquiryForm intake={intake} nav={document.getElementById("site-links")} plans={[...document.querySelectorAll<HTMLElement>("[data-plan-cta]")]} />
        </RawIntlProvider>
      </StrictMode>,
    );
  }
}
