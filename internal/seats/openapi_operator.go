package seats

import (
	"context"
	"errors"
	"time"

	"github.com/shutthegoatup/billing/entitlement"
	"github.com/shutthegoatup/billing/stripe"
	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/slicesx"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Who may make these is checked before they run, against PROSPECTOR_OPERATORS; each
// records the operator's address as who did it.

func operator(ctx context.Context) string { return request.ReqFrom(ctx).User.Email }

func (s SeatsAPI) ListOperatorOrgs(ctx context.Context, in api.ListOperatorOrgsRequestObject) (api.ListOperatorOrgsResponseObject, error) {
	now := time.Now()
	orgs, next, err := s.Seats.EveryOrg(ctx, paging.Page{Limit: in.Params.Limit, Cursor: in.Params.Cursor}, now)
	if err != nil {
		return nil, err
	}
	out := api.ListOperatorOrgs200JSONResponse{Headers: api.ListOperatorOrgs200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items = slicesx.Map(orgs, func(o OrgFacts) api.OperatorOrg { return s.operatorOrg(o, now) })
	out.Body.NextCursor = next
	return out, nil
}

func (s SeatsAPI) SetOperatorTerms(ctx context.Context, in api.SetOperatorTermsRequestObject) (api.SetOperatorTermsResponseObject, error) {
	if err := s.known(ctx, in.Id); err != nil {
		return nil, err
	}
	if err := s.Seats.SetSeatTerms(ctx, in.Id, &in.Body.ReadOnlyDays, &in.Body.LockedDays, operator(ctx)); err != nil {
		return nil, err
	}
	o, err := s.orgNow(ctx, in.Id)
	return api.SetOperatorTerms200JSONResponse(o), err
}

func (s SeatsAPI) ClearOperatorTerms(ctx context.Context, in api.ClearOperatorTermsRequestObject) (api.ClearOperatorTermsResponseObject, error) {
	if err := s.known(ctx, in.Id); err != nil {
		return nil, err
	}
	if err := s.Seats.SetSeatTerms(ctx, in.Id, nil, nil, operator(ctx)); err != nil {
		return nil, err
	}
	o, err := s.orgNow(ctx, in.Id)
	return api.ClearOperatorTerms200JSONResponse(o), err
}

func (s SeatsAPI) GrantOperatorWaiver(ctx context.Context, in api.GrantOperatorWaiverRequestObject) (api.GrantOperatorWaiverResponseObject, error) {
	if err := s.known(ctx, in.Id); err != nil {
		return nil, err
	}
	lifts, ok := BlockOf(slicesx.Map(in.Body.Lifts, func(l api.GrantOperatorWaiverJSONBodyLifts) string { return string(l) }))
	if !ok {
		return nil, say.New("a waiver lifts writes, entitlement, change or billing")
	}
	if _, err := s.Seats.WaiveSeatTerms(ctx, in.Id, lifts, in.Body.Until, operator(ctx), in.Body.Reason); err != nil {
		return nil, err
	}
	o, err := s.orgNow(ctx, in.Id)
	return api.GrantOperatorWaiver201JSONResponse(o), err
}

func (s SeatsAPI) EndOperatorWaiver(ctx context.Context, in api.EndOperatorWaiverRequestObject) (api.EndOperatorWaiverResponseObject, error) {
	if err := s.Seats.EndSeatWaiver(ctx, in.Id, in.Waiver, operator(ctx)); err != nil {
		return nil, err
	}
	o, err := s.orgNow(ctx, in.Id)
	return api.EndOperatorWaiver200JSONResponse(o), err
}

func (s SeatsAPI) ListOperatorInvoices(ctx context.Context, in api.ListOperatorInvoicesRequestObject) (api.ListOperatorInvoicesResponseObject, error) {
	if s.Billing == nil {
		return nil, notCharged
	}
	if err := s.known(ctx, in.Id); err != nil {
		return nil, err
	}
	owed, err := s.Billing.Owed(ctx, in.Id)
	if err != nil {
		return nil, err
	}
	page, next, err := paging.ListPage(owed, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListOperatorInvoices200JSONResponse{Headers: api.ListOperatorInvoices200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = slicesx.Map(page, owedOut), next
	return out, nil
}

func (s SeatsAPI) RecordOperatorPayment(ctx context.Context, in api.RecordOperatorPaymentRequestObject) (api.RecordOperatorPaymentResponseObject, error) {
	if s.Billing == nil {
		return nil, notCharged
	}
	if err := s.known(ctx, in.Id); err != nil {
		return nil, err
	}
	if err := s.Billing.PaidOutOfBand(ctx, in.Id, in.Invoice, in.Body.Reference, operator(ctx)); err != nil {
		return nil, err
	}
	o, err := s.orgNow(ctx, in.Id)
	return api.RecordOperatorPayment200JSONResponse(o), err
}

var noSuchOrg = store.NoSuch("no such organisation on this server")

func (s SeatsAPI) known(ctx context.Context, org int64) error {
	_, err := s.Seats.OrgFactsOf(ctx, org, time.Now())
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return noSuchOrg
	}
	return err
}

func (s SeatsAPI) orgNow(ctx context.Context, org int64) (api.OperatorOrg, error) {
	now := time.Now()
	o, err := s.Seats.OrgFactsOf(ctx, org, now)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return api.OperatorOrg{}, noSuchOrg
	}
	return s.operatorOrg(o, now), err
}

func (s SeatsAPI) operatorOrg(o OrgFacts, now time.Time) api.OperatorOrg {
	a := o.Account
	out := api.OperatorOrg{Id: o.Org.ID, Slug: o.Org.Slug, Name: o.Org.Name, Members: int(o.Members), Free: Free,
		HasCard: a.HasCard, HasBilling: a.StripeCustomer != "", Paying: Live(a), UnpaidSince: a.UnpaidSince,
		Standing: api.SeatStanding{Stage: "active", Blocks: []api.SeatStandingBlocks{}}, Waivers: []api.SeatWaiver{}}
	if s.Seats.Charged {
		out.Standing = StandingOut(o.Standing(now))
	}
	out.Terms.Default = a.ReadOnlyDays == nil && a.LockedDays == nil
	out.Terms.ReadOnlyDays, out.Terms.LockedDays = ReadOnlyDays, LockedDays
	if a.ReadOnlyDays != nil {
		out.Terms.ReadOnlyDays = *a.ReadOnlyDays
	}
	if a.LockedDays != nil {
		out.Terms.LockedDays = *a.LockedDays
	}
	for _, w := range o.Waivers {
		out.Waivers = append(out.Waivers, api.SeatWaiver{Id: w.ID, Until: w.Until, GrantedBy: w.GrantedBy, Reason: w.Reason, CreatedAt: w.CreatedAt,
			Lifts: slicesx.Map(BlockNames(entitlement.Block(w.Lifts)), func(n string) api.SeatWaiverLifts { return api.SeatWaiverLifts(n) })})
	}
	return out
}

func owedOut(inv stripe.Invoice) api.OwedInvoice {
	o := api.OwedInvoice{Id: inv.ID, Status: api.OwedInvoiceStatus(inv.Status), Amount: inv.Amount, Currency: inv.Currency, HostedUrl: inv.HostedURL}
	if !inv.Due.IsZero() {
		o.Due = &inv.Due
	}
	return o
}
