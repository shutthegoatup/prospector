package signing_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/jobtest"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/storetest"
)

// An edit to a draft that lands while it is being sent waits for the send, then finds
// it sent: nothing changes what was checked before it went.
func TestAnEditWaitsForASendAndIsRefused(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	fields := must(x.s.AgreementFields(t.Context(), x.o.ID, x.a.ID))
	// What SendAgreement does between its last check and its commit: the row held, sent.
	tx := x.s.DB.Begin()
	if _, err := store.LockAgreement(tx, x.o.ID, x.a.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&store.Agreement{}).Where("id = ?", x.a.ID).Update("status", store.AgreementSent).Error; err != nil {
		t.Fatal(err)
	}
	moved := append([]store.AgreementField(nil), fields...)
	moved[0].Page = 2
	edits := make(chan error, 2)
	go func() { _, err := x.s.PutAgreementFields(t.Context(), x.o.ID, x.a.ID, moved); edits <- err }()
	go func() {
		_, err := x.s.AddRecipient(t.Context(), x.o, x.a.ID, signing.RecipientSigner, &x.hannah.ID, nil, "Ada Lovelace")
		edits <- err
	}()
	select {
	case err := <-edits:
		t.Fatalf("an edit didn't wait for the send: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-edits; err == nil {
			t.Error("an edit landed on an agreement that had been sent")
		}
	}
	if got := must(x.s.AgreementFields(t.Context(), x.o.ID, x.a.ID)); got[0].Page != fields[0].Page {
		t.Errorf("a field moved after sending: page %d", got[0].Page)
	}
	if got := must(x.s.AgreementRecipients(t.Context(), x.o.ID, x.a.ID)); len(got) != 1 {
		t.Errorf("recipients after sending: %d", len(got))
	}
}

// Codes go a minute apart from a link, however many browsers open it, so someone holding
// a forwarded link can't spend the signer's day of codes; one that didn't go isn't counted.
func TestOpeningALinkAgainAndAgainSendsNoMoreCodes(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	link := x.link(t, "Hannah Pryce")
	session, g := must2(x.s.OpenSigning(t.Context(), link, ""))
	must(x.s.SigningCode(t.Context(), g, session, "", "", nil))
	for range 10 {
		other, og := must2(x.s.OpenSigning(t.Context(), link, ""))
		if _, err := x.s.SigningCode(t.Context(), og, other, "", "", nil); !errors.Is(err, signing.ErrCodeTooSoon) {
			t.Fatalf("a code a moment after the last, from another browser: %v", err)
		}
	}
	var l store.SignerLink
	if err := x.s.DB.First(&l, g.Link.ID).Error; err != nil || l.Codes != 1 {
		t.Fatalf("codes counted: %d (%v)", l.Codes, err)
	}
	// A code the mail server didn't take isn't counted, and holds nothing back.
	if err := x.s.DB.Model(&store.SignerLink{}).Where("id = ?", g.Link.ID).Update("code_sent_at", time.Now().Add(-2*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	failing := func(string, string) error { return errors.New("the mail server is away") }
	if _, err := x.s.SigningCode(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, "", "", failing); !errors.Is(err, signing.ErrCodeNotSent) {
		t.Fatalf("a code that didn't go: %v", err)
	}
	var after store.SignerLink
	if err := x.s.DB.First(&after, g.Link.ID).Error; err != nil || after.Codes != 1 || after.CodeSentAt != nil {
		t.Fatalf("after a code that didn't go: %d codes, last at %v (%v)", after.Codes, after.CodeSentAt, err)
	}
	if _, err := x.s.SigningCode(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, "", "", nil); err != nil {
		t.Errorf("asking again straight after one that didn't go: %v", err)
	}
}

// Someone whose turn hasn't come can't sign yet, but can decline now, rather than leave
// those before them to sign for nothing.
func TestAWaitingSignerMayDeclineButNotSign(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	grace := x.member(t, "grace@alpha.example", "Grace Hopper")
	x.send(t)
	if _, err := x.s.MemberSign(t.Context(), x.o, x.a.ID, grace, signs("Grace Hopper"), who); !errors.Is(err, signing.ErrNotYourTurn) {
		t.Fatalf("signing out of turn: %v", err)
	}
	a := must(x.s.MemberDecline(t.Context(), x.o, x.a.ID, grace, "not ours to sign", who))
	if a.Status != store.AgreementDeclined {
		t.Errorf("declined out of turn: %s", a.Status)
	}
}

// A contact's record can hold their title after their name; the name sent, signed and
// recorded is the person's alone.
func TestATitleIsntPartOfASignersName(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	if p := must(x.s.AgreementRecipients(t.Context(), x.o.ID, x.a.ID)); p[0].Name != "Hannah Pryce" {
		t.Fatalf("a signer with a title is named %q", p[0].Name)
	}
	x.send(t)
	var r store.AgreementRecipient
	if err := x.s.DB.First(&r, x.signers["Hannah Pryce"].ID).Error; err != nil || r.SentName != "Hannah Pryce" {
		t.Errorf("frozen as %q (%v)", r.SentName, err)
	}
}

// A seal that keeps failing is tried a minute later, then two, then four: never every few
// seconds for good.
func TestAFailingSealBacksOff(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	session, g := x.prove(t, x.link(t, "Hannah Pryce"))
	if _, err := x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who); err != nil {
		t.Fatal(err)
	}
	_ = session
	// A document that no longer matches its hash can't be sealed.
	if err := x.s.DB.Model(&store.AgreementFile{}).Where("agreement_id = ?", x.a.ID).Update("data", []byte("%PDF-1.7 changed")).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	w := &signing.Worker{Store: &x.s.AgreementStore, Now: func() time.Time { return now }}
	tried := func(at time.Time) bool {
		t.Helper()
		if err := x.s.DB.Model(&store.Agreement{}).Where("id = ?", x.a.ID).Update("seal_problem", "").Error; err != nil {
			t.Fatal(err)
		}
		now = at
		w.Upkeep(context.Background())
		return x.agreement(t).SealProblem != ""
	}
	start := now
	for _, c := range []struct {
		after time.Duration
		want  bool
	}{{0, true}, {30 * time.Second, false}, {61 * time.Second, true}, {2 * time.Minute, false}, {3*time.Minute + 2*time.Second, true}} {
		if got := tried(start.Add(c.after)); got != c.want {
			t.Errorf("%v after the first failure: tried %v, want %v", c.after, got, c.want)
		}
	}
	if got := x.agreement(t).Status; got != store.AgreementSealing {
		t.Errorf("status after failed seals: %s", got)
	}
}

// One organisation's mail taking its time holds nobody else's up.
func TestOneSlowMailDoesntHoldUpAnother(t *testing.T) {
	t.Parallel()
	alpha := newSite(t)
	beta := siteOn(t, alpha.s, "beta")
	alpha.send(t)
	beta.send(t)
	release := make(chan struct{})
	var mu sync.Mutex
	var sent []string
	w := &signing.Worker{Store: &alpha.s.AgreementStore, Mail: &mailer.Server{Host: "127.0.0.1", Port: 2525, From: "Prospector <site@prospector.example>"},
		Base: "https://prospector.example",
		Send: func(ctx context.Context, _ mailer.Server, m mailer.Message) error {
			if strings.HasPrefix(m.FromName, "Alpha") {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			mu.Lock()
			sent = append(sent, m.FromName)
			mu.Unlock()
			return nil
		}}
	// Alpha's mail is let go once beta's has gone past it, or after ten seconds.
	waited := make(chan bool, 1)
	go func() {
		defer close(release)
		deadline := time.After(10 * time.Second)
		for {
			mu.Lock()
			betaSent := len(sent) == 1 && strings.HasPrefix(sent[0], "Beta")
			mu.Unlock()
			if betaSent {
				return
			}
			select {
			case <-deadline:
				waited <- true
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	jobtest.WorkDue(t, storetest.JobsPool(alpha.s.Core), 0, jobtest.Queue{Name: store.QueueMails, Work: store.RowWork(w.SendMail), AtOnce: 4})
	if len(waited) > 0 {
		t.Fatal("beta's mail waited behind alpha's")
	}
	if len(sent) != 2 {
		t.Errorf("sent: %v", sent)
	}
	// Each went under its organisation's name, from this server's own address.
	for _, name := range sent {
		if !strings.HasSuffix(name, "via Prospector") {
			t.Errorf("sent as %q", name)
		}
	}
}
