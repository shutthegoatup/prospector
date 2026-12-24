package identity

import "gorm.io/gorm"

// SeatGate is what adding and taking out members asks of seat billing, inside the
// transaction that does it.
type SeatGate interface {
	// AdmitMember refuses one more member past the free seats of an organisation that
	// doesn't pay for more, with an *entitlement.Denial.
	AdmitMember(tx *gorm.DB, org int64) error
	// MembersChanged has a paying organisation's seats counted again.
	MembersChanged(tx *gorm.DB, org int64) error
}

func admitSeat(g SeatGate, tx *gorm.DB, org int64) error {
	if g == nil {
		return nil
	}
	return g.AdmitMember(tx, org)
}

func seatsChanged(g SeatGate, tx *gorm.DB, org int64) error {
	if g == nil {
		return nil
	}
	return g.MembersChanged(tx, org)
}
