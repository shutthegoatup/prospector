package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/onboarding"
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

// customerPages are a customer's pages and the mail that opens them.
type customerPages struct {
	Store *onboarding.CustomerStore
	App   customerApp
	// Base is PROSPECTOR_URL, which a link is built on.
	Base string
	// Render draws a page, which is the app's shell.
	Render func(w http.ResponseWriter, r *http.Request, code int, v CustomerView)
}

// customerApp is what a customer's pages ask of the app.
type customerApp interface {
	MailFor(org int64) (*mailer.Server, error)
	Deliver(ctx context.Context, via mailer.Server, m mailer.Message) error
	Secure(r *http.Request) bool
	Background(f func())
}

func (a *App) customers() customerPages {
	return customerPages{Store: &a.s.CustomerStore, App: a, Base: a.base, Render: a.customerRender}
}

// CustomerMailOn is whether a link can be mailed for this organisation.
func (a *App) CustomerMailOn(org int64) bool { return a.customers().mailOn(org) }

func (a *App) CustomerLinkMail(ctx context.Context, org *store.Org, to, token string) error {
	return a.customers().linkMail(ctx, org, to, token)
}

// CustomerControls fills in who has been let see each onboarding and who could be.
func (a *App) CustomerControls(org int64, rows []onboarding.OnboardingRow) error {
	return a.customers().controls(org, rows)
}

// mailOn is whether a link can be mailed for this organisation: it needs a mail
// server, its own or the app's, and PROSPECTOR_URL, because a link is never built from
// what a request claims its host is.
func (p customerPages) mailOn(org int64) bool {
	via, err := p.App.MailFor(org)
	return err == nil && via != nil && p.Base != ""
}

func (p customerPages) linkMail(ctx context.Context, org *store.Org, to, token string) error {
	via, err := p.App.MailFor(org.ID)
	if err != nil {
		return err
	}
	if via == nil || p.Base == "" {
		return onboarding.ErrNoCustomerMail
	}
	lang := org.Settings.WithDefaults().CustomerLanguage
	return p.App.Deliver(ctx, *via, mailer.Message{To: to, Subject: say.Errorf("%s: your onboarding steps", org.Name).In(lang),
		Body: say.Errorf("%[1]s has a page showing the steps that are yours while they set you up.\n\n"+
			"Open it here:\n%[2]s\n\n"+
			"The link works once, within 7 days, and opens the page in the browser you use it in. "+
			"To open it somewhere else, use the link again and ask for a fresh one: it is sent to this address.\n\n"+
			"If you weren't expecting this, ignore it: nothing happens unless the link is opened.\n", org.Name, p.Base+"/c/"+token).In(lang)})
}

// customerHeaders are for every page an outsider opens: a link in the address mustn't
// travel to another site in a Referer, and none of it belongs in a search index.
func customerHeaders(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("content-type", "text/html; charset=utf-8")
}

func (a *App) customerRender(w http.ResponseWriter, r *http.Request, code int, v CustomerView) {
	customerHeaders(w)
	shown := customerShown{Page: "customer", State: v.State, Token: v.Token, Org: v.Org, Email: v.Email, Day: v.Day, Steps: []customerStepShown{}}
	for _, st := range v.Steps {
		shown.Steps = append(shown.Steps, customerStepShown{st.ID, st.Name, st.Due, st.DoneOn, st.DoneBy == onboarding.CustomerActor})
	}
	writeShell(w, request.LanguageFor(r, v.Lang), code, shown, "This page needs a browser with JavaScript.\n")
}

// customerShown is CustomerView as the page gets it. A step says only whether the
// customer marked it, never which member did.
type customerShown struct {
	Page  string              `json:"page"`
	State string              `json:"state"`
	Token string              `json:"token,omitempty"`
	Org   string              `json:"org,omitempty"`
	Email string              `json:"email,omitempty"`
	Day   string              `json:"day,omitempty"`
	Steps []customerStepShown `json:"steps"`
}

type customerStepShown struct {
	ID     int64   `json:"id"`
	Name   string  `json:"name"`
	Due    *string `json:"due"`
	DoneOn *string `json:"done_on"`
	Mine   bool    `json:"mine"`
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

// customerLinkPage shows what a mailed link offers, and changes nothing: mail scanners
// and previews follow links, so opening it takes a press of the button.
func (p customerPages) customerLinkPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	acc, err := p.Store.CustomerByToken("link", token)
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

func (p customerPages) customerOpen(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	acc, err := p.Store.CustomerByToken("link", token)
	if err != nil {
		p.Render(w, r, http.StatusNotFound, CustomerView{State: "none"})
		return
	}
	session, err := p.Store.RedeemCustomerLink(acc.Grant.OrgID, acc, token)
	if err != nil {
		p.Render(w, r, http.StatusOK, CustomerView{State: "again", Token: token, Org: acc.Org.Name, Lang: acc.Org.Settings.CustomerLanguage})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: customerCookie, Value: session, Path: "/c", HttpOnly: true, Secure: p.App.Secure(r),
		SameSite: http.SameSiteLaxMode, Expires: time.Now().Add(onboarding.CustomerSessionLife)})
	customerHeaders(w)
	http.Redirect(w, r, "/c", http.StatusSeeOther)
}

// customerAgain mails a fresh link to the address the old one was sent to, and says
// the same thing whether or not it did: the page can't be used to learn whether a link
// was ever real, nor to reach any address but the invited one.
func (p customerPages) customerAgain(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if acc, err := p.Store.CustomerByToken("link", token); err == nil && p.mailOn(acc.Org.ID) {
		if fresh, err := p.Store.FreshCustomerLink(acc.Org.ID, acc.Grant.ID); err == nil {
			org, to := acc.Org, store.Deref(acc.Contact.Email)
			p.App.Background(func() {
				ctx, cancel := context.WithTimeout(context.Background(), mailer.SendLimit)
				defer cancel()
				if err := p.linkMail(ctx, &org, to, fresh); err != nil {
					// Nothing was sent, so the wait before another try doesn't apply.
					p.Store.DropCustomerLink(fresh)
					log.Printf("a customer's link wasn't sent: %v", err)
				}
			})
		}
	}
	// Not in the organisation's language: that would tell a real link from a made-up one.
	p.Render(w, r, http.StatusOK, CustomerView{State: "sent"})
}

func (p customerPages) customerSession(r *http.Request) (*onboarding.CustomerAccess, string) {
	c, err := r.Cookie(customerCookie)
	if err != nil {
		return nil, ""
	}
	acc, err := p.Store.CustomerByToken("session", c.Value)
	if err != nil {
		return nil, ""
	}
	return acc, c.Value
}

func (p customerPages) customerPage(w http.ResponseWriter, r *http.Request) {
	acc, _ := p.customerSession(r)
	if acc == nil {
		p.Render(w, r, http.StatusOK, CustomerView{State: "none"})
		return
	}
	steps, err := p.Store.CustomerSteps(acc.Grant.OrgID, acc)
	if err != nil {
		http.Error(w, "the page couldn't be read", http.StatusInternalServerError)
		return
	}
	v := CustomerView{State: "steps", Org: acc.Org.Name, Email: store.Deref(acc.Contact.Email), Steps: steps, Day: store.Today(), Lang: acc.Org.Settings.CustomerLanguage}
	p.Render(w, r, http.StatusOK, v)
}

func (p customerPages) customerLeave(w http.ResponseWriter, r *http.Request) {
	if _, token := p.customerSession(r); token != "" {
		if err := p.Store.EndCustomerSession(token); err != nil {
			log.Print(err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: customerCookie, Value: "", Path: "/c", HttpOnly: true, Secure: p.App.Secure(r), MaxAge: -1})
	customerHeaders(w)
	http.Redirect(w, r, "/c", http.StatusSeeOther)
}

// controls fills in, for the members' pages, who has been let see each
// onboarding and who at its company could be: anyone picked, with an email address.
func (p customerPages) controls(org int64, rows []onboarding.OnboardingRow) error {
	if len(rows) == 0 {
		return nil
	}
	invites, err := p.Store.CustomerInvites(org)
	if err != nil {
		return err
	}
	var companies []int64
	for _, r := range rows {
		companies = append(companies, r.CompanyID)
	}
	people, err := p.Store.Mailable(org, companies)
	if err != nil {
		return err
	}
	mailOn := p.mailOn(org)
	for i := range rows {
		rows[i].Invites, rows[i].MailOn = invites[rows[i].ID], mailOn
		for _, p := range people {
			if p.CompanyID != nil && *p.CompanyID == rows[i].CompanyID {
				rows[i].Invitable = append(rows[i].Invitable, p)
			}
		}
	}
	return nil
}

func (p customerPages) customerStep(done bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		customerHeaders(w)
		acc, _ := p.customerSession(r)
		if acc != nil {
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err := p.Store.CustomerSetStep(acc.Grant.OrgID, acc, id, done); err != nil && !errors.Is(err, onboarding.ErrNoCustomer) {
				log.Print(err)
				http.Error(w, "that couldn't be saved", http.StatusInternalServerError)
				return
			}
		}
		// The same answer whether or not anything changed: the page shows what is so.
		http.Redirect(w, r, "/c", http.StatusSeeOther)
	}
}
