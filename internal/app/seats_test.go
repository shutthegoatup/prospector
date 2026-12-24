package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/seats"
	"github.com/shutthegoatup/prospector/internal/store"
)

// fakeStripe is as much of Stripe as seat billing asks: a customer and its card, one
// subscription to the seat price, its quantity, the portal and invoices. A key sent again gets its first
// answer, as Stripe's idempotency keys do.
type fakeStripe struct {
	srv  *httptest.Server
	mu   sync.Mutex
	subs map[string]map[string]any
	// card is a card on the customer, which declines when declines is set.
	card, declines bool
	replies        map[string]string
	// keys are the idempotency keys of each change, in order; flows the portal pages asked for.
	keys  []string
	flows []string
	// failNext answers the next subscription made, once made, with a fault of Stripe's own.
	failNext bool
}

const (
	seatPrice   = "price_seat"
	stripeHooks = "whsec_test"
)

func newFakeStripe(t *testing.T) *fakeStripe {
	f := &fakeStripe{subs: map[string]map[string]any{}, replies: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeStripe) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	key := r.Header.Get("Idempotency-Key")
	if key != "" {
		f.keys = append(f.keys, key)
		if reply, ok := f.replies[key]; ok {
			if strings.HasPrefix(reply, `{"error"`) {
				http.Error(w, reply, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(reply))
			return
		}
	}
	var reply string
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/customers":
		reply = `{"id":"cus_1"}`
	case r.Method == http.MethodGet && r.URL.Path == "/v1/customers/cus_1":
		reply = `{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":null}}`
		if f.card {
			reply = `{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":"pm_1"}}`
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/subscriptions":
		id := "sub_" + strconv.Itoa(len(f.subs)+1)
		quantity, _ := strconv.Atoi(r.Form.Get("items[0][quantity]"))
		status := "active"
		switch {
		case quantity <= seats.Free:
		case !f.card:
			reply = `{"error":{"type":"invalid_request_error","message":"This customer has no attached payment source or default payment method."}}`
			f.replies[key] = reply
			http.Error(w, reply, http.StatusBadRequest)
			return
		case f.declines:
			status = "incomplete"
		}
		meta := map[string]any{}
		for k, v := range r.Form {
			if name, ok := strings.CutPrefix(k, "metadata["); ok {
				meta[strings.TrimSuffix(name, "]")] = v[0]
			}
		}
		f.subs[id] = map[string]any{"id": id, "status": status, "quantity": quantity, "metadata": meta}
		reply = f.subJSON(id)
		if f.failNext {
			f.failNext = false
			f.replies[key] = reply
			http.Error(w, `{"error":{"type":"api_error","message":"try again"}}`, http.StatusInternalServerError)
			return
		}
	case strings.HasPrefix(r.URL.Path, "/v1/subscriptions/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/subscriptions/")
		sub, ok := f.subs[id]
		if !ok {
			http.Error(w, `{"error":{"type":"invalid_request_error","message":"No such subscription"}}`, http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPost {
			sub["quantity"], _ = strconv.Atoi(r.Form.Get("items[0][quantity]"))
		}
		reply = f.subJSON(id)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/billing_portal/sessions":
		f.flows = append(f.flows, r.Form.Get("flow_data[type]"))
		reply = `{"url":"https://billing.stripe.example/session"}`
	case r.Method == http.MethodGet && r.URL.Path == "/v1/invoices":
		reply = `{"has_more":false,"data":[{"id":"in_1","status":"open","total":1000,"currency":"gbp","hosted_invoice_url":"https://invoice.stripe.example/in_1"}]}`
	default:
		http.Error(w, `{"error":{"type":"invalid_request_error","message":"unexpected"}}`, http.StatusBadRequest)
		return
	}
	if key != "" {
		f.replies[key] = reply
	}
	_, _ = w.Write([]byte(reply))
}

func (f *fakeStripe) subJSON(id string) string {
	sub := f.subs[id]
	b, _ := json.Marshal(map[string]any{"id": id, "customer": "cus_1", "status": sub["status"], "metadata": sub["metadata"],
		"items": map[string]any{"data": []any{map[string]any{"id": "si_" + id, "quantity": sub["quantity"],
			"current_period_end": time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC).Unix(), "price": map[string]any{"id": seatPrice}}}}})
	return string(b)
}

func (f *fakeStripe) set(id, field string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[id][field] = v
}

func (f *fakeStripe) quantity(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subs[id]["quantity"].(int)
}

func (f *fakeStripe) changes(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, k := range f.keys {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}

// event is Stripe's signed event about sub, carrying what it said when it was sent.
func (f *fakeStripe) event(t *testing.T, sub, status string) (body, signature string) {
	t.Helper()
	f.mu.Lock()
	snapshot := map[string]any{}
	maps.Copy(snapshot, f.subs[sub])
	f.mu.Unlock()
	snapshot["status"] = status
	return signed(map[string]any{"id": "evt_" + sub + status, "type": "customer.subscription.updated", "created": time.Now().Unix(),
		"data": map[string]any{"object": snapshot}})
}

// customerEvent is the customer.updated the portal's card flow makes Stripe send, about
// org's customer, carrying no card: what is kept is what Stripe has when it arrives.
func customerEvent(org int64) (body, signature string) {
	return signed(map[string]any{"id": "evt_cus_1", "type": "customer.updated", "created": time.Now().Unix(),
		"data": map[string]any{"object": map[string]any{"id": "cus_1", "object": "customer", "metadata": map[string]any{"org": strconv.FormatInt(org, 10)}}}})
}

func signed(event map[string]any) (body, signature string) {
	b, _ := json.Marshal(event)
	at := time.Now().Unix()
	mac := hmac.New(sha256.New, []byte(stripeHooks))
	fmt.Fprintf(mac, "%d.%s", at, b)
	return string(b), fmt.Sprintf("t=%d,v1=%s", at, hex.EncodeToString(mac.Sum(nil)))
}

// chargingServer is a server that charges for seats through f, with Ada, an owner of
// alpha, signed in.
func chargingServer(t *testing.T, f *fakeStripe) (*Store, *store.Org, *App, *httptest.Server, *http.Client) {
	t.Helper()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	mustUser(t, s, o, "ada@example.com", "Ada Lovelace", "owner")
	srv := httptest.NewUnstartedServer(nil)
	a := New(s, Config{Base: "http://" + srv.Listener.Addr().String(), SeatsAPI: f.srv.URL,
		Seats: &seats.Config{SecretKey: "sk_test_1", WebhookSecrets: []string{stripeHooks}, Price: seatPrice}})
	srv.Config.Handler = a.Routes()
	srv.Start()
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	ada := &http.Client{Jar: jar}
	if res, err := signInWith(ada, srv.URL, "ada@example.com", "correct horse battery"); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("signing in: %v %v", res, err)
	}
	return s, o, a, srv, ada
}

// stripePosts is Stripe posting to srv's /hooks/stripe, answering with the status.
func stripePosts(t *testing.T, srv *httptest.Server) func(body, signature string) int {
	return func(body, signature string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/hooks/stripe", strings.NewReader(body))
		req.Header.Set("Stripe-Signature", signature)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
}

func countSeats(t *testing.T, s *Store, a *App) {
	t.Helper()
	workDue(t, s, 0, []worked{{store.QueueSeats, store.RowWork(a.sendSeatCount), 1}})
}

type notEntitled struct {
	Type, Detail, Reason, Feature string
	Status, Limit, Used           int
	UpgradeURL                    string `json:"upgrade_url"`
}

func TestASixthMemberWaitsForTheSeatsToBePaidFor(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	s, o, a, srv, ada := chargingServer(t, f)
	for i := range 4 {
		mustUser(t, s, o, fmt.Sprintf("member%d@example.com", i), "Member "+strconv.Itoa(i), "member")
	}
	members := srv.URL + "/o/alpha/api/v1/members"

	code, body := call(t, ada, "POST", members, "application/json", map[string]any{"email": "edsger@example.com"})
	var refused notEntitled
	if json.Unmarshal([]byte(body), &refused); code != http.StatusPaymentRequired || refused.Type != "https://shutthegoatup.com/problems/not-entitled" ||
		refused.Reason != "limit" || refused.Feature != "members" || refused.Limit != 5 || refused.Used != 5 ||
		refused.UpgradeURL != "/o/alpha/settings" || !strings.Contains(refused.Detail, "5 free seats") {
		t.Fatalf("a sixth member before paying: %d %s", code, body)
	}
	if _, err := s.UserByEmail(t.Context(), "edsger@example.com"); err == nil {
		t.Fatal("refusing a sixth member still made them an account")
	}
	key := keySecret(s.CreateKey(t.Context(), o.ID, "robot", []string{"team:write"}, "Ada Lovelace"))
	if code, body := asKey(t, "POST", members, key, map[string]any{"email": "edsger@example.com"}); code != http.StatusPaymentRequired {
		t.Fatalf("a key adding a sixth member before paying: %d %s", code, body)
	}
	// As the CLI adds someone who already has an account.
	barbara := mustUser(t, s, nil, "barbara@example.com", "Barbara Liskov", "")
	if err := s.AddMember(t.Context(), o.ID, barbara.ID, "member", barbara.Name, "cli"); err == nil || !strings.Contains(err.Error(), "limit of 5") {
		t.Fatalf("adding a sixth member from the CLI: %v", err)
	}
	// A role isn't a seat.
	m0, _ := s.UserByEmail(t.Context(), "member0@example.com")
	if code, body := call(t, ada, "PATCH", members+"/"+itoa(m0.ID), "application/json", map[string]any{"role": "owner"}); code != http.StatusOK {
		t.Fatalf("changing a role at the free seats: %d %s", code, body)
	}

	if code, body := asKey(t, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", key, nil); code != http.StatusForbidden {
		t.Fatalf("a key started paying: %d %s", code, body)
	}
	code, body = call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/card", "application/json", nil)
	if code != http.StatusOK || !strings.Contains(body, "billing.stripe.example") || len(f.flows) != 1 || f.flows[0] != "payment_method_update" {
		t.Fatalf("putting a card on file: %d %s %v", code, body, f.flows)
	}
	code, body = call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil)
	var got api.Seats
	if json.Unmarshal([]byte(body), &got); code != http.StatusCreated || !got.Paying || got.HasCard || got.Subscription == nil ||
		got.Subscription.Status != "active" || got.Subscription.Quantity != 5 {
		t.Fatalf("starting to pay at five members: %d %s", code, body)
	}
	var started int64
	if s.DB.Model(&store.Event{}).Where("org_id = ? and action = ? and value = '5'", o.ID, store.ActSeatsStart.String()).Count(&started); started != 1 {
		t.Fatalf("starting to pay is in the history %d times", started)
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil); code != http.StatusConflict {
		t.Fatalf("starting to pay twice: %d %s", code, body)
	}
	countSeats(t, s, a)

	if code, body := call(t, ada, "POST", members, "application/json", map[string]any{"email": "edsger@example.com"}); code != http.StatusCreated {
		t.Fatalf("a sixth member once paying: %d %s", code, body)
	}
	countSeats(t, s, a)
	if q := f.quantity("sub_1"); q != 6 {
		t.Fatalf("Stripe charges for %d seats after a sixth joined", q)
	}
	if _, err := s.RemoveMember(t.Context(), o.ID, m0.ID, "test"); err != nil {
		t.Fatal(err)
	}
	countSeats(t, s, a)
	if q := f.quantity("sub_1"); q != 5 {
		t.Fatalf("Stripe charges for %d seats after one left", q)
	}
	// Each count is keyed by the membership it was counted from, so none repeats another.
	if got := f.changes("seats:"); len(got) != 2 || got[0] != "seats:sub_1:1" || got[1] != "seats:sub_1:2" {
		t.Fatalf("the seat counts' keys: %v", got)
	}
	if acct, _ := s.SeatAccount(t.Context(), o.ID); acct.Quantity != 5 || acct.MembersVersion != 2 {
		t.Fatalf("the account kept: %+v", acct)
	}
}

func TestStripesEventsKeepTheSubscriptionAsStripeHasIt(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	s, o, _, srv, ada := chargingServer(t, f)
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil); code != http.StatusCreated {
		t.Fatalf("starting to pay: %d %s", code, body)
	}
	post := stripePosts(t, srv)

	// The retries ran out after the event was sent: what is kept is what Stripe has now.
	body, signature := f.event(t, "sub_1", "past_due")
	f.set("sub_1", "status", "unpaid")
	if code := post(body, signature); code != http.StatusNoContent {
		t.Fatalf("Stripe's event: %d", code)
	}
	if acct, _ := s.SeatAccount(t.Context(), o.ID); acct.Status != "unpaid" || seats.Paying(acct) {
		t.Fatalf("the account after the event: %+v", acct)
	}
	for i := range 4 {
		mustUser(t, s, o, fmt.Sprintf("member%d@example.com", i), "Member", "member")
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/members", "application/json", map[string]any{"email": "edsger@example.com"}); code != http.StatusPaymentRequired {
		t.Fatalf("a sixth member while the seats are unpaid: %d %s", code, body)
	}
	if code := post(body, strings.Replace(signature, "v1=", "v1=00", 1)); code != http.StatusUnauthorized {
		t.Fatalf("an event Stripe didn't sign: %d", code)
	}

	// A late event about a subscription that ended doesn't undo the one that replaced it.
	f.set("sub_1", "status", "canceled")
	if code := post(f.event(t, "sub_1", "canceled")); code != http.StatusNoContent {
		t.Fatalf("the cancelling: %d", code)
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil); code != http.StatusCreated || !strings.Contains(body, `"active"`) {
		t.Fatalf("paying again after cancelling: %d %s", code, body)
	}
	if code := post(f.event(t, "sub_1", "canceled")); code != http.StatusNoContent {
		t.Fatalf("a late event: %d", code)
	}
	if acct, _ := s.SeatAccount(t.Context(), o.ID); acct.StripeSubscription != "sub_2" || acct.Status != "active" {
		t.Fatalf("a late event about the old subscription changed the new one: %+v", acct)
	}
}

func TestAnAnswerLostOnTheWayAsksStripeAgainUnderTheSameKey(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	f.failNext = true
	s, o, _, srv, ada := chargingServer(t, f)
	start := srv.URL + "/o/alpha/api/v1/seats/subscription"
	if code, body := call(t, ada, "POST", start, "application/json", nil); code != http.StatusBadGateway || !strings.Contains(body, "try again") {
		t.Fatalf("Stripe failing: %d %s", code, body)
	}
	mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	if code, body := call(t, ada, "POST", start, "application/json", nil); code != http.StatusCreated {
		t.Fatalf("asking again: %d %s", code, body)
	}
	if got := f.changes("seats-subscribe:"); len(got) != 2 || got[0] != got[1] || len(f.subs) != 1 {
		t.Fatalf("asking again made another subscription: keys %v, %d subscriptions", got, len(f.subs))
	}
}

func TestPayingPastTheFreeSeatsTakesACardThatPays(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	s, o, _, srv, ada := chargingServer(t, f)
	for i := range 6 {
		// Members from before the server charged.
		u := mustUser(t, s, nil, fmt.Sprintf("early%d@example.com", i), "Early", "")
		if err := s.DB.Create(&store.Membership{OrgID: o.ID, UserID: u.ID, Role: "member"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	start := srv.URL + "/o/alpha/api/v1/seats/subscription"
	if code, body := call(t, ada, "POST", start, "application/json", nil); code != http.StatusBadGateway || !strings.Contains(body, "no attached payment source") {
		t.Fatalf("paying for seven with no card: %d %s", code, body)
	}

	// Refused, the try is forgotten, so the next isn't answered with the same refusal.
	f.card, f.declines = true, true
	code, body := call(t, ada, "POST", start, "application/json", nil)
	var got api.Seats
	if json.Unmarshal([]byte(body), &got); code != http.StatusCreated || got.Paying || got.Subscription == nil ||
		got.Subscription.Status != "incomplete" || got.Subscription.PayUrl != "https://invoice.stripe.example/in_1" {
		t.Fatalf("paying for seven with a card that declines: %d %s", code, body)
	}
	if keys := f.changes("seats-subscribe:"); len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("a refused try was asked again under its own key: %v", keys)
	}
	if code, _ := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/members", "application/json", map[string]any{"email": "edsger@example.com"}); code != http.StatusPaymentRequired {
		t.Fatalf("an eighth member while the first invoice is unpaid: %d", code)
	}
	// The page to pay is an owner's.
	reader := keySecret(s.CreateKey(t.Context(), o.ID, "robot", []string{"read"}, "Ada Lovelace"))
	if code, body := asKey(t, "GET", srv.URL+"/o/alpha/api/v1/seats", reader, nil); code != http.StatusOK || strings.Contains(body, "pay_url") {
		t.Fatalf("a read key asking about the seats: %d %s", code, body)
	}
}

// Whether there is a card is kept as Stripe has it: from its events, and from Stripe
// itself when an owner is back from the card page before the event.
func TestTheCardOnFileIsKeptAsStripeHasIt(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	s, o, _, srv, ada := chargingServer(t, f)
	seats := func() api.Seats {
		t.Helper()
		code, body := call(t, ada, "GET", srv.URL+"/o/alpha/api/v1/seats", "", nil)
		var got api.Seats
		if err := json.Unmarshal([]byte(body), &got); code != http.StatusOK || err != nil {
			t.Fatalf("the seats: %d %s", code, body)
		}
		return got
	}
	if code, _ := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/card", "application/json", nil); code != http.StatusOK {
		t.Fatalf("opening the card page: %d", code)
	}
	if seats().HasCard {
		t.Fatal("a card before one was added")
	}
	f.card = true
	if !seats().HasCard {
		t.Fatal("no card on coming back from adding one")
	}
	f.card = false
	if code := stripePosts(t, srv)(customerEvent(o.ID)); code != http.StatusNoContent {
		t.Fatalf("Stripe's customer.updated: %d", code)
	}
	if acct, _ := s.SeatAccount(t.Context(), o.ID); acct.HasCard {
		t.Fatalf("the account after Stripe said the card was taken off: %+v", acct)
	}
	f.card = true
	if code := stripePosts(t, srv)(customerEvent(o.ID)); code != http.StatusNoContent {
		t.Fatalf("Stripe's customer.updated: %d", code)
	}
	if acct, _ := s.SeatAccount(t.Context(), o.ID); !acct.HasCard {
		t.Fatalf("the account after Stripe said there is a card: %+v", acct)
	}
}

func TestAnOrganisationPastItsFreeSeatsThatStopsPayingCanOnlyBeRead(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	f.card = true
	s, o, a, srv, ada := chargingServer(t, f)
	if code, _ := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/card", "application/json", nil); code != http.StatusOK {
		t.Fatalf("opening the card page: %d", code)
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil); code != http.StatusCreated {
		t.Fatalf("starting to pay: %d %s", code, body)
	}
	var seven []*store.User
	for i := range 6 {
		code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/members", "application/json", map[string]any{"email": fmt.Sprintf("member%d@example.com", i)})
		if code != http.StatusCreated {
			t.Fatalf("member %d while paying: %d %s", i+1, code, body)
		}
		u, _ := s.UserByEmail(t.Context(), fmt.Sprintf("member%d@example.com", i))
		seven = append(seven, u)
	}
	countSeats(t, s, a)
	task := func() int {
		code, _ := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/tasks", "application/json", map[string]any{"title": "Yachts", "brief": "Yacht builders."})
		return code
	}
	key := keySecret(s.CreateKey(t.Context(), o.ID, "robot", []string{"read", "tasks:write"}, "Ada Lovelace"))

	// past_due is Stripe still trying: everything goes on.
	f.set("sub_1", "status", "past_due")
	if code := stripePosts(t, srv)(f.event(t, "sub_1", "past_due")); code != http.StatusNoContent {
		t.Fatalf("Stripe's event: %d", code)
	}
	if code := task(); code != http.StatusCreated {
		t.Fatalf("a change while Stripe retries: %d", code)
	}

	f.set("sub_1", "status", "unpaid")
	if code := stripePosts(t, srv)(f.event(t, "sub_1", "unpaid")); code != http.StatusNoContent {
		t.Fatalf("Stripe's event: %d", code)
	}
	code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/tasks", "application/json", map[string]any{"title": "Yachts", "brief": "Yacht builders."})
	var refused notEntitled
	if json.Unmarshal([]byte(body), &refused); code != http.StatusPaymentRequired || refused.Reason != "standing" || refused.UpgradeURL != "/o/alpha/settings" ||
		!strings.Contains(refused.Detail, "can only be read") {
		t.Fatalf("a change once the seats are unpaid: %d %s", code, body)
	}
	if code, body := asKey(t, "POST", srv.URL+"/o/alpha/api/v1/tasks", key, map[string]any{"title": "Yachts", "brief": "Yacht builders."}); code != http.StatusPaymentRequired {
		t.Fatalf("a key's change once the seats are unpaid: %d %s", code, body)
	}
	if code, _ := call(t, ada, "GET", srv.URL+"/o/alpha/api/v1/tasks", "", nil); code != http.StatusOK {
		t.Fatalf("reading once the seats are unpaid: %d", code)
	}
	agent := mcpSession(t, srv.URL, keySecret(s.CreateKey(t.Context(), o.ID, "claude", []string{"read", "research:write"}, "Ada Lovelace")))
	res, err := agent.CallTool(t.Context(), &mcp.CallToolParams{Name: "add_company", Arguments: map[string]any{"name": "Larkmoor Yachts"}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "can only be read") {
		t.Fatalf("an agent's change once the seats are unpaid: %v %+v", err, res.Content[0])
	}
	if res, err := agent.CallTool(t.Context(), &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": "Larkmoor"}}); err != nil || res.IsError {
		t.Fatalf("an agent's search once the seats are unpaid: %v %+v", err, res)
	}
	code, body = call(t, ada, "GET", srv.URL+"/o/alpha/api/v1/seats", "", nil)
	if !strings.Contains(body, `"read_only":true`) {
		t.Fatalf("the seats once unpaid: %d %s", code, body)
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/export", "application/json", struct{}{}); code != http.StatusOK {
		t.Fatalf("taking the organisation's data out once unpaid: %d %s", code, body)
	}
	// The ways back stay open.
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/billing", "application/json", nil); code != http.StatusOK {
		t.Fatalf("reaching billing once unpaid: %d %s", code, body)
	}
	if code, body := call(t, ada, "DELETE", srv.URL+"/o/alpha/api/v1/members/"+itoa(seven[0].ID), "", nil); code != http.StatusNoContent {
		t.Fatalf("taking a member out once unpaid: %d %s", code, body)
	}
	if code := task(); code != http.StatusPaymentRequired {
		t.Fatalf("a change at six members, unpaid: %d", code)
	}
	if code, body := call(t, ada, "DELETE", srv.URL+"/o/alpha/api/v1/members/"+itoa(seven[1].ID), "", nil); code != http.StatusNoContent {
		t.Fatalf("taking the sixth member out: %d %s", code, body)
	}
	if code := task(); code != http.StatusCreated {
		t.Fatalf("a change back at the free seats: %d", code)
	}
}

// Stripe's event about a new subscription can come before Stripe's answer, or instead
// of one that was lost.
func TestASubscriptionWhoseAnswerWasLostIsKeptFromStripesEvent(t *testing.T) {
	t.Parallel()
	f := newFakeStripe(t)
	f.failNext = true
	s, o, _, srv, ada := chargingServer(t, f)
	start := srv.URL + "/o/alpha/api/v1/seats/subscription"
	if code, _ := call(t, ada, "POST", start, "application/json", nil); code != http.StatusBadGateway {
		t.Fatalf("Stripe failing: %d", code)
	}
	body, signature := f.event(t, "sub_1", "active")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/hooks/stripe", strings.NewReader(body))
	req.Header.Set("Stripe-Signature", signature)
	req.Header.Set("Content-Type", "application/json")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusNoContent {
		t.Fatalf("Stripe's event: %v %v", res, err)
	}
	if acct, _ := s.SeatAccount(t.Context(), o.ID); acct.StripeSubscription != "sub_1" || !seats.Paying(acct) {
		t.Fatalf("the account after Stripe's event: %+v", acct)
	}
	var started int64
	if s.DB.Model(&store.Event{}).Where("org_id = ? and action = ? and \"user\" = 'Stripe'", o.ID, store.ActSeatsStart.String()).Count(&started); started != 1 {
		t.Fatalf("starting to pay is in the history %d times", started)
	}
	if code, body := call(t, ada, "POST", start, "application/json", nil); code != http.StatusConflict {
		t.Fatalf("starting again once Stripe's event said it had: %d %s", code, body)
	}
	if len(f.subs) != 1 {
		t.Fatalf("Stripe has %d subscriptions", len(f.subs))
	}
}

func TestAServerWithNoStripeKeysTakesAnyNumberOfMembers(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	for i := range 6 {
		mustUser(t, s, o, fmt.Sprintf("member%d@example.com", i), "Member", "member")
	}
	if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/members", "application/json", map[string]any{"email": "edsger@example.com"}); code != http.StatusCreated {
		t.Fatalf("an eighth member on a server that doesn't charge: %d %s", code, body)
	}
	if code, body := call(t, ada, "GET", srv.URL+"/o/alpha/api/v1/seats", "", nil); code != http.StatusOK || !strings.Contains(body, `"charged":false`) {
		t.Fatalf("the seats on a server that doesn't charge: %d %s", code, body)
	}
	if code, _ := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/seats/subscription", "application/json", nil); code != http.StatusNotFound {
		t.Fatalf("paying on a server that doesn't charge: %d", code)
	}
	if code, _ := call(t, http.DefaultClient, "POST", srv.URL+"/hooks/stripe", "application/json", map[string]any{}); code != http.StatusNotFound {
		t.Fatalf("Stripe's hook on a server that doesn't charge: %d", code)
	}
}

func TestSomeoneJoiningThroughSingleSignOnWaitsForTheSeatsToBePaidFor(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	alpha := mustOrg(t, s, "alpha")
	mustUser(t, s, alpha, "ada@alpha.example", "Ada Lovelace", "owner")
	for i := range 4 {
		mustUser(t, s, alpha, fmt.Sprintf("member%d@alpha.example", i), "Member", "member")
	}
	f := newFakeStripe(t)
	okta := newIdP(t, "", false)
	dns := map[string][]string{}
	_, srv := ssoServerWith(t, s, dns, func(c *Config) {
		c.SeatsAPI, c.Seats = f.srv.URL, &seats.Config{SecretKey: "sk_test_1", WebhookSecrets: []string{stripeHooks}, Price: seatPrice}
	}, okta)
	connected(t, srv, dns, s, "alpha", "alpha.example", okta, map[string]any{"auto_join": true})

	okta.says(map[string]any{"sub": "o-dan", "email": "dan@alpha.example", "name": "Dan Okafor"})
	code, body, _ := newBrowser(t, srv.URL).through(okta, "/login/sso/start?org=alpha&email=dan@alpha.example")
	if code != http.StatusPaymentRequired || !strings.Contains(served(t, body).Message, "5 free seats") {
		t.Fatalf("a sixth member through single sign-on: %d %s", code, body)
	}
	if _, err := s.UserByEmail(t.Context(), "dan@alpha.example"); err == nil {
		t.Fatal("refusing someone joining still made them an account")
	}
}

// A tool a read key is given changes nothing, so a read-only organisation's agents keep it.
func TestEveryToolOfAReadKeyIsKeptWhenTheSeatsArentPaidFor(t *testing.T) {
	t.Parallel()
	s, o, srv, _ := signedIn(t)
	session := mcpSession(t, srv.URL, keySecret(s.CreateKey(t.Context(), o.ID, "reader", []string{"read"}, "Ada Lovelace")))
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if !readTools[tool.Name] {
			t.Errorf("%s is a read key's but not in readTools", tool.Name)
		}
	}
}

func TestEveryChangeAReadOnlyOrganisationIsRefusedDeclaresNotEntitled(t *testing.T) {
	t.Parallel()
	spec, err := api.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	exempt := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			if standingExempt[name] {
				exempt[name] = true
				if op.Responses.Status(http.StatusPaymentRequired) != nil {
					t.Errorf("%s %s is never refused while the seats aren't paid for but says 402", method, path)
				}
				continue
			}
			if strings.HasPrefix(path, "/o/{org}/") && method != http.MethodGet && op.Responses.Status(http.StatusPaymentRequired) == nil {
				t.Errorf("%s %s is refused while the seats aren't paid for but doesn't say 402", method, path)
			}
		}
	}
	for name := range standingExempt {
		if !exempt[name] {
			t.Errorf("standingExempt names %s, which isn't an operation", name)
		}
	}
}
