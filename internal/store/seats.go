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
	// MembersVersion goes up whenever a member joins or leaves, so a seat count sent to
	// Stripe is keyed by what it was counted from.
	MembersVersion int64 `gorm:"not null;default:0"`
	UpdatedAt      time.Time
}

// SeatAttempt is one try at starting to pay for seats. Its id keys the subscription Stripe
// is asked for, so asking again after a lost answer can't start a second one.
type SeatAttempt struct {
	ID                 int64  `gorm:"primaryKey"`
	OrgID              int64  `gorm:"index;not null"`
	StripeSubscription string `gorm:"not null;default:''"`
	// Quantity is the seats it asks for, the same each time it is asked again: Stripe
	// refuses a key sent again with anything changed.
	Quantity  int `gorm:"not null;default:0"`
	CreatedAt time.Time
}

// SeatJob counts an organisation's members when it runs and sends Stripe the count. One
// waits per organisation; a change while one runs queues the next.
func SeatJob(org int64) drover.Message {
	return drover.Message{Queue: QueueSeats, Data: RowJob{Org: org, ID: org},
		Options: []drover.SendOption{drover.UniqueWhileQueued("seats:" + strconv.FormatInt(org, 10))}}
}
