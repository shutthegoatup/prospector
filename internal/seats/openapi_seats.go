package seats

import (
	"context"
	"log"

	"github.com/shutthegoatup/billing/entitlement"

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

func (s SeatsAPI) GetSeats(ctx context.Context, in api.GetSeatsRequestObject) (api.GetSeatsResponseObject, error) {
	out, err := s.seats(ctx, in.Params.Fresh)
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
	out, err := s.seats(ctx, false)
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

func (s SeatsAPI) seats(ctx context.Context, fresh bool) (api.Seats, error) {
	q := request.ReqFrom(ctx)
	org := q.Org.ID
	members, _, err := s.Seats.SeatCount(ctx, org)
	if err != nil {
		return api.Seats{}, err
	}
	out := api.Seats{Charged: s.Billing != nil, Members: members, Free: Free, Standing: api.SeatStanding{Stage: entitlement.StageActive, Blocks: []api.SeatStandingBlocks{}}}
	if s.Billing == nil {
		return out, nil
	}
	a, err := s.Seats.SeatAccount(ctx, org)
	if err != nil {
		return api.Seats{}, err
	}
	if fresh && q.Owner() && a.StripeCustomer != "" {
		// Settings still shows the rest while Stripe is away.
		if a, err = s.Billing.CheckCard(ctx, org, a); err != nil {
			log.Printf("seats: org %d: the customer's card: %v", org, err)
		}
		if err := s.Billing.RefreshUnpaid(ctx, org, a.StripeCustomer); err != nil {
			log.Printf("seats: org %d: what is owed: %v", org, err)
		}
	}
	st, err := s.Seats.SeatStanding(ctx, org)
	if err != nil {
		return api.Seats{}, err
	}
	if a, err = s.Seats.SeatAccount(ctx, org); err != nil {
		return api.Seats{}, err
	}
	out.HasBilling, out.HasCard, out.Paying, out.UnpaidSince = a.StripeCustomer != "", a.HasCard, Live(a), a.UnpaidSince
	out.Standing = StandingOut(st)
	if a.StripeSubscription == "" {
		return out, nil
	}
	out.Subscription = &api.SeatSubscription{Status: api.SeatSubscriptionStatus(a.Status), Quantity: a.Quantity, PeriodEnd: a.PeriodEnd,
		CancelAtPeriodEnd: a.CancelAtPeriodEnd}
	if !q.Owner() {
		return out, nil
	}
	if out.Subscription.PayUrl, err = s.Billing.PayPage(ctx, a); err != nil {
		log.Printf("seats: org %d: the first invoice's page: %v", org, err)
	}
	return out, nil
}

// StandingOut is st as the API says it.
func StandingOut(st entitlement.Standing) api.SeatStanding {
	out := api.SeatStanding{Stage: st.Stage, Blocks: []api.SeatStandingBlocks{}}
	for _, name := range blockOrder {
		if st.Blocks(blockNamed[name]) {
			out.Blocks = append(out.Blocks, api.SeatStandingBlocks(name))
		}
	}
	if !st.Next.IsZero() {
		out.Next = &st.Next
	}
	return out
}

var blockOrder = []string{"writes", "entitlement", "change", "billing"}

// blockNamed is each block the API names, as Kill Bill names them.
var blockNamed = map[string]entitlement.Block{"writes": entitlement.BlockWrites, "entitlement": entitlement.BlockEntitlement,
	"change": entitlement.BlockChange, "billing": entitlement.BlockBilling}

// BlockNames are the names of what b blocks, or lifts, in a fixed order.
func BlockNames(b entitlement.Block) []string {
	var names []string
	for _, name := range blockOrder {
		if b&blockNamed[name] != 0 {
			names = append(names, name)
		}
	}
	return names
}

// BlockOf is the block the names say, and false if one isn't a block.
func BlockOf(names []string) (entitlement.Block, bool) {
	var b entitlement.Block
	for _, name := range names {
		n, ok := blockNamed[name]
		if !ok {
			return 0, false
		}
		b |= n
	}
	return b, true
}
