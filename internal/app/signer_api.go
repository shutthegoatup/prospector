package app

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/api/signer"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// The signing API is served from its own spec (api/signer): no key or member session
// reaches it, and everything after opening goes by the signer cookie alone.

const (
	signerCookie = "signer"
	// signerBodyLimit is the most a request to the signing API may carry: a link, a code,
	// a typed name, what a signer filled in, a reason.
	signerBodyLimit = 64 << 10
)

// signerRate is how often one address may open links and ask for codes.
var signerRate = rateLimit{0.5, 20}

// signerServer answers the signing API from the agreements' store, asking the app only
// for what is the server's: its mail, whether a request came over https, and a rate limit.
type signerServer struct {
	Store *signing.AgreementStore
	App   signerApp
	// Limit lets a request on under the caller's bucket who, or refuses it.
	Limit func(w http.ResponseWriter, r *http.Request, who string) bool
}

// signerApp is what the signing API asks of the app.
type signerApp interface {
	Secure(r *http.Request) bool
	SiteMail() *mailer.Server
	Deliver(ctx context.Context, via mailer.Server, m mailer.Message) error
}

var _ signer.StrictServerInterface = signerServer{}

// signingKey holds, for a request, the signing its cookie opened, if any.
type signingKey struct{}

type signerRequest struct {
	r     *http.Request
	token string
	g     *signing.Signing
}

// errSignerOut is a browser whose signing session is missing or has run out.
var errSignerOut = say.New("this browser has no signing session, or it has run out: open the link in the email again")

func (a *App) routeSigning(mux *http.ServeMux) {
	s := signerServer{Store: &a.s.AgreementStore, App: a,
		Limit: func(w http.ResponseWriter, r *http.Request, who string) bool { return a.limited(w, r, who, signerRate) }}
	strict := signer.NewStrictHandlerWithOptions(s, nil, signer.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			request.WriteProblem(w, r, http.StatusBadRequest, say.New(err.Error()))
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) { signerFail(w, r, err, apiFail) },
	})
	var router signer.ServeMux = mux
	if watchSigner != nil {
		router = watchSigner(mux)
	}
	signer.HandlerWithOptions(strict, signer.StdHTTPServerOptions{
		BaseRouter:  router,
		Middlewares: []signer.MiddlewareFunc{s.session},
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

// signerSession reads the signing a request's cookie opens, so its answers, errors
// included, are in the language the organisation that sent it speaks to its customers
// when the browser asks for none Prospector has. The link is in the page's address:
// nothing it opens sends it on as a Referer.
func (s signerServer) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		// Nobody signed in asks these: what anyone may send is small, and read no further.
		r.Body = http.MaxBytesReader(w, r.Body, signerBodyLimit)
		// Opening a link and asking for a code make rows and mail: each address gets a
		// few at once, then one now and then.
		if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/open") || strings.HasSuffix(r.URL.Path, "/code")) &&
			!s.Limit(w, r, "signer\x00"+request.ClientIP(r)) {
			return
		}
		sr := &signerRequest{r: r}
		if c, err := r.Cookie(signerCookie); err == nil {
			if g, err := s.Store.SigningBySession(c.Value); err == nil {
				sr.token, sr.g = c.Value, g
				r = request.Outsider(r, g.Org.Settings.WithDefaults().CustomerLanguage)
			}
		}
		sr.r = r
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), signingKey{}, sr)))
	})
}

func signerOf(ctx context.Context) *signerRequest { return ctx.Value(signingKey{}).(*signerRequest) }

// signing is the signing the request's cookie names.
func (s signerServer) signing(ctx context.Context) (*signing.Signing, string, error) {
	sr := signerOf(ctx)
	if sr.g == nil {
		return nil, "", errSignerOut
	}
	return sr.g, sr.token, nil
}

// proven is a session that has given its code back.
func (s signerServer) proven(ctx context.Context) (*signing.Signing, string, error) {
	g, token, err := s.signing(ctx)
	if err == nil && !g.Session.Proven {
		err = signing.ErrCodeFirst
	}
	return g, token, err
}

func signerFrom(ctx context.Context) signing.Who {
	r := signerOf(ctx).r
	return signing.Who{IP: request.ClientIP(r), Browser: request.Browser(r)}
}

// signerFail answers a signer with what went wrong: a typed problem where the page acts
// on it, else as otherwise tells any API caller.
func signerFail(w http.ResponseWriter, r *http.Request, err error, otherwise func(http.ResponseWriter, *http.Request, error)) {
	typedAs := func(status int, kind api.ProblemType, text *say.Text) { request.WriteTyped(w, r, status, kind, text) }
	switch {
	case errors.Is(err, errSignerOut):
		typedAs(http.StatusUnauthorized, api.ProblemTypeSignerOut, errSignerOut)
	case errors.Is(err, signing.ErrCodeFirst):
		typedAs(http.StatusForbidden, api.ProblemTypeCodeNeeded, signing.ErrCodeFirst)
	case errors.Is(err, signing.ErrNoSigning):
		typedAs(http.StatusGone, api.ProblemTypeLinkUsed, signing.ErrNoSigning)
	case errors.Is(err, signing.ErrCodeTooSoon):
		w.Header().Set("Retry-After", strconv.Itoa(int(signing.CodeGap/time.Second)))
		typedAs(http.StatusTooManyRequests, api.ProblemTypeThrottled, signing.ErrCodeTooSoon)
	case errors.Is(err, signing.ErrCodesToday):
		now := time.Now().UTC()
		tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		w.Header().Set("Retry-After", strconv.Itoa(int(tomorrow.Sub(now)/time.Second)+1))
		typedAs(http.StatusTooManyRequests, api.ProblemTypeThrottled, signing.ErrCodesToday)
	case errors.Is(err, signing.ErrCodeNotSent):
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
		request.WriteProblem(w, r, http.StatusBadGateway, signing.ErrCodeNotSent)
	default:
		otherwise(w, r, err)
	}
}

// view is what a session sees: before the code, only who is asking and what.
func (s signerServer) view(ctx context.Context, g *signing.Signing) (signer.Signing, error) {
	lang := request.LanguageOf(signerOf(ctx).r)
	out := signer.Signing{Org: g.Agreement.SentOrg, Agreement: g.Agreement.Name, SentTo: signing.Masked(g.Recipient.SentEmail), Proven: g.Session.Proven,
		State: stateOf(g), Consent: signing.ConsentText.In(lang), Signers: []signer.SigningSigner{}, Fields: []signer.SigningField{}}
	if !g.Session.Proven {
		return out, nil
	}
	out.Name, out.Message, out.Pages, out.ExpiresAt = g.Recipient.SentName, g.Agreement.Message, g.Agreement.PageCount, g.Agreement.ExpiresAt
	signers, fields, err := s.Store.SigningView(g)
	if err != nil {
		return out, err
	}
	for _, r := range signers {
		out.Signers = append(out.Signers, signer.SigningSigner{Name: r.SentName, Signed: r.Status == store.SignerSigned, You: r.ID == g.Recipient.ID, Position: r.Position})
	}
	for _, f := range fields {
		out.Fields = append(out.Fields, signer.SigningField{Id: f.ID, Page: f.Page, Kind: signer.SigningFieldKind(f.Kind), Label: f.Label, X: f.X, Y: f.Y, W: f.W, H: f.H})
	}
	return out, nil
}

// stateOf is where a signing stands, for the one it was sent to.
func stateOf(g *signing.Signing) signer.SigningState {
	a, r := g.Agreement, g.Recipient
	switch a.Status {
	case store.AgreementSent:
		if a.ExpiresAt != nil && time.Now().After(*a.ExpiresAt) {
			return signer.Expired
		}
		switch {
		case r.Role == signing.RecipientCopy:
			return signer.Copy
		case r.Status == store.SignerDue:
			return signer.Sign
		case r.Status == store.SignerWaiting:
			return signer.Waiting
		case r.Status == store.SignerSigned:
			return signer.Signed
		}
		return signer.Declined
	case store.AgreementSealing:
		return signer.Sealing
	case store.AgreementCompleted:
		return signer.Completed
	case store.AgreementDeclined:
		return signer.Declined
	case store.AgreementExpired:
		return signer.Expired
	}
	return signer.Voided
}

func (s signerServer) OpenSigning(ctx context.Context, in signer.OpenSigningRequestObject) (signer.OpenSigningResponseObject, error) {
	if in.Body == nil {
		return nil, signing.ErrNoSigning
	}
	sr := signerOf(ctx)
	token, g, err := s.Store.OpenSigning(strings.TrimSpace(in.Body.Link), sr.token)
	if err != nil {
		return nil, err
	}
	sr.r = request.Outsider(sr.r, g.Org.Settings.WithDefaults().CustomerLanguage)
	out, err := s.view(ctx, g)
	if err != nil {
		return nil, err
	}
	// Strict: the session is only ever sent with the signing API's own requests.
	cookie := &http.Cookie{Name: signerCookie, Value: token, Path: "/s/", HttpOnly: true, Secure: s.App.Secure(sr.r),
		SameSite: http.SameSiteStrictMode, MaxAge: int(signing.SessionProven / time.Second)}
	return signer.OpenSigning200JSONResponse{Body: out, Headers: signer.OpenSigning200ResponseHeaders{SetCookie: cookie.String()}}, nil
}

func (s signerServer) GetSigning(ctx context.Context, _ signer.GetSigningRequestObject) (signer.GetSigningResponseObject, error) {
	g, _, err := s.signing(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.GetSigning200JSONResponse(out), err
}

func (s signerServer) SendSigningCode(ctx context.Context, _ signer.SendSigningCodeRequestObject) (signer.SendSigningCodeResponseObject, error) {
	g, token, err := s.signing(ctx)
	if err != nil {
		return nil, err
	}
	// Through this server's own mail server, never the organisation's: a code that went
	// through the sender's mail could be read there, and used to sign as the signer.
	if s.App.SiteMail() == nil {
		return nil, signing.ErrCodeNotSent
	}
	// As the link's own mail is: someone put on the never-contact list since is sent nothing.
	if g.Recipient.Erased || g.Org.Settings.Listed(g.Recipient.SentEmail, "") != nil {
		return nil, signing.ErrCodeNotSent
	}
	lang := request.LanguageOf(signerOf(ctx).r)
	who := signerFrom(ctx)
	_, err = s.Store.SigningCode(g, token, who.IP, who.Browser, func(to, code string) error {
		return s.App.Deliver(ctx, *s.App.SiteMail(), signing.CodeMail(g.Agreement, to, code, lang))
	})
	if err != nil {
		return nil, err
	}
	return signer.SendSigningCode200JSONResponse{SentTo: signing.Masked(g.Recipient.SentEmail)}, nil
}

func (s signerServer) CheckSigningCode(ctx context.Context, in signer.CheckSigningCodeRequestObject) (signer.CheckSigningCodeResponseObject, error) {
	g, token, err := s.signing(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil {
		return nil, say.New("send the code")
	}
	who := signerFrom(ctx)
	if err := s.Store.ProveSigning(g, token, in.Body.Code, who.IP, who.Browser); err != nil {
		return nil, err
	}
	if g, err = s.Store.SigningBySession(token); err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.CheckSigningCode200JSONResponse(out), err
}

func (s signerServer) GetSigningDocument(ctx context.Context, _ signer.GetSigningDocumentRequestObject) (signer.GetSigningDocumentResponseObject, error) {
	g, _, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	_, data, err := s.Store.SignerDocument(g, signerFrom(ctx))
	if err != nil {
		return nil, err
	}
	return signer.GetSigningDocument200ApplicationpdfResponse{Body: bytes.NewReader(data), ContentLength: int64(len(data))}, nil
}

func (s signerServer) GetSealedDocument(ctx context.Context, _ signer.GetSealedDocumentRequestObject) (signer.GetSealedDocumentResponseObject, error) {
	g, _, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	if g.Agreement.Status != store.AgreementCompleted {
		return nil, signing.ErrNotSent
	}
	ag, data, err := s.Store.SealedDocument(g.Org.ID, g.Agreement.ID)
	if err != nil {
		return nil, err
	}
	return signer.GetSealedDocument200ApplicationpdfResponse{Body: bytes.NewReader(data), ContentLength: int64(len(data)),
		Headers: signer.GetSealedDocument200ResponseHeaders{ContentDisposition: signing.SealedName(ag)}}, nil
}

func (s signerServer) SignAgreement(ctx context.Context, in signer.SignAgreementRequestObject) (signer.SignAgreementResponseObject, error) {
	g, token, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil {
		return nil, say.New(`send {"typed_name": …, "consent": true}`)
	}
	values := map[int64]string{}
	for _, v := range in.Body.Values {
		values[v.Field] = v.Value
	}
	if _, err := s.Store.SignerSigns(g, signing.SignIn{Typed: in.Body.TypedName, Consent: in.Body.Consent, Values: values}, signerFrom(ctx)); err != nil {
		return nil, err
	}
	if g, err = s.Store.SigningBySession(token); err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.SignAgreement200JSONResponse(out), err
}

func (s signerServer) DeclineAgreement(ctx context.Context, in signer.DeclineAgreementRequestObject) (signer.DeclineAgreementResponseObject, error) {
	g, token, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	reason := ""
	if in.Body != nil {
		reason = in.Body.Reason
	}
	if _, err := s.Store.SignerDeclines(g, reason, signerFrom(ctx)); err != nil {
		return nil, err
	}
	if g, err = s.Store.SigningBySession(token); err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.DeclineAgreement200JSONResponse(out), err
}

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
	} else if c, err := r.Cookie(signerCookie); err == nil {
		if g, err := a.s.SigningBySession(c.Value); err == nil {
			r = request.Outsider(r, g.Org.Settings.WithDefaults().CustomerLanguage)
		}
	}
	customerHeaders(w)
	w.Header().Set("Content-Security-Policy", pdfPolicy)
	writeShell(w, a.pickLanguage(w, r), http.StatusOK, signerShown{Page: "sign", Token: token}, "This page needs a browser with JavaScript.\n")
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
