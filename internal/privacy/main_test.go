package privacy_test

import (
	"context"
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/prospecting"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/sales"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/storetest"
)

func TestMain(m *testing.M) {
	storetest.Main(m, func(c *store.Core) { (&crm.CRMStore{Core: c}).IndexSearch(context.Background()) })
}

// Store is privacy's store and the areas its tests call on, put together as the server does.
type Store struct {
	*store.Core
	privacy.PrivacyStore
	research.ResearchStore
	prospecting.ProspectingStore
	crm.CRMStore
	identity.IdentityStore
	marketing.OutreachStore
	marketing.SuppressionStore
	sales.DealStore
	sales.SubscriptionStore
}

func tempStore(t *testing.T) *Store {
	t.Helper()
	c := storetest.Core(t)
	s := &Store{Core: c, IdentityStore: identity.IdentityStore{Core: c}, SuppressionStore: marketing.SuppressionStore{Core: c},
		DealStore: sales.DealStore{Core: c}, SubscriptionStore: sales.SubscriptionStore{Core: c}}
	s.CRMStore = crm.CRMStore{Core: c, Sales: &s.DealStore}
	s.ProspectingStore = prospecting.ProspectingStore{Core: c, Identity: &s.IdentityStore, CRM: &s.CRMStore}
	s.OutreachStore = marketing.OutreachStore{Core: c, Identity: &s.IdentityStore, Suppression: &s.SuppressionStore, Billing: &s.SubscriptionStore}
	s.ResearchStore = research.ResearchStore{Core: c, Prospecting: &s.ProspectingStore, CRM: &s.CRMStore, Identity: &s.IdentityStore, Outreach: &s.OutreachStore}
	s.PrivacyStore = privacy.PrivacyStore{Core: c, Identity: &s.IdentityStore, CRM: &s.CRMStore}
	return s
}

func mustOrg(t *testing.T, s *Store, slug string) *store.Org {
	t.Helper()
	o, err := s.CreateOrg(t.Context(), slug, strings.ToUpper(slug[:1])+slug[1:])
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// readFixtures parses testdata/, invented companies and people only.
func readFixtures(t *testing.T) *privacy.ImportPayload {
	t.Helper()
	p, err := privacy.ReadRepo("testdata", "example.co")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func firstOf[T, U any](v T, _ U, err error) (T, error) { return v, err }
