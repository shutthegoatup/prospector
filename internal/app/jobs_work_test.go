package app

import (
	"context"
	"testing"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/webhooks"
)

// workDue works, through the handlers given, every job of theirs that is due by later
// from now, as serve's worker would, and returns once none is ready or running: a job
// failed or put off past then waits for the next call. later stands in for time passing.
func workDue(t *testing.T, s *Store, later time.Duration, handlers []worked) {
	t.Helper()
	jobs, err := drover.New(s.jobsPool, drover.Config{Now: func() time.Time { return time.Now().Add(later) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := drover.NewSupervisor(jobs, drover.SupervisorConfig{}).RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := drover.NewWorker(jobs, drover.WorkerConfig{NoSupervisor: true, PollInterval: 5 * time.Millisecond, PollIntervalMax: 20 * time.Millisecond})
	for _, q := range handlers {
		w.Handle(q.name, q.work, drover.Concurrency(q.atOnce))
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
		for _, q := range handlers {
			d, err := jobs.Depth(t.Context(), q.name)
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

// deliverDue works the webhook deliveries due by later, sent by d.
func deliverDue(t *testing.T, s *Store, d *webhooks.Deliverer, later time.Duration) {
	t.Helper()
	workDue(t, s, later, []worked{{store.QueueWebhooks, rowJob(d.Deliver), 20}, {store.QueueWebhooksDead, rowJob(d.GiveUp), 1}})
}
