package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strconv"
	"time"
	"uuid"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"
)

// The queues of what the server does in the background, each worked through drover. A
// queue's dead letters are the jobs it gave up on, which settle their rows as failed.
const (
	QueueWebhooks      = "webhook-deliveries"
	QueueWebhooksDead  = "webhook-deliveries-dead"
	QueueMails         = "agreement-mail"
	QueueMailsDead     = "agreement-mail-dead"
	QueueCampaigns     = "campaign-mail"
	QueueCampaignsDead = "campaign-mail-dead"
	QueueRuns          = "agent-runs"
	QueueRunsDead      = "agent-runs-dead"
	// QueueSeats sends Stripe each organisation's seat count.
	QueueSeats = "seat-counts"
	// QueueSeatCollection pauses and resumes Stripe's collection of each organisation's
	// seats as its standing blocks billing.
	QueueSeatCollection = "seat-collection"
)

// JobQueues are the queues' settings, declared whenever the store is opened.
var JobQueues = []struct {
	Name   string
	Config drover.QueueConfig
}{
	// Its own schedule of retries is the delivery's, given with each failure; the
	// attempts are a ceiling past what its window allows.
	{QueueWebhooksDead, drover.QueueConfig{MaxAttempts: 10, Lease: 30 * time.Second}},
	// A delivery's own retries count too; attempts that fail outright back off to six
	// hours, so it takes longer than its window to give up on them.
	{QueueWebhooks, drover.QueueConfig{MaxAttempts: 25, RetryDelayMax: 6 * time.Hour, Lease: 30 * time.Second, TimeLimit: 2 * time.Minute, DeadLetter: QueueWebhooksDead}},
	// A mail gives itself up after its own tries, which count here too; attempts that
	// fail outright back off to six hours, so a lasting fault takes days to run out.
	{QueueMailsDead, drover.QueueConfig{MaxAttempts: 10, Lease: 30 * time.Second}},
	{QueueMails, drover.QueueConfig{MaxAttempts: 20, RetryDelayMax: 6 * time.Hour, Lease: 30 * time.Second, TimeLimit: 5 * time.Minute, DeadLetter: QueueMailsDead}},
	// A campaign's job sends it a round at a time for as long as it is sent; only a
	// round cut short (a crash, a panic) counts against it, over the campaign's life, so
	// one is tried again within minutes.
	{QueueCampaignsDead, drover.QueueConfig{MaxAttempts: 10, Lease: 30 * time.Second}},
	{QueueCampaigns, drover.QueueConfig{MaxAttempts: 10, RetryDelayMax: 5 * time.Minute, Lease: 30 * time.Second, TimeLimit: 5 * time.Minute, DeadLetter: QueueCampaignsDead}},
	// A run goes on for as long as it has work, so its attempts have no time limit; one
	// a stopping server lets go of, or the database fails, costs none, and only those cut
	// short (a crash, a panic, a lease lost) count, over the run's life.
	{QueueRunsDead, drover.QueueConfig{MaxAttempts: 10, Lease: 30 * time.Second}},
	{QueueRuns, drover.QueueConfig{MaxAttempts: 10, Lease: 2 * time.Minute, DeadLetter: QueueRunsDead}},
	// A count is absolute, so two sent at once could land out of order: one runs at a
	// time across every server.
	{QueueSeats, drover.QueueConfig{MaxAttempts: 20, RetryDelayMax: time.Hour, Lease: 30 * time.Second, TimeLimit: 2 * time.Minute, MaxRunning: 1}},
	// A pause and a resume of one subscription sent at once could land out of order.
	{QueueSeatCollection, drover.QueueConfig{MaxAttempts: 20, RetryDelayMax: time.Hour, Lease: 30 * time.Second, TimeLimit: 2 * time.Minute, MaxRunning: 1}},
}

// ReadyJobs brings drover's schema up to date and declares the queues.
func ReadyJobs(ctx context.Context, c *drover.Client) error {
	if err := c.Migrate(ctx); err != nil {
		return err
	}
	for _, q := range JobQueues {
		if err := c.DeclareQueue(ctx, q.Name, q.Config); err != nil {
			return err
		}
	}
	return nil
}

// jobs is drover, carried by the store's database so that every transaction on it,
// however it was handed down, can send a job in itself.
type jobs struct{ c *drover.Client }

func (jobs) Name() string              { return "drover" }
func (jobs) Initialize(*gorm.DB) error { return nil }
func jobsOf(tx *gorm.DB) (jobs, bool)  { j, ok := tx.Plugins["drover"].(jobs); return j, ok }

// UseJobs has the store's transactions send their jobs through c.
func UseJobs(db *gorm.DB, c *drover.Client) error { return db.Use(jobs{c}) }

var (
	errNoJobs   = errors.New("the store was opened without its job queue")
	errNotInATx = errors.New("a job is sent inside the transaction that calls for it")
)

// SendJobs sends jobs inside tx, so they go only if it commits.
func SendJobs(tx *gorm.DB, msgs ...drover.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	j, ok := jobsOf(tx)
	if !ok {
		return errNoJobs
	}
	in, ok := tx.Statement.ConnPool.(*sql.Tx)
	if !ok {
		return errNotInATx
	}
	_, err := j.c.With(drover.SQLTx(in)).SendMany(tx.Statement.Context, msgs...)
	return err
}

// JobID is the id of the job for one row of a kind, so the row is sent once however
// often it is asked for: a second send is a duplicate while the first job is kept.
func JobID(kind string, id int64) uuid.UUID {
	sum := sha256.Sum256([]byte(kind + ":" + strconv.FormatInt(id, 10)))
	var u uuid.UUID
	copy(u[:], sum[:16])
	u[6] = u[6]&0x0f | 0x80 // version 8, made to its own rule
	u[8] = u[8]&0x3f | 0x80 // RFC 9562's variant
	return u
}

// RunJob is the job that drives an agent run. A run has one job at a time, and gets
// another if one finished while it was still going.
func RunJob(org, id int64) drover.Message {
	return drover.Message{Queue: QueueRuns, Data: RowJob{Org: org, ID: id},
		Options: []drover.SendOption{drover.UniqueWhileUnfinished("agent-run:" + strconv.FormatInt(id, 10))}}
}

// RowJob is the payload of a job about one row: its organisation and its id.
type RowJob struct {
	Org int64 `json:"org"`
	ID  int64 `json:"id"`
}

// rowJob is the job for one row of a kind, keyed by its id, at a time of its own or now.
func rowJob(queue, kind string, org, id int64, at time.Time) drover.Message {
	opts := []drover.SendOption{drover.ID(JobID(kind, id))}
	if !at.IsZero() {
		opts = append(opts, drover.At(at))
	}
	return drover.Message{Queue: queue, Data: RowJob{Org: org, ID: id}, Options: opts}
}

// RowWork is a handler of jobs about one row.
func RowWork(work func(context.Context, *drover.Job[RowJob]) error) drover.Handler {
	return func(ctx context.Context, raw *drover.RawJob) error {
		j, err := drover.Decode[RowJob](raw)
		if err != nil {
			return drover.Discard(err)
		}
		return work(ctx, j)
	}
}
