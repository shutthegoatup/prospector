package seats

import (
	"context"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/billing/stripe"
	"github.com/shutthegoatup/drover"
	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/egress"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

type Config struct {
	SecretKey string
	// WebhookSecrets sign what Stripe posts to /hooks/stripe; two while one is rolled.
	WebhookSecrets []string
	// Price is the Stripe price a member is a unit of: graduated, with a first tier of
	// Free units at nothing.
	Price string
}

// ConfigFrom reads the Stripe settings from the environment: none of them is no
// charging, and some but not all is a mistake to stop on.
func ConfigFrom(getenv func(string) string) (*Config, error) {
	c := &Config{SecretKey: strings.TrimSpace(getenv("STRIPE_SECRET_KEY")), Price: strings.TrimSpace(getenv("STRIPE_SEAT_PRICE"))}
	for secret := range strings.SplitSeq(getenv("STRIPE_WEBHOOK_SECRET"), ",") {
		if secret = strings.TrimSpace(secret); secret != "" {
			c.WebhookSecrets = append(c.WebhookSecrets, secret)
		}
	}
	var missing []string
	for name, v := range map[string]bool{"STRIPE_SECRET_KEY": c.SecretKey != "", "STRIPE_WEBHOOK_SECRET": len(c.WebhookSecrets) > 0, "STRIPE_SEAT_PRICE": c.Price != ""} {
		if !v {
			missing = append(missing, name)
		}
	}
	switch len(missing) {
	case 3:
		return nil, nil
	case 0:
		return c, nil
	}
	slices.Sort(missing)
	return nil, errors.New("charging for seats needs STRIPE_SECRET_KEY, STRIPE_WEBHOOK_SECRET and STRIPE_SEAT_PRICE together; missing " + strings.Join(missing, ", "))
}

type Billing struct {
	Store  *SeatStore
	Stripe *stripe.Client
	Hook   stripe.Webhook
	Price  string
	Base   string
}

func New(c Config, s *SeatStore, base string) *Billing {
	return &Billing{Store: s, Price: c.Price, Base: strings.TrimSuffix(base, "/"), Hook: stripe.Webhook{Secrets: c.WebhookSecrets},
		Stripe: &stripe.Client{APIKey: c.SecretKey, HTTPClient: egress.Client(egress.Options{Timeout: 30 * time.Second})}}
}

// Start subscribes org for every member it has, the free ones included, since the
// price's first tier is free. While they are all free there is nothing to charge, so it
// needs no card; past them Stripe charges the customer's card at once, or refuses.
func (b *Billing) Start(ctx context.Context, org *store.Org, owner *store.User, actor string) error {
	st, err := b.Store.SeatStanding(ctx, org.ID)
	if err != nil {
		return err
	}
	if err := request.Allowed(mayi.Decide(access.StartSeats, mayi.Resource{Type: access.Org, ID: org.Slug},
		mayi.Inputs{Permission: mayi.Permitted, Standing: st.Standing})); err != nil {
		return err
	}
	a, err := b.Store.SeatAccount(ctx, org.ID)
	if err != nil {
		return err
	}
	if Live(a) {
		return store.Conflict{Text: alreadyPaying}
	}
	members, _, err := b.Store.SeatCount(ctx, org.ID)
	if err != nil {
		return err
	}
	customer, err := b.customer(ctx, org, owner, a)
	if err != nil {
		return err
	}
	at, err := b.Store.SeatAttempt(ctx, org.ID, max(members, 1))
	if err != nil {
		return err
	}
	id := strconv.FormatInt(at.ID, 10)
	sub, err := b.Stripe.CreateSubscription(ctx, stripe.SubscriptionParams{CustomerID: customer, PriceID: b.Price, Quantity: at.Quantity,
		Metadata:       map[string]string{"org": strconv.FormatInt(org.ID, 10), "attempt": id},
		IdempotencyKey: "seats-subscribe:" + id})
	if err != nil {
		if !stripe.Retryable(err) {
			if err := b.Store.RefuseSeatAttempt(ctx, org.ID, at.ID); err != nil {
				log.Printf("seats: org %d: recording a refused attempt: %v", org.ID, err)
			}
		}
		return fromStripe(err)
	}
	if err := b.Store.StartSeats(ctx, org.ID, at.ID, sub, actor); err != nil {
		return err
	}
	// A first invoice it couldn't charge is owed from now.
	if err := b.RefreshUnpaid(ctx, org.ID, customer); err != nil {
		log.Printf("seats: org %d: what is owed: %v", org.ID, err)
	}
	return nil
}

func (b *Billing) customer(ctx context.Context, org *store.Org, owner *store.User, a store.SeatAccount) (string, error) {
	if a.StripeCustomer != "" {
		return a.StripeCustomer, nil
	}
	id, err := b.Stripe.CreateCustomer(ctx, stripe.CustomerParams{Name: org.Name, Email: owner.Email,
		Metadata: map[string]string{"org": strconv.FormatInt(org.ID, 10)}, IdempotencyKey: "seats-customer:" + strconv.FormatInt(org.ID, 10)})
	if err != nil {
		return "", fromStripe(err)
	}
	return id, b.Store.KeepSeatCustomer(ctx, org.ID, id)
}

// CheckCard asks Stripe whether the account's customer has a card while it is
// recorded as having none, as when an owner is back from the card page ahead of
// Stripe's event saying so.
func (b *Billing) CheckCard(ctx context.Context, org int64, a store.SeatAccount) (store.SeatAccount, error) {
	if a.HasCard || a.StripeCustomer == "" {
		return a, nil
	}
	c, err := b.Stripe.GetCustomer(ctx, a.StripeCustomer)
	if err != nil {
		return a, fromStripe(err)
	}
	a.HasCard = c.HasPaymentMethod()
	if !a.HasCard {
		return a, nil
	}
	return a, b.Store.KeepSeatCard(ctx, org, c.ID, true)
}

// RefreshUnpaid asks Stripe when the oldest invoice org's customer still owes fell due,
// and keeps it, for its terms to run from.
func (b *Billing) RefreshUnpaid(ctx context.Context, org int64, customer string) error {
	since, err := b.Stripe.UnpaidSince(ctx, customer)
	if err != nil {
		return fromStripe(err)
	}
	return b.Store.KeepUnpaidSince(ctx, org, customer, since)
}

// PaidOutOfBand records that org paid invoice outside Stripe, by cash, cheque or
// transfer, under reference, and tells Stripe, which stops asking for it. The record's
// id keys telling Stripe, so recording it again asks the same.
func (b *Billing) PaidOutOfBand(ctx context.Context, org int64, invoice, reference, actor string) error {
	a, err := b.Store.SeatAccount(ctx, org)
	if err != nil {
		return err
	}
	owed, err := b.Owed(ctx, org)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(owed, func(inv stripe.Invoice) bool { return inv.ID == invoice }) {
		return store.NoSuch("%s isn't an invoice this organisation still owes", invoice)
	}
	rec, err := b.Store.SeatPayment(ctx, org, invoice, reference, actor)
	if err != nil {
		return err
	}
	if _, err := b.Stripe.MarkPaidOutOfBand(ctx, stripe.PaidOutOfBandParams{InvoiceID: invoice,
		IdempotencyKey: "seats-paid:" + strconv.FormatInt(rec.ID, 10)}); err != nil {
		return fromStripe(err)
	}
	return b.RefreshUnpaid(ctx, org, a.StripeCustomer)
}

// Owed is every invoice org's customer still owes, oldest due first; none for an
// organisation that has never had billing. Only an open invoice is owed, as for
// UnpaidSince: one marked uncollectible is written off.
func (b *Billing) Owed(ctx context.Context, org int64) ([]stripe.Invoice, error) {
	a, err := b.Store.SeatAccount(ctx, org)
	if err != nil || a.StripeCustomer == "" {
		return nil, err
	}
	var owed []stripe.Invoice
	after := ""
	for {
		page, more, err := b.Stripe.Invoices(ctx, stripe.InvoiceParams{CustomerID: a.StripeCustomer, Status: stripe.InvoiceOpen, After: after, Limit: 100})
		if err != nil {
			return nil, fromStripe(err)
		}
		owed = append(owed, page...)
		if !more || len(page) == 0 {
			break
		}
		after = page[len(page)-1].ID
	}
	slices.SortFunc(owed, func(x, y stripe.Invoice) int { return x.Due.Compare(y.Due) })
	return owed, nil
}

func (b *Billing) CardPage(ctx context.Context, org *store.Org, owner *store.User) (string, error) {
	a, err := b.Store.SeatAccount(ctx, org.ID)
	if err != nil {
		return "", err
	}
	customer, err := b.customer(ctx, org, owner, a)
	if err != nil {
		return "", err
	}
	url, err := b.Stripe.CreatePortalSession(ctx, stripe.PortalParams{CustomerID: customer, ReturnURL: b.settings(org), CardOnly: true})
	return url, fromStripe(err)
}

func (b *Billing) Portal(ctx context.Context, org *store.Org) (string, error) {
	a, err := b.Store.SeatAccount(ctx, org.ID)
	if err != nil {
		return "", err
	}
	if a.StripeCustomer == "" {
		return "", store.Conflict{Text: say.New("this organisation has no billing yet: add a card or start paying for seats first")}
	}
	url, err := b.Stripe.CreatePortalSession(ctx, stripe.PortalParams{CustomerID: a.StripeCustomer, ReturnURL: b.settings(org)})
	return url, fromStripe(err)
}

// PayPage is Stripe's page for the oldest invoice the account still owes, or "" when
// nothing is owed.
func (b *Billing) PayPage(ctx context.Context, a store.SeatAccount) (string, error) {
	if a.UnpaidSince == nil || a.StripeCustomer == "" {
		return "", nil
	}
	invoices, _, err := b.Stripe.Invoices(ctx, stripe.InvoiceParams{CustomerID: a.StripeCustomer, Status: stripe.InvoiceOpen, Limit: 100})
	if err != nil {
		return "", fromStripe(err)
	}
	var oldest stripe.Invoice
	for _, inv := range invoices {
		if inv.HostedURL != "" && (oldest.ID == "" || inv.Due.Before(oldest.Due)) {
			oldest = inv
		}
	}
	return oldest.HostedURL, nil
}

func (b *Billing) settings(org *store.Org) string { return b.Base + "/o/" + org.Slug + "/settings" }

// SendCount is the job that tells Stripe how many members an organisation has. It
// counts them as it runs, and keys the change by the version it counted, so a retry of
// the same count is one change and a later count is another.
func (b *Billing) SendCount(ctx context.Context, j *drover.Job[store.RowJob]) error {
	org := j.Data.Org
	a, err := b.Store.SeatAccount(ctx, org)
	if err != nil || !Live(a) {
		return err
	}
	members, version, err := b.Store.SeatCount(ctx, org)
	if err != nil {
		return err
	}
	sub, err := b.Stripe.GetSubscription(ctx, a.StripeSubscription)
	if err != nil {
		return settle(org, "the seat count", err)
	}
	if sub.Live() && members > 0 && sub.Quantity != members {
		sub, err = b.Stripe.SetQuantity(ctx, sub, stripe.QuantityParams{Quantity: members, Proration: stripe.ProrateNextInvoice,
			IdempotencyKey: "seats:" + sub.ID + ":" + strconv.FormatInt(version, 10)})
		if err != nil {
			return settle(org, "the seat count", err)
		}
	}
	_, err = b.Store.KeepSeatSubscription(ctx, org, sub)
	return err
}

// settle is a failed call to Stripe as the job ends on it: tried again when the same
// call may yet work, and otherwise given up until what the job is about next changes.
func settle(org int64, what string, err error) error {
	if stripe.Retryable(err) {
		return err
	}
	log.Printf("seats: org %d: Stripe refused %s: %v", org, what, err)
	return drover.Discard(err)
}

func fromStripe(err error) error {
	if err == nil {
		return nil
	}
	if stripe.Retryable(err) {
		return store.NotSent{Err: say.New("Stripe couldn't be reached just now: try again in a moment")}
	}
	if e, ok := errors.AsType[*stripe.Error](err); ok && e.Message != "" {
		return store.NotSent{Err: say.Errorf("Stripe refused that: %s", e.Message)}
	}
	log.Printf("seats: %v", err)
	return store.NotSent{Err: say.New("Stripe refused that")}
}
