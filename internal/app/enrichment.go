package app

import "github.com/shutthegoatup/prospector/internal/research"

// enrichment is the vendor lookups as this server is now set up, so tests that set
// vendorClient after building the App are still heard.
func (a *App) enrichment() *research.Enrichment {
	return &research.Enrichment{Research: &a.s.ResearchStore, Client: a.vendorClient, VendorBase: a.vendorBase}
}
