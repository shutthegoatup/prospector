package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/seats"
	"github.com/shutthegoatup/prospector/internal/store"
)

func TestTheServersOperatorsAreReadAsAddresses(t *testing.T) {
	t.Parallel()
	for list, want := range map[string][]string{
		"":                                    nil,
		"  ":                                  nil,
		"ops@host.example":                    {"ops@host.example"},
		"Ops@Host.example, kim@host.example ": {"ops@host.example", "kim@host.example"},
	} {
		ops, err := ParseOperators(list)
		if err != nil || len(ops) != len(want) {
			t.Errorf("%q: %v %v", list, ops, err)
		}
		for _, w := range want {
			if !ops[w] {
				t.Errorf("%q: %s isn't an operator", list, w)
			}
		}
	}
	for _, bad := range []string{"ops", "ops@host.example,,kim@host.example", "Ops <ops@host.example>", "ops@host", "ops@host.example kim@host.example", "ops@host.example;kim@host.example"} {
		if _, err := ParseOperators(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// operatorServer is chargingServer with ops@host.example running it, signed in, and
// belonging to no organisation.
func operatorServer(t *testing.T, f *fakeStripe) (*Store, *store.Org, *httptest.Server, *http.Client, *http.Client) {
	t.Helper()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	mustUser(t, s, o, "ada@example.com", "Ada Lovelace", "owner")
	mustUser(t, s, nil, "ops@host.example", "Olu Host", "")
	srv := httptest.NewUnstartedServer(nil)
	ops, err := ParseOperators("ops@host.example")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Base: "http://" + srv.Listener.Addr().String(), Operators: ops}
	if f != nil {
		cfg.SeatsAPI, cfg.Seats = f.srv.URL, &seats.Config{SecretKey: "sk_test_1", WebhookSecrets: []string{stripeHooks}, Price: seatPrice}
	}
	srv.Config.Handler = New(s, cfg).Routes()
	srv.Start()
	t.Cleanup(srv.Close)
	return s, o, srv, signInAs(t, srv, "ada@example.com", "correct horse battery"), signInAs(t, srv, "ops@host.example", "correct horse battery")
}

// operatorCalls are every operation the spec tags operator, as method and path with
// their ids filled in for org.
func operatorCalls(t *testing.T, org int64) map[string][2]string {
	t.Helper()
	spec, err := api.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][2]string{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			tagged := strings.Contains(strings.Join(op.Tags, " "), "operator")
			under := strings.HasPrefix(path, "/api/v1/operator/")
			if tagged != under {
				t.Errorf("%s %s: tagged operator %v, under /api/v1/operator/ %v", method, path, tagged, under)
			}
			if !tagged {
				continue
			}
			if op.Responses.Status(http.StatusForbidden) == nil {
				t.Errorf("%s %s is refused to all but operators but doesn't say 403", method, path)
			}
			if op.Security == nil || len(*op.Security) != 1 || (*op.Security)[0]["session"] == nil {
				t.Errorf("%s %s should take a signed-in person only", method, path)
			}
			u := strings.NewReplacer("{id}", strconv.FormatInt(org, 10), "{waiver}", "1", "{invoice}", "in_1").Replace(path)
			calls[op.OperationID] = [2]string{method, u}
		}
	}
	if len(calls) == 0 {
		t.Fatal("no operator operations in the spec")
	}
	return calls
}

func TestOnlyTheServersOperatorsReachItsOperatorCalls(t *testing.T) {
	t.Parallel()
	s, o, srv, ada, ops := operatorServer(t, nil)
	key := keySecret(s.CreateKey(t.Context(), o.ID, "robot", []string{"read", "team:write", "settings:write"}, "Ada Lovelace"))

	// Listed, but the account was made by an owner with a first password they saw, and
	// whoever has it chose their own: the address was never proved.
	if _, err := s.InviteUser(t.Context(), "kim@host.example", "Kim", "first password seen"); err != nil {
		t.Fatal(err)
	}
	kim, _ := s.UserByEmail(t.Context(), "kim@host.example")
	if err := s.ChangePassword(t.Context(), kim, "first password seen", "mallory's own choice", ""); err != nil {
		t.Fatal(err)
	}
	mallory := signInAs(t, srv, "kim@host.example", "mallory's own choice")

	for name, c := range operatorCalls(t, o.ID) {
		for who, client := range map[string]*http.Client{"an owner": ada, "an unproved address": mallory} {
			if code, body := call(t, client, c[0], srv.URL+c[1], "application/json", map[string]any{"junk": true}); code != http.StatusForbidden {
				t.Errorf("%s as %s: %d %s", name, who, code, body)
			}
		}
		if code, body := asKey(t, c[0], srv.URL+c[1], key, map[string]any{"junk": true}); code != http.StatusForbidden {
			t.Errorf("%s with a key: %d %s", name, code, body)
		}
		if code, _ := call(t, http.DefaultClient, c[0], srv.URL+c[1], "application/json", nil); code != http.StatusUnauthorized {
			t.Errorf("%s signed out: %d", name, code)
		}
	}
	if code, body := call(t, ops, "GET", srv.URL+"/api/v1/operator/orgs", "", nil); code != http.StatusOK {
		t.Fatalf("the operator's list: %d %s", code, body)
	}
}

// operatorReq is a request signed in as email, on a session no sign-on limits.
func operatorReq(t *testing.T, s *Store, email string) *request.Req {
	t.Helper()
	u, err := s.UserByEmail(t.Context(), email)
	if err != nil {
		t.Fatal(err)
	}
	return &request.Req{User: u, Session: &store.Session{}}
}

func TestAnAddressProvedByAMailedLinkMakesAnOperator(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	if _, err := s.InviteUser(t.Context(), "kim@host.example", "Kim", "first password seen"); err != nil {
		t.Fatal(err)
	}
	kim, _ := s.UserByEmail(t.Context(), "kim@host.example")
	sess, _ := s.NewSession(t.Context(), kim.ID, 0)
	ops, _ := ParseOperators("kim@host.example")
	if ops.Operator(operatorReq(t, s, "kim@host.example")) {
		t.Fatal("an invited account was an operator")
	}
	token, err := s.ResetToken(t.Context(), kim.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RedeemPasswordToken(t.Context(), token, "kim's own password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(t.Context(), sess); err == nil {
		t.Fatal("a session from before the address was proved lasted")
	}
	q := operatorReq(t, s, "kim@host.example")
	if !ops.Operator(q) {
		t.Fatal("a proved, listed address isn't an operator")
	}
	q.Session.Limited = true
	if ops.Operator(q) {
		t.Fatal("a session one organisation's sign-on began ran the server")
	}
}

func TestAnOperatorSetsTermsGrantsWaiversAndRecordsPayments(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	s, o, srv, ada, ops := operatorServer(t, f)
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil); code != http.StatusCreated {
		t.Fatalf("starting to pay: %d %s", code, body)
	}
	for i := range 6 {
		mustUser(t, s, o, fmt.Sprintf("member%d@example.com", i), "Member", "member")
	}
	f.owe(t, srv, "in_1", 31*24*time.Hour)
	base := srv.URL + "/api/v1/operator/orgs/" + strconv.FormatInt(o.ID, 10)
	org := func(code int, body string, what string, want int) api.OperatorOrg {
		t.Helper()
		var got api.OperatorOrg
		if json.Unmarshal([]byte(body), &got); code != want {
			t.Fatalf("%s: %d %s", what, code, body)
		}
		return got
	}

	code, body := call(t, ops, "GET", srv.URL+"/api/v1/operator/orgs", "", nil)
	var list struct{ Items []api.OperatorOrg }
	if json.Unmarshal([]byte(body), &list); code != http.StatusOK || len(list.Items) != 1 {
		t.Fatalf("the list: %d %s", code, body)
	}
	if got := list.Items[0]; got.Slug != "alpha" || got.Members != 7 || got.Standing.Stage != "read_only" || got.UnpaidSince == nil || !got.Terms.Default || got.Terms.ReadOnlyDays != 30 {
		t.Fatalf("alpha in the list: %+v", got)
	}

	code, body = call(t, ops, "PUT", base+"/terms", "application/json", map[string]any{"read_only_days": 90, "locked_days": 120})
	if got := org(code, body, "longer terms", http.StatusOK); got.Standing.Stage != "grace" || got.Terms.Default || got.Terms.LockedDays != 120 {
		t.Fatalf("on longer terms: %+v", got)
	}
	if code, body := call(t, ops, "PUT", base+"/terms", "application/json", map[string]any{"read_only_days": 90, "locked_days": 60}); code != http.StatusBadRequest {
		t.Fatalf("locking before read-only: %d %s", code, body)
	}
	code, body = call(t, ops, "DELETE", base+"/terms", "", nil)
	if got := org(code, body, "the default again", http.StatusOK); got.Standing.Stage != "read_only" || !got.Terms.Default ||
		!slices.Equal(got.Standing.Blocks, []api.SeatStandingBlocks{"writes", "change"}) {
		t.Fatalf("back on the default: %+v", got)
	}

	until := time.Now().Add(10 * 24 * time.Hour).UTC().Truncate(time.Second)
	code, body = call(t, ops, "POST", base+"/waivers", "application/json", map[string]any{"lifts": []string{"writes", "entitlement", "change", "billing"}, "until": until, "reason": "renewal agreed", "granted_by": "someone else"})
	got := org(code, body, "a waiver", http.StatusCreated)
	if len(got.Waivers) != 1 || got.Waivers[0].GrantedBy != "ops@host.example" || !got.Waivers[0].Until.Equal(until) || got.Standing.Stage != "read_only" || len(got.Standing.Blocks) != 0 {
		t.Fatalf("under a waiver: %+v", got)
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/tasks", "application/json", map[string]any{"title": "Yachts", "brief": "Yacht builders."}); code != http.StatusCreated {
		t.Fatalf("a change under a waiver: %d %s", code, body)
	}
	if code, body := call(t, ops, "POST", base+"/waivers", "application/json", map[string]any{"lifts": []string{"writes"}, "until": time.Now().Add(-time.Hour), "reason": "late"}); code != http.StatusBadRequest {
		t.Fatalf("a waiver already over: %d %s", code, body)
	}
	if code, body := call(t, ops, "POST", base+"/waivers", "application/json", map[string]any{"lifts": []string{"writes", "entitlement", "change"}, "until": until, "reason": "free"}); code != http.StatusBadRequest {
		t.Fatalf("a waiver opening it while unbilled: %d %s", code, body)
	}
	code, body = call(t, ops, "DELETE", base+"/waivers/"+strconv.FormatInt(got.Waivers[0].Id, 10), "", nil)
	if got := org(code, body, "ending the waiver", http.StatusOK); len(got.Waivers) != 0 || len(got.Standing.Blocks) == 0 {
		t.Fatalf("once the waiver ended: %+v", got)
	}
	if code, _ := call(t, ops, "DELETE", base+"/waivers/"+strconv.FormatInt(got.Waivers[0].Id, 10), "", nil); code != http.StatusNotFound {
		t.Fatalf("ending it again: %d", code)
	}
	var ended store.SeatWaiver
	if s.DB.First(&ended, got.Waivers[0].Id); ended.EndedAt == nil || ended.EndedBy != "ops@host.example" {
		t.Fatalf("the ended waiver's record: %+v", ended)
	}

	code, body = call(t, ops, "GET", base+"/invoices", "", nil)
	if code != http.StatusOK || !strings.Contains(body, `"id":"in_1"`) || !strings.Contains(body, "invoice.stripe.example/in_1") {
		t.Fatalf("what it owes: %d %s", code, body)
	}
	if code, body := call(t, ops, "POST", base+"/invoices/in_9/paid", "application/json", map[string]any{"reference": "transfer 42"}); code != http.StatusNotFound {
		t.Fatalf("paying an invoice it doesn't owe: %d %s", code, body)
	}
	code, body = call(t, ops, "POST", base+"/invoices/in_1/paid", "application/json", map[string]any{"reference": "transfer 42"})
	if got := org(code, body, "paid by transfer", http.StatusOK); got.UnpaidSince != nil || got.Standing.Stage != "active" {
		t.Fatalf("once paid by transfer: %+v", got)
	}
	var paid store.SeatPayment
	if s.DB.Where("stripe_invoice = ?", "in_1").First(&paid); paid.RecordedBy != "ops@host.example" || paid.Reference != "transfer 42" {
		t.Fatalf("the payment's record: %+v", paid)
	}
	if keys := f.changes("seats-paid:"); len(keys) != 1 || keys[0] != "seats-paid:"+strconv.FormatInt(paid.ID, 10) {
		t.Fatalf("telling Stripe: %v", keys)
	}

	for _, action := range []store.Action{store.ActSeatsTerms, store.ActSeatsWaive, store.ActSeatsUnwaive, store.ActSeatsPaid} {
		var n int64
		if s.DB.Model(&store.Event{}).Where(`org_id = ? and action = ? and "user" = ?`, o.ID, action.String(), "ops@host.example").Count(&n); n == 0 {
			t.Errorf("%s isn't in alpha's history", action)
		}
	}
}

func TestAnOperatorOfAServerThatDoesntChargeStillSetsTerms(t *testing.T) {
	t.Parallel()
	_, o, srv, _, ops := operatorServer(t, nil)
	base := srv.URL + "/api/v1/operator/orgs/" + strconv.FormatInt(o.ID, 10)
	if code, body := call(t, ops, "PUT", base+"/terms", "application/json", map[string]any{"read_only_days": 0, "locked_days": 0}); code != http.StatusOK || !strings.Contains(body, `"stage":"active"`) {
		t.Fatalf("terms off: %d %s", code, body)
	}
	if code, _ := call(t, ops, "GET", base+"/invoices", "", nil); code != http.StatusNotFound {
		t.Fatalf("what is owed, not charging: %d", code)
	}
	if code, _ := call(t, ops, "PUT", srv.URL+"/api/v1/operator/orgs/999999/terms", "application/json", map[string]any{"read_only_days": 1, "locked_days": 2}); code != http.StatusNotFound {
		t.Fatalf("an organisation that isn't: %d", code)
	}
	// Belonging to no organisation, the operator is sent to their own page.
	ops.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := ops.Get(srv.URL + "/")
	if err != nil || res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/operator" {
		t.Fatalf("an operator's home: %v %v", res, err)
	}
}
