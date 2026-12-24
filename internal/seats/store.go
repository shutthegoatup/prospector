// Package seats is what an organisation pays this server's host for its members: the
// first Free are free, and each past them is a seat on a Stripe subscription. It has
// nothing to do with the subscriptions in package sales, which are an organisation's
// records of what its own customers are on.
package seats

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/shutthegoatup/billing/entitlement"
	"github.com/shutthegoatup/billing/stripe"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

const Free = 5

const Members = "members"

var alreadyPaying = say.New("this organisation already pays for its seats: change the card or cancel under Manage billing")

type SeatStore struct {
	*store.Core
	// Charged is whether this server charges for seats. Off, as on a server with no
	// Stripe keys, an organisation has as many members as it likes.
	Charged bool
}

func Paying(a store.SeatAccount) bool {
	return a.StripeSubscription != "" && Standing(a).Allows(entitlement.Write)
}

func Standing(a store.SeatAccount) entitlement.Standing {
	return stripe.Subscription{Status: stripe.SubscriptionStatus(a.Status)}.Standing()
}

// Ended is a subscription that can't come back, so starting again takes a new one.
func Ended(a store.SeatAccount) bool {
	status := stripe.SubscriptionStatus(a.Status)
	return a.StripeSubscription == "" || status == stripe.SubscriptionCanceled || status == stripe.SubscriptionIncompleteExpired
}

// ReadOnly is an organisation over its free seats whose subscription no longer pays:
// unpaid, cancelled, or never paid at all past its first invoice. past_due is not, as
// Stripe is still retrying.
func ReadOnly(a store.SeatAccount, members int64) bool {
	return members > Free && a.StripeSubscription != "" && !Paying(a)
}

// AdmitMember is nil when org may gain a member, and a Denial when one more would pass
// its free seats with no subscription paying for them. It is called in the transaction
// that adds the member, once that holds the organisation.
func (s *SeatStore) AdmitMember(tx *gorm.DB, org int64) error {
	if !s.Charged {
		return nil
	}
	n, a, err := standingIn(tx, org)
	if err != nil || n < Free || Paying(a) {
		return err
	}
	return entitlement.Limit(Members, Free, n)
}

// CheckWrites is nil unless org is ReadOnly, when it is the standing's Denial.
func (s *SeatStore) CheckWrites(ctx context.Context, org int64) error {
	if !s.Charged {
		return nil
	}
	n, a, err := standingIn(s.DB.WithContext(ctx), org)
	if err != nil || !ReadOnly(a, n) {
		return err
	}
	return Standing(a).Check(entitlement.Write)
}

func standingIn(tx *gorm.DB, org int64) (int64, store.SeatAccount, error) {
	var n int64
	if err := tx.Model(&store.Membership{}).Where("org_id = ?", org).Count(&n).Error; err != nil {
		return 0, store.SeatAccount{}, err
	}
	a, err := accountIn(tx, org)
	return n, a, err
}

// MembersChanged is called in the transaction that adds or removes a member: an
// organisation with a subscription has its seats counted again.
func (s *SeatStore) MembersChanged(tx *gorm.DB, org int64) error {
	res := tx.Model(&store.SeatAccount{}).Where("org_id = ? and stripe_subscription <> ''", org).
		UpdateColumn("members_version", gorm.Expr("members_version + 1"))
	if res.Error != nil || res.RowsAffected == 0 {
		return res.Error
	}
	return store.SendJobs(tx, store.SeatJob(org))
}

func (s *SeatStore) SeatAccount(ctx context.Context, org int64) (store.SeatAccount, error) {
	var a store.SeatAccount
	return a, s.InOrg(ctx, org).Limit(1).Find(&a).Error
}

// SeatCount reads the members and the version of the membership in one statement, so
// the version is the one the count is of.
func (s *SeatStore) SeatCount(ctx context.Context, org int64) (members int, version int64, err error) {
	err = s.DB.WithContext(ctx).Raw(`select (select count(*) from memberships where org_id = ?),
		coalesce((select members_version from seat_accounts where org_id = ?), 0)`, org, org).Row().Scan(&members, &version)
	return members, version, err
}

func (s *SeatStore) KeepSeatCustomer(ctx context.Context, org int64, customer string) error {
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "org_id"}}, DoUpdates: clause.AssignmentColumns([]string{"stripe_customer", "updated_at"})}).
		Create(&store.SeatAccount{OrgID: org, StripeCustomer: customer, UpdatedAt: time.Now()}).Error
}

// KeepSeatCard records whether org's customer has a payment method, as Stripe has it now.
func (s *SeatStore) KeepSeatCard(ctx context.Context, org int64, customer string, has bool) error {
	return s.DB.WithContext(ctx).Model(&store.SeatAccount{}).Where("org_id = ? and stripe_customer = ?", org, customer).
		Updates(map[string]any{"has_card": has, "updated_at": time.Now()}).Error
}

// attemptsLast is how long an unanswered try at subscribing is asked again under its own
// key, inside the day Stripe keeps a key's answer.
const attemptsLast = 23 * time.Hour

// SeatAttempt is the try at subscribing to make now, for quantity seats: the last one,
// as it was, if it was never answered and its key still holds, so a lost answer is asked
// for again, not repeated.
func (s *SeatStore) SeatAttempt(ctx context.Context, org int64, quantity int) (store.SeatAttempt, error) {
	var at store.SeatAttempt
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.HoldOrg(tx, org); err != nil {
			return err
		}
		err := tx.Where("org_id = ? and stripe_subscription = '' and created_at > ?", org, time.Now().Add(-attemptsLast)).
			Order("id desc").First(&at).Error
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		at = store.SeatAttempt{OrgID: org, Quantity: quantity, CreatedAt: time.Now()}
		return tx.Create(&at).Error
	})
	return at, err
}

// DropSeatAttempt forgets a try that Stripe refused, so the next has a key of its own:
// Stripe answers a key it refused with the same refusal for a day.
func (s *SeatStore) DropSeatAttempt(ctx context.Context, org, attempt int64) error {
	return s.InOrg(ctx, org).Where("id = ? and stripe_subscription = ''", attempt).Delete(&store.SeatAttempt{}).Error
}

// StartSeats records the subscription an attempt began, in place of any that ended, and
// has the seats counted again in case a member came or went meanwhile.
func (s *SeatStore) StartSeats(ctx context.Context, org, attempt int64, sub stripe.Subscription, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.HoldOrg(tx, org); err != nil {
			return err
		}
		a, err := accountIn(tx, org)
		if err != nil {
			return err
		}
		if a.StripeSubscription != sub.ID && !Ended(a) {
			return store.Conflict{Text: alreadyPaying}
		}
		if ok, err := claimAttempt(tx, org, attempt, sub.ID); err != nil {
			return err
		} else if !ok {
			return store.NoSuch("that try at paying for seats isn't this organisation's")
		}
		if a.StripeSubscription != sub.ID {
			if err := replace(tx, org, sub.ID); err != nil {
				return err
			}
		}
		if err := keep(tx, org, sub); err != nil {
			return err
		}
		if err := store.SendJobs(tx, store.SeatJob(org)); err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActSeatsStart, new(strconv.Itoa(sub.Quantity)))
	})
}

// KeepSeatSubscription stores the subscription as Stripe has it now, if it is org's: the
// one on its account, or one its own attempt began whose answer was lost, while the
// account has none going. It reports whether it was kept.
func (s *SeatStore) KeepSeatSubscription(ctx context.Context, org int64, sub stripe.Subscription) (kept bool, err error) {
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.HoldOrg(tx, org); err != nil {
			return err
		}
		a, err := accountIn(tx, org)
		if err != nil {
			return err
		}
		if a.StripeSubscription != sub.ID {
			if a.OrgID == 0 || !Ended(a) {
				return nil
			}
			attempt, _ := strconv.ParseInt(sub.Metadata["attempt"], 10, 64)
			if ok, err := claimAttempt(tx, org, attempt, sub.ID); err != nil || !ok {
				return err
			}
			if err := replace(tx, org, sub.ID); err != nil {
				return err
			}
			if err := s.Log(tx, org, 0, nil, "Stripe", store.ActSeatsStart, new(strconv.Itoa(sub.Quantity))); err != nil {
				return err
			}
		}
		kept = true
		if err := keep(tx, org, sub); err != nil {
			return err
		}
		var members int64
		if err := tx.Model(&store.Membership{}).Where("org_id = ?", org).Count(&members).Error; err != nil {
			return err
		}
		// A count changed in Stripe's dashboard, or one sent before a member came or went.
		if int64(sub.Quantity) != members && !Ended(store.SeatAccount{StripeSubscription: sub.ID, Status: string(sub.Status)}) {
			return store.SendJobs(tx, store.SeatJob(org))
		}
		return nil
	})
	return kept, err
}

func claimAttempt(tx *gorm.DB, org, attempt int64, sub string) (bool, error) {
	res := tx.Model(&store.SeatAttempt{}).Where("org_id = ? and id = ? and stripe_subscription in ('', ?)", org, attempt, sub).
		Update("stripe_subscription", sub)
	return res.RowsAffected > 0, res.Error
}

func replace(tx *gorm.DB, org int64, sub string) error {
	return tx.Model(&store.SeatAccount{}).Where("org_id = ?", org).Updates(map[string]any{"stripe_subscription": sub, "members_version": 0}).Error
}

func accountIn(tx *gorm.DB, org int64) (store.SeatAccount, error) {
	var a store.SeatAccount
	return a, tx.Where("org_id = ?", org).Limit(1).Find(&a).Error
}

func keep(tx *gorm.DB, org int64, sub stripe.Subscription) error {
	var end *time.Time
	if !sub.CurrentPeriodEnd.IsZero() {
		end = &sub.CurrentPeriodEnd
	}
	return tx.Model(&store.SeatAccount{}).Where("org_id = ? and stripe_subscription = ?", org, sub.ID).Updates(map[string]any{
		"status": string(sub.Status), "quantity": sub.Quantity, "period_end": end, "cancel_at_period_end": sub.CancelAtPeriodEnd, "updated_at": time.Now(),
	}).Error
}
