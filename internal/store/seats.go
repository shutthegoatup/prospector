package store

import (
	"strconv"
	"time"

	"github.com/shutthegoatup/drover"
)

// SeatAccount is what an organisation pays this server's host for its members, as Stripe
// last said. It is not a Subscription, which is a customer's contract the organisation
// keeps a record of.
type SeatAccount struct {
	OrgID          int64  `gorm:"primaryKey;autoIncrement:false"`
	StripeCustomer string `gorm:"not null;default:''"`
	// HasCard is whether the customer has a payment method, as Stripe last said.
	HasCard bool `gorm:"not null;default:false"`
	// The rest is the Stripe subscription as last fetched, which Stripe owns.
	StripeSubscription string `gorm:"index;not null;default:''"`
	Status             string `gorm:"not null;default:''"`
	Quantity           int    `gorm:"not null;default:0"`
	PeriodEnd          *time.Time
	CancelAtPeriodEnd  bool `gorm:"not null;default:false"`
	// CollectionPause is how Stripe's collection of the subscription is paused, and empty
	// while it collects.
	CollectionPause string `gorm:"not null;default:''"`
	// UnpaidSince is when the oldest invoice still owed fell due, as Stripe last said; nil
	// when nothing is owed. The organisation's terms run from it.
	UnpaidSince *time.Time
	// ReadOnlyDays and LockedDays are the organisation's own terms: how long past
	// UnpaidSince until it can only be read, and until it can't be opened. Nil is the
	// server's default, and zero is never.
	ReadOnlyDays *int
	LockedDays   *int
	// MembersVersion goes up whenever a member joins or leaves, so a seat count sent to
	// Stripe is keyed by what it was counted from.
	MembersVersion int64 `gorm:"not null;default:0"`
	UpdatedAt      time.Time
}

// SeatAttempt is one try at starting to pay for seats. Its id keys the subscription Stripe
// is asked for, so asking again after a lost answer can't start a second one. State is
// one of package seats' attempt states, moved only as its table of moves allows.
type SeatAttempt struct {
	ID                 int64  `gorm:"primaryKey"`
	OrgID              int64  `gorm:"index;not null"`
	State              string `gorm:"not null;default:'pending'"`
	StripeSubscription string `gorm:"not null;default:''"`
	// Quantity is the seats it asks for, the same each time it is asked again: Stripe
	// refuses a key sent again with anything changed.
	Quantity  int `gorm:"not null;default:0"`
	CreatedAt time.Time
}

// SeatWaiver keeps an organisation clear of some of what its terms would block until a
// day, as while its renewal is agreed. Lifts is the blocks it
// lifts, a bit each, as package seats names them.
type SeatWaiver struct {
	ID        int64     `gorm:"primaryKey"`
	OrgID     int64     `gorm:"index;not null"`
	Lifts     int       `gorm:"not null"`
	Until     time.Time `gorm:"not null"`
	GrantedBy string    `gorm:"not null;default:''"`
	Reason    string    `gorm:"not null;default:''"`
	CreatedAt time.Time
	// EndedAt is when it was ended before Until, by EndedBy.
	EndedAt *time.Time
	EndedBy string `gorm:"not null;default:''"`
}

// SeatPayment is an invoice paid outside Stripe, as recorded here. Its id keys telling
// Stripe, so recording it again asks the same.
type SeatPayment struct {
	ID            int64  `gorm:"primaryKey"`
	OrgID         int64  `gorm:"index;not null"`
	StripeInvoice string `gorm:"uniqueIndex;not null"`
	Reference     string `gorm:"not null;default:''"`
	RecordedBy    string `gorm:"not null;default:''"`
	CreatedAt     time.Time
}

// SeatJob counts an organisation's members when it runs and sends Stripe the count. One
// waits per organisation; a change while one runs queues the next.
func SeatJob(org int64) drover.Message {
	return drover.Message{Queue: QueueSeats, Data: RowJob{Org: org, ID: org},
		Options: []drover.SendOption{drover.UniqueWhileQueued("seats:" + strconv.FormatInt(org, 10))}}
}

// SeatCollectionJob brings Stripe's collection of an organisation's subscription in line
// with its standing, now or, for when the standing next changes, at at. One waits per
// organisation for each time.
func SeatCollectionJob(org int64, at time.Time) drover.Message {
	key := "seat-collection:" + strconv.FormatInt(org, 10)
	opts := []drover.SendOption{}
	if !at.IsZero() {
		key += ":" + strconv.FormatInt(at.Unix(), 10)
		opts = append(opts, drover.At(at))
	}
	return drover.Message{Queue: QueueSeatCollection, Data: RowJob{Org: org, ID: org}, Options: append(opts, drover.UniqueWhileQueued(key))}
}
