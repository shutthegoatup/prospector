package app

import (
	"context"
	"log"
	"time"

	"github.com/shutthegoatup/drover"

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

// workJobs runs the sweeps fired, and drover's supervisor, until ctx ends.
func (a *App) workJobs(ctx context.Context) {
	w := drover.NewWorker(a.jobs, drover.WorkerConfig{ShutdownTimeout: stopWithin / 3, StuckTimeout: stopWithin / 6, Middleware: []drover.Middleware{traced}})
	for _, s := range a.sweeps() {
		w.Handle(s.queue, func(ctx context.Context, _ *drover.RawJob) error { return s.run(ctx) })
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
