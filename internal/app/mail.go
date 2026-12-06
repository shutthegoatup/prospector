package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// mailSlots bounds the sends running at once; a request past that is dropped rather
// than queued, so a flood of them can't pile up.
var mailSlots = make(chan struct{}, 4)

func (a *App) Background(f func()) {
	if a.later != nil {
		a.later(f)
		return
	}
	select {
	case mailSlots <- struct{}{}:
		a.sending.Go(func() {
			defer func() { <-mailSlots }()
			f()
		})
	default:
		log.Print("mail is backed up: a password reset wasn't sent")
	}
}

// mailOn is whether the app can email a link back to itself: it needs a server, and
// PROSPECTOR_URL, because a link is never built from what a request claims its host is.
func (a *App) MailOn() bool { return a.mail != nil && a.base != "" }

func (a *App) Deliver(ctx context.Context, via mailer.Server, m mailer.Message) error {
	if a.send != nil {
		return a.send(ctx, via, m)
	}
	return mailer.Send(ctx, via, m)
}

// MailFor is the organisation's own server when it has one, else the app's, else nil.
func (a *App) MailFor(ctx context.Context, org int64) (*mailer.Server, error) {
	m, err := a.s.OrgMail(ctx, org)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return a.mail, nil
	}
	if err != nil {
		return nil, err
	}
	via := &mailer.Server{Host: m.Host, Port: m.Port, Username: m.Username, From: m.Sender}
	if m.Password != "" {
		if via.Password, err = a.s.Keyring.Open(m.Password); err != nil {
			return nil, fmt.Errorf("this organisation's mail password can't be read: %w", err)
		}
	}
	return via, nil
}

// MailView is what Settings shows of an organisation's server: never the password.
type MailView struct {
	Host, Username, Sender string
	Port                   int
	HasPassword            bool
	// SiteMail is whether the app has a server of its own to fall back to.
	SiteMail bool
}

func (a *App) mailView(ctx context.Context, org int64) MailView {
	v := MailView{Port: 587, SiteMail: a.MailOn()}
	if m, err := a.s.OrgMail(ctx, org); err == nil {
		v.Host, v.Port, v.Username, v.Sender, v.HasPassword = m.Host, m.Port, m.Username, m.Sender, m.Password != ""
	}
	return v
}

type mailIn struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	Sender   string `json:"sender"`
}

// saveMail keeps an organisation's own mail server, or drops it for an empty host.
func (a *App) saveMail(ctx context.Context, org int64, in mailIn, actor string) (cleared bool, err error) {
	in.Host = strings.TrimSpace(in.Host)
	if in.Host == "" {
		return true, a.s.DeleteOrgMail(ctx, org, actor)
	}
	m := &store.OrgMail{OrgID: org, Host: in.Host, Port: in.Port, Username: strings.TrimSpace(in.Username), Sender: strings.TrimSpace(in.Sender)}
	err = (mailer.Server{Host: m.Host, Port: m.Port, From: m.Sender}).Check()
	// Only the operator may name this machine, where any port and no TLS are allowed.
	if err == nil && mailer.Loopback(m.Host) {
		err = say.New("an organisation's mail server can't be this machine")
	}
	if err != nil {
		return false, err
	}
	// An empty password field means the one already saved, which is never sent back.
	if old, err := a.s.OrgMail(ctx, org); err == nil && in.Password == "" && old.Host == m.Host && old.Username == m.Username {
		m.Password = old.Password
	} else if in.Password != "" {
		if a.s.Keyring == nil {
			return false, say.New("this server has no secret key, so it can't keep a mail password safely: ask whoever runs it")
		}
		if m.Password, err = a.s.Keyring.Seal(in.Password); err != nil {
			return false, err
		}
	}
	return false, a.s.SaveOrgMail(ctx, org, m, actor)
}

func (a *App) testMail(ctx context.Context, q *request.Req) (string, error) {
	via, err := a.MailFor(ctx, q.Org.ID)
	if err == nil && via == nil {
		err = say.New("there is no mail server to test: save one first")
	}
	if err != nil {
		return "", err
	}
	// It goes to whoever asked for it, so it is in the language they asked in.
	lang := request.LanguageOf(request.RequestFrom(ctx))
	err = a.Deliver(ctx, *via, mailer.Message{To: q.User.Email, Subject: say.Errorf("Prospector can send mail for %s", q.Org.Name).In(lang),
		Body: say.Errorf("This is the test %s asked for in Settings.\n\nIt was sent through %s as %s.\n", q.Actor(), via.Host, via.From).In(lang)})
	if err != nil {
		return "", store.NotSent{Err: err}
	}
	return say.Errorf("Sent to %s through %s.", q.User.Email, via.Host).In(lang), nil
}

// SiteMail is the app's own mail server, for password resets and invitations; nil is none.
func (a *App) SiteMail() *mailer.Server { return a.mail }
