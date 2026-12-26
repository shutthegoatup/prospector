package access_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/store"
)

const frontEnds = "../../web/src/mayi.gen.ts"

// Run with PROSPECTOR_WRITE_MAYI=1 to write it after changing the catalogue.
func TestTheFrontEndsCatalogueIsThisOne(t *testing.T) {
	t.Parallel()
	var want bytes.Buffer
	if err := access.Catalogue.WriteTypeScript(&want); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PROSPECTOR_WRITE_MAYI") != "" {
		if err := os.WriteFile(frontEnds, want.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(frontEnds)
	if err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("%s is out of step with the catalogue: run PROSPECTOR_WRITE_MAYI=1 go test -run TestTheFrontEndsCatalogueIsThisOne ./internal/access", frontEnds)
	}
}

func TestRolesAndAreasSayWhoMay(t *testing.T) {
	t.Parallel()
	owner := &store.Membership{Role: "owner"}
	sales := &store.Membership{Role: "member", Areas: "sales"}
	reader := &store.Membership{Role: "member"}
	for _, a := range access.Catalogue.Actions() {
		by := access.WhoMay(a)
		for _, c := range []struct {
			name string
			m    *store.Membership
			may  bool
		}{
			{"an owner", owner, true},
			{"someone in sales", sales, by == access.Sales || by == access.AnyArea || by == access.Member},
			{"someone with no area", reader, by == access.Member},
			{"someone outside", nil, false},
		} {
			if access.May(c.m, a) != c.may {
				t.Errorf("%s may do %s: %v", c.name, a.Name(), !c.may)
			}
		}
	}
	if access.May(owner, mayi.Action{}) {
		t.Error("an owner may do what isn't in the catalogue")
	}
}
