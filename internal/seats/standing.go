package seats

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/billing/stripe"
	"github.com/shutthegoatup/mayi"
	"github.com/shutthegoatup/mayi/overdue"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

const day = 24 * time.Hour

// Default terms run from when the oldest invoice still owed fell due: a warning from
// GraceDays, nothing changed after ReadOnlyDays, and nothing opened or billed after
// LockedDays.
const (
	GraceDays    = 14
	ReadOnlyDays = 30
	LockedDays   = 60
)

// Terms is the organisation's policy for being behind on paying: the server's default
// unless the host set its own, where a stage given zero days never comes. The grace
// stage, which blocks nothing, comes only before the first that blocks, so terms of
// zero and zero have no stages at all.
func Terms(a store.SeatAccount) overdue.Policy {
	readOnly, locked := ReadOnlyDays, LockedDays
	if a.ReadOnlyDays != nil {
		readOnly = *a.ReadOnlyDays
	}
	if a.LockedDays != nil {
		locked = *a.LockedDays
	}
	var p overdue.Policy
	if first := min(nonZero(readOnly), nonZero(locked)); first < math.MaxInt && GraceDays < first {
		p = append(p, overdue.Stage{Name: overdue.StageGrace, After: GraceDays * day})
	}
	if readOnly > 0 {
		p = append(p, overdue.Stage{Name: overdue.StageReadOnly, After: time.Duration(readOnly) * day, Blocks: ReadOnly})
	}
	if locked > 0 {
		p = append(p, overdue.Stage{Name: overdue.StageLocked, After: time.Duration(locked) * day, Blocks: Locked})
	}
	return p
}

func nonZero(days int) int {
	if days <= 0 {
		return math.MaxInt
	}
	return days
}

// What the terms' stages block, as Kill Bill's overdue states do. A locked organisation
// has no free plan to fall back to, so BlockEntitlement refuses even its reads.
var (
	ReadOnly = []mayi.Block{mayi.BlockWrites, mayi.BlockChange}
	Locked   = []mayi.Block{mayi.BlockWrites, mayi.BlockEntitlement, mayi.BlockChange, mayi.BlockBilling}
)

// blockBit is each block as the waivers' lifts column stores it.
var blockBit = map[mayi.Block]int{mayi.BlockWrites: 1, mayi.BlockEntitlement: 2, mayi.BlockChange: 4, mayi.BlockBilling: 8}

// bitsOf is blocks as the column holds them, and false if it has no bit for one.
func bitsOf(blocks []mayi.Block) (int, bool) {
	bits := 0
	for _, b := range blocks {
		if blockBit[b] == 0 {
			return 0, false
		}
		bits |= blockBit[b]
	}
	return bits, true
}

// blocksOf is the blocks the column's bits are of, in Locked's order.
func blocksOf(bits int) []mayi.Block {
	var blocks []mayi.Block
	for _, b := range Locked {
		if bits&blockBit[b] != 0 {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

// StageNoPlan names the standing of an organisation past its free seats whose
// subscription isn't Live, while it owes nothing.
const StageNoPlan = request.NoPlanStage

func active() overdue.Standing {
	return overdue.Standing{Stage: overdue.StageActive}
}

// StandingOf is where an organisation's billing stands at now, worked out afresh from
// what is stored: every check of what it may do asks this. While anything is owed its
// terms run from when it fell behind, less what waivers lift, however few members it
// has and whatever became of its subscription: neither taking members out nor
// cancelling gets out of a debt. Past its free seats with no Live subscription, it has
// no plan for them, and can at most read.
func StandingOf(a store.SeatAccount, members int64, waivers []store.SeatWaiver, now time.Time) overdue.Standing {
	st := active()
	if a.StripeSubscription == "" {
		return st
	}
	if a.UnpaidSince != nil {
		lifts := make([]overdue.Waiver, len(waivers))
		for i, w := range waivers {
			lifts[i] = overdue.Waiver{Lifts: blocksOf(w.Lifts), Until: w.Until}
		}
		st = Terms(a).At(*a.UnpaidSince, now).Waive(now, lifts...)
	}
	if members > Free && !Live(a) && !st.Blocked(mayi.BlockWrites) {
		// Not BlockEntitlement, which would refuse reads the free seats still grant, nor
		// BlockChange, since starting a plan is the way out.
		st.Stage, st.Blocks = StageNoPlan, append(st.Blocks, mayi.BlockWrites)
	}
	return st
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
func (f Facts) Standing(now time.Time) overdue.Standing {
	return StandingOf(f.Account, f.Members, f.Waivers, now)
}

// Usage is how many members there are, and the free seats as their limit unless a Live
// subscription pays for more.
func (f Facts) Usage() mayi.Usage {
	if Live(f.Account) {
		return mayi.Used(f.Members)
	}
	return mayi.Used(f.Members).Of(Free)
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
	return f, inForce(tx, now).Where("org_id = ?", org).Order("until").Find(&f.Waivers).Error
}

// SeatFacts are org's facts at now.
func (s *SeatStore) SeatFacts(ctx context.Context, org int64, now time.Time) (Facts, error) {
	return FactsIn(s.DB.WithContext(ctx), org, now)
}

// SeatStanding is org's standing now.
func (s *SeatStore) SeatStanding(ctx context.Context, org int64) (overdue.Standing, error) {
	if !s.Charged {
		return active(), nil
	}
	now := time.Now()
	f, err := FactsIn(s.DB.WithContext(ctx), org, now)
	return f.Standing(now), err
}

// SeatUsage is org's members now, with no limit on a server that doesn't charge.
func (s *SeatStore) SeatUsage(ctx context.Context, org int64) (mayi.Usage, error) {
	f, err := FactsIn(s.DB.WithContext(ctx), org, time.Now())
	if err != nil {
		return mayi.Usage{}, err
	}
	if !s.Charged {
		return mayi.Used(f.Members), nil
	}
	return f.Usage(), nil
}

var (
	errFewerThanNone = say.New("days can't be fewer than none")
	errLockFirst     = say.New("locking has to come after read-only, or never")
	errWaiverPast    = say.New("a waiver has to end after now")
	errWaiverLifts   = say.New("a waiver has to lift writes, the entitlement, changes or billing, and nothing else")
	errWaiverUnpaid  = say.New("a waiver that lifts the entitlement has to lift billing too, or the organisation is used and not billed")
)

// SetSeatTerms sets org's own terms, or with both nil the server's default again, for
// actor. A lock before read-only would open again what read-only shuts, so it is refused.
func (s *SeatStore) SetSeatTerms(ctx context.Context, org int64, readOnly, locked *int, actor string) error {
	for _, d := range []*int{readOnly, locked} {
		if d != nil && *d < 0 {
			return errFewerThanNone
		}
	}
	if readOnly != nil && locked != nil && *readOnly > 0 && *locked > 0 && *locked <= *readOnly {
		return errLockFirst
	}
	said := "default"
	if readOnly != nil || locked != nil {
		said = days(readOnly, ReadOnlyDays) + " " + days(locked, LockedDays)
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "org_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"read_only_days", "locked_days", "updated_at"})}).
			Create(&store.SeatAccount{OrgID: org, ReadOnlyDays: readOnly, LockedDays: locked, UpdatedAt: time.Now()}).Error
		if err != nil {
			return err
		}
		if err := s.checkCollection(tx, org); err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActSeatsTerms, &said)
	})
}

func days(d *int, otherwise int) string {
	if d == nil {
		return strconv.Itoa(otherwise)
	}
	return strconv.Itoa(*d)
}

// WaiveSeatTerms lifts lifts of org's terms until until, granted by actor.
func (s *SeatStore) WaiveSeatTerms(ctx context.Context, org int64, lifts []mayi.Block, until time.Time, actor, reason string) (store.SeatWaiver, error) {
	bits, known := bitsOf(lifts)
	w := store.SeatWaiver{OrgID: org, Lifts: bits, Until: until, GrantedBy: actor, Reason: strings.TrimSpace(reason), CreatedAt: time.Now()}
	if !until.After(w.CreatedAt) {
		return w, errWaiverPast
	}
	if !known || bits == 0 {
		return w, errWaiverLifts
	}
	if slices.Contains(lifts, mayi.BlockEntitlement) && !slices.Contains(lifts, mayi.BlockBilling) {
		return w, errWaiverUnpaid
	}
	return w, s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&w).Error; err != nil {
			return err
		}
		if err := s.checkCollection(tx, org); err != nil {
			return err
		}
		said := until.UTC().Format(time.DateOnly) + ": " + w.Reason
		return s.Log(tx, org, 0, nil, actor, store.ActSeatsWaive, &said)
	})
}

// EndSeatWaiver ends org's waiver now, before its day, for actor.
func (s *SeatStore) EndSeatWaiver(ctx context.Context, org, waiver int64, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		ended := inForce(tx.Model(&store.SeatWaiver{}), now).Where("org_id = ? and id = ?", org, waiver).
			Updates(map[string]any{"ended_at": now, "ended_by": actor})
		if ended.Error != nil {
			return ended.Error
		}
		if ended.RowsAffected != 1 {
			return store.NoSuch("no such waiver of this organisation's in force")
		}
		if err := s.checkCollection(tx, org); err != nil {
			return err
		}
		said := strconv.FormatInt(waiver, 10)
		return s.Log(tx, org, 0, nil, actor, store.ActSeatsUnwaive, &said)
	})
}

// inForce narrows q to the waivers lifting anything at now: before their day, and not
// ended early.
func inForce(q *gorm.DB, now time.Time) *gorm.DB {
	return q.Where("until > ? and ended_at is null", now)
}

// KeepUnpaidSince records when the oldest invoice org's customer still owes fell due, a
// zero time being nothing owed.
func (s *SeatStore) KeepUnpaidSince(ctx context.Context, org int64, customer string, since time.Time) error {
	var at *time.Time
	if !since.IsZero() {
		at = &since
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Model(&store.SeatAccount{}).Where("org_id = ? and stripe_customer = ?", org, customer).
			Updates(map[string]any{"unpaid_since": at, "updated_at": time.Now()}).Error
		if err != nil {
			return err
		}
		return s.checkCollection(tx, org)
	})
}

// SeatPayment is the record of org's invoice paid outside Stripe: the one already made for
// it, so recording it again is the same request, or a new one, recorded by actor.
func (s *SeatStore) SeatPayment(ctx context.Context, org int64, invoice, reference, actor string) (store.SeatPayment, error) {
	p := store.SeatPayment{OrgID: org, StripeInvoice: invoice, Reference: strings.TrimSpace(reference), RecordedBy: actor, CreatedAt: time.Now()}
	if p.Reference == "" {
		return p, errNoReference
	}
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
		if err := tx.Create(&p).Error; err != nil {
			return err
		}
		said := invoice + ": " + p.Reference
		return s.Log(tx, org, 0, nil, actor, store.ActSeatsPaid, &said)
	})
	return p, err
}

var errNoReference = say.New("say how it was paid: a transfer's or cheque's reference")

// OrgFacts is an organisation with the facts its standing is worked out from.
type OrgFacts struct {
	Org store.Org
	Facts
}

// EveryOrg is a page of every organisation on the server, in id order, with its facts at
// now, for whoever runs the server.
func (s *SeatStore) EveryOrg(ctx context.Context, page paging.Page, now time.Time) ([]OrgFacts, string, error) {
	db := s.DB.WithContext(ctx)
	orgs, next, err := paging.ByID(db.Model(&store.Org{}), page, false, func(o store.Org) int64 { return o.ID })
	if err != nil {
		return nil, "", err
	}
	out := make([]OrgFacts, len(orgs))
	for i, o := range orgs {
		out[i].Org = o
		if out[i].Facts, err = FactsIn(db, o.ID, now); err != nil {
			return nil, "", err
		}
	}
	return out, next, nil
}

// OrgFactsOf is org with its facts at now.
func (s *SeatStore) OrgFactsOf(ctx context.Context, org int64, now time.Time) (OrgFacts, error) {
	db := s.DB.WithContext(ctx)
	var o OrgFacts
	if err := db.First(&o.Org, org).Error; err != nil {
		return o, err
	}
	var err error
	o.Facts, err = FactsIn(db, org, now)
	return o, err
}
