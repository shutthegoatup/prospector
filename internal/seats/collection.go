package seats

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/shutthegoatup/billing/stripe"
	"github.com/shutthegoatup/drover"
	"github.com/shutthegoatup/mayi"
	"github.com/shutthegoatup/mayi/overdue"
	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/store"
)

// Collection is whether Stripe collects a subscription's payments. While an
// organisation's standing blocks billing (Kill Bill's blockBilling) it is Paused: what
// the subscription invoices meanwhile is voided, so nothing accrues, and the invoice
// from before stays open, for paying it to end the lock.
//
// A standing is worked out when asked for, so nothing moves Collection by itself:
// every change that can move a standing (what is owed, the terms, a waiver, the
// subscription) checks it in the same transaction and sends the organisation a
// collection job when what is stored isn't what the standing wants, as does a sweep and
// a job at the standing's Next. The job makes the move in collectionMoves.
type Collection string

const (
	Collecting Collection = "collecting"
	Paused     Collection = "paused"
)

// collectionMoves are the only moves the collection job makes, each one call to Stripe.
var collectionMoves = map[Collection]Collection{Collecting: Paused, Paused: Collecting}

// CanMoveCollection is whether collectionMoves takes collection from from to to.
func CanMoveCollection(from, to Collection) bool { return collectionMoves[from] == to }

// CollectionWanted is the collection st calls for.
func CollectionWanted(st overdue.Standing) Collection {
	if st.Blocked(mayi.BlockBilling) {
		return Paused
	}
	return Collecting
}

// CollectionOf is the collection of a subscription paused as pause says. Only a pause
// that voids is Paused: one made another way, as in Stripe's dashboard, still accrues or
// forgives, so a standing blocking billing replaces it.
func CollectionOf(pause stripe.PauseBehavior) Collection {
	if pause == stripe.PauseVoid {
		return Paused
	}
	return Collecting
}

// checkCollection sends org's collection job if the collection stored isn't what its
// standing wants now, and one for when its standing next changes. It is called in the
// transaction of each change that can move the standing.
func (s *SeatStore) checkCollection(tx *gorm.DB, org int64) error {
	if !s.Charged {
		return nil
	}
	now := time.Now()
	f, err := FactsIn(tx, org, now)
	if err != nil || !Live(f.Account) {
		return err
	}
	st := f.Standing(now)
	var jobs []drover.Message
	if CollectionWanted(st) != CollectionOf(stripe.PauseBehavior(f.Account.CollectionPause)) {
		jobs = append(jobs, store.SeatCollectionJob(org, time.Time{}))
	}
	if !st.Next.IsZero() {
		jobs = append(jobs, store.SeatCollectionJob(org, st.Next))
	}
	return store.SendJobs(tx, jobs...)
}

// CheckSeatCollections checks every organisation with a Live subscription, as the
// sweep that catches a standing moved by time alone.
func (s *SeatStore) CheckSeatCollections(ctx context.Context) error {
	var orgs []int64
	if err := s.DB.WithContext(ctx).Model(&store.SeatAccount{}).Where("stripe_subscription <> ''").Order("org_id").Pluck("org_id", &orgs).Error; err != nil {
		return err
	}
	for _, org := range orgs {
		if err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return s.checkCollection(tx, org) }); err != nil {
			return err
		}
	}
	return nil
}

// CheckSeatCollection checks org, as its collection job does once it has run, for the
// job at its standing's next change.
func (s *SeatStore) CheckSeatCollection(ctx context.Context, org int64) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return s.checkCollection(tx, org) })
}

var errNoSuchCollectionMove = errors.New("seats: collection can't move that way")

// MoveSeatCollection records that Stripe's collection of org's subscription moved from
// from to to, as sub now is.
func (s *SeatStore) MoveSeatCollection(ctx context.Context, org int64, sub stripe.Subscription, from, to Collection) error {
	if !CanMoveCollection(from, to) || CollectionOf(sub.CollectionPause) != to {
		return fmt.Errorf("%w: %s to %s", errNoSuchCollectionMove, from, to)
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := keep(tx, org, sub); err != nil {
			return err
		}
		said := string(to)
		return s.Log(tx, org, 0, nil, "Prospector", store.ActSeatsCollect, &said)
	})
}

// ReconcileCollection is org's collection job: it asks Stripe how the subscription is
// collected, and moves it to what the standing wants if they differ. The key names the
// job and the direction, so a retry of this job is one change, and a later move the
// other way and back is another.
func (b *Billing) ReconcileCollection(ctx context.Context, j *drover.Job[store.RowJob]) error {
	org := j.Data.Org
	now := time.Now()
	f, err := b.Store.SeatFacts(ctx, org, now)
	if err != nil || !Live(f.Account) {
		return err
	}
	want := CollectionWanted(f.Standing(now))
	sub, err := b.Stripe.GetSubscription(ctx, f.Account.StripeSubscription)
	if err != nil {
		return settle(org, "the subscription", err)
	}
	if from := CollectionOf(sub.CollectionPause); sub.Live() && from != want {
		sub, err = b.Stripe.SetCollectionPaused(ctx, sub.ID, stripe.CollectionParams{Paused: want == Paused,
			IdempotencyKey: "seats-collection:" + sub.ID + ":" + string(want) + ":" + j.ID.String()})
		if err != nil {
			return settle(org, "pausing or resuming collection", err)
		}
		if err := b.Store.MoveSeatCollection(ctx, org, sub, from, want); err != nil {
			return err
		}
		log.Printf("seats: org %d: Stripe's collection %s", org, want)
	} else if _, err := b.Store.KeepSeatSubscription(ctx, org, sub); err != nil {
		return err
	}
	return b.Store.CheckSeatCollection(ctx, org)
}
