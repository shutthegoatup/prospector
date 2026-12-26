package seats

import (
	"slices"
	"testing"
	"time"

	"github.com/shutthegoatup/billing/entitlement"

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
	at := func(a store.SeatAccount, members int64, after time.Duration, ws ...store.SeatWaiver) entitlement.Standing {
		return StandingOf(a, members, ws, due.Add(after))
	}
	for _, c := range []struct {
		name    string
		a       store.SeatAccount
		members int64
		after   time.Duration
		stage   string
		block   entitlement.Block
	}{
		{"owing a day", live, 7, day, entitlement.StageActive, 0},
		{"past the grace", live, 7, 15 * day, entitlement.StageGrace, 0},
		{"past thirty days", live, 7, 30 * day, entitlement.StageReadOnly, entitlement.BlockWrites | entitlement.BlockChange},
		{"past sixty days", live, 7, 60 * day, entitlement.StageLocked, entitlement.BlockWrites | entitlement.BlockChange | entitlement.BlockEntitlement | entitlement.BlockBilling},
		{"at the free seats, owing", live, 5, 90 * day, entitlement.StageLocked, Locked},
		{"cancelled, owing", canceled, 7, 90 * day, entitlement.StageLocked, Locked},
		{"cancelled at the free seats, owing", canceled, 3, 30 * day, entitlement.StageReadOnly, ReadOnly},
		{"cancelled, owing a little", canceled, 7, 15 * day, StageNoPlan, entitlement.BlockWrites},
		{"never subscribed", store.SeatAccount{}, 9, 90 * day, entitlement.StageActive, 0},
		{"nothing owed", store.SeatAccount{StripeSubscription: "sub_1", Status: "active"}, 7, 90 * day, entitlement.StageActive, 0},
		{"longer terms", withTerms(live, 90, 120), 7, 61 * day, entitlement.StageGrace, 0},
		{"terms off", withTerms(live, 0, 0), 7, 400 * day, entitlement.StageActive, 0},
		{"no plan", store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 7, 0, StageNoPlan, entitlement.BlockWrites},
		{"no plan at the free seats", store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 5, 0, entitlement.StageActive, 0},
	} {
		st := at(c.a, c.members, c.after)
		if st.Stage != c.stage || st.Block != c.block {
			t.Errorf("%s: %s blocking %04b, wanted %s blocking %04b", c.name, st.Stage, st.Block, c.stage, c.block)
		}
	}
	if st := at(live, 7, 30*day); st.Allows(entitlement.Write) || !st.Allows(entitlement.Read) || st.Allows(entitlement.Change) {
		t.Errorf("read-only allows writes or more seats, or refuses reads: %+v", st)
	}
	if st := at(live, 7, 60*day); st.Allows(entitlement.Read) || CollectionWanted(st) != Paused {
		t.Errorf("locked allows reads or is still collected: %+v", st)
	}
	if st := at(store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 7, 0); !st.Allows(entitlement.Change) || !st.Allows(entitlement.Read) {
		t.Errorf("an organisation with no plan can't start one, or can't read: %+v", st)
	}
	if len(Terms(withTerms(live, 0, 0))) != 0 {
		t.Errorf("terms off have stages: %+v", Terms(withTerms(live, 0, 0)))
	}
	if st := at(withTerms(live, 0, 0), 7, 400*day); !st.Allows(entitlement.Write) {
		t.Errorf("terms off block: %+v", st)
	}

	all := store.SeatWaiver{Lifts: int(Locked), Until: due.Add(70 * day)}
	if st := at(live, 7, 35*day, all); !st.Allows(entitlement.Write) || !st.Allows(entitlement.Change) || !st.Next.Equal(due.Add(60*day)) {
		t.Errorf("a waiver didn't lift read-only: %+v", st)
	}
	if st := at(live, 7, 65*day, all); st.Block != 0 || st.Waived != Locked || !st.Next.Equal(all.Until) || CollectionWanted(st) != Collecting {
		t.Errorf("a waiver of everything left something blocked, or went on past its day: %+v", st)
	}
	if st := at(live, 7, 70*day, all); st.Allows(entitlement.Read) {
		t.Errorf("a waiver went on past its day: %+v", st)
	}
	lock := store.SeatWaiver{Lifts: int(entitlement.BlockEntitlement | entitlement.BlockBilling), Until: due.Add(90 * day)}
	if st := at(live, 7, 61*day, lock); !st.Allows(entitlement.Read) || st.Allows(entitlement.Write) || st.Allows(entitlement.Change) || CollectionWanted(st) != Collecting {
		t.Errorf("a waiver of the lock alone: %+v", st)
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
