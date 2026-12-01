package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/store"
)

func toCall(t *testing.T, s *Store, o *store.Org, name, company, phone string) *store.Contact {
	t.Helper()
	c := must(s.QuickAddPerson(o, crm.QuickAdd{Name: name, Company: company}, "Ada Lovelace"))
	if err := s.Update(o.ID, c.ID, "phone", phone, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	return must(s.ContactByID(o.ID, c.ID))
}

func claimOf(t *testing.T, client *http.Client, base string, body map[string]any) (int, api.OutreachClaim, string) {
	t.Helper()
	code, said := call(t, client, "POST", base+"claims", "application/json", body)
	var claim api.OutreachClaim
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(said), &claim); err != nil {
			t.Fatal(err)
		}
	}
	return code, claim, said
}

func callCards(t *testing.T, client *http.Client, base string) []api.DueCard {
	t.Helper()
	return readToday(t, client, base+"today?step=call").Items
}

func TestAClaimMovesACompanyDownForEveryoneElse(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	grace := signInAs(t, srv, "grace@example.com", "correct horse battery")
	base := srv.URL + "/o/alpha/api/v1/"
	iris := toCall(t, s, o, "Iris Vane", "Corvane Boats", "+44 20 7946 0321")
	toCall(t, s, o, "Hannah Pryce", "Larkmoor Yachts", "+44 20 7946 0322")
	toCall(t, s, o, "Tobias Wren", "Fjordline Saunas", "+44 20 7946 0323")
	if first := callCards(t, grace, base)[0]; first.Id != iris.ID {
		t.Fatalf("Iris should be first before anyone claims her: %s", first.Name)
	}

	code, claim, said := claimOf(t, ada, base, map[string]any{"contact_id": iris.ID})
	if code != http.StatusOK || !claim.Mine || claim.By != "Ada Lovelace" || claim.CompanyId != *iris.CompanyID || !claim.Until.After(time.Now().Add(14*time.Minute)) {
		t.Fatalf("claiming: %d %s", code, said)
	}

	theirs := callCards(t, grace, base)
	last := theirs[len(theirs)-1]
	if last.Id != iris.ID || last.Claim == nil || last.Claim.Mine || last.Claim.By != "Ada Lovelace" {
		t.Fatalf("someone else's claim should put Iris last, saying who: %+v", theirs)
	}
	if theirs[len(theirs)-2].Next != iris.ID || last.Next != 0 {
		t.Errorf("marking the last free card should move on to the claimed one, and that to none: %+v", theirs)
	}
	mine := callCards(t, ada, base)
	if mine[0].Id != iris.ID || mine[0].Claim == nil || !mine[0].Claim.Mine {
		t.Errorf("your own claim stays where it was: %+v", mine)
	}

	if code, _, said := claimOf(t, grace, base, map[string]any{"contact_id": iris.ID}); code != http.StatusConflict ||
		!strings.Contains(said, `"type":"/api/problems/claimed"`) || !strings.Contains(said, "Ada Lovelace") {
		t.Fatalf("claiming someone else's company: %d %s", code, said)
	}
	time.Sleep(10 * time.Millisecond)
	if code, again, _ := claimOf(t, ada, base, map[string]any{"contact_id": iris.ID}); code != http.StatusOK || again.Id != claim.Id ||
		!again.Since.Equal(claim.Since) || !again.Until.After(claim.Until) {
		t.Errorf("claiming again should renew it from when it began: %+v then %+v", claim, again)
	}

	code, taken, said := claimOf(t, grace, base, map[string]any{"contact_id": iris.ID, "take_over": true})
	if code != http.StatusOK || !taken.Mine || taken.By != "Grace Hopper" {
		t.Fatalf("taking it over: %d %s", code, said)
	}
	if code, _ := call(t, ada, "DELETE", base+"claims/"+strconv.FormatInt(taken.Id, 10), "", nil); code != http.StatusNotFound {
		t.Errorf("letting go of someone else's claim: %d", code)
	}
	if code, _ := call(t, grace, "DELETE", base+"claims/"+strconv.FormatInt(taken.Id, 10), "", nil); code != http.StatusNoContent {
		t.Errorf("letting go of your own: %d", code)
	}
	if callCards(t, ada, base)[0].Claim != nil {
		t.Error("a claim let go of is still shown")
	}

	if code, _, _ := claimOf(t, ada, base, map[string]any{"contact_id": iris.ID}); code != http.StatusOK {
		t.Fatal("claiming after it was let go of")
	}
	if code, said := call(t, ada, "POST", base+"marks", "application/json", map[string]any{"contact_id": iris.ID, "step": "call"}); code != http.StatusOK {
		t.Fatalf("marking: %d %s", code, said)
	}
	if left := must(s.LiveClaims(o.ID, time.Now())); len(left) != 0 {
		t.Errorf("marking should end your claim: %+v", left)
	}

	reader, _ := apiKey(t, s, o, "reader", "read")
	if code, _ := asKey(t, "POST", base+"claims", reader, map[string]any{"contact_id": iris.ID}); code != http.StatusForbidden {
		t.Errorf("a key that can't record outcomes claiming: %d", code)
	}
}

func TestAClaimLapsesByItself(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	c := must(s.QuickAddPerson(o, crm.QuickAdd{Name: "Iris Vane", Company: "Corvane Boats"}, "Ada Lovelace"))
	company, now := *c.CompanyID, time.Now()
	if _, taken, err := s.ClaimCompany(o.ID, company, 0, "user:1", "Ada", false, now); err != nil || !taken {
		t.Fatal(taken, err)
	}
	later := now.Add(crm.ClaimFor + time.Second)
	if live := must(s.LiveClaims(o.ID, later)); len(live) != 0 {
		t.Errorf("a claim past its time is still live: %+v", live)
	}
	claim, taken, err := s.ClaimCompany(o.ID, company, 0, "user:2", "Grace", false, later)
	if err != nil || !taken || claim.Actor != "Grace" || claim.ClaimedAt.Sub(later).Abs() > time.Millisecond {
		t.Errorf("a lapsed claim should go to whoever asks next, starting afresh: %+v %v %v", claim, taken, err)
	}
	if _, _, err := s.ClaimCompany(o.ID, company+1000, 0, "user:2", "Grace", false, later); !errors.As(err, new(store.NotFound)) {
		t.Errorf("claiming a company that isn't here: %v", err)
	}
}

func TestAClaimStaysInItsOrganisation(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	alpha, beta := mustOrg(t, s, "alpha"), mustOrg(t, s, "beta")
	c := must(s.QuickAddPerson(alpha, crm.QuickAdd{Name: "Iris Vane", Company: "Corvane Boats"}, "Ada Lovelace"))
	company, now := *c.CompanyID, time.Now()
	claim, _, err := s.ClaimCompany(alpha.ID, company, 0, "user:1", "Ada", false, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimCompany(beta.ID, company, 0, "user:1", "Ada", true, now); !errors.As(err, new(store.NotFound)) {
		t.Errorf("another organisation claiming alpha's company: %v", err)
	}
	if err := s.LetGoOfClaim(beta.ID, claim.ID, "user:1"); !errors.As(err, new(store.NotFound)) {
		t.Errorf("another organisation letting go of alpha's claim: %v", err)
	}
	if err := s.ClaimDone(beta.ID, company, 0, "user:1"); err != nil {
		t.Fatal(err)
	}
	if live := must(s.LiveClaims(beta.ID, now)); len(live) != 0 {
		t.Errorf("another organisation sees alpha's claims: %+v", live)
	}
	if live := must(s.LiveClaims(alpha.ID, now)); len(live) != 1 || live[0].Holder != "user:1" {
		t.Errorf("alpha's claim should be untouched: %+v", live)
	}
}

func TestAnotherOfferingsClaimLeavesTheCompanyFree(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	grace := signInAs(t, srv, "grace@example.com", "correct horse battery")
	base := srv.URL + "/o/alpha/api/v1/"
	retainers := must(s.AddOffering(o.ID, store.Offering{Name: "Retainers"}, "Ada Lovelace"))
	ours := toCall(t, s, o, "Iris Vane", "Corvane Boats", "+44 20 7946 0321")
	theirs := toCall(t, s, o, "Kit Moreau", "Corvane Boats", "+44 20 7946 0324")
	if err := s.DB.Model(&store.Contact{}).Where("id = ?", theirs.ID).Update("offering_id", retainers.ID).Error; err != nil {
		t.Fatal(err)
	}
	if code, _, said := claimOf(t, grace, base, map[string]any{"contact_id": theirs.ID}); code != http.StatusOK {
		t.Fatalf("claiming for Retainers: %d %s", code, said)
	}
	for _, c := range callCards(t, ada, base) {
		switch c.Id {
		case ours.ID:
			if c.Claim != nil || len(c.Elsewhere) != 1 || c.Elsewhere[0].By != "Grace Hopper" || c.Elsewhere[0].Offering != "Retainers" || c.Offering != "" {
				t.Errorf("the company is free for the organisation's own offering, saying who is on it for Retainers: %+v", c)
			}
		default:
			if c.Claim == nil || c.Claim.Mine || c.Offering != "Retainers" {
				t.Errorf("the Retainers card is Grace's: %+v", c)
			}
		}
	}
}

func TestACardMarkedByOneIsRefusedToTheNext(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	grace := signInAs(t, srv, "grace@example.com", "correct horse battery")
	marks := srv.URL + "/o/alpha/api/v1/marks"
	iris := toCall(t, s, o, "Iris Vane", "Corvane Boats", "+44 20 7946 0321")
	fromCall := func(step string) map[string]any {
		return map[string]any{"contact_id": iris.ID, "step": step, "from_card": "call"}
	}

	if code, said := call(t, ada, "POST", marks, "application/json", fromCall("call")); code != http.StatusOK {
		t.Fatalf("the first mark: %d %s", code, said)
	}
	for _, step := range []string{"call", "declined", "replied"} {
		code, said := call(t, grace, "POST", marks, "application/json", fromCall(step))
		if code != http.StatusConflict || !strings.Contains(said, `"type":"/api/problems/already_marked"`) || !strings.Contains(said, "Ada Lovelace has already marked this") {
			t.Errorf("marking %s from a call card Ada had marked: %d %s", step, code, said)
		}
	}
	if code, said := call(t, grace, "POST", marks, "application/json", map[string]any{"contact_id": iris.ID, "step": "call", "from_card": "linkedin"}); code != http.StatusBadRequest {
		t.Errorf("a mark the card doesn't offer: %d %s", code, said)
	}
	if code, said := call(t, grace, "POST", marks, "application/json", map[string]any{"contact_id": iris.ID, "step": "call"}); code != http.StatusOK {
		t.Errorf("marking again from no card, as correcting a date does: %d %s", code, said)
	}
	if n := eventsNamed(t, s, o.ID, store.Marked.Of("call")); n != 2 {
		t.Errorf("the refused marks should leave no entry: %d", n)
	}
	if n := eventsNamed(t, s, o.ID, store.Marked.Of("declined")); n != 0 {
		t.Errorf("a refused decline left %d entries", n)
	}
}

func TestOfTwoMarksAtOnceOnlyOneIsTaken(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	for round := range 8 {
		c := must(s.QuickAddPerson(o, crm.QuickAdd{Name: "Iris Vane " + strconv.Itoa(round), Company: "Corvane Boats"}, "Ada Lovelace"))
		var wg sync.WaitGroup
		var mu sync.Mutex
		took, refused := 0, 0
		for who, step := range map[string]string{"Ada Lovelace": "call", "Grace Hopper": "declined"} {
			wg.Go(func() {
				err := s.AgentMark(o.ID, store.Actor{Name: who}, research.MarkIn{ContactID: c.ID, Step: step, FromCard: "call"})
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					took++
				case errors.As(err, new(crm.AlreadyMarked)):
					refused++
				default:
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if took != 1 || refused != 1 {
			t.Fatalf("round %d: %d taken, %d refused", round, took, refused)
		}
	}
}
