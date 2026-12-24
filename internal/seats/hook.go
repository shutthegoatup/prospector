package seats

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/shutthegoatup/billing/stripe"

	"github.com/shutthegoatup/prospector/internal/hooks"
)

const Provider = "stripe"

// Hook takes Stripe's events about seat subscriptions and their customers. Each is only
// a poke: what is stored is the subscription or customer as Stripe has it when the event
// arrives, so events late, twice or out of order all end at what Stripe has now.
type Hook struct{ Billing *Billing }

// Verify finds the organisation whose Stripe customer the event is about; an event about
// anything else, or another customer, names none, and is taken and ignored.
func (h Hook) Verify(r *http.Request, body []byte) (int64, error) {
	e, err := h.Billing.Hook.Parse(body, r.Header.Get("Stripe-Signature"))
	if err != nil {
		return 0, hooks.ErrUnauthorized
	}
	if !e.IsSubscription() && !aboutCustomer(e.Type) && !aboutInvoice(e.Type) {
		return 0, nil
	}
	customer, err := e.CustomerID()
	if err != nil {
		return 0, hooks.ErrMalformed
	}
	return h.Billing.Store.OrgOfCustomer(r.Context(), customer)
}

// aboutCustomer is an event that can change whether the customer has a card: the
// portal's card flow sets the default payment method, which Stripe tells as
// customer.updated.
func aboutCustomer(kind string) bool { return kind == "customer.updated" || kind == "customer.deleted" }

// aboutInvoice is an event that can change what the customer owes.
func aboutInvoice(kind string) bool { return strings.HasPrefix(kind, "invoice.") }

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
	e := stripe.Event{ID: in.ID, Type: in.Type, Object: in.Data.Object}
	customer, err := e.CustomerID()
	if err != nil {
		return hooks.ErrMalformed
	}
	if aboutCustomer(e.Type) {
		c, err := h.Billing.Stripe.RefreshCustomer(ctx, e)
		if err != nil {
			return err
		}
		return h.Billing.Store.KeepSeatCard(ctx, org, c.ID, c.HasPaymentMethod())
	}
	if e.IsSubscription() {
		sub, err := h.Billing.Stripe.Refresh(ctx, e)
		if err != nil {
			return err
		}
		kept, err := h.Billing.Store.KeepSeatSubscription(ctx, org, sub)
		if err != nil {
			return err
		}
		if !kept {
			log.Printf("seats: org %d: Stripe's %s is about subscription %s, which isn't the organisation's", org, in.Type, sub.ID)
		}
	}
	return h.Billing.RefreshUnpaid(ctx, org, customer)
}
