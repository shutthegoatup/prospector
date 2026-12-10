package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/internal/store"
)

// backoff is how long after each failed attempt the next is made, as Standard Webhooks
// suggests; the last repeats until the delivery's window closes.
var backoff = []time.Duration{5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour, 10 * time.Hour}

// timeout bounds one attempt's wait for the endpoint.
const timeout = 15 * time.Second

// Deliverer sends each delivery as drover hands it the job, and gives up on those
// drover gave up on.
type Deliverer struct {
	Store *WebhookStore
	// Client reaches the endpoints; internal/egress keeps it off this host and private networks.
	Client *http.Client
	// Base is the server's own address, which the events' links are on.
	Base string
	// Now and Jitter stand in for the clock and chance in tests; nil is the real ones.
	Now    func() time.Time
	Jitter func() float64
}

func (d *Deliverer) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Sign is a Standard Webhooks signature, "v1," and the HMAC-SHA256 of
// "{id}.{timestamp}.{body}" under the secret, base64.
func sign(secret, id string, at time.Time, body []byte) (string, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return "", fmt.Errorf("a webhook secret that isn't one: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = fmt.Fprintf(mac, "%s.%d.", id, at.Unix())
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// payload is what is sent: what happened, when, and to which records, with links to read
// them through the API with the endpoint's key. Nothing about anyone is in it.
type payload struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Data      eventData `json:"data"`
}

type eventData struct {
	Organisation string            `json:"organisation"`
	Action       string            `json:"action"`
	CompanyID    int64             `json:"company_id,omitempty"`
	ContactID    int64             `json:"contact_id,omitempty"`
	TaskID       int64             `json:"task_id,omitempty"`
	Links        map[string]string `json:"links"`
}

func (d *Deliverer) payloadOf(due Due) payload {
	e, base := due.Event, strings.TrimRight(d.Base, "/")+"/o/"+due.Slug+"/api/v1/"
	data := eventData{Organisation: due.Slug, Action: e.Action, ContactID: e.ContactID, TaskID: e.TaskID, Links: map[string]string{}}
	if e.CompanyID != nil && *e.CompanyID != 0 {
		data.CompanyID = *e.CompanyID
		data.Links["company"] = base + "companies/" + strconv.FormatInt(*e.CompanyID, 10)
	}
	if e.ContactID != 0 {
		data.Links["contact"] = base + "contacts/" + strconv.FormatInt(e.ContactID, 10)
	}
	if e.TaskID != 0 {
		data.Links["task"] = base + "tasks/" + strconv.FormatInt(e.TaskID, 10)
	}
	return payload{Type: due.Type, Timestamp: e.At.UTC(), Data: data}
}

// signatures are the delivery's webhook-signature: one by each of the endpoint's keys
// still live, the newest first.
func (d *Deliverer) signatures(due Due, at time.Time, body []byte) (string, error) {
	var out []string
	for _, k := range due.Keys {
		if !k.Live(at) {
			continue
		}
		secret, err := d.Store.Keyring.Open(k.Secret)
		if err != nil {
			return "", err
		}
		sig, err := sign(secret, due.MessageID, at, body)
		if err != nil {
			return "", err
		}
		out = append(out, sig)
	}
	if len(out) == 0 {
		return "", errors.New("it has no key that signs")
	}
	return strings.Join(out, " "), nil
}

// send posts body as due's delivery and says what came of it: the status it answered
// with, or why it couldn't be asked, and how long it asked to be left.
func (d *Deliverer) send(ctx context.Context, due Due, body []byte) (code int, why string, retryAfter time.Duration) {
	at := d.now()
	sigs, err := d.signatures(due, at, body)
	if err != nil {
		return 0, "its secret couldn't be opened: " + err.Error(), 0
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, due.Endpoint.URL, bytes.NewReader(body))
	if err != nil {
		return 0, err.Error(), 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Prospector-Webhooks/1")
	req.Header.Set("webhook-id", due.MessageID)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(at.Unix(), 10))
	req.Header.Set("webhook-signature", sigs)
	res, err := d.Client.Do(req)
	if err != nil {
		return 0, err.Error(), 0
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if secs, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && secs > 0 {
		retryAfter = time.Duration(secs) * time.Second
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res.StatusCode, "", 0
	}
	return res.StatusCode, fmt.Sprintf("it answered %s", res.Status), retryAfter
}

// next is when to try again after attempt n failed, with a tenth either way so that many
// failing together don't all come back at once.
func (d *Deliverer) next(n int, at time.Time, asked time.Duration) time.Time {
	wait := backoff[min(n, len(backoff))-1]
	spread := rand.Float64
	if d.Jitter != nil {
		spread = d.Jitter
	}
	wait = time.Duration(float64(wait) * (0.9 + 0.2*spread()))
	return at.Add(max(wait, asked))
}

// errUntaken is what a failed attempt records on its job; what went wrong is the
// delivery's last_error.
var errUntaken = errors.New("the endpoint didn't take it")

// Deliver is the job that sends one delivery. Each attempt counts on the delivery, and
// one that fails is tried again on the delivery's own schedule until its window closes.
func (d *Deliverer) Deliver(ctx context.Context, j *drover.Job[store.RowJob]) error {
	due, wait, err := d.Store.StartDelivery(ctx, j.Data.Org, j.Data.ID, d.now())
	switch {
	case err != nil:
		return err
	case wait > 0:
		return drover.Snooze(wait)
	case due == nil:
		return nil
	}
	return d.settle(ctx, *due)
}

// GiveUp settles a delivery whose job drover gave up on, after attempts that never
// recorded an answer, as failed.
func (d *Deliverer) GiveUp(ctx context.Context, j *drover.Job[store.RowJob]) error {
	return d.Store.DropDelivery(context.WithoutCancel(ctx), j.Data.Org, j.Data.ID)
}

// settle records what came of one attempt, and says when the next is.
func (d *Deliverer) settle(ctx context.Context, due Due) error {
	if !due.Live {
		return d.Store.CancelDelivery(ctx, due.OrgID, due.ID, "its endpoint was stopped or removed, its key revoked, or its event erased")
	}
	body, err := json.Marshal(d.payloadOf(due))
	if err != nil {
		return err
	}
	code, why, asked := d.send(ctx, due, body)
	if ctx.Err() != nil {
		// Stopping, or no longer this attempt's: the job goes back to be sent again.
		return context.Cause(ctx)
	}
	// Asked, the answer is recorded even on a server that is stopping, or it would be sent again.
	sent := context.WithoutCancel(ctx)
	switch {
	case why == "":
		return d.Store.DeliveryTaken(sent, due.OrgID, due.ID, code, d.now())
	case code == http.StatusGone:
		return d.Store.GiveUpDelivery(sent, due.OrgID, due.ID, due.EndpointID, code, why, stoppedGone, d.now())
	}
	at := d.now()
	if next := d.next(due.Attempts, at, asked); next.Before(due.RetryUntil) {
		if err := d.Store.RetryDelivery(sent, due.OrgID, due.ID, code, why, next); err != nil {
			return err
		}
		return drover.RetryAfter(next.Sub(at), errUntaken)
	}
	return d.Store.GiveUpDelivery(sent, due.OrgID, due.ID, due.EndpointID, code, why, unanswered+strconv.Itoa(code), at)
}

// Tested is what came of a test sent to an endpoint.
type Tested struct {
	// Code is the status it answered with, 0 when it couldn't be reached.
	Code  int
	Taken bool
	Took  time.Duration
}

// testEvent is the type a test is sent as.
const testEvent = "webhook.test"

// Test posts a webhook.test event to an endpoint now, signed as every delivery is, and
// says what came back. It is neither kept with the deliveries nor tried again.
func (d *Deliverer) Test(ctx context.Context, org, id int64) (Tested, error) {
	due, err := d.Store.testDue(ctx, org, id)
	if err != nil {
		return Tested{}, err
	}
	body, err := json.Marshal(payload{Type: testEvent, Timestamp: d.now().UTC(),
		Data: eventData{Organisation: due.Slug, Action: testEvent, Links: map[string]string{}}})
	if err != nil {
		return Tested{}, err
	}
	began := time.Now()
	code, why, _ := d.send(ctx, due, body)
	return Tested{Code: code, Taken: why == "", Took: time.Since(began)}, nil
}
