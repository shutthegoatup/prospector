package signing

import (
	"context"
	"errors"
	"log"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

const (
	// mailTries is how many times a queued mail is tried before it is given up on.
	mailTries = 8
	// sendingLease is how long a mail being sent is left to the server sending it.
	sendingLease = 10 * time.Minute
)

// Worker sends the mail agreements queue, seals those everyone has signed, ends those
// whose time ran out and tidies spent links, as long as Run runs. Several servers can run
// one each: every step claims what it does first.
type Worker struct {
	Store *AgreementStore
	// Mail is this server's own mail server, nil when it has none. Never an organisation's:
	// whoever can read what the organisation sends must not see a signer's link or code, or
	// they could sign in the signer's place. Mail goes out under the organisation's name.
	Mail *mailer.Server
	Send mailer.SendFunc
	// Base is the server's public address, which links are on; with none, nothing is sent.
	Base string
	// Now stands in for the clock in tests; nil is the real one.
	Now func() time.Time
	wg  sync.WaitGroup

	mu sync.Mutex
	// sealWait is when an agreement whose sealing failed is tried again, and how many
	// times it has failed: a seal that keeps failing is tried less and less often.
	sealWait map[int64]sealTry
}

type sealTry struct {
	failed int
	next   time.Time
}

const (
	// sealBackoffMost is the longest a failing seal waits before it is tried again.
	sealBackoffMost = time.Hour
	// mailOrgsAtOnce is how many organisations' mail goes at once in a round, each
	// organisation's one mail after another, so one slow batch holds nobody else's up.
	mailOrgsAtOnce = 4
)

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Run keeps agreements moving until ctx ends; Wait waits for it to stop. Mail has its own
// loop, so sealing and ending agreements never wait behind a mail server taking its time.
func (w *Worker) Run(ctx context.Context, every time.Duration) {
	loop := func(name string, step func(context.Context)) {
		w.wg.Go(func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				round, span := tracing.Round(ctx, name)
				step(round)
				span.End()
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}
	loop("agreement upkeep", w.Upkeep)
	loop("agreement mail", w.SendMail)
}

func (w *Worker) Wait() { w.wg.Wait() }

// Round is one go of both, upkeep first, so the copies a seal queues go in the same round:
// safe beside another server doing the same.
func (w *Worker) Round(ctx context.Context) {
	w.Upkeep(ctx)
	w.SendMail(ctx)
}

// Upkeep tidies spent links, ends agreements whose time ran out and seals those everyone
// has signed.
func (w *Worker) Upkeep(ctx context.Context) {
	now := w.now()
	w.Store.TidySigning(ctx, now)
	if err := w.Store.ExpireAgreements(ctx, now); err != nil {
		log.Printf("ending agreements whose time ran out: %v", err)
	}
	sealing, err := w.Store.AgreementsSealing(ctx)
	if err != nil {
		log.Printf("agreements to seal: %v", err)
	}
	for _, ag := range sealing {
		if !w.sealDue(ag.ID, now) {
			continue
		}
		if err := w.seal(ctx, ag); err != nil {
			log.Printf("sealing agreement %d: %v", ag.ID, err)
			w.Store.NoteSealProblem(ctx, ag, err)
			w.sealFailed(ag.ID, now)
			continue
		}
		w.mu.Lock()
		delete(w.sealWait, ag.ID)
		w.mu.Unlock()
	}
}

// sealDue is whether an agreement waiting to be sealed is to be tried now.
func (w *Worker) sealDue(id int64, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.sealWait[id]
	return !ok || !now.Before(t.next)
}

// sealFailed puts off the next try at sealing: a minute, then twice as long each time it
// fails again, an hour at most.
func (w *Worker) sealFailed(id int64, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealWait == nil {
		w.sealWait = map[int64]sealTry{}
	}
	t := w.sealWait[id]
	t.failed++
	t.next = now.Add(min(time.Minute<<min(t.failed-1, 10), sealBackoffMost))
	w.sealWait[id] = t
}

// SendMail sends the agreement mail that is due: each organisation's in turn, a few
// organisations at once.
func (w *Worker) SendMail(ctx context.Context) {
	queued, err := w.Store.QueuedAgreementMail(ctx, w.now())
	if err != nil {
		log.Printf("agreement mail due: %v", err)
	}
	byOrg := map[int64][]store.AgreementMail{}
	var orgs []int64
	for _, m := range queued {
		if _, ok := byOrg[m.OrgID]; !ok {
			orgs = append(orgs, m.OrgID)
		}
		byOrg[m.OrgID] = append(byOrg[m.OrgID], m)
	}
	slots := make(chan struct{}, mailOrgsAtOnce)
	var wg sync.WaitGroup
	for _, org := range orgs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			for _, m := range byOrg[org] {
				if ctx.Err() != nil {
					return
				}
				w.send(ctx, m)
			}
		})
	}
	wg.Wait()
}

// seal seals an agreement everyone has signed. Whatever goes wrong, a panic in the PDF
// libraries included, is a seal that failed, tried again later: never a server that stops.
func (w *Worker) seal(ctx context.Context, ag store.Agreement) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = say.Errorf("sealing it failed unexpectedly: %v", p)
		}
	}()
	o, err := w.Store.Identity.OrgByID(ctx, ag.OrgID)
	if err != nil {
		return err
	}
	return w.Store.SealSigned(ctx, o, ag)
}

// errNoMailToSend is a queued mail with nothing left to send: the agreement moved on, or
// whom it was for can't be mailed any more.
var errNoMailToSend = errors.New("nothing to send any more")

var errNoServer = say.New("this server's own mail server, or its public address, has gone")

// send claims a queued mail, writes it and sends it. What has to follow it (a link's
// event in the record) is recorded once the mail server has taken it.
func (w *Worker) send(ctx context.Context, m store.AgreementMail) {
	if !w.Store.ClaimAgreementMail(ctx, m) {
		return
	}
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = say.Errorf("writing it failed unexpectedly: %v", p)
			}
		}()
		return w.writeAndSend(ctx, m)
	}()
	if err == nil {
		return
	}
	m.Tries++
	status, next := store.MailQueued, w.now().Add(time.Duration(1<<min(m.Tries, 8))*time.Minute)
	if m.Tries >= mailTries || errors.Is(err, errNoMailToSend) {
		status = store.MailFailed
	}
	w.Store.AgreementMailFailed(context.WithoutCancel(ctx), m, status, next, err)
	if !errors.Is(err, errNoMailToSend) {
		log.Printf("agreement %d's mail %d: %v", m.AgreementID, m.ID, err)
	}
}

func (w *Worker) writeAndSend(ctx context.Context, m store.AgreementMail) error {
	o, err := w.Store.Identity.OrgByID(ctx, m.OrgID)
	if err != nil {
		return err
	}
	ag, err := w.Store.Agreement(ctx, o.ID, m.AgreementID)
	if err != nil {
		return err
	}
	r, err := w.Store.MailRecipient(ctx, m)
	if err != nil || r.Erased {
		return errNoMailToSend
	}
	// The never-contact list is checked as each mail goes, not only when it was sent:
	// someone added to it since hears nothing more.
	if m.Kind != store.MailDeclined && o.Settings.Listed(r.SentEmail, "") != nil {
		return errNoMailToSend
	}
	if w.Mail == nil || w.Base == "" {
		return errNoServer
	}
	// The link is made, and the mail written, first; it is sent with no transaction open,
	// since a mail server can take its time; then what went is recorded.
	msg, kind, event, err := w.Store.WriteAgreementMail(ctx, w.Base, o, ag, r, m)
	if err != nil {
		return err
	}
	if err := w.Send(ctx, *w.Mail, msg); err != nil {
		return err
	}
	// Gone, it is recorded even on a server that is stopping, or it would go again.
	return w.Store.AgreementMailSent(context.WithoutCancel(ctx), o, ag, r, m, kind, event)
}

// mailLanguage is what a recipient reads: a member's own language, or else, as for
// anyone outside, the one the organisation speaks to its customers.
func mailLanguage(o *store.Org, u *store.User) string {
	lang := o.Settings.WithDefaults().CustomerLanguage
	if u != nil {
		return request.Locales.Choose(u.Language, "", lang)
	}
	return request.Locales.Choose("", "", lang)
}

// WriteAgreementMail makes what a queued mail needs (a signer's link) and writes it, in
// its reader's language: the message, and the kind and wording of the event to record
// once it has gone. The record's wording is English, like the certificate drawn from it.
func (s *AgreementStore) WriteAgreementMail(ctx context.Context, base string, o *store.Org, ag *store.Agreement, r *store.AgreementRecipient, m store.AgreementMail) (msg mailer.Message, kind, event string, err error) {
	to := r.SentEmail
	kind = store.EventLinkSent
	until := ""
	if ag.ExpiresAt != nil {
		until = ag.ExpiresAt.Format(time.DateOnly)
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var member *store.User
		if r.UserID != nil {
			var u store.User
			if tx.First(&u, *r.UserID).Error == nil {
				member = &u
			}
		}
		lang := mailLanguage(o, member)
		var link string
		var err error
		switch m.Kind {
		case store.MailLink:
			if ag.Status != store.AgreementSent || r.Status != store.SignerDue || ag.ExpiresAt == nil {
				return errNoMailToSend
			}
			if r.UserID != nil {
				link = base + "/o/" + o.Slug + "/agreements/" + strconv.FormatInt(ag.ID, 10) + "/sign"
			} else if link, err = NewSignerLink(tx, *ag, *r, *ag.ExpiresAt); err == nil {
				link = base + "/s/" + link
			}
			subject := ag.Subject
			if subject == ag.Name {
				subject = say.Errorf("Please sign: %s", ag.Name).In(lang)
			}
			body := say.Errorf("%[1]s has sent you %[2]s to sign.\n\nOpen it here:\n%[3]s\n\n"+
				"To sign, you'll be asked for a code we email to this address, and to type your name. The link works until %[4]s.\n\n"+
				"If this wasn't meant for you, you can ignore it.\n", ag.SentOrg, ag.Name, link, until)
			if ag.Message != "" {
				body = say.Errorf("%[1]s has sent you %[2]s to sign, and wrote:\n\n%[3]s\n\nOpen it here:\n%[4]s\n\n"+
					"To sign, you'll be asked for a code we email to this address, and to type your name. The link works until %[5]s.\n\n"+
					"If this wasn't meant for you, you can ignore it.\n", ag.SentOrg, ag.Name, mailQuote(ag.Message), link, until)
			}
			if r.UserID != nil {
				body = say.Errorf("%[1]s is waiting for your signature on %[2]s.\n\nSign it in Prospector:\n%[3]s\n\nIt can be signed until %[4]s.\n", ag.SentOrg, ag.Name, link, until)
			}
			msg = mailer.Message{Subject: subject, Body: body.In(lang)}
			event = "Link emailed to " + r.SentEmail
		case store.MailCompleted:
			if ag.Status != store.AgreementCompleted {
				return errNoMailToSend
			}
			var body *say.Text
			if r.UserID != nil {
				link = base + "/o/" + o.Slug + "/companies/" + strconv.FormatInt(ag.CompanyID, 10)
				body = say.Errorf("%[1]s has been signed by everyone and sealed. The signed copy, with its certificate, is on the company's page:\n%[2]s\n", ag.Name, link)
			} else if link, err = NewSignerLink(tx, *ag, *r, time.Now().Add(CopyLife)); err == nil {
				link = base + "/s/" + link
				body = say.Errorf("%[1]s has been signed by everyone and sealed. Download the signed copy, with its certificate, here:\n%[2]s\n\n"+
					"You'll be asked for a code we email to this address. The link works for 90 days.\n", ag.Name, link)
			}
			msg = mailer.Message{Subject: say.Errorf("Signed: %s", ag.Name).In(lang), Body: body.In(lang)}
			kind, event = store.EventCopySent, "Sealed copy emailed to "+r.SentEmail
		case store.MailVoided:
			msg = mailer.Message{Subject: say.Errorf("Withdrawn: %s", ag.Name).In(lang),
				Body: say.Errorf("%[1]s has withdrawn %[2]s. There is nothing for you to sign, and the link you were sent no longer opens it.\n", ag.SentOrg, ag.Name).In(lang)}
			kind = ""
		case store.MailDeclined:
			// Only to a sender who is still a member: someone who has left hears nothing of it.
			var sender store.User
			if ag.SentByUser == 0 || tx.First(&sender, ag.SentByUser).Error != nil ||
				tx.Where("org_id = ? and user_id = ?", o.ID, ag.SentByUser).First(&store.Membership{}).Error != nil {
				return errNoMailToSend
			}
			to, lang = sender.Email, mailLanguage(o, &sender)
			page := base + "/o/" + o.Slug + "/companies/" + strconv.FormatInt(ag.CompanyID, 10)
			body := say.Errorf("%[1]s declined to sign %[2]s.\n\nIt can't be signed now. Start it again from %[3]s.\n", r.SentName, ag.Name, page)
			if r.DeclineReason != "" {
				body = say.Errorf("%[1]s declined to sign %[2]s. Their reason:\n\n%[3]s\n\nIt can't be signed now. Start it again from %[4]s.\n",
					r.SentName, ag.Name, mailQuote(r.DeclineReason), page)
			}
			msg = mailer.Message{Subject: say.Errorf("Declined: %s", ag.Name).In(lang), Body: body.In(lang)}
			kind = ""
		default:
			return errNoMailToSend
		}
		if err != nil {
			return err
		}
		if _, err := mail.ParseAddress(to); err != nil {
			return errNoMailToSend
		}
		msg.To, msg.FromName = to, FromName(ag.SentOrg, lang)
		if m.Kind != store.MailDeclined {
			var sender store.User
			if ag.SentByUser != 0 && tx.First(&sender, ag.SentByUser).Error == nil {
				msg.ReplyTo = sender.Email
			}
		}
		return nil
	})
	return msg, kind, event, err
}

// AgreementMailSent records that the mail server took a queued mail, and what it did.
func (s *AgreementStore) AgreementMailSent(ctx context.Context, o *store.Org, ag *store.Agreement, r *store.AgreementRecipient, m store.AgreementMail, kind, event string) error {
	now := time.Now().UTC()
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.AgreementMail{}).Where("org_id = ? and id = ?", o.ID, m.ID).
			Updates(map[string]any{"status": store.MailSent, "sent_at": now, "error": ""}).Error; err != nil {
			return err
		}
		if kind == "" {
			return nil
		}
		if _, err := store.LockAgreement(tx, o.ID, ag.ID); err != nil {
			return err
		}
		rid := r.ID
		_, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: o.ID, AgreementID: ag.ID, Round: ag.Round, At: now, Kind: kind, RecipientID: &rid, Detail: event})
		return err
	})
}

// FromName is whose signing mail is: the organisation's, sent by Prospector.
func FromName(org, lang string) string { return say.Errorf("%s via Prospector", org).In(lang) }

// CodeMail is the mail carrying a code a signer asked for, in lang.
func CodeMail(ag store.Agreement, to, code, lang string) mailer.Message {
	return mailer.Message{To: to, FromName: FromName(ag.SentOrg, lang), Subject: say.Errorf("Your code to sign %[1]s: %[2]s", ag.Name, code).In(lang),
		Body: say.Errorf("Your code to sign %[1]s, from %[2]s, is:\n\n%[3]s\n\nIt lasts ten minutes. If you didn't ask for it, you can ignore this mail.\n",
			ag.Name, ag.SentOrg, code).In(lang)}
}

// mailQuote is a sender's own words set apart in a plain-text mail.
func mailQuote(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}
