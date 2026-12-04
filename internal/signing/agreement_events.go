package signing

import (
	"fmt"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

var ErrBrokenChain = say.New("the agreement's record has been changed since it was written")

// EventHash is the SHA-256 of everything an event says, the hash before it included.
func EventHash(e store.AgreementEvent) string { return store.AgreementEventHash(e) }

// CheckChain is whether events, in order, each follow the one before and say what their
// hash says they did.
func CheckChain(events []store.AgreementEvent) error {
	prev := ""
	for _, e := range events {
		if e.Prev != prev || EventHash(e) != e.Hash {
			return fmt.Errorf("agreement %d, event %d: %w", e.AgreementID, e.ID, ErrBrokenChain)
		}
		prev = e.Hash
	}
	return nil
}
