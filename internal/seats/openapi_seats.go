package seats

import (
	"context"
	"log"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
)

type SeatsAPI struct {
	Seats *SeatStore
	// Billing is nil on a server that doesn't charge for seats.
	Billing *Billing
}

var notCharged = store.NoSuch("this server doesn't charge for seats")

func (s SeatsAPI) GetSeats(ctx context.Context, _ api.GetSeatsRequestObject) (api.GetSeatsResponseObject, error) {
	out, err := s.seats(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetSeats200JSONResponse(out), nil
}

func (s SeatsAPI) StartSeats(ctx context.Context, _ api.StartSeatsRequestObject) (api.StartSeatsResponseObject, error) {
	if s.Billing == nil {
		return nil, notCharged
	}
	q := request.ReqFrom(ctx)
	if err := s.Billing.Start(ctx, q.Org, q.User, q.Actor()); err != nil {
		return nil, err
	}
	out, err := s.seats(ctx)
	if err != nil {
		return nil, err
	}
	return api.StartSeats201JSONResponse(out), nil
}

func (s SeatsAPI) OpenSeatsCard(ctx context.Context, _ api.OpenSeatsCardRequestObject) (api.OpenSeatsCardResponseObject, error) {
	if s.Billing == nil {
		return nil, notCharged
	}
	q := request.ReqFrom(ctx)
	url, err := s.Billing.CardPage(ctx, q.Org, q.User)
	if err != nil {
		return nil, err
	}
	return api.OpenSeatsCard200JSONResponse{Url: url}, nil
}

func (s SeatsAPI) OpenSeatsBilling(ctx context.Context, _ api.OpenSeatsBillingRequestObject) (api.OpenSeatsBillingResponseObject, error) {
	if s.Billing == nil {
		return nil, notCharged
	}
	url, err := s.Billing.Portal(ctx, request.ReqFrom(ctx).Org)
	if err != nil {
		return nil, err
	}
	return api.OpenSeatsBilling200JSONResponse{Url: url}, nil
}

func (s SeatsAPI) seats(ctx context.Context) (api.Seats, error) {
	q := request.ReqFrom(ctx)
	org := q.Org.ID
	members, _, err := s.Seats.SeatCount(ctx, org)
	if err != nil {
		return api.Seats{}, err
	}
	out := api.Seats{Charged: s.Billing != nil, Members: members, Free: Free}
	if s.Billing == nil {
		return out, nil
	}
	a, err := s.Seats.SeatAccount(ctx, org)
	if err != nil {
		return api.Seats{}, err
	}
	if q.Owner() {
		// Settings still shows the rest while Stripe is away.
		if a, err = s.Billing.CheckCard(ctx, org, a); err != nil {
			log.Printf("seats: org %d: the customer's card: %v", org, err)
		}
	}
	out.HasBilling, out.HasCard, out.Paying = a.StripeCustomer != "", a.HasCard, Paying(a)
	out.ReadOnly = ReadOnly(a, int64(members))
	if a.StripeSubscription == "" {
		return out, nil
	}
	out.Subscription = &api.SeatSubscription{Status: api.SeatSubscriptionStatus(a.Status), Quantity: a.Quantity, PeriodEnd: a.PeriodEnd,
		CancelAtPeriodEnd: a.CancelAtPeriodEnd}
	if !q.Owner() {
		return out, nil
	}
	// Settings still shows the rest while Stripe is away.
	if out.Subscription.PayUrl, err = s.Billing.PayPage(ctx, a); err != nil {
		log.Printf("seats: org %d: the first invoice's page: %v", org, err)
	}
	return out, nil
}
