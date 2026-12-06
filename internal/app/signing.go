package app

import (
	"context"
	"net/http"

	"github.com/shutthegoatup/prospector/api/signer"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/ratelimit"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// CanSendAgreements is why this server can't send an organisation's agreements for signature.
func (a *App) CanSendAgreements(_ *store.Org) error { return signing.CanSend(a.mail, a.secureBase()) }

// signerRate is how often one address may open links and ask for codes.
var signerRate = ratelimit.Limit{PerSecond: 0.5, Burst: 20}

func (a *App) routeSigning(mux *http.ServeMux) {
	s := signing.SignerAPI{Store: &a.s.AgreementStore, App: a,
		Limit: func(w http.ResponseWriter, r *http.Request, who string) bool { return a.limited(w, r, who, signerRate) }}
	strict := signer.NewStrictHandlerWithOptions(s, nil, signer.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			request.WriteProblem(w, r, http.StatusBadRequest, say.New(err.Error()))
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) { signing.SignerFail(w, r, err, apiFail) },
	})
	var router signer.ServeMux = mux
	if watchSigner != nil {
		router = watchSigner(mux)
	}
	signer.HandlerWithOptions(strict, signer.StdHTTPServerOptions{
		BaseRouter:  router,
		Middlewares: []signer.MiddlewareFunc{s.Session},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			request.WriteProblem(w, r, http.StatusBadRequest, say.New(err.Error()))
		},
	})
	mux.HandleFunc("GET /s/{$}", a.signerPage)
	mux.HandleFunc("GET /s/{token}", a.signerPage)
}

// watchSigner, when set, wraps the router the signing operations go on, as watchAPI
// does the organisation's.
var watchSigner func(*http.ServeMux) signer.ServeMux

// signerShown is the signing page as the shell carries it: the link to open, if the
// address had one.
type signerShown struct {
	Page  string `json:"page"`
	Token string `json:"token,omitempty"`
}

// signerPage serves the shell for a mailed link, in the language the organisation that
// sent it speaks to its customers, unless one is picked. Opening the link is the page's
// to do, on a press: mail scanners follow links, and serving it changes nothing. The
// page draws pdf.js, so it has its policy.
func (a *App) signerPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if o, err := a.s.LinkOrg(token); err == nil {
		r = request.Outsider(r, o.Settings.WithDefaults().CustomerLanguage)
	} else if c, err := r.Cookie(signing.SignerCookie); err == nil {
		if g, err := a.s.SigningBySession(c.Value); err == nil {
			r = request.Outsider(r, g.Org.Settings.WithDefaults().CustomerLanguage)
		}
	}
	request.OutsiderHeaders(w)
	w.Header().Set("Content-Security-Policy", pdfPolicy)
	writeShell(w, request.PickLanguage(w, r, a.Secure(r)), http.StatusOK, signerShown{Page: "sign", Token: token}, "This page needs a browser with JavaScript.\n")
}

// signingWorker is the one that sends agreements' mail and seals them, once serve has
// made it, else one for tests to run rounds with.
func (a *App) signingWorker() *signing.Worker {
	if a.signer != nil {
		return a.signer
	}
	return &signing.Worker{Store: &a.s.AgreementStore, Mail: a.mail, Base: a.base,
		Send: func(ctx context.Context, via mailer.Server, m mailer.Message) error { return a.Deliver(ctx, via, m) }}
}
