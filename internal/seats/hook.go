package seats

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"

	"github.com/shutthegoatup/billing/stripe"

	"github.com/shutthegoatup/prospector/internal/hooks"
)

const Provider = "stripe"

// Hook takes Stripe's events about seat subscriptions. Each is only a poke: what is
// stored is the subscription as Stripe has it when the event arrives, so events late,
// twice or out of order all end at what Stripe has now.
type Hook struct{ Billing *Billing }

// Verify finds the organisation in the metadata the subscription was made with; an
// event about anything else names none, and is taken and ignored.
func (h Hook) Verify(r *http.Request, body []byte) (int64, error) {
	e, err := h.Billing.Hook.Parse(body, r.Header.Get("Stripe-Signature"))
	if err != nil {
		return 0, hooks.ErrUnauthorized
	}
	var org int64
	if sub, err := e.Subscription(); e.IsSubscription() && err == nil {
		org, _ = strconv.ParseInt(sub.Metadata["org"], 10, 64)
	}
	return org, nil
}

// Handle rebuilds the event from the cleaned body, which is all hooks hands it.
func (h Hook) Handle(ctx context.Context, org int64, _ *http.Request, body []byte) error {
	if org == 0 {
		return nil
	}
	var in struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return hooks.ErrMalformed
	}
	sub, err := h.Billing.Stripe.Refresh(ctx, stripe.Event{ID: in.ID, Type: in.Type, Object: in.Data.Object})
	if err != nil {
		return err
	}
	kept, err := h.Billing.Store.KeepSeatSubscription(ctx, org, sub)
	if err == nil && !kept {
		log.Printf("seats: org %d: Stripe's %s is about subscription %s, which isn't the organisation's", org, in.Type, sub.ID)
	}
	return err
}
