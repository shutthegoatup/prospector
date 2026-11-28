package store

// HookKey is one secret a provider posts to /hooks/{provider} with, an organisation's: a
// key of a key set (KeyLife). A secret that is only ever compared is kept as its hash.
type HookKey struct {
	ID       int64  `gorm:"primaryKey"`
	OrgID    int64  `gorm:"index:idx_hook_keys_for,priority:1;not null"`
	Provider string `gorm:"index:idx_hook_keys_for,priority:2;not null"`
	Hash     string `gorm:"not null"`
	KeyLife
}
