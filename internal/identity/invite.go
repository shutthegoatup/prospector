package identity

import (
	"context"
	"errors"
	"log"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// sendReset mails a link to choose a new password, in the language its owner chose, or
// else in that of whoever asked for it, who is most likely the one who reads it.
func (a *Auth) sendReset(ctx context.Context, email, lang string) {
	u, err := a.Store.UserByEmail(ctx, email)
	if err != nil {
		return
	}
	if u.Language != "" {
		lang = u.Language
	}
	token, err := a.Store.ResetToken(ctx, u.ID)
	if err != nil {
		if !errors.Is(err, ErrTooSoon) {
			log.Print("password reset: ", err)
		}
		return
	}
	err = a.App.Deliver(ctx, *a.App.SiteMail(), mailer.Message{To: u.Email, Subject: say.New("Reset your Prospector password").In(lang),
		Body: say.Errorf("Someone asked to reset the password for this address at %s.\n\n"+
			"Choose a new one here, within the hour:\n%s\n\n"+
			"If that wasn't you, ignore this email: your password stays as it is.\n", a.Base, a.Base+"/reset/"+token).In(lang)})
	if err != nil {
		log.Print("password reset: ", err)
	}
}

// invite emails a new member a link to choose their password. It reports false when
// there is no way to send one, and then the first password is shown instead.
//
// The organisation's own server carries it only for an account this request created.
// Whoever runs that server reads the link, and for an account that was already here
// the link would hand them someone else's account.
func (a *Auth) invite(ctx context.Context, q *request.Req, u *store.User, created bool) (bool, error) {
	via, err := a.App.SiteMail(), error(nil)
	if created {
		via, err = a.App.MailFor(ctx, q.Org.ID)
	}
	if a.Base == "" || (via == nil && err == nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	token, err := a.Store.InviteToken(ctx, u.ID)
	if err != nil {
		return false, err
	}
	// Not the language of whoever added them, who may read another.
	lang := u.Language
	if lang == "" {
		lang = q.Org.Settings.WithDefaults().CustomerLanguage
	}
	err = a.App.Deliver(ctx, *via, mailer.Message{To: u.Email, Subject: say.Errorf("%s added you to %s on Prospector", q.Actor(), q.Org.Name).In(lang),
		Body: say.Errorf("%s added you to %s on Prospector, at %s.\n\n"+
			"Choose your password here, within 7 days:\n%s\n\n"+
			"Then sign in with %s.\n", q.Actor(), q.Org.Name, a.Base, a.Base+"/reset/"+token, u.Email).In(lang)})
	if err != nil {
		// Nothing was sent, so the wait before another try doesn't apply.
		if err := a.Store.DropInvites(ctx, u.ID); err != nil {
			log.Printf("user %d: unsent invite not dropped: %v", u.ID, err)
		}
	}
	return err == nil, err
}

type memberIn struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
}

// addMember puts someone on the team, making them an account if they have none, and
// says how they get in.
func (a *Auth) addMember(ctx context.Context, q *request.Req, in memberIn) (string, error) {
	if in.Role != "owner" && in.Role != "member" {
		in.Role = "member"
	}
	u, err := a.Store.UserByEmail(ctx, in.Email)
	password := ""
	if err != nil {
		if err := a.Store.CanAddMember(ctx, q.Org.ID); err != nil {
			return "", err
		}
		password = store.RandomToken(12)
		u, err = a.Store.InviteUser(ctx, in.Email, in.Name, password)
	}
	if err == nil {
		err = a.Store.AddMember(ctx, q.Org.ID, u.ID, in.Role, u.Name, q.Actor())
	}
	if err != nil {
		return "", err
	}
	msg := u.Email + " added to " + q.Org.Name + "."
	// Someone who never chose a password is sent the link again, so a lost one isn't the end.
	if password != "" || u.MustChangePassword {
		sent, err := a.invite(ctx, q, u, password != "")
		if sent {
			return msg + " They've been emailed a link to choose their password; it lasts 7 days.", nil
		}
		if errors.Is(err, ErrTooSoon) {
			msg += " They were emailed a link to choose their password a moment ago, so no other was sent."
		} else if err != nil {
			msg += " The invitation couldn't be emailed (" + err.Error() + ")."
		}
	} else if !u.HasPassword() {
		msg += " They have no password: they sign in through a provider, so they can open this organisation only by one it accepts."
	}
	if password != "" {
		msg += " Their first password, shown once: " + password + " (they choose their own when they first sign in)"
	}
	return msg, nil
}
