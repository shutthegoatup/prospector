package app

import (
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// sender is the campaign sender as this server is now set up: it holds nothing of its
// own, so tests that change the App after building it are still heard.
func (a *App) sender() *marketing.Sender {
	return &marketing.Sender{Campaigns: &a.s.OutreachStore, Contacts: &a.s.CRMStore, Send: a.Deliver,
		Base: a.base, Linkable: a.secureBase() != nil, Sleep: a.sleep}
}

// Sendable is why a campaign can't be sent from this server for this organisation.
func (a *App) Sendable(o *store.Org) error { return a.sender().Sendable(o) }
