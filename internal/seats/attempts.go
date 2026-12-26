package seats

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/store"
)

// AttemptState is where a try at subscribing stands.
type AttemptState string

const (
	// Pending was asked of Stripe and not answered, or the answer was lost: asked again,
	// it goes under the same key.
	Pending AttemptState = "pending"
	// Answered began a subscription, the one it names.
	Answered AttemptState = "answered"
	// Refused was turned down by Stripe, which answers its key with the same refusal for a
	// day, so the next try is a new attempt.
	Refused AttemptState = "refused"
	// Superseded waited unanswered past the day Stripe keeps a key, so the next try is a
	// new attempt.
	Superseded AttemptState = "superseded"
)

// attemptMoves are the only moves an attempt makes. A superseded attempt can still be
// answered: Stripe may have made its subscription, and an event says so late.
var attemptMoves = map[AttemptState][]AttemptState{
	Pending:    {Answered, Refused, Superseded},
	Superseded: {Answered},
}

// CanMove is whether attemptMoves takes an attempt from from to to.
func CanMove(from, to AttemptState) bool { return slices.Contains(attemptMoves[from], to) }

// ErrNoSuchMove is an attempt asked to move where attemptMoves doesn't take it.
var ErrNoSuchMove = errors.New("seats: an attempt can't move that way")

// attemptsLast is how long a pending attempt is asked again under its own key, inside
// the day Stripe keeps a key's answer.
const attemptsLast = 23 * time.Hour

// moveAttempt moves org's attempt to to, naming the subscription it began when to is
// Answered. Answering it again with the same subscription changes nothing.
func moveAttempt(tx *gorm.DB, org, id int64, to AttemptState, sub string) error {
	var at store.SeatAttempt
	if err := tx.Clauses(forUpdate).Where("org_id = ? and id = ?", org, id).First(&at).Error; err != nil {
		return err
	}
	from := AttemptState(at.State)
	if from == Answered && to == Answered && at.StripeSubscription == sub {
		return nil
	}
	if !CanMove(from, to) {
		return fmt.Errorf("%w: %s to %s", ErrNoSuchMove, from, to)
	}
	return tx.Model(&store.SeatAttempt{}).Where("id = ? and state = ?", id, from).
		Updates(map[string]any{"state": string(to), "stripe_subscription": sub}).Error
}

// SeatAttempt is the try at subscribing to make now, for quantity seats: the pending one,
// as it was, while its key still holds, so a lost answer is asked for again, not
// repeated; otherwise a new one, the old one superseded.
func (s *SeatStore) SeatAttempt(ctx context.Context, org int64, quantity int) (store.SeatAttempt, error) {
	var at store.SeatAttempt
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.HoldOrg(tx, org); err != nil {
			return err
		}
		var pending []store.SeatAttempt
		if err := tx.Where("org_id = ? and state = ?", org, string(Pending)).Order("id desc").Find(&pending).Error; err != nil {
			return err
		}
		for _, p := range pending {
			if at.ID == 0 && time.Since(p.CreatedAt) < attemptsLast {
				at = p
				continue
			}
			if err := moveAttempt(tx, org, p.ID, Superseded, ""); err != nil {
				return err
			}
		}
		if at.ID != 0 {
			return nil
		}
		at = store.SeatAttempt{OrgID: org, State: string(Pending), Quantity: quantity, CreatedAt: time.Now()}
		return tx.Create(&at).Error
	})
	return at, err
}

// RefuseSeatAttempt records that Stripe turned the attempt down.
func (s *SeatStore) RefuseSeatAttempt(ctx context.Context, org, attempt int64) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return moveAttempt(tx, org, attempt, Refused, "")
	})
}
