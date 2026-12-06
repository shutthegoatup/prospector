package signing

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
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// The signing API is served from its own spec (api/signer): no key or member session
// reaches it, and everything after opening goes by the signer cookie alone.

const (
	SignerCookie = "signer"
	// signerBodyLimit is the most a request to the signing API may carry: a link, a code,
	// a typed name, what a signer filled in, a reason.
	signerBodyLimit = 64 << 10
)

// SignerAPI answers the signing API from the agreements' store, asking the app only
// for what is the server's: its mail, whether a request came over https, and a rate limit.
type SignerAPI struct {
	Store *AgreementStore
	App   SigningApp
	// Limit lets a request on under the caller's bucket who, or refuses it.
	Limit func(w http.ResponseWriter, r *http.Request, who string) bool
}

var _ signer.StrictServerInterface = SignerAPI{}

// signingKey holds, for a request, the signing its cookie opened, if any.
type signingKey struct{}

type signerRequest struct {
	r     *http.Request
	token string
	g     *Signing
}

// errSignerOut is a browser whose signing session is missing or has run out.
var errSignerOut = say.New("this browser has no signing session, or it has run out: open the link in the email again")

// Session reads the signing a request's cookie opens, so its answers, errors
// included, are in the language the organisation that sent it speaks to its customers
// when the browser asks for none Prospector has. The link is in the page's address:
// nothing it opens sends it on as a Referer.
func (s SignerAPI) Session(next http.Handler) http.Handler {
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
		if c, err := r.Cookie(SignerCookie); err == nil {
			if g, err := s.Store.SigningBySession(r.Context(), c.Value); err == nil {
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
func (s SignerAPI) signing(ctx context.Context) (*Signing, string, error) {
	sr := signerOf(ctx)
	if sr.g == nil {
		return nil, "", errSignerOut
	}
	return sr.g, sr.token, nil
}

// proven is a session that has given its code back.
func (s SignerAPI) proven(ctx context.Context) (*Signing, string, error) {
	g, token, err := s.signing(ctx)
	if err == nil && !g.Session.Proven {
		err = ErrCodeFirst
	}
	return g, token, err
}

func signerFrom(ctx context.Context) Who {
	r := signerOf(ctx).r
	return Who{IP: request.ClientIP(r), Browser: request.Browser(r)}
}

// SignerFail answers a signer with what went wrong: a typed problem where the page acts
// on it, else as otherwise tells any API caller.
func SignerFail(w http.ResponseWriter, r *http.Request, err error, otherwise func(http.ResponseWriter, *http.Request, error)) {
	typedAs := func(status int, kind api.ProblemType, text *say.Text) { request.WriteTyped(w, r, status, kind, text) }
	switch {
	case errors.Is(err, errSignerOut):
		typedAs(http.StatusUnauthorized, api.ProblemTypeSignerOut, errSignerOut)
	case errors.Is(err, ErrCodeFirst):
		typedAs(http.StatusForbidden, api.ProblemTypeCodeNeeded, ErrCodeFirst)
	case errors.Is(err, ErrNoSigning):
		typedAs(http.StatusGone, api.ProblemTypeLinkUsed, ErrNoSigning)
	case errors.Is(err, ErrCodeTooSoon):
		w.Header().Set("Retry-After", strconv.Itoa(int(CodeGap/time.Second)))
		typedAs(http.StatusTooManyRequests, api.ProblemTypeThrottled, ErrCodeTooSoon)
	case errors.Is(err, ErrCodesToday):
		now := time.Now().UTC()
		tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		w.Header().Set("Retry-After", strconv.Itoa(int(tomorrow.Sub(now)/time.Second)+1))
		typedAs(http.StatusTooManyRequests, api.ProblemTypeThrottled, ErrCodesToday)
	case errors.Is(err, ErrCodeNotSent):
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
		request.WriteProblem(w, r, http.StatusBadGateway, ErrCodeNotSent)
	default:
		otherwise(w, r, err)
	}
}

// view is what a session sees: before the code, only who is asking and what.
func (s SignerAPI) view(ctx context.Context, g *Signing) (signer.Signing, error) {
	lang := request.LanguageOf(signerOf(ctx).r)
	out := signer.Signing{Org: g.Agreement.SentOrg, Agreement: g.Agreement.Name, SentTo: Masked(g.Recipient.SentEmail), Proven: g.Session.Proven,
		State: stateOf(g), Consent: ConsentText.In(lang), Signers: []signer.SigningSigner{}, Fields: []signer.SigningField{}}
	if !g.Session.Proven {
		return out, nil
	}
	out.Name, out.Message, out.Pages, out.ExpiresAt = g.Recipient.SentName, g.Agreement.Message, g.Agreement.PageCount, g.Agreement.ExpiresAt
	signers, fields, err := s.Store.SigningView(ctx, g)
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
func stateOf(g *Signing) signer.SigningState {
	a, r := g.Agreement, g.Recipient
	switch a.Status {
	case store.AgreementSent:
		if a.ExpiresAt != nil && time.Now().After(*a.ExpiresAt) {
			return signer.Expired
		}
		switch {
		case r.Role == RecipientCopy:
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

func (s SignerAPI) OpenSigning(ctx context.Context, in signer.OpenSigningRequestObject) (signer.OpenSigningResponseObject, error) {
	if in.Body == nil {
		return nil, ErrNoSigning
	}
	sr := signerOf(ctx)
	token, g, err := s.Store.OpenSigning(ctx, strings.TrimSpace(in.Body.Link), sr.token)
	if err != nil {
		return nil, err
	}
	sr.r = request.Outsider(sr.r, g.Org.Settings.WithDefaults().CustomerLanguage)
	out, err := s.view(ctx, g)
	if err != nil {
		return nil, err
	}
	// Strict: the session is only ever sent with the signing API's own requests.
	cookie := &http.Cookie{Name: SignerCookie, Value: token, Path: "/s/", HttpOnly: true, Secure: s.App.Secure(sr.r),
		SameSite: http.SameSiteStrictMode, MaxAge: int(SessionProven / time.Second)}
	return signer.OpenSigning200JSONResponse{Body: out, Headers: signer.OpenSigning200ResponseHeaders{SetCookie: cookie.String()}}, nil
}

func (s SignerAPI) GetSigning(ctx context.Context, _ signer.GetSigningRequestObject) (signer.GetSigningResponseObject, error) {
	g, _, err := s.signing(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.GetSigning200JSONResponse(out), err
}

func (s SignerAPI) SendSigningCode(ctx context.Context, _ signer.SendSigningCodeRequestObject) (signer.SendSigningCodeResponseObject, error) {
	g, token, err := s.signing(ctx)
	if err != nil {
		return nil, err
	}
	// Through this server's own mail server, never the organisation's: a code that went
	// through the sender's mail could be read there, and used to sign as the signer.
	if s.App.SiteMail() == nil {
		return nil, ErrCodeNotSent
	}
	// As the link's own mail is: someone put on the never-contact list since is sent nothing.
	if g.Recipient.Erased || g.Org.Settings.Listed(g.Recipient.SentEmail, "") != nil {
		return nil, ErrCodeNotSent
	}
	lang := request.LanguageOf(signerOf(ctx).r)
	who := signerFrom(ctx)
	// The code is mailed inside the transaction that keeps it, which a signer going away
	// mustn't roll back once the mail has gone.
	_, err = s.Store.SigningCode(context.WithoutCancel(ctx), g, token, who.IP, who.Browser, func(to, code string) error {
		return s.App.Deliver(ctx, *s.App.SiteMail(), CodeMail(g.Agreement, to, code, lang))
	})
	if err != nil {
		return nil, err
	}
	return signer.SendSigningCode200JSONResponse{SentTo: Masked(g.Recipient.SentEmail)}, nil
}

func (s SignerAPI) CheckSigningCode(ctx context.Context, in signer.CheckSigningCodeRequestObject) (signer.CheckSigningCodeResponseObject, error) {
	g, token, err := s.signing(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil {
		return nil, say.New("send the code")
	}
	who := signerFrom(ctx)
	if err := s.Store.ProveSigning(ctx, g, token, in.Body.Code, who.IP, who.Browser); err != nil {
		return nil, err
	}
	if g, err = s.Store.SigningBySession(ctx, token); err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.CheckSigningCode200JSONResponse(out), err
}

func (s SignerAPI) GetSigningDocument(ctx context.Context, _ signer.GetSigningDocumentRequestObject) (signer.GetSigningDocumentResponseObject, error) {
	g, _, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	_, data, err := s.Store.SignerDocument(ctx, g, signerFrom(ctx))
	if err != nil {
		return nil, err
	}
	return signer.GetSigningDocument200ApplicationpdfResponse{Body: bytes.NewReader(data), ContentLength: int64(len(data))}, nil
}

func (s SignerAPI) GetSealedDocument(ctx context.Context, _ signer.GetSealedDocumentRequestObject) (signer.GetSealedDocumentResponseObject, error) {
	g, _, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	if g.Agreement.Status != store.AgreementCompleted {
		return nil, ErrNotSent
	}
	ag, data, err := s.Store.SealedDocument(ctx, g.Org.ID, g.Agreement.ID)
	if err != nil {
		return nil, err
	}
	return signer.GetSealedDocument200ApplicationpdfResponse{Body: bytes.NewReader(data), ContentLength: int64(len(data)),
		Headers: signer.GetSealedDocument200ResponseHeaders{ContentDisposition: SealedName(ag)}}, nil
}

func (s SignerAPI) SignAgreement(ctx context.Context, in signer.SignAgreementRequestObject) (signer.SignAgreementResponseObject, error) {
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
	if _, err := s.Store.SignerSigns(ctx, g, SignIn{Typed: in.Body.TypedName, Consent: in.Body.Consent, Values: values}, signerFrom(ctx)); err != nil {
		return nil, err
	}
	if g, err = s.Store.SigningBySession(ctx, token); err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.SignAgreement200JSONResponse(out), err
}

func (s SignerAPI) DeclineAgreement(ctx context.Context, in signer.DeclineAgreementRequestObject) (signer.DeclineAgreementResponseObject, error) {
	g, token, err := s.proven(ctx)
	if err != nil {
		return nil, err
	}
	reason := ""
	if in.Body != nil {
		reason = in.Body.Reason
	}
	if _, err := s.Store.SignerDeclines(ctx, g, reason, signerFrom(ctx)); err != nil {
		return nil, err
	}
	if g, err = s.Store.SigningBySession(ctx, token); err != nil {
		return nil, err
	}
	out, err := s.view(ctx, g)
	return signer.DeclineAgreement200JSONResponse(out), err
}
