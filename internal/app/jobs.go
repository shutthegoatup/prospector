package app

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

// sweep is a round of upkeep that drover fires on a schedule: once across every server,
// the next waiting for the last to finish.
type sweep struct {
	queue, cron string
	run         func(ctx context.Context) error
}

func (a *App) sweeps() []sweep {
	return []sweep{
		// A few domains each round, so people and imports get the same check agents do
		// without waiting on DNS.
		{"mail-domains", "*/10 * * * *", func(ctx context.Context) error {
			a.s.CheckSomeMail(ctx, 100)
			return nil
		}},
		// Spent links tidied, agreements whose time ran out ended, and those everyone
		// has signed sealed.
		{"agreement-upkeep", "*/5 * * * * *", func(ctx context.Context) error {
			a.signer.Upkeep(ctx)
			return nil
		}},
		// Rows left without a job to finish them (queued by a release still draining, or
		// whose job gave up and couldn't settle them) get one; see carryOver.
		{"carry-over", "*/15 * * * *", func(ctx context.Context) error {
			a.carryOver(ctx)
			return nil
		}},
		// Each change that can move a standing checks its collection as it is made, and
		// asks for a check at the standing's next stage; this catches any it missed.
		{"seat-collection-check", "*/15 * * * *", func(ctx context.Context) error {
			if a.seats == nil {
				return nil
			}
			if err := a.s.CheckSeatCollections(ctx); err != nil {
				log.Printf("seats: checking what Stripe collects: %v", err)
			}
			return nil
		}},
		{"webhook-prune", "@hourly", func(ctx context.Context) error {
			if err := a.s.PruneDeliveries(ctx, time.Now()); err != nil {
				log.Printf("webhooks: forgetting old deliveries: %v", err)
			}
			return nil
		}},
	}
}

// sweepConfig runs one round at a time and never tries a failed one again: the next
// round does the same work. A round that hangs, or whose server went, gives up its place
// within the time limit or the lease, so one stuck server can't stop the rest. A round is
// kept an hour, to look at.
var sweepConfig = drover.QueueConfig{MaxAttempts: 1, MaxRunning: 1, TimeLimit: 5 * time.Minute, Lease: 15 * time.Second, Retention: time.Hour}

// scheduleSweeps declares each sweep's queue and schedule.
func (a *App) scheduleSweeps(ctx context.Context) error {
	for _, s := range a.sweeps() {
		if err := a.jobs.DeclareQueue(ctx, s.queue, sweepConfig); err != nil {
			return err
		}
		if err := a.jobs.PutSchedule(ctx, drover.Schedule{Name: s.queue, Queue: s.queue, Cron: s.cron}); err != nil {
			return err
		}
	}
	return nil
}

// worked is one of the store's queues (store.JobQueues) as this server works it: its
// handler, and how many of its jobs it runs at once.
type worked struct {
	name   string
	work   drover.Handler
	atOnce int
}

func (a *App) queues() []worked {
	return []worked{
		// Each endpoint waits up to its timeout, so many go at once.
		{store.QueueWebhooks, store.RowWork(a.deliverer.Deliver), 20},
		{store.QueueWebhooksDead, store.RowWork(a.deliverer.GiveUp), 1},
		// A few at once, so one organisation's slow mail server holds nobody else's up.
		{store.QueueMails, store.RowWork(a.signer.SendMail), 4},
		{store.QueueMailsDead, store.RowWork(a.signer.GiveUpMail), 1},
		// One round at a time on a server, as the daily cap is counted at a round's start.
		{store.QueueCampaigns, store.RowWork(a.sender.SendCampaignMail), 1},
		{store.QueueCampaignsDead, store.RowWork(a.sender.PauseFaultedCampaign), 1},
		{store.QueueRuns, store.RowWork(a.runs.Run), agents.MaxRunning},
		{store.QueueRunsDead, store.RowWork(a.runs.Abandon), 1},
		{store.QueueSeats, store.RowWork(a.sendSeatCount), 1},
		{store.QueueSeatCollection, store.RowWork(a.reconcileSeatCollection), 1},
	}
}

// carryOver sends a job for each row still waiting on one: those an older release
// queued before it went through drover, which kept no job, and those whose job finished
// without settling them. A row that has its job already is left alone, so this is safe
// at every start and every round.
func (a *App) carryOver(ctx context.Context) {
	if err := a.s.QueuePendingDeliveries(ctx); err != nil {
		log.Printf("jobs: queueing the webhook deliveries waiting: %v", err)
	}
	if err := a.s.QueuePendingAgreementMail(ctx); err != nil {
		log.Printf("jobs: queueing the agreement mail waiting: %v", err)
	}
	if err := a.s.QueuePendingCampaigns(ctx); err != nil {
		log.Printf("jobs: queueing the campaigns being sent: %v", err)
	}
	if err := a.s.QueuePendingRuns(ctx); err != nil {
		log.Printf("jobs: queueing the agent runs going: %v", err)
	}
}

// workJobs runs the sweeps fired and the queues' jobs, and drover's supervisor, until
// ctx ends.
func (a *App) workJobs(ctx context.Context) {
	w := drover.NewWorker(a.jobs, drover.WorkerConfig{ShutdownTimeout: stopWithin / 3, StuckTimeout: stopWithin / 6, Middleware: []drover.Middleware{traced}})
	for _, s := range a.sweeps() {
		w.Handle(s.queue, func(ctx context.Context, _ *drover.RawJob) error { return s.run(ctx) })
	}
	for _, q := range a.queues() {
		w.Handle(q.name, q.work, drover.Concurrency(q.atOnce))
	}
	a.loops.Go(func() {
		if err := w.Run(ctx); err != nil {
			log.Printf("jobs: %v", err)
		}
	})
}

// traced gives each job a trace of its own, named for its queue.
func traced(next drover.Handler) drover.Handler {
	return func(ctx context.Context, j *drover.RawJob) error {
		ctx, span := tracing.Round(ctx, j.Queue)
		defer span.End()
		return next(ctx, j)
	}
}

// sendSeatCount is a seat count's job, which a server that no longer charges lets go.
func (a *App) sendSeatCount(ctx context.Context, j *drover.Job[store.RowJob]) error {
	if a.seats == nil {
		return drover.Discard(errors.New("this server doesn't charge for seats"))
	}
	return a.seats.SendCount(ctx, j)
}

// reconcileSeatCollection is a collection job, which a server that no longer charges
// lets go.
func (a *App) reconcileSeatCollection(ctx context.Context, j *drover.Job[store.RowJob]) error {
	if a.seats == nil {
		return drover.Discard(errors.New("this server doesn't charge for seats"))
	}
	return a.seats.ReconcileCollection(ctx, j)
}
