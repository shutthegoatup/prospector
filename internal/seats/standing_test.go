package seats

import (
	"slices"
	"testing"
	"time"

	"github.com/shutthegoatup/mayi"
	"github.com/shutthegoatup/mayi/overdue"

	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/store"
)

func TestAnAttemptMovesOnlyAsItsTableSays(t *testing.T) {
	t.Parallel()
	states := []AttemptState{Pending, Answered, Refused, Superseded}
	allowed := map[[2]AttemptState]bool{
		{Pending, Answered}: true, {Pending, Refused}: true, {Pending, Superseded}: true, {Superseded, Answered}: true,
	}
	for _, from := range states {
		for _, to := range states {
			if CanMove(from, to) != allowed[[2]AttemptState{from, to}] {
				t.Errorf("%s to %s: CanMove says %v", from, to, CanMove(from, to))
			}
		}
	}
	for from, tos := range attemptMoves {
		for _, to := range append([]AttemptState{from}, tos...) {
			if !slices.Contains(states, to) {
				t.Errorf("attemptMoves names %s, which isn't a state", to)
			}
		}
	}
}

func TestTheTermsRunFromWhenAnInvoiceFellDue(t *testing.T) {
	t.Parallel()
	due := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	live := store.SeatAccount{StripeSubscription: "sub_1", Status: "unpaid", UnpaidSince: &due}
	canceled := live
	canceled.Status = "canceled"
	at := func(a store.SeatAccount, members int64, after time.Duration, ws ...store.SeatWaiver) overdue.Standing {
		return StandingOf(a, members, ws, due.Add(after))
	}
	for _, c := range []struct {
		name    string
		a       store.SeatAccount
		members int64
		after   time.Duration
		stage   string
		blocks  []mayi.Block
	}{
		{"owing a day", live, 7, day, overdue.StageActive, nil},
		{"past the grace", live, 7, 15 * day, overdue.StageGrace, nil},
		{"past thirty days", live, 7, 30 * day, overdue.StageReadOnly, ReadOnly},
		{"past sixty days", live, 7, 60 * day, overdue.StageLocked, Locked},
		{"at the free seats, owing", live, 5, 90 * day, overdue.StageLocked, Locked},
		{"cancelled, owing", canceled, 7, 90 * day, overdue.StageLocked, Locked},
		{"cancelled at the free seats, owing", canceled, 3, 30 * day, overdue.StageReadOnly, ReadOnly},
		{"cancelled, owing a little", canceled, 7, 15 * day, StageNoPlan, []mayi.Block{mayi.BlockWrites}},
		{"never subscribed", store.SeatAccount{}, 9, 90 * day, overdue.StageActive, nil},
		{"nothing owed", store.SeatAccount{StripeSubscription: "sub_1", Status: "active"}, 7, 90 * day, overdue.StageActive, nil},
		{"longer terms", withTerms(live, 90, 120), 7, 61 * day, overdue.StageGrace, nil},
		{"terms off", withTerms(live, 0, 0), 7, 400 * day, overdue.StageActive, nil},
		{"no plan", store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 7, 0, StageNoPlan, []mayi.Block{mayi.BlockWrites}},
		{"no plan at the free seats", store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 5, 0, overdue.StageActive, nil},
	} {
		st := at(c.a, c.members, c.after)
		if st.Stage != c.stage || !sameBlocks(st.Blocks, c.blocks) {
			t.Errorf("%s: %s blocking %v, wanted %s blocking %v", c.name, st.Stage, st.Blocks, c.stage, c.blocks)
		}
	}
	if st := at(live, 7, 30*day); allows(t, st, access.ChangeSales) || !allows(t, st, access.Read) || allows(t, st, access.StartSeats) {
		t.Errorf("read-only allows writes or more seats, or refuses reads: %+v", st)
	}
	if st := at(live, 7, 60*day); allows(t, st, access.Read) || CollectionWanted(st) != Paused {
		t.Errorf("locked allows reads or is still collected: %+v", st)
	}
	if st := at(store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 7, 0); !allows(t, st, access.StartSeats) || !allows(t, st, access.Read) {
		t.Errorf("an organisation with no plan can't start one, or can't read: %+v", st)
	}
	if len(Terms(withTerms(live, 0, 0))) != 0 {
		t.Errorf("terms off have stages: %+v", Terms(withTerms(live, 0, 0)))
	}
	if st := at(withTerms(live, 0, 0), 7, 400*day); !allows(t, st, access.ChangeSales) {
		t.Errorf("terms off block: %+v", st)
	}

	all := store.SeatWaiver{Lifts: 15, Until: due.Add(70 * day)}
	if st := at(live, 7, 35*day, all); !allows(t, st, access.ChangeSales) || !allows(t, st, access.StartSeats) || !st.Next.Equal(due.Add(60*day)) {
		t.Errorf("a waiver didn't lift read-only: %+v", st)
	}
	if st := at(live, 7, 65*day, all); len(st.Blocks) != 0 || !sameBlocks(st.Waived, Locked) || !st.Next.Equal(all.Until) || CollectionWanted(st) != Collecting {
		t.Errorf("a waiver of everything left something blocked, or went on past its day: %+v", st)
	}
	if st := at(live, 7, 70*day, all); allows(t, st, access.Read) {
		t.Errorf("a waiver went on past its day: %+v", st)
	}
	lock := store.SeatWaiver{Lifts: 2 | 8, Until: due.Add(90 * day)}
	if st := at(live, 7, 61*day, lock); !allows(t, st, access.Read) || allows(t, st, access.ChangeSales) || allows(t, st, access.StartSeats) || CollectionWanted(st) != Collecting {
		t.Errorf("a waiver of the lock alone: %+v", st)
	}
}

func sameBlocks(a, b []mayi.Block) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func allows(t *testing.T, st overdue.Standing, a mayi.Action) bool {
	t.Helper()
	d, err := mayi.Decide(a, mayi.Resource{Type: access.Org, ID: "alpha"}, mayi.Inputs{Permission: mayi.Permitted, Standing: st.Standing})
	if err != nil {
		t.Fatal(err)
	}
	return d.Allowed()
}

// The column is written already, so a block's bit is the one it has always had.
func TestAWaiversBlocksAreStoredAsTheirBits(t *testing.T) {
	t.Parallel()
	for b, bit := range map[mayi.Block]int{mayi.BlockWrites: 1, mayi.BlockEntitlement: 2, mayi.BlockChange: 4, mayi.BlockBilling: 8} {
		if bits, ok := bitsOf([]mayi.Block{b}); !ok || bits != bit || !slices.Equal(blocksOf(bit), []mayi.Block{b}) {
			t.Errorf("%s is stored as %d and read back as %v", b, bits, blocksOf(bit))
		}
	}
	if bits, ok := bitsOf(Locked); !ok || bits != 15 || !slices.Equal(blocksOf(15), Locked) {
		t.Errorf("every block is stored as %d and read back as %v", bits, blocksOf(15))
	}
	if _, ok := bitsOf([]mayi.Block{mayi.BlockWrites, "reads"}); ok {
		t.Error("a block there is no bit for was stored")
	}
}

func TestCollectionMovesOnlyAsItsTableSays(t *testing.T) {
	t.Parallel()
	for _, from := range []Collection{Collecting, Paused} {
		for _, to := range []Collection{Collecting, Paused} {
			if CanMoveCollection(from, to) != (from != to) {
				t.Errorf("%s to %s: CanMoveCollection says %v", from, to, CanMoveCollection(from, to))
			}
		}
	}
	if CollectionOf("keep_as_draft") != Collecting || CollectionOf("void") != Paused || CollectionOf("") != Collecting {
		t.Error("only a pause that voids is paused")
	}
}

func withTerms(a store.SeatAccount, readOnly, locked int) store.SeatAccount {
	a.ReadOnlyDays, a.LockedDays = new(readOnly), new(locked)
	return a
}
