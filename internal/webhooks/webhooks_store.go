// Package webhooks sends an organisation's events to the endpoints its owners set up,
// each as the key it is bound to may read them, signed as Standard Webhooks sign them.
package webhooks

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/egress"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// maxEndpoints bounds what one organisation sets up.
const maxEndpoints = 20

type WebhookStore struct{ *store.Core }

// newSecret is a signing secret as Standard Webhooks' libraries take it, and as it is
// kept: sealed under the server's keys.
func (s *WebhookStore) newSecret() (plain, sealed string, err error) {
	if s.Keyring == nil {
		return "", "", say.New("a webhook's secret has to be kept sealed, and this server has no PROSPECTOR_SECRET_KEYS")
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	plain = "whsec_" + base64.StdEncoding.EncodeToString(b)
	sealed, err = s.Keyring.Seal(plain)
	return plain, sealed, err
}

// checkURL refuses an address that isn't https on the public internet. A name is
// judged again as each delivery connects; one written as an address is judged now.
func checkURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", say.Errorf("an endpoint is an https address, such as https://example.com/hooks, not %q", raw)
	}
	host := u.Hostname()
	ip, err := netip.ParseAddr(host)
	public := err == nil && egress.Public(ip) || err != nil && strings.Contains(host, ".") && !strings.EqualFold(host, "localhost")
	if !public {
		return "", say.Errorf("%s isn't on the public internet", host)
	}
	return u.String(), nil
}

func checkEvents(events []string) (string, error) {
	if len(events) == 0 {
		return "", say.New("name at least one event to send")
	}
	var out []string
	for _, e := range events {
		e = strings.TrimSpace(e)
		if !store.KnownEventType(e) {
			return "", say.Errorf("no event %q: GET /webhook-events lists them", e)
		}
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return strings.Join(out, " "), nil
}

// readingKey refuses a key an endpoint can't be bound to: not the organisation's, revoked,
// or unable to read.
func readingKey(tx *gorm.DB, org, id int64) error {
	k, reads, err := keyReads(tx, org, id)
	switch {
	case err != nil:
		return err
	case k == nil:
		return store.NoSuch("no key %d in this organisation", id)
	case !reads:
		return say.Errorf("the key %s can't read, so it would be sent nothing: give it the read scope", k.Name)
	}
	return nil
}

// keyReads is the organisation's key id, unless it is revoked, and whether it can read.
// An error is the look-up failing, which says neither.
func keyReads(tx *gorm.DB, org, id int64) (*store.APIKey, bool, error) {
	var k store.APIKey
	res := tx.Where("org_id = ? and id = ? and revoked_at is null", org, id).Limit(1).Find(&k)
	if res.Error != nil || res.RowsAffected == 0 {
		return nil, false, res.Error
	}
	return &k, k.Has("read"), nil
}

// heldEndpoint is the organisation's endpoint id, held for the rest of tx, so two changes
// to it at once take their turns.
func heldEndpoint(tx *gorm.DB, org, id int64) (*store.WebhookEndpoint, error) {
	if err := store.Hold(tx, &store.WebhookEndpoint{}, org, id); err != nil {
		return nil, err
	}
	var e store.WebhookEndpoint
	if err := tx.Where("org_id = ? and id = ?", org, id).First(&e).Error; err != nil {
		return nil, store.Missing(err, "no webhook %d in this organisation", id)
	}
	return &e, nil
}

func (s *WebhookStore) Webhooks(ctx context.Context, org int64) ([]store.WebhookEndpoint, error) {
	var out []store.WebhookEndpoint
	return out, s.InOrg(ctx, org).Order("id desc").Find(&out).Error
}

func (s *WebhookStore) Webhook(ctx context.Context, org, id int64) (*store.WebhookEndpoint, error) {
	var e store.WebhookEndpoint
	if err := s.InOrg(ctx, org).Where("id = ?", id).First(&e).Error; err != nil {
		return nil, store.Missing(err, "no webhook %d in this organisation", id)
	}
	return &e, nil
}

// AddWebhook sets up an endpoint and gives back its secret, which isn't shown again.
func (s *WebhookStore) AddWebhook(ctx context.Context, org, key int64, rawURL string, events []string, actor string) (*store.WebhookEndpoint, string, error) {
	u, err := checkURL(rawURL)
	if err != nil {
		return nil, "", err
	}
	kinds, err := checkEvents(events)
	if err != nil {
		return nil, "", err
	}
	secret, sealed, err := s.newSecret()
	if err != nil {
		return nil, "", err
	}
	e := store.WebhookEndpoint{OrgID: org, KeyID: key, URL: u, Events: kinds, CreatedBy: actor, CreatedAt: time.Now()}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.HoldOrg(tx, org); err != nil {
			return err
		}
		if err := readingKey(tx, org, key); err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&store.WebhookEndpoint{}).Where("org_id = ?", org).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxEndpoints {
			return say.Errorf("an organisation can send to %d endpoints", maxEndpoints)
		}
		if err := tx.Create(&e).Error; err != nil {
			return err
		}
		if err := store.AddKey(tx, &store.EndpointKey{OrgID: org, EndpointID: e.ID, Secret: sealed}, e.CreatedAt); err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActEndpointNew, &u)
	})
	if err != nil {
		return nil, "", err
	}
	return &e, secret, nil
}

// WebhookChange is what an owner changes of an endpoint; nil is left as it is.
type WebhookChange struct {
	URL     *string
	Events  *[]string
	Enabled *bool
}

func (s *WebhookStore) ChangeWebhook(ctx context.Context, org, id int64, c WebhookChange, actor string) (*store.WebhookEndpoint, error) {
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		e, err := heldEndpoint(tx, org, id)
		if err != nil {
			return err
		}
		updates := map[string]any{}
		if c.URL != nil {
			u, err := checkURL(*c.URL)
			if err != nil {
				return err
			}
			updates["url"] = u
		}
		if c.Events != nil {
			kinds, err := checkEvents(*c.Events)
			if err != nil {
				return err
			}
			updates["events"] = kinds
		}
		if c.Enabled != nil {
			if *c.Enabled {
				if err := readingKey(tx, org, e.KeyID); err != nil {
					return err
				}
				updates["disabled_at"], updates["disabled_why"] = nil, ""
			} else if e.DisabledAt == nil {
				updates["disabled_at"], updates["disabled_why"] = time.Now(), stoppedBy+actor
			}
		}
		if len(updates) == 0 {
			return nil
		}
		if err := tx.Model(e).Updates(updates).Error; err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActEndpointSet, &e.URL)
	})
	if err != nil {
		return nil, err
	}
	return s.Webhook(ctx, org, id)
}

func (s *WebhookStore) DeleteWebhook(ctx context.Context, org, id int64, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		e, err := heldEndpoint(tx, org, id)
		if err != nil {
			return err
		}
		if err := tx.Delete(e).Error; err != nil {
			return err
		}
		if err := tx.Where("org_id = ? and endpoint_id = ?", org, id).Delete(&store.EndpointKey{}).Error; err != nil {
			return err
		}
		if err := tx.Where("org_id = ? and endpoint_id = ?", org, id).Delete(&store.WebhookDelivery{}).Error; err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActEndpointDrop, &e.URL)
	})
}

// RotateWebhookSecret gives an endpoint a new secret; the one it replaces signs too for
// store.KeyOverlap. It gives back the new one, which isn't shown again.
func (s *WebhookStore) RotateWebhookSecret(ctx context.Context, org, id int64, actor string) (string, error) {
	secret, sealed, err := s.newSecret()
	if err != nil {
		return "", err
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		e, err := heldEndpoint(tx, org, id)
		if err != nil {
			return err
		}
		fresh := &store.EndpointKey{OrgID: org, EndpointID: id, Secret: sealed}
		if err := store.RotateKeys(tx, fresh, time.Now(), "org_id = ? and endpoint_id = ?", org, id); err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, actor, store.ActEndpointKey, &e.URL)
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// KeyNames are the names of the organisation's keys, revoked ones too, by id.
func (s *WebhookStore) KeyNames(ctx context.Context, org int64) (map[int64]string, error) {
	var keys []store.APIKey
	if err := s.InOrg(ctx, org).Select("id, name").Find(&keys).Error; err != nil {
		return nil, err
	}
	out := map[int64]string{}
	for _, k := range keys {
		out[k.ID] = k.Name
	}
	return out, nil
}
