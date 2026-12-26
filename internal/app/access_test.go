package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/store"
)

type answer struct {
	Decision bool
	Context  struct {
		Reason   string
		Error    any
		Standing *struct{ Stage string }
		Quota    *struct{ Used, HardLimit int64 }
	}
}

// says is an answer in a word: yes, a refusal's reason, or that there was none.
func (a answer) says() string {
	switch {
	case a.Context.Error != nil:
		return "no answer"
	case a.Decision:
		return "yes"
	}
	return a.Context.Reason
}

func checks(user, org string, actions ...mayi.Action) map[string]any {
	var each []map[string]any
	for _, a := range actions {
		each = append(each, map[string]any{"action": map[string]string{"name": a.Name()}, "resource": mayi.Resource{Type: a.Resource(), ID: org}})
	}
	return map[string]any{"subject": mayi.Subject{Type: "user", ID: user}, "evaluations": each}
}

func asks(t *testing.T, as *http.Client, at string, user int64, actions ...mayi.Action) map[mayi.Action]answer {
	t.Helper()
	code, body := call(t, as, "POST", at+"/o/alpha/api/v1/access/evaluations", "application/json", checks(itoa(user), "alpha", actions...))
	var got struct{ Evaluations []answer }
	if err := json.Unmarshal([]byte(body), &got); code != http.StatusOK || err != nil || len(got.Evaluations) != len(actions) {
		t.Fatalf("asking what someone may do: %d %s", code, body)
	}
	out := map[mayi.Action]answer{}
	for i, a := range actions {
		out[a] = got.Evaluations[i]
	}
	return out
}

func TestAPageIsToldWhatTheAPIThenDoes(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	f.card = true
	s, o, _, srv, ada := chargingServer(t, f)
	owner := must(s.UserByEmail(t.Context(), "ada@example.com"))
	grace := mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	reader := mustUser(t, s, o, "alan@example.com", "Alan Turing", "member")
	for id, areas := range map[int64][]string{grace.ID: {"sales"}, reader.ID: {}} {
		if err := s.SetAreas(t.Context(), o.ID, id, areas); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 {
		mustUser(t, s, o, fmt.Sprintf("member%d@example.com", i), "Member", "member")
	}
	people := []struct {
		name string
		id   int64
		as   *http.Client
	}{
		{"an owner", owner.ID, ada},
		{"someone in sales", grace.ID, signInAs(t, srv, "grace@example.com", "correct horse battery")},
		{"a reader", reader.ID, signInAs(t, srv, "alan@example.com", "correct horse battery")},
	}
	base := srv.URL + "/o/alpha/api/v1/"
	invited := 0
	tries := []struct {
		actions      []mayi.Action
		method, path string
		body         func() any
	}{
		{[]mayi.Action{access.Read}, "GET", "tasks", nil},
		{[]mayi.Action{access.Enter}, "GET", "nav", nil},
		{[]mayi.Action{access.ChangeSales}, "POST", "tasks", func() any { return map[string]any{"title": "Yachts", "brief": "Yacht builders."} }},
		{[]mayi.Action{access.ChangeSupport}, "DELETE", "subscriptions/999", nil},
		{[]mayi.Action{access.ChangeSettings}, "DELETE", "offerings/999", nil},
		{[]mayi.Action{access.Suppress}, "POST", "suppressions", func() any { return map[string]any{"email": "edsger@eindhoven.example"} }},
		{[]mayi.Action{access.ReadWebhooks}, "GET", "webhooks", nil},
		{[]mayi.Action{access.ConfigureAgents}, "DELETE", "agents/999", nil},
		{[]mayi.Action{access.RevokeKey}, "DELETE", "keys/999", nil},
		{[]mayi.Action{access.ExportOrg}, "POST", "export", func() any { return struct{}{} }},
		{[]mayi.Action{access.ChangeMember}, "PATCH", "members/999", func() any { return map[string]any{"role": "member"} }},
		{[]mayi.Action{access.RemoveMember}, "DELETE", "members/999", nil},
		{[]mayi.Action{access.PayForSeats}, "POST", "seats/card", nil},
		// Every member these add is past the free seats.
		{[]mayi.Action{access.InviteMember, access.AddSeat}, "POST", "members", func() any {
			invited++
			return map[string]any{"email": fmt.Sprintf("invited%d@example.com", invited)}
		}},
	}
	agree := func(when string) {
		t.Helper()
		for _, p := range people {
			for _, try := range tries {
				told := asks(t, p.as, srv.URL, p.id, try.actions...)
				says := "yes"
				for _, a := range try.actions {
					if says == "yes" {
						says = told[a].says()
					}
				}
				var body any
				if try.body != nil {
					body = try.body()
				}
				code, got := call(t, p.as, try.method, base+try.path, "application/json", body)
				var no refusal
				_ = json.Unmarshal([]byte(got), &no)
				did := "yes"
				if code == http.StatusForbidden {
					if did = strings.TrimPrefix(no.Type, "https://shutthegoatup.com/mayi/problems/"); did == "about:blank" {
						did = "rbac"
					}
				}
				if says != did {
					t.Errorf("%s, %s is told %q of %s and then %s %s says %q: %d %s", when, p.name, says, try.actions[0].Name(), try.method, try.path, did, code, got)
				}
			}
		}
	}
	agree("at the free seats")
	if q := asks(t, ada, srv.URL, owner.ID, access.InviteMember)[access.InviteMember]; q.says() != "quota" || q.Context.Quota == nil || q.Context.Quota.Used != 5 || q.Context.Quota.HardLimit != 5 {
		t.Fatalf("inviting past the free seats: %+v", q)
	}

	if code, body := call(t, ada, "POST", base+"seats/subscription", "application/json", nil); code != http.StatusCreated {
		t.Fatalf("starting to pay: %d %s", code, body)
	}
	agree("paying")
	day := 24 * time.Hour
	f.owe(t, srv, "in_1", 31*day)
	agree("read-only")
	waiver := must(s.WaiveSeatTerms(t.Context(), o.ID, []mayi.Block{mayi.BlockWrites}, time.Now().Add(day), "Ada at the host", "renewal agreed"))
	agree("read-only, with writes waived")
	if err := s.EndSeatWaiver(t.Context(), o.ID, waiver.ID, "test"); err != nil {
		t.Fatal(err)
	}
	f.owe(t, srv, "in_1", 61*day)
	agree("locked")
	f.settles(t, srv, "in_1", "invoice.paid")
	if err := s.DB.Model(&store.SeatAccount{}).Where("org_id = ?", o.ID).Update("status", "canceled").Error; err != nil {
		t.Fatal(err)
	}
	if st := must(s.SeatStanding(t.Context(), o.ID)); st.Stage != "no_plan" {
		t.Fatalf("cancelled, past the free seats: %+v", st)
	}
	agree("with no plan")
}

func TestAPageAsksOnlyOfItsOwnPersonAndOrganisation(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	beta := mustOrg(t, s, "beta")
	owner := must(s.UserByEmail(t.Context(), "ada@example.com"))
	if err := s.AddMember(t.Context(), beta.ID, owner.ID, "owner", owner.Name, "test"); err != nil {
		t.Fatal(err)
	}
	grace := mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	at := srv.URL + "/o/alpha/api/v1/access/evaluations"

	if code, body := call(t, ada, "POST", at, "application/json", checks(itoa(grace.ID), "alpha", access.Read)); code != http.StatusForbidden || !strings.Contains(body, `"type":"about:blank"`) {
		t.Errorf("asking of someone else: %d %s", code, body)
	}
	code, body := call(t, ada, "POST", at, "application/json", checks(itoa(owner.ID), "beta", access.Read))
	_, nowhere := call(t, ada, "POST", at, "application/json", checks(itoa(owner.ID), "nowhere", access.Read))
	if code != http.StatusOK || !strings.Contains(body, `"reason":"rbac"`) || body != nowhere {
		t.Errorf("asking of another organisation: %d %s, and of none: %s", code, body, nowhere)
	}
	if code, body := call(t, http.DefaultClient, "POST", at, "application/json", checks(itoa(owner.ID), "alpha", access.Read)); code != http.StatusUnauthorized {
		t.Errorf("asking signed out: %d %s", code, body)
	}
	key := keySecret(s.CreateKey(t.Context(), o.ID, "robot", []string{"read"}, "Ada Lovelace"))
	if code, body := asKey(t, "POST", at, key, checks(itoa(owner.ID), "alpha", access.Read)); code != http.StatusForbidden {
		t.Errorf("a key asking: %d %s", code, body)
	}
	if code, body := call(t, ada, "POST", at, "application/json", map[string]any{"subject": "ada"}); code != http.StatusBadRequest {
		t.Errorf("asking nothing: %d %s", code, body)
	}
}
