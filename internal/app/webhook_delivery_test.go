package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/webhooks"
)

// hookReceiver is an endpoint that answers with what its status says, and keeps what it got.
type hookReceiver struct {
	mu     sync.Mutex
	status int
	got    []*http.Request
	bodies [][]byte
	srv    *httptest.Server
}

func newHookReceiver(t *testing.T) *hookReceiver {
	r := &hookReceiver{status: http.StatusNoContent}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.got, r.bodies = append(r.got, req), append(r.bodies, b)
		w.WriteHeader(r.status)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// hooked is an organisation with a key and an endpoint at rcv for the events named; the
// endpoint is pointed at the test's server, which a real one couldn't be.
func hooked(t *testing.T, s *Store, o *store.Org, rcv *hookReceiver, events ...string) (*store.WebhookEndpoint, string, *webhooks.Deliverer) {
	t.Helper()
	_, key, err := s.CreateKey(t.Context(), o.ID, "crm-sync", []string{"read"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	e, secret := must2(s.AddWebhook(t.Context(), o.ID, key.ID, hookURL, events, "Ada Lovelace"))
	if err := s.DB.Model(e).Update("url", rcv.srv.URL).Error; err != nil {
		t.Fatal(err)
	}
	return e, secret, &webhooks.Deliverer{Store: &s.WebhookStore, Client: rcv.srv.Client(), Base: "https://prospector.example", Jitter: func() float64 { return 0.5 }}
}

func deliveriesOf(t *testing.T, s *Store, org int64) []store.WebhookDelivery {
	t.Helper()
	var out []store.WebhookDelivery
	if err := s.DB.Where("org_id = ?", org).Order("id").Find(&out).Error; err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnEventGoesToItsEndpointSigned(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	_, secret, d := hooked(t, s, o, rcv, "contact.added")
	c := must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	queued := deliveriesOf(t, s, o.ID)
	if len(queued) != 1 || queued[0].Type != "contact.added" || queued[0].Status != store.DeliveryPending || !strings.HasPrefix(queued[0].MessageID, "msg_") {
		t.Fatalf("queued: %+v", queued)
	}
	deliverDue(t, s, d, 0)
	if len(rcv.got) != 1 {
		t.Fatalf("received %d", len(rcv.got))
	}
	req, body := rcv.got[0], rcv.bodies[0]
	id, ts := req.Header.Get("webhook-id"), req.Header.Get("webhook-timestamp")
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(body)
	if want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)); req.Header.Get("webhook-signature") != want || id != queued[0].MessageID {
		t.Fatalf("signed %q with id %q, want %q", req.Header.Get("webhook-signature"), id, want)
	}
	var got struct {
		Type string `json:"type"`
		Data struct {
			Organisation string            `json:"organisation"`
			ContactID    int64             `json:"contact_id"`
			Links        map[string]string `json:"links"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Type != "contact.added" || got.Data.Organisation != "alpha" || got.Data.ContactID != c.ID ||
		got.Data.Links["contact"] != "https://prospector.example/o/alpha/api/v1/contacts/"+itoa(c.ID) {
		t.Fatalf("sent %s", body)
	}
	if strings.Contains(string(body), "Hannah") || strings.Contains(string(body), "Larkmoor") {
		t.Fatalf("someone's details were sent: %s", body)
	}
	if now := deliveriesOf(t, s, o.ID)[0]; now.Status != store.DeliveryDelivered || now.LastCode != http.StatusNoContent || now.DeliveredAt == nil {
		t.Fatalf("settled as %+v", now)
	}
	// Its job run again, as when a lease runs out after it was sent, sends nothing.
	if err := d.Deliver(t.Context(), &drover.Job[store.RowJob]{Data: store.RowJob{Org: o.ID, ID: deliveriesOf(t, s, o.ID)[0].ID}}); err != nil || len(rcv.got) != 1 {
		t.Fatalf("run again once taken: %v, %d sent", err, len(rcv.got))
	}
}

// TestADeliveryLeftPastItsWindowIsFailed: one still waiting once its window has closed,
// as when its job was lost for days, is failed when its job comes, not sent.
func TestADeliveryLeftPastItsWindowIsFailed(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	_, _, d := hooked(t, s, o, rcv, "contact.added")
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	d.Now = func() time.Time { return time.Now().Add(pastAnyWindow) }
	deliverDue(t, s, d, pastAnyWindow)
	if got := deliveriesOf(t, s, o.ID)[0]; got.Status != store.DeliveryFailed || got.LastError == "" || len(rcv.got) != 0 {
		t.Fatalf("past its window: %+v, %d sent", got, len(rcv.got))
	}
}

// TestNothingIsQueuedWithoutAnEndpointThatAsked: no endpoint, another event, a key that
// can't read or is revoked, or a stopped endpoint, and the history writes nothing more.
func TestNothingIsQueuedWithoutAnEndpointThatAsked(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o, beta := mustOrg(t, s, "alpha"), mustOrg(t, s, "beta")
	rcv := newHookReceiver(t)
	e, _, _ := hooked(t, s, o, rcv, "deal.changed")
	must(s.QuickAddPerson(t.Context(), beta, crm.QuickAdd{Name: "Tom Vell", Company: "Vell Studio"}, "Bob"))
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	if got := deliveriesOf(t, s, o.ID); len(got) != 0 {
		t.Fatalf("an event it didn't ask for was queued: %+v", got)
	}
	if got := deliveriesOf(t, s, beta.ID); len(got) != 0 {
		t.Fatalf("queued for an organisation with no endpoint: %+v", got)
	}
	must(s.ChangeWebhook(t.Context(), o.ID, e.ID, webhooks.WebhookChange{Events: &[]string{"contact.added"}, Enabled: new(false)}, "Ada Lovelace"))
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Ines Ward", Company: "Harbourline"}, "Ada Lovelace"))
	if got := deliveriesOf(t, s, o.ID); len(got) != 0 {
		t.Fatalf("queued for a stopped endpoint: %+v", got)
	}
	must(s.ChangeWebhook(t.Context(), o.ID, e.ID, webhooks.WebhookChange{Enabled: new(true)}, "Ada Lovelace"))
	if err := s.RevokeKey(t.Context(), o.ID, e.KeyID, "test"); err != nil {
		t.Fatal(err)
	}
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Olu Bright", Company: "Brightworks"}, "Ada Lovelace"))
	if got := deliveriesOf(t, s, o.ID); len(got) != 0 {
		t.Fatalf("queued for a revoked key: %+v", got)
	}
}

func TestAFailingEndpointIsTriedAgainThenStopped(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, d := hooked(t, s, o, rcv, "contact.added")
	rcv.status = http.StatusInternalServerError
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	now := time.Now()
	d.Now = func() time.Time { return now }
	deliverDue(t, s, d, 0)
	got := deliveriesOf(t, s, o.ID)[0]
	if got.Status != store.DeliveryPending || got.Attempts != 1 || got.LastCode != 500 || !got.NextAt.After(now) {
		t.Fatalf("after one failure: %+v", got)
	}
	deliverDue(t, s, d, 0)
	if len(rcv.got) != 1 {
		t.Fatal("tried again before its time")
	}
	// Asked for again, as at a start, it keeps the job it has.
	if err := s.QueuePendingDeliveries(t.Context()); err != nil {
		t.Fatal(err)
	}
	var jobs int64
	if err := s.DB.Raw("select count(*) from drover.job where queue = ?", store.QueueWebhooks).Scan(&jobs).Error; err != nil || jobs != 1 {
		t.Fatalf("%d jobs after asking again (%v)", jobs, err)
	}
	// Its job run early, as after a server stopped as it settled, it waits its time.
	now = now.Add(time.Second)
	if err := d.Deliver(t.Context(), &drover.Job[store.RowJob]{Data: store.RowJob{Org: o.ID, ID: got.ID}}); !errors.As(err, new(*drover.SnoozeError)) {
		t.Fatalf("run early: %v", err)
	}
	if again := deliveriesOf(t, s, o.ID)[0]; again.Attempts != 1 || len(rcv.got) != 1 {
		t.Fatalf("run early: %+v, %d sent", again, len(rcv.got))
	}
	// The next is due five seconds on, a tenth either way.
	now = now.Add(5 * time.Second)
	deliverDue(t, s, d, 6*time.Second)
	if got := deliveriesOf(t, s, o.ID)[0]; got.Attempts != 2 || len(rcv.got) != 2 {
		t.Fatalf("after its first retry was due: %+v, %d sent", got, len(rcv.got))
	}
	// Three days on, the last try fails too, and the endpoint is stopped.
	now = got.RetryUntil.Add(-time.Minute)
	deliverDue(t, s, d, pastAnyWindow)
	if got := deliveriesOf(t, s, o.ID)[0]; got.Status != store.DeliveryFailed {
		t.Fatalf("after its window: %+v", got)
	}
	if stopped := must(s.Webhook(t.Context(), o.ID, e.ID)); stopped.DisabledAt == nil || !strings.HasPrefix(stopped.DisabledWhy, "unanswered:") {
		t.Fatalf("not stopped: %+v", stopped)
	}
	var said int64
	s.DB.Model(&store.Event{}).Where("org_id = ? and action = ? and \"user\" = ?", o.ID, store.ActEndpointSet.String(), "Prospector").Count(&said)
	if said != 1 {
		t.Fatalf("stopping it isn't in the history: %d", said)
	}
}

// TestADeliveryIsSentOnlyWithItsEvent: the job that sends a delivery goes in the
// transaction that records its event, in a savepoint of it as well, and not if that
// is rolled back; an event recorded with no transaction open gets one of its own.
func TestADeliveryIsSentOnlyWithItsEvent(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	_, _, d := hooked(t, s, o, rcv, "contact.added")
	added := func() *store.Event {
		return &store.Event{OrgID: o.ID, User: "Ada Lovelace", Action: store.ActAddPerson.String(), At: time.Now()}
	}
	rolledBack := errors.New("rolled back")
	if err := s.DB.Transaction(func(tx *gorm.DB) error {
		if err := store.Record(tx, added()); err != nil {
			return err
		}
		return rolledBack
	}); !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	if err := s.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Transaction(func(tx *gorm.DB) error { return store.Record(tx, added()) }); err != nil {
			return err
		}
		// A savepoint rolled back takes its job with it, and the rest still commits.
		if err := tx.Transaction(func(tx *gorm.DB) error {
			if err := store.Record(tx, added()); err != nil {
				return err
			}
			return rolledBack
		}); !errors.Is(err, rolledBack) {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(s.DB.WithContext(t.Context()), added()); err != nil {
		t.Fatal(err)
	}
	depth := must(s.jobs.Depth(t.Context(), store.QueueWebhooks))
	if got := deliveriesOf(t, s, o.ID); len(got) != 2 || depth.Available != 2 {
		t.Fatalf("%d deliveries and %d jobs, want the two committed", len(got), depth.Available)
	}
	deliverDue(t, s, d, 0)
	if len(rcv.got) != 2 {
		t.Fatalf("%d sent", len(rcv.got))
	}
}

// pastAnyWindow is later than any delivery is tried for.
const pastAnyWindow = store.DeliveryWindow + time.Hour

// TestADeliveryCutShortEveryTimeIsGivenUp: attempts that never get as far as an
// answer, as when the server stops mid-send each time, run out, and the delivery is
// failed rather than left waiting for good.
func TestADeliveryCutShortEveryTimeIsGivenUp(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	_, _, d := hooked(t, s, o, rcv, "contact.added")
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	cut := []worked{{store.QueueWebhooks, func(context.Context, *drover.RawJob) error { panic("cut short") }, 1}, {store.QueueWebhooksDead, store.RowWork(d.GiveUp), 1}}
	// Each retry waits longer, an hour at most, so each round is a couple of days on.
	for i := range 30 {
		workDue(t, s, time.Duration(i+1)*48*time.Hour, cut)
	}
	if got := deliveriesOf(t, s, o.ID)[0]; got.Status != store.DeliveryFailed || got.LastError == "" || len(rcv.got) != 0 {
		t.Fatalf("after its attempts ran out: %+v", got)
	}
}

// TestDeliveriesQueuedBeforeDroverAreSent: a delivery an older release queued has no
// job; the pass at start gives it one, due when the delivery was, and it goes then.
func TestDeliveriesQueuedBeforeDroverAreSent(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, d := hooked(t, s, o, rcv, "contact.added")
	c := must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	var event store.Event
	if err := s.DB.Where("org_id = ? and contact_id = ?", o.ID, c.ID).First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec("delete from drover.job").Error; err != nil {
		t.Fatal(err)
	}
	// Two as the older release left them: one due now, one put off after a failure.
	later := time.Now().Add(time.Hour)
	for i, next := range []time.Time{time.Now(), later} {
		row := store.WebhookDelivery{OrgID: o.ID, EndpointID: e.ID, EventID: event.ID, Type: "contact.added", MessageID: "msg_old" + itoa(int64(i)),
			Status: store.DeliveryPending, NextAt: next, RetryUntil: time.Now().Add(store.DeliveryWindow), Attempts: i, CreatedAt: time.Now()}
		if err := s.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.QueuePendingDeliveries(t.Context()); err != nil {
		t.Fatal(err)
	}
	deliverDue(t, s, d, 0)
	if len(rcv.got) != 2 {
		t.Fatalf("%d sent of the two due now", len(rcv.got))
	}
	d.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	deliverDue(t, s, d, 2*time.Hour)
	for _, got := range deliveriesOf(t, s, o.ID) {
		if got.Status != store.DeliveryDelivered {
			t.Fatalf("not sent once due: %+v", got)
		}
	}
	if len(rcv.got) != 3 {
		t.Fatalf("%d sent in all, want each delivery once", len(rcv.got))
	}
}

func TestAnEndpointThatIsGoneIsStoppedAtOnce(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, d := hooked(t, s, o, rcv, "contact.added")
	rcv.status = http.StatusGone
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	deliverDue(t, s, d, 0)
	if got := deliveriesOf(t, s, o.ID)[0]; got.Status != store.DeliveryFailed || got.LastCode != http.StatusGone {
		t.Fatalf("%+v", got)
	}
	if stopped := must(s.Webhook(t.Context(), o.ID, e.ID)); stopped.DisabledAt == nil || stopped.DisabledWhy != "gone" {
		t.Fatalf("not stopped: %+v", stopped)
	}
}

// TestADeliveryThatMayNoLongerGoIsCancelled: queued, then its key revoked before it went.
func TestADeliveryThatMayNoLongerGoIsCancelled(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, d := hooked(t, s, o, rcv, "contact.added")
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	if err := s.RevokeKey(t.Context(), o.ID, e.KeyID, "test"); err != nil {
		t.Fatal(err)
	}
	deliverDue(t, s, d, 0)
	if got := deliveriesOf(t, s, o.ID)[0]; got.Status != store.DeliveryCancelled || len(rcv.got) != 0 {
		t.Fatalf("%+v, %d sent", got, len(rcv.got))
	}
}

// TestANewSecretSignsBesideTheOld: for a day after a new secret, both sign.
func TestANewSecretSignsBesideTheOld(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, d := hooked(t, s, o, rcv, "contact.added")
	must(s.RotateWebhookSecret(t.Context(), o.ID, e.ID, "Ada Lovelace"))
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	deliverDue(t, s, d, 0)
	if sigs := strings.Fields(rcv.got[0].Header.Get("webhook-signature")); len(sigs) != 2 {
		t.Fatalf("signatures: %v", sigs)
	}
}
