package app

import (
	"sync"
	"testing"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/onboarding"
	"github.com/shutthegoatup/prospector/internal/store"
)

// markedOnboarding is an onboarding at Hannah's company with one step for them and one for us.
func markedOnboarding(t *testing.T, s *Store, o *store.Org) (theirs, ours store.OnboardingStep, hannah *store.Contact, plan *store.Onboarding) {
	t.Helper()
	o.Settings.OnboardingSteps = "them: Send your product files\nus: Set up the account"
	if err := s.SaveOrg(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	hannah = must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts", Email: "hannah@larkmoor.example"}, "Ada Lovelace"))
	plan = must(s.StartOnboarding(t.Context(), o.ID, onboarding.OnboardingIn{Company: *hannah.CompanyID, Start: store.Today()}, "Ada Lovelace"))
	var steps []store.OnboardingStep
	if err := s.DB.Where("org_id = ? and onboarding_id = ?", o.ID, plan.ID).Order("seq").Find(&steps).Error; err != nil || len(steps) != 2 {
		t.Fatalf("steps: %v %+v", err, steps)
	}
	return steps[0], steps[1], hannah, plan
}

func eventsNamed(t *testing.T, s *Store, org int64, action store.Action) int64 {
	t.Helper()
	var n int64
	if err := s.DB.Model(&store.Event{}).Where("org_id = ? and action = ?", org, action.String()).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestACustomersMarkReachesTheWebhooks: a step a customer marks done goes to an endpoint
// that asked for onboarding.step_done, as a member's mark does.
func TestACustomersMarkReachesTheWebhooks(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	hooked(t, s, o, rcv, "onboarding.step_done")
	theirs, ours, hannah, plan := markedOnboarding(t, s, o)
	grant := store.CustomerGrant{OrgID: o.ID, OnboardingID: plan.ID, ContactID: hannah.ID}
	if err := s.DB.Create(&grant).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.CustomerSetStep(t.Context(), o.ID, &onboarding.CustomerAccess{Grant: grant, Org: *o, Onboarding: *plan, Contact: *hannah}, theirs.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOnboardingStep(t.Context(), o.ID, ours.ID, "done", "yes", "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, d := range deliveriesOf(t, s, o.ID) {
		types = append(types, d.Type)
	}
	if len(types) != 2 {
		t.Fatalf("the customer's and the member's marks should each be queued: %v", types)
	}
}

// TestAStepIsMarkedOnceWhenTwoMarkItAtOnce: two members pressing done together write one
// entry, and taking back a mark that was never made writes none.
func TestAStepIsMarkedOnceWhenTwoMarkItAtOnce(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	_, ours, _, _ := markedOnboarding(t, s, o)
	if err := s.SetOnboardingStep(t.Context(), o.ID, ours.ID, "done", "", "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if n := eventsNamed(t, s, o.ID, store.ActOnboardUndone); n != 0 {
		t.Fatalf("taking back a mark never made wrote %d entries", n)
	}
	for round := range 8 {
		var wg sync.WaitGroup
		for _, who := range []string{"Ada Lovelace", "Kit Moreau"} {
			wg.Go(func() {
				if err := s.SetOnboardingStep(t.Context(), o.ID, ours.ID, "done", "yes", who); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if n := eventsNamed(t, s, o.ID, store.ActOnboardDone); n != int64(round+1) {
			t.Fatalf("round %d: %d entries for marking it done", round, n)
		}
		if err := s.SetOnboardingStep(t.Context(), o.ID, ours.ID, "done", "", "Ada Lovelace"); err != nil {
			t.Fatal(err)
		}
	}
}
