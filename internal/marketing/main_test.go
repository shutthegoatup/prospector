package marketing_test

import (
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/sales"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/storetest"
)

func TestMain(m *testing.M) { storetest.Main(m) }

// Store is marketing's stores and the areas they call on, put together as the server does.
type Store struct {
	*store.Core
	marketing.OutreachStore
	marketing.SuppressionStore
	identity.IdentityStore
	sales.SubscriptionStore
}

func tempStore(t *testing.T) *Store {
	t.Helper()
	c := storetest.Core(t)
	s := &Store{Core: c, IdentityStore: identity.IdentityStore{Core: c}, SuppressionStore: marketing.SuppressionStore{Core: c},
		SubscriptionStore: sales.SubscriptionStore{Core: c}}
	s.OutreachStore = marketing.OutreachStore{Core: c, Identity: &s.IdentityStore, Suppression: &s.SuppressionStore, Billing: &s.SubscriptionStore}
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

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
