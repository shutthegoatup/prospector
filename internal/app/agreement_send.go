package app

import (
	"net/url"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

var (
	errAgreementMail = say.New("an agreement's links and codes go out through this server's own mail server (SMTP_ADDR), which isn't set")
	errAgreementBase = say.New("a signer's link needs this server's public https address (PROSPECTOR_URL)")
)

// CanSendAgreements is why this server can't send an organisation's agreements for
// signature. Their mail goes through this server's own mail server, under the
// organisation's name, never the organisation's: whoever can read what the organisation
// sends must not see a signer's link or code. Links are to its public https address.
func (a *App) CanSendAgreements(_ *store.Org) error { return canSendAgreements(a.mail, a.secureBase()) }

func canSendAgreements(mail *mailer.Server, base *url.URL) error {
	if mail == nil {
		return errAgreementMail
	}
	if base == nil {
		return errAgreementBase
	}
	return nil
}
