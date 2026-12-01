package store

import "time"

// OutreachClaim says a member is working a company's people for one offering, so the
// others' Today moves them down instead of two people ringing the same firm. It lapses
// by itself, so a claim someone walked away from never blocks anyone for long.
type OutreachClaim struct {
	ID         int64     `gorm:"primaryKey"`
	OrgID      int64     `gorm:"uniqueIndex:idx_outreach_claims_company,priority:1;not null"`
	CompanyID  int64     `gorm:"uniqueIndex:idx_outreach_claims_company,priority:2;not null"`
	OfferingID int64     `gorm:"uniqueIndex:idx_outreach_claims_company,priority:3;not null"`
	Holder     string    `gorm:"not null"`
	Actor      string    `gorm:"not null"`
	ClaimedAt  time.Time `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"index;not null"`
}
