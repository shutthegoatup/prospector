package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/webhooks"
)

// jobsApp is an app with drover on a database of the test's own, since drover's schema
// isn't emptied between the tests that borrow one.
func jobsApp(t *testing.T) (*App, *Store) {
	t.Helper()
	s := ownStore(t)
	jobs, stop, err := s.OpenJobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	a := New(s, Config{Jobs: jobs})
	if err := a.scheduleSweeps(t.Context()); err != nil {
		t.Fatal(err)
	}
	return a, s
}

// working runs the app's jobs until the test ends, then waits for them to stop.
func working(t *testing.T, a *App) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	a.workJobs(ctx)
	t.Cleanup(func() {
		stop()
		a.loops.Wait()
	})
}

func settled(t *testing.T, a *App, sent drover.Sent) *drover.RawJob {
	t.Helper()
	for range 300 {
		j, err := a.jobs.GetJob(t.Context(), sent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if j.State.Finished() {
			return j
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("job %s never finished", sent.ID)
	return nil
}

func TestEachSweepHasAScheduleAndAQueueThatRunsOneRoundAtATime(t *testing.T) {
	t.Parallel()
	a, _ := jobsApp(t)
	// Declaring them again, as every start does, changes nothing.
	if err := a.scheduleSweeps(t.Context()); err != nil {
		t.Fatal(err)
	}
	schedules, err := a.jobs.Schedules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range schedules {
		got = append(got, s.Name+" "+s.Queue+" "+s.Cron)
	}
	want := []string{"agreement-upkeep agreement-upkeep */5 * * * * *", "mail-domains mail-domains */10 * * * *", "webhook-prune webhook-prune @hourly"}
	if !slices.Equal(got, want) {
		t.Errorf("schedules %q, want %q", got, want)
	}
	for _, s := range a.sweeps() {
		q, err := a.jobs.Queue(t.Context(), s.queue)
		if err != nil {
			t.Fatal(err)
		}
		if q.Config.MaxRunning != 1 || q.Config.MaxAttempts != 1 || q.Config.TimeLimit <= 0 {
			t.Errorf("%s runs %d at once, tries %d times and is limited to %v, want one of each and a limit", s.queue, q.Config.MaxRunning, q.Config.MaxAttempts, q.Config.TimeLimit)
		}
	}
}

// A schedule fires with nobody sending anything: the worker's supervisor does it.
func TestASweepRunsWhenItsScheduleFires(t *testing.T) {
	t.Parallel()
	a, _ := jobsApp(t)
	working(t, a)
	for range 300 {
		page, err := a.jobs.ListJobs(t.Context(), "agreement-upkeep", drover.StateCompleted, drover.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Jobs) > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the agreement upkeep, due every five seconds, never ran")
}

func TestTheSweepsDoTheirRounds(t *testing.T) {
	t.Parallel()
	a, s := jobsApp(t)
	o := mustOrg(t, s, "alpha")
	ctx := t.Context()

	person(t, s, o, "Hannah Pryce", "Larkmoor Yachts", "hannah@larkmoor.example", true)
	s.DNS = &fakeDNS{}

	long := time.Now().Add(-webhooks.DeliveriesKept - time.Hour)
	for _, d := range []store.WebhookDelivery{
		{OrgID: o.ID, EndpointID: 1, EventID: 1, Type: "contact.updated", MessageID: "msg_settled", Status: store.DeliveryDelivered, NextAt: long, RetryUntil: long, CreatedAt: long},
		{OrgID: o.ID, EndpointID: 1, EventID: 2, Type: "contact.updated", MessageID: "msg_pending", Status: store.DeliveryPending, NextAt: time.Now().Add(time.Hour), RetryUntil: time.Now().Add(time.Hour), CreatedAt: long},
	} {
		if err := s.DB.Create(&d).Error; err != nil {
			t.Fatal(err)
		}
	}
	spent := store.SignerLink{OrgID: o.ID, AgreementID: 1, RecipientID: 1, TokenHash: "spent", ExpiresAt: time.Now().Add(-48 * time.Hour)}
	if err := s.DB.Create(&spent).Error; err != nil {
		t.Fatal(err)
	}

	working(t, a)
	for _, sw := range a.sweeps() {
		sent, err := a.jobs.Send(ctx, sw.queue, nil)
		if err != nil {
			t.Fatal(err)
		}
		if j := settled(t, a, sent); j.State != drover.StateCompleted {
			t.Errorf("%s ended %s: %s", sw.queue, j.State, j.Error)
		}
	}

	var n int64
	if s.DB.Model(&store.MailDomain{}).Where("domain = ?", "larkmoor.example").Count(&n); n != 1 {
		t.Error("the mail domains' round asked about no domain")
	}
	var left []string
	s.DB.Model(&store.WebhookDelivery{}).Order("message_id").Pluck("message_id", &left)
	if !slices.Equal(left, []string{"msg_pending"}) {
		t.Errorf("deliveries left %v, want only the one still being tried", left)
	}
	if s.DB.Model(&store.SignerLink{}).Where("id = ?", spent.ID).Count(&n); n != 0 {
		t.Error("the agreement upkeep left a link spent two days ago")
	}
}
