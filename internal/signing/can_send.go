package signing

import (
	"net/url"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/say"
)

var (
	errAgreementMail = say.New("an agreement's links and codes go out through this server's own mail server (SMTP_ADDR), which isn't set")
	errAgreementBase = say.New("a signer's link needs this server's public https address (PROSPECTOR_URL)")
)

// CanSend is why a server with this mail server and public https address can't send
// agreements for signature. Their mail goes through the server's own mail server, under
// the organisation's name, never the organisation's: whoever can read what the
// organisation sends must not see a signer's link or code. Links are to its base.
func CanSend(mail *mailer.Server, base *url.URL) error {
	if mail == nil {
		return errAgreementMail
	}
	if base == nil {
		return errAgreementBase
	}
	return nil
}
