package privacy_test

import (
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/store"
)

func TestRestoreKeepsHistoryWithItsPerson(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Import(t.Context(), o.ID, readFixtures(t), "import"); err != nil {
		t.Fatal(err)
	}
	hannah, jonas := must(s.FindOne(t.Context(), o.ID, "Hannah")), must(s.FindOne(t.Context(), o.ID, "Jonas"))
	do(s.Update(t.Context(), o.ID, hannah.ID, "phone", "+44 20 7946 0000", "ada"))
	do(s.Update(t.Context(), o.ID, jonas.ID, "tz", "Europe/Berlin", "ada"))
	before := must(s.SnapshotText(t.Context(), o.ID))

	nia := must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Nia Okafor", Company: store.Deref(hannah.Maker), Email: "nia.okafor@larkmoor.example"}, "ada"))
	do(s.Update(t.Context(), o.ID, nia.ID, "call_notes", "asked for a callback in spring", "ada"))
	do(s.Mark(t.Context(), o.ID, nia.ID, "replied", "2020-01-02", "ada"))
	do(s.DB.Create(&store.Fact{OrgID: o.ID, CompanyID: *nia.CompanyID, ContactID: &nia.ID, Field: "role", Value: "Head of Digital", SourceURL: "https://larkmoor.example/team"}).Error)
	do(s.DB.Create(&store.Enquiry{OrgID: o.ID, Name: "Nia Okafor", Email: "nia.okafor@larkmoor.example", Message: "Could you call me?", ContactID: &nia.ID}).Error)

	if _, err := s.Restore(t.Context(), o.ID, before); err != nil {
		t.Fatal(err)
	}
	history := func(id int64) map[string]bool {
		var events []store.Event
		do(s.InOrg(t.Context(), o.ID).Where("contact_id = ?", id).Find(&events).Error)
		out := map[string]bool{}
		for _, e := range events {
			out[e.Action] = true
		}
		return out
	}
	if h := history(hannah.ID); !h["set:phone"] {
		t.Fatalf("the restore lost the history of someone it kept: %v", h)
	}
	if h := history(nia.ID); len(h) != 0 {
		t.Fatalf("history is still filed under someone the restore dropped, for whoever gets her id next: %v", h)
	}
	var events []store.Event
	do(s.InOrg(t.Context(), o.ID).Find(&events).Error)
	replied := false
	for _, e := range events {
		if v := strings.ToLower(store.Deref(e.Value)); strings.Contains(v, "callback") || strings.Contains(v, "nia") {
			t.Errorf("the history still says %q about someone who is gone", store.Deref(e.Value))
		}
		replied = replied || (e.Action == "mark:replied" && store.Deref(e.Value) == "2020-01-02")
	}
	if !replied {
		t.Fatal("the history lost that a reply happened, which the counts are built from")
	}
	var facts int64
	s.InOrg(t.Context(), o.ID).Model(&store.Fact{}).Where("contact_id = ?", nia.ID).Count(&facts)
	if facts != 0 {
		t.Fatal("a fact about someone the restore dropped is still filed under her id")
	}
	var enquiry store.Enquiry
	do(s.InOrg(t.Context(), o.ID).Where("email = ?", "nia.okafor@larkmoor.example").First(&enquiry).Error)
	if enquiry.ContactID != nil || enquiry.Message == "" {
		t.Fatalf("what she wrote to us should stay, matched to nobody: %+v", enquiry)
	}

	if _, err := s.Restore(t.Context(), o.ID, "not a snapshot at all"); err == nil {
		t.Fatal("a file with no contacts in it replaced everyone")
	}
	if h := history(hannah.ID); !h["set:phone"] || must(s.FindOne(t.Context(), o.ID, "Hannah")) == nil {
		t.Fatal("a refused restore still changed something")
	}

	// A snapshot from another host can number the same people differently.
	do(s.DB.Create(&store.Suggestion{OrgID: o.ID, ContactID: hannah.ID, Field: "phone", Value: "+44 20 7946 0111", By: "agent:scout"}).Error)
	waitsFor := func() (id int64) {
		s.DB.Model(&store.Suggestion{}).Where("org_id = ?", o.ID).Limit(1).Pluck("contact_id", &id)
		return id
	}
	var rows []store.Contact
	do(s.InOrg(t.Context(), o.ID).Find(&rows).Error)
	for i := range rows {
		switch rows[i].ID {
		case hannah.ID:
			rows[i].ID = jonas.ID
		case jonas.ID:
			rows[i].ID = hannah.ID
		}
	}
	if _, err := s.ReplaceContacts(t.Context(), o.ID, rows, nil); err != nil {
		t.Fatal(err)
	}
	if now := must(s.FindOne(t.Context(), o.ID, "Hannah")); now.ID != jonas.ID {
		t.Fatalf("the test didn't trade their ids: Hannah is %d", now.ID)
	}
	if h := history(jonas.ID); !h["set:phone"] || h["set:tz"] {
		t.Fatalf("Hannah's history didn't follow her to her new id: %v", h)
	}
	if h := history(hannah.ID); !h["set:tz"] || h["set:phone"] {
		t.Fatalf("Jonas's history didn't follow him to his new id: %v", h)
	}
	if waitsFor() != jonas.ID {
		t.Fatalf("what was suggested for Hannah didn't follow her to her new id: it waits for %d", waitsFor())
	}

	do(s.InOrg(t.Context(), o.ID).Find(&rows).Error)
	for i := range rows {
		if rows[i].ID == jonas.ID {
			rows[i].Key, rows[i].Person = "omar-haddad", new("Omar Haddad")
		}
	}
	if _, err := s.ReplaceContacts(t.Context(), o.ID, rows, nil); err != nil {
		t.Fatal(err)
	}
	if h := history(jonas.ID); len(h) != 0 {
		t.Fatalf("a stranger who arrived under Hannah's id inherited her history: %v", h)
	}
	if waitsFor() != 0 {
		t.Fatal("a stranger who arrived under Hannah's id inherited what was suggested for her")
	}
}
