package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/jobtest"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/webhooks"
)

// workDue works the jobs of the queues given that are due by later (see jobtest.WorkDue).
func workDue(t *testing.T, s *Store, later time.Duration, queues []worked) {
	t.Helper()
	as := make([]jobtest.Queue, len(queues))
	for i, q := range queues {
		as[i] = jobtest.Queue{Name: q.name, Work: q.work, AtOnce: q.atOnce}
	}
	jobtest.WorkDue(t, s.jobsPool, later, as...)
}

// deliverDue works the webhook deliveries due by later, sent by d.
func deliverDue(t *testing.T, s *Store, d *webhooks.Deliverer, later time.Duration) {
	t.Helper()
	workDue(t, s, later, []worked{{store.QueueWebhooks, store.RowWork(d.Deliver), 20}, {store.QueueWebhooksDead, store.RowWork(d.GiveUp), 1}})
}

// rounds counts the campaign rounds the run has worked, each a SendEvery on from the
// last, so a round always finds the campaign's job due again after its snooze.
var rounds atomic.Int64

// campaignRound is a round of each campaign of a's that is being sent.
func campaignRound(t *testing.T, a *App) {
	t.Helper()
	later := time.Duration(rounds.Add(1)) * marketing.SendEvery
	workDue(t, a.s, later, []worked{{store.QueueCampaigns, store.RowWork(a.sender.SendCampaignMail), 4},
		{store.QueueCampaignsDead, store.RowWork(a.sender.PauseFaultedCampaign), 1}})
}

// runsDue drives a's agent runs until none is left to drive.
func runsDue(t *testing.T, a *App) {
	t.Helper()
	workDue(t, a.s, 0, []worked{{store.QueueRuns, store.RowWork(a.runs.Run), agents.MaxRunning}, {store.QueueRunsDead, store.RowWork(a.runs.Abandon), 1}})
}

// driveRunsMeanwhile drives a's agent runs as they start, for the rest of the test, as
// a server does.
func driveRunsMeanwhile(t *testing.T, a *App) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	w := drover.NewWorker(a.s.jobs, drover.WorkerConfig{PollInterval: 5 * time.Millisecond, PollIntervalMax: 20 * time.Millisecond})
	w.Handle(store.QueueRuns, store.RowWork(a.runs.Run), drover.Concurrency(agents.MaxRunning))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := w.Run(ctx); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// mailDue sends the agreement mail due by later, through w.
func mailDue(t *testing.T, s *Store, w *signing.Worker, later time.Duration) {
	t.Helper()
	workDue(t, s, later, []worked{{store.QueueMails, store.RowWork(w.SendMail), 4}, {store.QueueMailsDead, store.RowWork(w.GiveUpMail), 1}})
}
