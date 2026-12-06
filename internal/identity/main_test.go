package identity_test

import (
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/storetest"
)

func TestMain(m *testing.M) {
	// A hash at the real cost takes tens of milliseconds, and the tests make users.
	identity.PasswordCost = bcrypt.MinCost
	identity.DummyHash, _ = bcrypt.GenerateFromPassword([]byte("unused"), identity.PasswordCost)
	storetest.Main(m)
}

// Store is identity's store on a test database, with keys for sessions and API keys.
type Store struct {
	*store.Core
	identity.IdentityStore
}

func tempStore(t *testing.T) *Store {
	t.Helper()
	c := storetest.Core(t, identity.Sessions, identity.ApiKeys)
	return &Store{Core: c, IdentityStore: identity.IdentityStore{Core: c}}
}

func mustOrg(t *testing.T, s *Store, slug string) *store.Org {
	t.Helper()
	o, err := s.CreateOrg(t.Context(), slug, strings.ToUpper(slug[:1])+slug[1:])
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func mustUser(t *testing.T, s *Store, o *store.Org, email, name, role string) *store.User {
	t.Helper()
	u, err := s.CreateUser(t.Context(), email, name, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if o != nil {
		if err := s.AddMember(t.Context(), o.ID, u.ID, role, name, "Owner One"); err != nil {
			t.Fatal(err)
		}
	}
	return u
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
