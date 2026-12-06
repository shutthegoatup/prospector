package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/store"
)

var purposes = []store.Purpose{store.Sealing, identity.Attempts, identity.Sessions, identity.ApiKeys}

// ParseKeys reads PROSPECTOR_SECRET_KEYS, deriving a key for each of the server's purposes.
func ParseKeys(spec string) (*store.Keyring, error) { return store.ParseKeys(spec, purposes) }

// NewSecretKey is a fresh key for PROSPECTOR_SECRET_KEYS, in hex.
func NewSecretKey() string {
	b := make([]byte, store.KeySize)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sealedColumn is where one kind of sealed secret is stored, and the column that tells
// its rows apart: an organisation's, where it has one, or each row's own id.
type sealedColumn struct {
	table             string
	column, what, row string
}

var sealedColumns = []sealedColumn{
	{"sso_connections", "client_secret", "single sign-on secret", "org_id"},
	{"org_mails", "password", "mail password", "org_id"},
	{"agents", "api_key", "agent endpoint key", "id"},
	{"seal_keys", "key", "agreement sealing key", "org_id"},
	{"endpoint_keys", "secret", "webhook signing key", "id"},
}

type storedSecret struct {
	RowID  int64
	OrgID  int64
	Secret string
}

func (s *Store) stored(ctx context.Context, in sealedColumn) *gorm.DB {
	return s.DB.WithContext(ctx).Table(in.table).Select(in.row + " as row_id, org_id, " + in.column + " as secret").Where(in.column + " <> ''")
}

// Reseal moves every stored secret onto the current key, sealing for the first time any
// stored before there was one. Once it reports nothing left, an older key can be removed.
func (s *Store) Reseal(ctx context.Context) (moved int, err error) {
	if s.Keyring == nil {
		return 0, store.ErrNoKeys
	}
	var failed []error
	for _, in := range sealedColumns {
		var rows []storedSecret
		if err := s.stored(ctx, in).Scan(&rows).Error; err != nil {
			return moved, err
		}
		for _, row := range rows {
			was, raced, err := s.resealOne(ctx, in, row)
			// Somebody else changed it meanwhile: another server sealing it too, or its owner.
			// What is there now is what counts.
			if err == nil && raced {
				var now []storedSecret
				if err = s.stored(ctx, in).Where(in.row+" = ?", row.RowID).Scan(&now).Error; err == nil && len(now) > 0 {
					if _, err = s.Keyring.Open(now[0].Secret); err == nil && s.Keyring.Behind(now[0].Secret) {
						err = errors.New("changed while it was being sealed again, and is still under an older key: restart to move it")
					}
				}
			}
			if err != nil {
				failed = append(failed, fmt.Errorf("organisation %d's %s: %w", row.OrgID, in.what, err))
			} else if was {
				moved++
			}
		}
	}
	return moved, errors.Join(failed...)
}

// resealOne moves one stored secret to the current key, if it isn't under it already.
// raced is the row having changed between being read and being written.
func (s *Store) resealOne(ctx context.Context, in sealedColumn, row storedSecret) (moved, raced bool, err error) {
	// One that names the current key is still opened: a key replaced under the same
	// version would otherwise pass for current and open nothing.
	plain, err := s.Keyring.Open(row.Secret)
	if err != nil || !s.Keyring.Behind(row.Secret) {
		return false, false, err
	}
	again, err := s.Keyring.Seal(plain)
	if err != nil {
		return false, false, err
	}
	// Only the value that was read is replaced, so an owner's change made meanwhile wins.
	res := s.DB.WithContext(ctx).Table(in.table).Where(in.row+" = ? and "+in.column+" = ?", row.RowID, row.Secret).Update(in.column, again)
	return res.RowsAffected > 0, res.RowsAffected == 0, res.Error
}

// ResealAtStart runs when the server starts, since a new key only ever arrives with a restart.
func (s *Store) ResealAtStart(ctx context.Context) {
	if s.Keyring == nil {
		var clear int64
		_ = store.Logged(s.DB.WithContext(ctx).Model(&store.SSOConnection{}).Where("client_secret <> ''").Count(&clear))
		if clear > 0 {
			log.Printf("secrets: PROSPECTOR_SECRET_KEYS isn't set: single sign-on secrets kept as stored, which none can be changed from: %d", clear)
		}
		return
	}
	moved, err := s.Reseal(ctx)
	current := s.Keyring.Versions[0].Kid
	if err != nil {
		log.Printf("secrets: %v", err)
		log.Printf("secrets: not every stored secret is under key %s: keep the older keys", current)
	} else {
		log.Printf("secrets: every stored secret opens, and none is under a key older than %s (%d moved to it now)", current, moved)
	}
	// An API key can't be moved until it is next shown, so an old key that is removed
	// first takes with it whichever haven't been used since.
	var hashes []string
	_ = store.Logged(s.DB.WithContext(ctx).Model(&store.APIKey{}).Where("revoked_at is null").Pluck("hash", &hashes))
	waiting := 0
	for _, h := range hashes {
		if s.Keyring.LookupBehind(h) {
			waiting++
		}
	}
	if waiting > 0 {
		log.Printf("secrets: API keys still found by an older key or none: %d. Each moves to key %s when it is next used, and stops working if its key is removed first", waiting, current)
	}
}
