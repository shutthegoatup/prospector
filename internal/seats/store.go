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

	"github.com/shutthegoatup/billing/stripe"
	"github.com/shutthegoatup/mayi"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

const Free = 5

var alreadyPaying = say.New("this organisation already pays for its seats: change the card or cancel under Manage billing")

type SeatStore struct {
	*store.Core
	// Charged is whether this server charges for seats. Off, as on a server with no
	// Stripe keys, an organisation has as many members as it likes.
	Charged bool
}

// AdmitMember is nil when org may gain a member, and otherwise a request.Refusal: its
// standing refuses a write, its free seats are taken with no Live subscription paying for
// more, or, for a seat past the free ones, its standing refuses a change to what it pays
// for. Who is adding them has been asked already. It is called in the transaction that
// adds the member, once that holds the organisation.
func (s *SeatStore) AdmitMember(tx *gorm.DB, org int64) error {
	if !s.Charged {
		return nil
	}
	now := time.Now()
	f, err := FactsIn(tx, org, now)
	if err != nil {
		return err
	}
	in := mayi.Inputs{Permission: mayi.Permitted, Standing: f.Standing(now).Standing, Usage: map[mayi.Limit]mayi.Usage{access.Members: f.Usage()}}
	to := mayi.Resource{Type: access.Org, ID: strconv.FormatInt(org, 10)}
	if err := request.Allowed(mayi.Decide(access.InviteMember, to, in)); err != nil || f.Members < Free {
		return err
	}
	return request.Allowed(mayi.Decide(access.AddSeat, to, in))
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

// OrgOfCustomer is the organisation whose seats customer pays for, or 0 for a customer
// that isn't one of ours.
func (s *SeatStore) OrgOfCustomer(ctx context.Context, customer string) (int64, error) {
	var a store.SeatAccount
	err := s.DB.WithContext(ctx).Where("stripe_customer = ? and stripe_customer <> ''", customer).Limit(1).Find(&a).Error
	return a.OrgID, err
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
		if a.StripeSubscription != sub.ID && Live(a) {
			return store.Conflict{Text: alreadyPaying}
		}
		if err := moveAttempt(tx, org, attempt, Answered, sub.ID); errors.Is(err, gorm.ErrRecordNotFound) {
			return store.NoSuch("that try at paying for seats isn't this organisation's")
		} else if err != nil {
			return err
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
			if a.OrgID == 0 || Live(a) {
				return nil
			}
			attempt, _ := strconv.ParseInt(sub.Metadata["attempt"], 10, 64)
			if err := moveAttempt(tx, org, attempt, Answered, sub.ID); errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, ErrNoSuchMove) {
				return nil
			} else if err != nil {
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
		if err := s.checkCollection(tx, org); err != nil {
			return err
		}
		var members int64
		if err := tx.Model(&store.Membership{}).Where("org_id = ?", org).Count(&members).Error; err != nil {
			return err
		}
		// A count changed in Stripe's dashboard, or one sent before a member came or went.
		if int64(sub.Quantity) != members && sub.Live() {
			return store.SendJobs(tx, store.SeatJob(org))
		}
		return nil
	})
	return kept, err
}

func replace(tx *gorm.DB, org int64, sub string) error {
	return tx.Model(&store.SeatAccount{}).Where("org_id = ?", org).Updates(map[string]any{"stripe_subscription": sub, "members_version": 0}).Error
}

var forUpdate = clause.Locking{Strength: "UPDATE"}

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
		"status": string(sub.Status), "quantity": sub.Quantity, "period_end": end, "cancel_at_period_end": sub.CancelAtPeriodEnd,
		"collection_pause": string(sub.CollectionPause), "updated_at": time.Now(),
	}).Error
}
