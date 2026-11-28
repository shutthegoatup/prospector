package store

import (
	"time"

	"gorm.io/gorm"
)

// KeyOverlap is how long a replaced key still works beside the one that replaced it, so
// whoever uses it can change over without anything being refused meanwhile.
const KeyOverlap = 24 * time.Hour

// KeyLife is what every key of a key set has, as the keys the server seals with do: its
// own id, when it was made, and once replaced, until when it still works.
type KeyLife struct {
	Kid       string     `gorm:"not null"`
	CreatedAt time.Time  `gorm:"not null"`
	ExpiresAt *time.Time `gorm:"index"`
}

// Live is whether the key still works at now.
func (k KeyLife) Live(now time.Time) bool { return k.ExpiresAt == nil || now.Before(*k.ExpiresAt) }

// Life is the key's, for RotateKeys to set.
func (k *KeyLife) Life() *KeyLife { return k }

// A Key is a row of a key set.
type Key interface{ Life() *KeyLife }

// RotateKeys adds fresh to the set of keys that where (with args) picks out, at now: those
// that have stopped working are removed, and those still current go on working for
// KeyOverlap. Run in the transaction that holds the set's owner.
func RotateKeys(tx *gorm.DB, fresh Key, now time.Time, where string, args ...any) error {
	if err := tx.Where(where+" and expires_at <= ?", append(args, now)...).Delete(fresh).Error; err != nil {
		return err
	}
	if err := tx.Model(fresh).Where(where+" and expires_at is null", args...).Update("expires_at", now.Add(KeyOverlap)).Error; err != nil {
		return err
	}
	return AddKey(tx, fresh, now)
}

// AddKey adds the first key of a set, current from now.
func AddKey(tx *gorm.DB, fresh Key, now time.Time) error {
	life := fresh.Life()
	life.Kid, life.CreatedAt, life.ExpiresAt = RandomToken(8), now, nil
	return tx.Create(fresh).Error
}
