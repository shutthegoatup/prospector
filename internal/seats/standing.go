package seats

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/shutthegoatup/billing/entitlement"
	"github.com/shutthegoatup/billing/stripe"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
)

const day = 24 * time.Hour

// The stages of an organisation's terms, in the order they come.
const (
	StageGrace    = "grace"
	StageReadOnly = "read_only"
	StageLocked   = request.LockedStage
)

// Default terms run from when the oldest invoice still owed fell due: a warning from
// GraceDays, nothing changed after ReadOnlyDays, and nothing opened after LockedDays.
const (
	GraceDays    = 14
	ReadOnlyDays = 30
	LockedDays   = 60
)

// Terms is the organisation's policy for being behind on paying: the server's default
// unless the host set its own, where a stage given zero days never comes. The grace
// stage, which blocks nothing, comes only before the first that blocks, so terms of
// zero and zero have no stages at all.
func Terms(a store.SeatAccount) entitlement.Policy {
	readOnly, locked := ReadOnlyDays, LockedDays
	if a.ReadOnlyDays != nil {
		readOnly = *a.ReadOnlyDays
	}
	if a.LockedDays != nil {
		locked = *a.LockedDays
	}
	var p entitlement.Policy
	if first := min(nonZero(readOnly), nonZero(locked)); first < math.MaxInt && GraceDays < first {
		p = append(p, entitlement.Stage{Name: StageGrace, After: GraceDays * day})
	}
	if readOnly > 0 {
		p = append(p, entitlement.Stage{Name: StageReadOnly, After: time.Duration(readOnly) * day, Block: entitlement.BlockChanges})
	}
	if locked > 0 {
		p = append(p, entitlement.Stage{Name: StageLocked, After: time.Duration(locked) * day, Block: entitlement.BlockChanges | entitlement.BlockPlan})
	}
	return p
}

func nonZero(days int) int {
	if days <= 0 {
		return math.MaxInt
	}
	return days
}

// StageNoPlan names the standing of an organisation whose subscription isn't Live.
const StageNoPlan = "no_plan"

// StandingOf is where an organisation's billing stands at now, worked out afresh from
// what is stored: every check of what it may do asks this. Only an organisation past its
// free seats with a subscription is held to anything; one whose subscription isn't Live
// has no plan past the free seats, so nothing in it changes; otherwise its terms run
// from when it fell behind, less what waivers lift.
func StandingOf(a store.SeatAccount, members int64, waivers []store.SeatWaiver, now time.Time) entitlement.Standing {
	if members <= Free || a.StripeSubscription == "" {
		return entitlement.Standing{Stage: entitlement.StageActive}
	}
	return planStanding(a, waivers, now)
}

func planStanding(a store.SeatAccount, waivers []store.SeatWaiver, now time.Time) entitlement.Standing {
	if !Live(a) {
		return entitlement.Standing{Stage: StageNoPlan, Block: entitlement.BlockChanges}
	}
	var due time.Time
	if a.UnpaidSince != nil {
		due = *a.UnpaidSince
	}
	lifts := make([]entitlement.Waiver, len(waivers))
	for i, w := range waivers {
		lifts[i] = entitlement.Waiver{Lifts: entitlement.Block(w.Lifts), Until: w.Until}
	}
	return Terms(a).At(due, now).Waive(now, lifts...)
}

// Live is whether the account's subscription is one Stripe still bills, as the billing
// library reads Stripe's status.
func Live(a store.SeatAccount) bool {
	return a.StripeSubscription != "" && stripe.Subscription{Status: stripe.SubscriptionStatus(a.Status)}.Live()
}

// Facts is what StandingOf works from, as stored.
type Facts struct {
	Members int64
	Account store.SeatAccount
	Waivers []store.SeatWaiver
}

// Standing is StandingOf the facts, at now.
func (f Facts) Standing(now time.Time) entitlement.Standing {
	return StandingOf(f.Account, f.Members, f.Waivers, now)
}

// FactsIn reads org's facts in tx, the waivers being those not ended at now.
func FactsIn(tx *gorm.DB, org int64, now time.Time) (Facts, error) {
	var f Facts
	if err := tx.Model(&store.Membership{}).Where("org_id = ?", org).Count(&f.Members).Error; err != nil {
		return f, err
	}
	var err error
	if f.Account, err = accountIn(tx, org); err != nil {
		return f, err
	}
	return f, tx.Where("org_id = ? and until > ?", org, now).Find(&f.Waivers).Error
}

// CheckAccess is nil when org may do what access is, and otherwise the standing's
// Denial. A server that doesn't charge holds no one to anything.
func (s *SeatStore) CheckAccess(ctx context.Context, org int64, access entitlement.Access) error {
	st, err := s.SeatStanding(ctx, org)
	if err != nil {
		return err
	}
	return st.Check(access)
}

// SeatStanding is org's standing now.
func (s *SeatStore) SeatStanding(ctx context.Context, org int64) (entitlement.Standing, error) {
	if !s.Charged {
		return entitlement.Standing{Stage: entitlement.StageActive}, nil
	}
	now := time.Now()
	f, err := FactsIn(s.DB.WithContext(ctx), org, now)
	return f.Standing(now), err
}

// SetSeatTerms sets org's own terms, or with both nil the server's default again. A lock
// before read-only would open again what read-only shuts, so it is refused.
func (s *SeatStore) SetSeatTerms(ctx context.Context, org int64, readOnly, locked *int) error {
	for _, d := range []*int{readOnly, locked} {
		if d != nil && *d < 0 {
			return errors.New("days can't be fewer than none")
		}
	}
	if readOnly != nil && locked != nil && *readOnly > 0 && *locked > 0 && *locked <= *readOnly {
		return errors.New("locking has to come after read-only, or never")
	}
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "org_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"read_only_days", "locked_days", "updated_at"})}).
		Create(&store.SeatAccount{OrgID: org, ReadOnlyDays: readOnly, LockedDays: locked, UpdatedAt: time.Now()}).Error
}

// WaiveSeatTerms lifts lifts of org's terms until until.
func (s *SeatStore) WaiveSeatTerms(ctx context.Context, org int64, lifts entitlement.Block, until time.Time, by, reason string) error {
	if !until.After(time.Now()) {
		return errors.New("a waiver has to end after now")
	}
	return s.DB.WithContext(ctx).Create(&store.SeatWaiver{OrgID: org, Lifts: int(lifts), Until: until, GrantedBy: by, Reason: reason, CreatedAt: time.Now()}).Error
}

// KeepUnpaidSince records when the oldest invoice org's customer still owes fell due, a
// zero time being nothing owed.
func (s *SeatStore) KeepUnpaidSince(ctx context.Context, org int64, customer string, since time.Time) error {
	var at *time.Time
	if !since.IsZero() {
		at = &since
	}
	return s.DB.WithContext(ctx).Model(&store.SeatAccount{}).Where("org_id = ? and stripe_customer = ?", org, customer).
		Updates(map[string]any{"unpaid_since": at, "updated_at": time.Now()}).Error
}

// SeatPayment is the record of org's invoice paid outside Stripe: the one already made for
// it, so recording it again is the same request, or a new one.
func (s *SeatStore) SeatPayment(ctx context.Context, org int64, invoice, reference, by string) (store.SeatPayment, error) {
	p := store.SeatPayment{OrgID: org, StripeInvoice: invoice, Reference: reference, RecordedBy: by, CreatedAt: time.Now()}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var had store.SeatPayment
		if err := tx.Where("stripe_invoice = ?", invoice).Limit(1).Find(&had).Error; err != nil {
			return err
		}
		if had.ID != 0 {
			if had.OrgID != org {
				return store.NoSuch("no such invoice of this organisation's")
			}
			p = had
			return nil
		}
		return tx.Create(&p).Error
	})
	return p, err
}
