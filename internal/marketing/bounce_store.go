package marketing

import (
	"context"
	"crypto/subtle"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/store"
)

// Postmark is the provider the bounce hook's keys are for, and its name in /hooks/{provider}.
const Postmark = "postmark"

// NewBounceHook adds a secret for the organisation's bounce webhook and gives it back
// the once. One it had already goes on signing in for store.KeyOverlap, so bounces
// Postmark posts while its settings are changed over aren't refused.
func (s *OutreachStore) NewBounceHook(ctx context.Context, org int64, actor string) (string, error) {
	secret := store.RandomToken(32)
	now := time.Now()
	return secret, s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.HoldOrg(tx, org); err != nil {
			return err
		}
		fresh := &store.HookKey{OrgID: org, Provider: Postmark, Hash: store.HashToken(secret)}
		if err := store.RotateKeys(tx, fresh, now, "org_id = ? and provider = ?", org, Postmark); err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActWebhookNew, nil)
	})
}

// DropBounceHook stops taking bounces: every secret the hook had stops signing in.
func (s *OutreachStore) DropBounceHook(ctx context.Context, org int64, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		keys := tx.Where("org_id = ? and provider = ?", org, Postmark).Delete(&store.HookKey{})
		if keys.Error != nil || keys.RowsAffected == 0 {
			return keys.Error
		}
		return s.Log(tx, org, 0, nil, actor, store.ActWebhookDrop, nil)
	})
}

func (s *OutreachStore) HasBounceHook(ctx context.Context, org int64) bool {
	var n int64
	return s.DB.WithContext(ctx).Model(&store.HookKey{}).Where("org_id = ? and provider = ? and (expires_at is null or expires_at > ?)", org, Postmark, time.Now()).
		Count(&n).Error == nil && n > 0
}

// BounceHookOrg is the organisation a webhook's sign-in is for: its slug, and one of its
// live secrets. Each is compared in full, so how long the check takes says nothing of
// which came close.
func (s *OutreachStore) BounceHookOrg(ctx context.Context, slug, secret string) (*store.Org, bool) {
	o, err := s.Identity.OrgBySlug(ctx, slug)
	if err != nil || secret == "" {
		return nil, false
	}
	now, given := time.Now(), []byte(store.HashToken(secret))
	var keys []store.HookKey
	if s.DB.WithContext(ctx).Where("org_id = ? and provider = ?", o.ID, Postmark).Find(&keys).Error != nil {
		return nil, false
	}
	match := 0
	for _, k := range keys {
		if k.Live(now) {
			match |= subtle.ConstantTimeCompare(given, []byte(k.Hash))
		}
	}
	return o, match == 1
}

// MailFailed puts an address on the list. A bounce is kept beside any reason it already
// had, and says so on the last mail that went to it; a complaint is about a mail that
// arrived, which stays sent.
func (s *OutreachStore) MailFailed(ctx context.Context, org int64, addr, reason, said string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := s.Suppression.SuppressIn(tx, org, addr, reason, bounceBy); err != nil {
			return err
		}
		if reason != SuppressBounced {
			return nil
		}
		if err := tx.Model(&store.Suppression{}).Where("org_id = ? and address = ?", org, addr).Update("bounced_at", time.Now()).Error; err != nil {
			return err
		}
		var last store.CampaignRecipient
		found := tx.Where("org_id = ? and address = ? and status = ?", org, addr, MailSent).Order("sent_at desc, id desc").Limit(1).Find(&last)
		if found.Error != nil || found.RowsAffected == 0 {
			return found.Error
		}
		return tx.Model(&store.CampaignRecipient{}).Where("org_id = ? and id = ?", org, last.ID).Updates(map[string]any{"status": MailFailed, "reason": said}).Error
	})
}
