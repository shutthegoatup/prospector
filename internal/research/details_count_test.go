package research_test

import (
	"testing"

	"github.com/shutthegoatup/prospector/internal/prospecting"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/store"
)

// TestTheDetailsCountIsTheDetailsList: the count is worked out without reading what
// the list shows, so it is held to the list. A suggestion the person has since been
// given some other way leaves nothing to check in either.
func TestTheDetailsCountIsTheDetailsList(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	scout, second := store.Actor{Name: "agent:scout", KeyID: 1}, store.Actor{Name: "agent:second", KeyID: 2}
	for _, name := range []string{"Larkmoor Yachts", "Windrush Marine", "Quay Boats"} {
		must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: name}))
		must(s.AgentAddContact(t.Context(), o, scout, prospecting.AddContactIn{Company: name, Name: "Hannah " + name, Phone: "+44 20 7946 0000", SourceURL: "https://example.example/team"}))
		// Another number for someone already here waits for a person to check.
		must(s.AgentAddContact(t.Context(), o, second, prospecting.AddContactIn{Company: name, Name: "Hannah " + name, Phone: "+44 20 7946 0111", SourceURL: "https://example.example/contact"}))
	}
	agrees := func(want int) {
		t.Helper()
		rows := must(s.DetailsToCheck(t.Context(), o.ID, 0, 0))
		if n := must(s.DetailsCount(t.Context(), o.ID, 0, 0)); n != len(rows) || n != want || s.ResearchCounts(t.Context(), o.ID)["details"] != want {
			t.Fatalf("%d companies listed, %d counted, %d in the counts; want %d", len(rows), n, s.ResearchCounts(t.Context(), o.ID)["details"], want)
		}
	}
	agrees(3)

	// One is given the suggested number by hand: nothing is left to check there.
	c := must(s.FindOne(t.Context(), o.ID, "Hannah Quay Boats"))
	if err := s.Update(t.Context(), o.ID, c.ID, "phone", "+44 20 7946 0111", "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	agrees(2)
}
