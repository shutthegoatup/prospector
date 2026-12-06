package app

import (
	"context"
	"net/http"

	"github.com/shutthegoatup/prospector/internal/onboarding"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
)

func (a *App) customers() onboarding.CustomerPages {
	return onboarding.CustomerPages{Store: &a.s.CustomerStore, App: a, Base: a.base, Render: a.customerRender}
}

// CustomerMailOn is whether a link can be mailed for this organisation.
func (a *App) CustomerMailOn(org int64) bool { return a.customers().MailOn(org) }

func (a *App) CustomerLinkMail(ctx context.Context, org *store.Org, to, token string) error {
	return a.customers().LinkMail(ctx, org, to, token)
}

// CustomerControls fills in who has been let see each onboarding and who could be.
func (a *App) CustomerControls(org int64, rows []onboarding.OnboardingRow) error {
	return a.customers().Controls(org, rows)
}

func (a *App) customerRender(w http.ResponseWriter, r *http.Request, code int, v onboarding.CustomerView) {
	request.OutsiderHeaders(w)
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
