package app

import (
	"errors"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

var (
	errAgreementMail       = say.New("an agreement goes out through your organisation's own mail server, so an owner sets one in Settings first; the server's own is for sign-in mail")
	errAgreementSubmission = say.New("an agreement goes out through a mail server you sign in to, with a username and password, on port 587, 465 or 2525; not straight to a recipient's server on port 25")
	errAgreementBase       = say.New("a signer's link needs this server's public https address (PROSPECTOR_URL)")
)

// CanSendAgreements is why this server can't send an organisation's agreements for
// signature: they go through the organisation's own mail server, as campaigns do, with
// links to this server's public https address.
func (a *App) CanSendAgreements(o *store.Org) error {
	via, err := a.campaignMail(o.ID)
	if errors.Is(err, errCampaignSubmission) {
		return errAgreementSubmission
	}
	if err != nil {
		return err
	}
	if via == nil {
		return errAgreementMail
	}
	if a.secureBase() == nil {
		return errAgreementBase
	}
	return nil
}
