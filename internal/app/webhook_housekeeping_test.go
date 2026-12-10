package app

import (
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/store"
)

// TestDeliveriesAreListedAPageAtATime: newest first, every one reached by following the
// cursor, none twice.
func TestDeliveriesAreListedAPageAtATime(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, _ := hooked(t, s, o, rcv, "contact.added")
	for _, name := range []string{"Ada Brook", "Kit Moreau", "Sol Nakamura", "Ines Ward", "Olu Bright"} {
		must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: name, Company: name + " Ltd"}, "Ada Lovelace"))
	}
	var seen []int64
	cursor := ""
	for range 5 {
		rows, next, err := s.Deliveries(t.Context(), o.ID, e.ID, paging.Page{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if len(seen) > 0 && r.ID >= seen[len(seen)-1] {
				t.Fatalf("not newest first: %d after %d", r.ID, seen[len(seen)-1])
			}
			seen = append(seen, r.ID)
		}
		if cursor = next; cursor == "" {
			break
		}
	}
	if len(seen) != 5 {
		t.Fatalf("listed %d of 5", len(seen))
	}
}

// TestOldDeliveriesAreForgotten: settled ones a month old go, what is still being tried
// and what is recent stays; removing an endpoint takes its deliveries.
func TestOldDeliveriesAreForgotten(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, _ := hooked(t, s, o, rcv, "contact.added")
	for _, name := range []string{"Ada Brook", "Kit Moreau", "Sol Nakamura"} {
		must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: name, Company: name + " Ltd"}, "Ada Lovelace"))
	}
	rows := deliveriesOf(t, s, o.ID)
	old := time.Now().Add(-31 * 24 * time.Hour)
	s.DB.Model(&rows[0]).Updates(map[string]any{"status": store.DeliveryDelivered, "created_at": old})
	s.DB.Model(&rows[1]).Updates(map[string]any{"created_at": old})
	if err := s.PruneDeliveries(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	left := deliveriesOf(t, s, o.ID)
	if len(left) != 2 || left[0].ID != rows[1].ID {
		t.Fatalf("after forgetting: %+v", left)
	}
	if err := s.DeleteWebhook(t.Context(), o.ID, e.ID, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if left := deliveriesOf(t, s, o.ID); len(left) != 0 {
		t.Fatalf("a removed endpoint's deliveries stayed: %+v", left)
	}
}
