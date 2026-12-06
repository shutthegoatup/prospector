package onboarding

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// A customer's page shows someone outside the organisation the onboarding steps that
// are theirs. They have no account: a member invites a contact, who is mailed a link.
// The link opens the page in one browser, once; another browser needs a link of its own,
// mailed to the same address. Nothing about who they may see comes from their request:
// the link or the browser's cookie names a grant, and the grant names one onboarding.

const (
	customerCookie = "customer"
)

// CustomerPages are a customer's pages and the mail that opens them.
type CustomerPages struct {
	Store *CustomerStore
	App   CustomerApp
	// Base is PROSPECTOR_URL, which a link is built on.
	Base string
	// Render draws a page, which is the app's shell.
	Render func(w http.ResponseWriter, r *http.Request, code int, v CustomerView)
}

// CustomerApp is what a customer's pages ask of the app.
type CustomerApp interface {
	MailFor(ctx context.Context, org int64) (*mailer.Server, error)
	Deliver(ctx context.Context, via mailer.Server, m mailer.Message) error
	Secure(r *http.Request) bool
	Background(f func())
}

// MailOn is whether a link can be mailed for this organisation: it needs a mail
// server, its own or the app's, and PROSPECTOR_URL, because a link is never built from
// what a request claims its host is.
func (p CustomerPages) MailOn(ctx context.Context, org int64) bool {
	via, err := p.App.MailFor(ctx, org)
	return err == nil && via != nil && p.Base != ""
}

func (p CustomerPages) LinkMail(ctx context.Context, org *store.Org, to, token string) error {
	via, err := p.App.MailFor(ctx, org.ID)
	if err != nil {
		return err
	}
	if via == nil || p.Base == "" {
		return ErrNoCustomerMail
	}
	lang := org.Settings.WithDefaults().CustomerLanguage
	return p.App.Deliver(ctx, *via, mailer.Message{To: to, Subject: say.Errorf("%s: your onboarding steps", org.Name).In(lang),
		Body: say.Errorf("%[1]s has a page showing the steps that are yours while they set you up.\n\n"+
			"Open it here:\n%[2]s\n\n"+
			"The link works once, within 7 days, and opens the page in the browser you use it in. "+
			"To open it somewhere else, use the link again and ask for a fresh one: it is sent to this address.\n\n"+
			"If you weren't expecting this, ignore it: nothing happens unless the link is opened.\n", org.Name, p.Base+"/c/"+token).In(lang)})
}

// CustomerView is what a customer's page shows. It holds no teammate's name and no
// step that isn't the customer's.
type CustomerView struct {
	// Token is the link being opened, on the pages that ask for it to be confirmed.
	Token string
	// State is which page this is: "open", "again", "sent", "none" or "steps".
	State string
	Org   string
	Email string
	Steps []store.OnboardingStep
	Day   string
	// Lang is the organisation's language for its customers, for a browser that asks
	// for none Prospector has.
	Lang string
}

// LinkPage shows what a mailed link offers, and changes nothing: mail scanners
// and previews follow links, so opening it takes a press of the button.
func (p CustomerPages) LinkPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	acc, err := p.Store.CustomerByToken(r.Context(), "link", token)
	if err != nil {
		p.Render(w, r, http.StatusNotFound, CustomerView{State: "none"})
		return
	}
	state := "again"
	if acc.Link.Opens() {
		state = "open"
	}
	p.Render(w, r, http.StatusOK, CustomerView{State: state, Token: token, Org: acc.Org.Name, Lang: acc.Org.Settings.CustomerLanguage})
}

func (p CustomerPages) Open(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	acc, err := p.Store.CustomerByToken(r.Context(), "link", token)
	if err != nil {
		p.Render(w, r, http.StatusNotFound, CustomerView{State: "none"})
		return
	}
	session, err := p.Store.RedeemCustomerLink(r.Context(), acc.Grant.OrgID, acc, token)
	if err != nil {
		p.Render(w, r, http.StatusOK, CustomerView{State: "again", Token: token, Org: acc.Org.Name, Lang: acc.Org.Settings.CustomerLanguage})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: customerCookie, Value: session, Path: "/c", HttpOnly: true, Secure: p.App.Secure(r),
		SameSite: http.SameSiteLaxMode, Expires: time.Now().Add(CustomerSessionLife)})
	request.OutsiderHeaders(w)
	http.Redirect(w, r, "/c", http.StatusSeeOther)
}

// Again mails a fresh link to the address the old one was sent to, and says
// the same thing whether or not it did: the page can't be used to learn whether a link
// was ever real, nor to reach any address but the invited one.
func (p CustomerPages) Again(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if acc, err := p.Store.CustomerByToken(r.Context(), "link", token); err == nil && p.MailOn(r.Context(), acc.Org.ID) {
		if fresh, err := p.Store.FreshCustomerLink(r.Context(), acc.Org.ID, acc.Grant.ID); err == nil {
			org, to := acc.Org, store.Deref(acc.Contact.Email)
			// Sent after the answer, so the request ending mustn't stop it.
			detached := context.WithoutCancel(r.Context())
			p.App.Background(func() {
				ctx, cancel := context.WithTimeout(detached, mailer.SendLimit)
				defer cancel()
				if err := p.LinkMail(ctx, &org, to, fresh); err != nil {
					// Nothing was sent, so the wait before another try doesn't apply.
					p.Store.DropCustomerLink(detached, fresh)
					log.Printf("a customer's link wasn't sent: %v", err)
				}
			})
		}
	}
	// Not in the organisation's language: that would tell a real link from a made-up one.
	p.Render(w, r, http.StatusOK, CustomerView{State: "sent"})
}

func (p CustomerPages) session(r *http.Request) (*CustomerAccess, string) {
	c, err := r.Cookie(customerCookie)
	if err != nil {
		return nil, ""
	}
	acc, err := p.Store.CustomerByToken(r.Context(), "session", c.Value)
	if err != nil {
		return nil, ""
	}
	return acc, c.Value
}

func (p CustomerPages) Page(w http.ResponseWriter, r *http.Request) {
	acc, _ := p.session(r)
	if acc == nil {
		p.Render(w, r, http.StatusOK, CustomerView{State: "none"})
		return
	}
	steps, err := p.Store.CustomerSteps(r.Context(), acc.Grant.OrgID, acc)
	if err != nil {
		http.Error(w, "the page couldn't be read", http.StatusInternalServerError)
		return
	}
	v := CustomerView{State: "steps", Org: acc.Org.Name, Email: store.Deref(acc.Contact.Email), Steps: steps, Day: store.Today(), Lang: acc.Org.Settings.CustomerLanguage}
	p.Render(w, r, http.StatusOK, v)
}

func (p CustomerPages) Leave(w http.ResponseWriter, r *http.Request) {
	if _, token := p.session(r); token != "" {
		if err := p.Store.EndCustomerSession(r.Context(), token); err != nil {
			log.Print(err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: customerCookie, Value: "", Path: "/c", HttpOnly: true, Secure: p.App.Secure(r), MaxAge: -1})
	request.OutsiderHeaders(w)
	http.Redirect(w, r, "/c", http.StatusSeeOther)
}

// Controls fills in, for the members' pages, who has been let see each
// onboarding and who at its company could be: anyone picked, with an email address.
func (p CustomerPages) Controls(ctx context.Context, org int64, rows []OnboardingRow) error {
	if len(rows) == 0 {
		return nil
	}
	invites, err := p.Store.CustomerInvites(ctx, org)
	if err != nil {
		return err
	}
	var companies []int64
	for _, r := range rows {
		companies = append(companies, r.CompanyID)
	}
	people, err := p.Store.Mailable(ctx, org, companies)
	if err != nil {
		return err
	}
	MailOn := p.MailOn(ctx, org)
	for i := range rows {
		rows[i].Invites, rows[i].MailOn = invites[rows[i].ID], MailOn
		for _, p := range people {
			if p.CompanyID != nil && *p.CompanyID == rows[i].CompanyID {
				rows[i].Invitable = append(rows[i].Invitable, p)
			}
		}
	}
	return nil
}

func (p CustomerPages) Step(done bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request.OutsiderHeaders(w)
		acc, _ := p.session(r)
		if acc != nil {
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err := p.Store.CustomerSetStep(r.Context(), acc.Grant.OrgID, acc, id, done); err != nil && !errors.Is(err, ErrNoCustomer) {
				log.Print(err)
				http.Error(w, "that couldn't be saved", http.StatusInternalServerError)
				return
			}
		}
		// The same answer whether or not anything changed: the page shows what is so.
		http.Redirect(w, r, "/c", http.StatusSeeOther)
	}
}
