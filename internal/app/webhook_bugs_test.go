package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/store"
)

// TestAKeyThatCantBeLookedUpIsntTakenAsRevoked: a delivery whose key's look-up fails
// stays to be sent, rather than being cancelled for good.
func TestAKeyThatCantBeLookedUpIsntTakenAsRevoked(t *testing.T) {
	t.Parallel()
	s := ownStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	_, _, d := hooked(t, s, o, rcv, "contact.added")
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	if err := s.DB.Exec("alter table api_keys rename to api_keys_away").Error; err != nil {
		t.Fatal(err)
	}
	deliverDue(t, s, d, 0)
	if got := deliveriesOf(t, s, o.ID)[0]; got.Status != store.DeliveryPending || len(rcv.got) != 0 {
		t.Fatalf("with the keys unreadable: %+v, %d sent", got, len(rcv.got))
	}
}

// TestStoppingIsntAFailedAttempt: a send cut short by the server stopping records no
// failure on the delivery, and hands its job back to drover as stopped, to go again.
func TestStoppingIsntAFailedAttempt(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	arrived, done := make(chan struct{}, 1), make(chan struct{})
	slow := &hookReceiver{srv: httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))}
	t.Cleanup(slow.srv.Close)
	t.Cleanup(func() { close(done) })
	_, _, d := hooked(t, s, o, slow, "contact.added")
	must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Company: "Larkmoor Yachts"}, "Ada Lovelace"))
	ctx, stop := context.WithCancelCause(t.Context())
	go func() {
		<-arrived
		stop(drover.ErrShutdown)
	}()
	queued := deliveriesOf(t, s, o.ID)[0]
	err := d.Deliver(ctx, &drover.Job[store.RowJob]{Data: store.RowJob{Org: o.ID, ID: queued.ID}})
	got := deliveriesOf(t, s, o.ID)[0]
	if !errors.Is(err, drover.ErrShutdown) || got.Status != store.DeliveryPending || got.LastError != "" || got.NextAt.After(time.Now()) {
		t.Fatalf("after stopping mid-send: %v, %+v", err, got)
	}
}

// TestNewSecretsAtOnceLeaveOneCurrent: rotations made together take their turns, so
// one key is current and the rest expire.
func TestNewSecretsAtOnceLeaveOneCurrent(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	rcv := newHookReceiver(t)
	e, _, _ := hooked(t, s, o, rcv, "contact.added")
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := s.RotateWebhookSecret(t.Context(), o.ID, e.ID, "Ada Lovelace"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var current int64
	s.DB.Model(&store.EndpointKey{}).Where("endpoint_id = ? and expires_at is null", e.ID).Count(&current)
	if current != 1 {
		t.Fatalf("%d keys current after rotations at once", current)
	}
}
