package crm_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/sales"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/storetest"
)

func TestMain(m *testing.M) {
	storetest.Main(m, func(c *store.Core) { (&crm.CRMStore{Core: c}).IndexSearch(context.Background()) })
}

// Store is crm's store and the areas its tests call on, put together as the server does.
type Store struct {
	*store.Core
	crm.CRMStore
	identity.IdentityStore
	sales.DealStore
}

func tempStore(t *testing.T) *Store {
	t.Helper()
	c := storetest.Core(t)
	s := &Store{Core: c, IdentityStore: identity.IdentityStore{Core: c}, DealStore: sales.DealStore{Core: c}}
	s.CRMStore = crm.CRMStore{Core: c, Sales: &s.DealStore}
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

func repliedPerson(t *testing.T, s *Store, o *store.Org, name string) *store.Contact {
	t.Helper()
	c := must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: name, Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	if err := s.Mark(t.Context(), o.ID, c.ID, "replied", time.Now().Format("2006-01-02"), "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	return c
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
