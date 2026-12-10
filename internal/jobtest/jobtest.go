// Package jobtest works drover's jobs in tests, as serve's worker would, on demand.
package jobtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shutthegoatup/drover"
)

// Queue is a queue to work, with its handler and how many of its jobs run at once.
type Queue struct {
	Name   string
	Work   drover.Handler
	AtOnce int
}

// WorkDue works, through the queues' handlers, every job of theirs that is due by later
// from now, and returns once none is ready or running: a job failed or put off past then
// waits for the next call. later stands in for time passing.
func WorkDue(t testing.TB, pool *pgxpool.Pool, later time.Duration, queues ...Queue) {
	t.Helper()
	jobs, err := drover.New(pool, drover.Config{Now: func() time.Time { return time.Now().Add(later) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := drover.NewSupervisor(jobs, drover.SupervisorConfig{}).RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := drover.NewWorker(jobs, drover.WorkerConfig{NoSupervisor: true, PollInterval: 5 * time.Millisecond, PollIntervalMax: 20 * time.Millisecond})
	for _, q := range queues {
		w.Handle(q.Name, q.Work, drover.Concurrency(max(q.AtOnce, 1)))
	}
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	ran := make(chan error, 1)
	go func() { ran <- w.Run(ctx) }()
	defer func() {
		stop()
		if err := <-ran; err != nil {
			t.Error(err)
		}
	}()
	for range 1000 {
		busy := false
		for _, q := range queues {
			d, err := jobs.Depth(t.Context(), q.Name)
			if err != nil {
				t.Fatal(err)
			}
			busy = busy || d.Available > 0 || d.Running > 0
		}
		if !busy {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the jobs were still being worked after ten seconds")
}
