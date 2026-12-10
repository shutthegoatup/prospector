package webhooks

import (
	"context"
	"time"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Due is a delivery claimed to be sent now, with what sending it needs.
type Due struct {
	store.WebhookDelivery
	Endpoint store.WebhookEndpoint
	// Keys are the endpoint's, newest first; those still live sign.
	Keys  []store.EndpointKey
	Event store.Event
	Slug  string
	// Live is whether it may still go: its endpoint there and not stopped, its key not
	// revoked and still able to read, its event not erased.
	Live bool
}

// StartDelivery counts an attempt at a delivery still being tried and due by now, and
// reads what sending it needs. It is nil, with how long until it is due, for one not due
// yet, as when its job ran early; and nil with no wait once it has been settled, or
// failed here for its window having closed before it could be tried again.
func (s *WebhookStore) StartDelivery(ctx context.Context, org, id int64, now time.Time) (*Due, time.Duration, error) {
	var started []store.WebhookDelivery
	res := s.InOrg(ctx, org).Model(&started).Clauses(clause.Returning{}).
		Where("id = ? and status = ? and next_at <= ? and retry_until > ?", id, store.DeliveryPending, now, now).
		Update("attempts", gorm.Expr("attempts + 1"))
	if res.Error != nil {
		return nil, 0, res.Error
	}
	if len(started) == 0 {
		return s.notStarted(ctx, org, id, now)
	}
	due, err := s.sendable(ctx, started)
	if err != nil {
		return nil, 0, err
	}
	return &due[0], 0, nil
}

// notStarted says why a delivery wasn't started: settled, not due yet, or past its
// window, which fails it.
func (s *WebhookStore) notStarted(ctx context.Context, org, id int64, now time.Time) (*Due, time.Duration, error) {
	var d store.WebhookDelivery
	res := s.InOrg(ctx, org).Where("id = ? and status = ?", id, store.DeliveryPending).Limit(1).Find(&d)
	switch {
	case res.Error != nil || res.RowsAffected == 0:
		return nil, 0, res.Error
	case !d.RetryUntil.After(now):
		return nil, 0, s.InOrg(ctx, org).Model(&store.WebhookDelivery{}).Where("id = ? and status = ?", id, store.DeliveryPending).
			Updates(map[string]any{"status": store.DeliveryFailed, "last_error": gorm.Expr("coalesce(nullif(last_error, ''), ?)", "its window closed before it could be tried again")}).Error
	}
	return nil, d.NextAt.Sub(now), nil
}

// DropDelivery fails a delivery still being tried whose job ran out of attempts, each
// cut short by a stopped server or a fault of its own. What the endpoint last answered,
// if it ever did, is kept as why.
func (s *WebhookStore) DropDelivery(ctx context.Context, org, id int64) error {
	return s.InOrg(ctx, org).Model(&store.WebhookDelivery{}).Where("id = ? and status = ?", id, store.DeliveryPending).
		Updates(map[string]any{"status": store.DeliveryFailed, "last_error": gorm.Expr("coalesce(nullif(last_error, ''), ?)", "every attempt was cut short before it was answered")}).Error
}

// QueuePendingDeliveries sends a job, in every organisation, for each delivery still
// being tried, at the time it was due: those queued before deliveries went through
// drover, and any whose job is gone. One that has its job already is left alone.
func (s *WebhookStore) QueuePendingDeliveries(ctx context.Context) error {
	var pending []store.WebhookDelivery
	return s.DB.WithContext(ctx).Select("id, org_id, next_at").Where("status = ?", store.DeliveryPending).
		FindInBatches(&pending, 500, func(tx *gorm.DB, _ int) error {
			msgs := make([]drover.Message, len(pending))
			for i, d := range pending {
				msgs[i] = store.DeliveryJob(d.OrgID, d.ID, d.NextAt)
			}
			return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return store.SendJobs(tx, msgs...) })
		}).Error
}

// sendable is what sending each claimed delivery needs, read a kind at a time rather
// than a row at a time: its endpoint and keys, its event, its organisation's slug, and
// whether its key may still read.
func (s *WebhookStore) sendable(ctx context.Context, claimed []store.WebhookDelivery) ([]Due, error) {
	var endpointIDs, eventIDs, orgIDs []int64
	for _, d := range claimed {
		endpointIDs, eventIDs, orgIDs = append(endpointIDs, d.EndpointID), append(eventIDs, d.EventID), append(orgIDs, d.OrgID)
	}
	var endpoints []store.WebhookEndpoint
	var keys []store.EndpointKey
	var events []store.Event
	var orgs []store.Org
	for _, q := range []struct {
		into any
		db   *gorm.DB
	}{
		{&endpoints, s.DB.WithContext(ctx).Where("id in ?", endpointIDs)},
		{&keys, s.DB.WithContext(ctx).Where("endpoint_id in ?", endpointIDs).Order("id desc")},
		{&events, s.DB.WithContext(ctx).Where("id in ?", eventIDs)},
		{&orgs, s.DB.WithContext(ctx).Where("id in ?", orgIDs)},
	} {
		if err := q.db.Find(q.into).Error; err != nil {
			return nil, err
		}
	}
	var keyIDs []int64
	for _, e := range endpoints {
		keyIDs = append(keyIDs, e.KeyID)
	}
	var apiKeys []store.APIKey
	if err := s.DB.WithContext(ctx).Where("id in ? and revoked_at is null", keyIDs).Find(&apiKeys).Error; err != nil {
		return nil, err
	}
	// Each is matched by its organisation as well as its id.
	endpointOf, eventOf, slugOf, reads := map[[2]int64]store.WebhookEndpoint{}, map[[2]int64]store.Event{}, map[int64]string{}, map[[2]int64]bool{}
	for _, e := range endpoints {
		endpointOf[[2]int64{e.OrgID, e.ID}] = e
	}
	for _, e := range events {
		eventOf[[2]int64{e.OrgID, e.ID}] = e
	}
	for _, o := range orgs {
		slugOf[o.ID] = o.Slug
	}
	for _, k := range apiKeys {
		reads[[2]int64{k.OrgID, k.ID}] = k.Has("read")
	}
	out := make([]Due, 0, len(claimed))
	for _, d := range claimed {
		due := Due{WebhookDelivery: d, Endpoint: endpointOf[[2]int64{d.OrgID, d.EndpointID}], Event: eventOf[[2]int64{d.OrgID, d.EventID}], Slug: slugOf[d.OrgID]}
		for _, k := range keys {
			if k.OrgID == d.OrgID && k.EndpointID == d.EndpointID {
				due.Keys = append(due.Keys, k)
			}
		}
		due.Live = due.Endpoint.ID != 0 && reads[[2]int64{d.OrgID, due.Endpoint.KeyID}] && due.Endpoint.DisabledAt == nil && due.Event.ID != 0
		out = append(out, due)
	}
	return out, nil
}

func (s *WebhookStore) settleDelivery(ctx context.Context, org, id int64, updates map[string]any) error {
	return s.DB.WithContext(ctx).Model(&store.WebhookDelivery{}).Where("org_id = ? and id = ?", org, id).Updates(updates).Error
}

// Delivered records a delivery the endpoint took.
func (s *WebhookStore) DeliveryTaken(ctx context.Context, org, id int64, code int, at time.Time) error {
	return s.settleDelivery(ctx, org, id, map[string]any{"status": store.DeliveryDelivered, "last_code": code, "last_error": "", "delivered_at": at})
}

// Retry records an attempt that failed and when the next is.
func (s *WebhookStore) RetryDelivery(ctx context.Context, org, id int64, code int, why string, next time.Time) error {
	return s.settleDelivery(ctx, org, id, map[string]any{"last_code": code, "last_error": why, "next_at": next})
}

// Cancel drops a delivery that may no longer go.
func (s *WebhookStore) CancelDelivery(ctx context.Context, org, id int64, why string) error {
	return s.settleDelivery(ctx, org, id, map[string]any{"status": store.DeliveryCancelled, "last_error": why})
}

// GiveUpDelivery fails a delivery for good, with what last went wrong, and stops its
// endpoint for reason, one of stoppedIn's, which the owner sees in their language.
func (s *WebhookStore) GiveUpDelivery(ctx context.Context, org, id, endpoint int64, code int, lastError, reason string, at time.Time) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.WebhookDelivery{}).Where("org_id = ? and id = ?", org, id).
			Updates(map[string]any{"status": store.DeliveryFailed, "last_code": code, "last_error": lastError}).Error; err != nil {
			return err
		}
		res := tx.Model(&store.WebhookEndpoint{}).Where("org_id = ? and id = ? and disabled_at is null", org, endpoint).
			Updates(map[string]any{"disabled_at": at, "disabled_why": reason})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		var e store.WebhookEndpoint
		if err := tx.Where("org_id = ? and id = ?", org, endpoint).First(&e).Error; err != nil {
			return err
		}
		return s.Log(tx, org, 0, nil, "Prospector", store.ActEndpointSet, &e.URL)
	})
}

// Deliveries are an endpoint's deliveries, newest first.
func (s *WebhookStore) Deliveries(ctx context.Context, org, endpoint int64, page paging.Page) ([]store.WebhookDelivery, string, error) {
	if _, err := s.Webhook(ctx, org, endpoint); err != nil {
		return nil, "", err
	}
	return paging.ByID(s.InOrg(ctx, org).Where("endpoint_id = ?", endpoint), page, true, func(d store.WebhookDelivery) int64 { return d.ID })
}

// DeliveriesKept is how long a settled delivery is kept to be listed.
const DeliveriesKept = 30 * 24 * time.Hour

// PruneDeliveries forgets settled deliveries older than DeliveriesKept, in every
// organisation; what is still being tried stays.
func (s *WebhookStore) PruneDeliveries(ctx context.Context, now time.Time) error {
	return s.DB.WithContext(ctx).Where("status <> ? and created_at < ?", store.DeliveryPending, now.Add(-DeliveriesKept)).Delete(&store.WebhookDelivery{}).Error
}

// testDue is what sending a test to an endpoint needs: the endpoint, its keys and its
// organisation's slug, under a message id of its own.
func (s *WebhookStore) testDue(ctx context.Context, org, id int64) (Due, error) {
	e, err := s.Webhook(ctx, org, id)
	if err != nil {
		return Due{}, err
	}
	due := Due{Endpoint: *e,
		MessageID: "msg_test_" + store.RandomToken(12)}
	if err := s.DB.WithContext(ctx).Where("org_id = ? and endpoint_id = ?", org, id).Order("id desc").Find(&due.Keys).Error; err != nil {
		return Due{}, err
	}
	var o store.Org
	if err := s.DB.WithContext(ctx).Where("id = ?", org).First(&o).Error; err != nil {
		return Due{}, err
	}
	due.Slug = o.Slug
	return due, nil
}
