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
	at := func(a store.SeatAccount, members int64, after time.Duration, ws ...store.SeatWaiver) entitlement.Standing {
		return StandingOf(a, members, ws, due.Add(after))
	}
	for _, c := range []struct {
		name    string
		a       store.SeatAccount
		members int64
		after   time.Duration
		stage   string
		ws      []store.SeatWaiver
	}{
		{"owing a day", live, 7, day, entitlement.StageActive, nil},
		{"past the grace", live, 7, 15 * day, StageGrace, nil},
		{"past thirty days", live, 7, 30 * day, StageReadOnly, nil},
		{"past sixty days", live, 7, 60 * day, StageLocked, nil},
		{"at the free seats", live, 5, 90 * day, entitlement.StageActive, nil},
		{"never subscribed", store.SeatAccount{}, 9, 90 * day, entitlement.StageActive, nil},
		{"nothing owed", store.SeatAccount{StripeSubscription: "sub_1", Status: "active"}, 7, 90 * day, entitlement.StageActive, nil},
		{"longer terms", withTerms(live, 90, 120), 7, 61 * day, StageGrace, nil},
		{"terms off", withTerms(live, 0, 0), 7, 400 * day, entitlement.StageActive, nil},
		{"no plan", store.SeatAccount{StripeSubscription: "sub_1", Status: "canceled"}, 7, 0, StageNoPlan, nil},
	} {
		st := at(c.a, c.members, c.after, c.ws...)
		if st.Stage != c.stage {
			t.Errorf("%s: %s, wanted %s", c.name, st.Stage, c.stage)
		}
	}
	if st := at(live, 7, 30*day); st.Allows(entitlement.Write) || !st.Allows(entitlement.Read) {
		t.Errorf("read-only allows writes or refuses reads: %+v", st)
	}
	if st := at(live, 7, 60*day); st.Allows(entitlement.Read) {
		t.Errorf("locked allows reads: %+v", st)
	}
	if len(Terms(withTerms(live, 0, 0))) != 0 {
		t.Errorf("terms off have stages: %+v", Terms(withTerms(live, 0, 0)))
	}
	if st := at(withTerms(live, 0, 0), 7, 400*day); !st.Allows(entitlement.Write) {
		t.Errorf("terms off block: %+v", st)
	}

	waiver := store.SeatWaiver{Lifts: int(entitlement.BlockWrites | entitlement.BlockEntitlement), Until: due.Add(40 * day)}
	if st := at(live, 7, 35*day, waiver); !st.Allows(entitlement.Write) || !st.Next.Equal(waiver.Until) {
		t.Errorf("a waiver didn't lift read-only until it ends: %+v", st)
	}
	if st := at(live, 7, 40*day, waiver); st.Allows(entitlement.Write) {
		t.Errorf("a waiver went on past its day: %+v", st)
	}
	lock := store.SeatWaiver{Lifts: int(entitlement.BlockEntitlement), Until: due.Add(90 * day)}
	if st := at(live, 7, 61*day, lock); !st.Allows(entitlement.Read) || st.Allows(entitlement.Write) {
		t.Errorf("a waiver of the lock alone: %+v", st)
	}
}

func withTerms(a store.SeatAccount, readOnly, locked int) store.SeatAccount {
	a.ReadOnlyDays, a.LockedDays = new(readOnly), new(locked)
	return a
}
