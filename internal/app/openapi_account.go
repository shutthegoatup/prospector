package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

var errSignedOut = request.Typed{Status: http.StatusUnauthorized, Kind: api.ProblemTypeSignedOut, Text: say.New("signed out")}

func signedInFrom(ctx context.Context) (*request.Req, error) {
	q := request.ReqFrom(ctx)
	if q.User == nil {
		return nil, errSignedOut
	}
	return q, nil
}

// sessionOut is a session as the API shows it: the organisations it opens, each saying
// whether its own sign-on still stands in the way.
func (a *Auth) sessionOut(sess *store.Session, u *store.User) (api.Session, error) {
	out := api.Session{User: api.SessionUser{Id: u.ID, Name: u.Name, Email: u.Email, HasPassword: u.HasPassword()},
		MustChangePassword: u.MustChangePassword, Limited: sess.Limited, Orgs: []api.SessionOrg{}}
	orgs, err := a.Store.OrgsFor(u.ID)
	if err != nil {
		return out, err
	}
	for _, o := range orgs {
		if !sess.Opens(o.ID) {
			continue
		}
		out.Orgs = append(out.Orgs, api.SessionOrg{Slug: o.Slug, Name: o.Name, Role: api.SessionOrgRole(o.Role),
			SsoRequired: a.ssoRequired(&o.Org, u, &store.Membership{Role: o.Role}, sess)})
	}
	return out, nil
}

func (s IdentityAPI) GetSession(ctx context.Context, _ api.GetSessionRequestObject) (api.GetSessionResponseObject, error) {
	q, err := signedInFrom(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.Auth().sessionOut(q.Session, q.User)
	return api.GetSession200JSONResponse(out), err
}

type signInDone struct {
	api.SignIn200JSONResponse
	cookies []*http.Cookie
}

func (s signInDone) VisitSignInResponse(w http.ResponseWriter) error {
	setCookies(w, s.cookies)
	return s.SignIn200JSONResponse.VisitSignInResponse(w)
}

func setCookies(w http.ResponseWriter, cookies []*http.Cookie) {
	for _, c := range cookies {
		if c != nil {
			http.SetCookie(w, c)
		}
	}
}

func (s IdentityAPI) SignIn(ctx context.Context, in api.SignInRequestObject) (api.SignInResponseObject, error) {
	if in.Body == nil {
		return nil, say.New(`send {"email": "…", "password": "…"}`)
	}
	r := requestFrom(ctx)
	token, u, device, wait, err := s.Auth().passwordSignIn(r, in.Body.Email, in.Body.Password)
	switch {
	case wait > 0:
		return nil, request.Throttled(wait)
	case errors.Is(err, identity.ErrWrongLogin):
		return nil, request.Typed{Status: http.StatusUnauthorized, Kind: api.ProblemTypeWrongLogin, Text: identity.ErrWrongLogin}
	case err != nil:
		return nil, err
	}
	sess, _, err := s.Store.SessionFor(token)
	if err != nil {
		return nil, err
	}
	out, err := s.Auth().sessionOut(sess, u)
	if err != nil {
		return nil, err
	}
	return signInDone{api.SignIn200JSONResponse(out), []*http.Cookie{s.Auth().App.SessionCookie(r, token), device}}, nil
}

type signedOut struct{ api.SignOut204Response }

func (signedOut) VisitSignOutResponse(w http.ResponseWriter) error {
	http.SetCookie(w, signedOutCookie())
	return api.SignOut204Response{}.VisitSignOutResponse(w)
}

func (s IdentityAPI) SignOut(ctx context.Context, _ api.SignOutRequestObject) (api.SignOutResponseObject, error) {
	s.Auth().App.EndSession(requestFrom(ctx))
	return signedOut{}, nil
}

type newPassword struct {
	api.ChangePassword204Response
	device *http.Cookie
}

func (p newPassword) VisitChangePasswordResponse(w http.ResponseWriter) error {
	setCookies(w, []*http.Cookie{p.device})
	return p.ChangePassword204Response.VisitChangePasswordResponse(w)
}

func (s IdentityAPI) ChangePassword(ctx context.Context, in api.ChangePasswordRequestObject) (api.ChangePasswordResponseObject, error) {
	q, err := signedInFrom(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil {
		return nil, say.New(`send {"current": "…", "new": "…"}`)
	}
	device, wait, err := s.Auth().passwordChange(requestFrom(ctx), q.User, in.Body.Current, in.Body.New)
	if wait > 0 {
		return nil, request.Throttled(wait)
	}
	if err != nil {
		return nil, err
	}
	return newPassword{device: device}, nil
}

func (s IdentityAPI) GetSignInWays(context.Context, api.GetSignInWaysRequestObject) (api.GetSignInWaysResponseObject, error) {
	out := api.GetSignInWays200JSONResponse{Password: true, Forgot: s.Auth().App.MailOn(), Sso: s.Auth().Base != "", Social: []api.SocialWay{}}
	for _, way := range s.Auth().Social {
		out.Social = append(out.Social, api.SocialWay{Key: way.Key, Label: way.Label, StartUrl: "/login/with/" + way.Key})
	}
	return out, nil
}

type ssoFound struct {
	api.FindSingleSignOn200JSONResponse
	asked *http.Cookie
}

func (f ssoFound) VisitFindSingleSignOnResponse(w http.ResponseWriter) error {
	http.SetCookie(w, f.asked)
	return f.FindSingleSignOn200JSONResponse.VisitFindSingleSignOnResponse(w)
}

func (s IdentityAPI) FindSingleSignOn(ctx context.Context, in api.FindSingleSignOnRequestObject) (api.FindSingleSignOnResponseObject, error) {
	if s.Auth().Base == "" {
		return nil, store.NoSuch("this server has no address of its own (PROSPECTOR_URL) for a provider to send people back to, so it has no single sign-on")
	}
	if in.Body == nil {
		return nil, say.New(`send {"email": "…"}`)
	}
	email := store.EmailKey(in.Body.Email)
	orgs, err := s.SSO.SSOOrgsFor(store.AddressDomain(email))
	if err != nil {
		return nil, err
	}
	out := ssoFound{api.FindSingleSignOn200JSONResponse{Orgs: []api.SingleSignOnOrg{}}, s.Auth().askedCookie(requestFrom(ctx))}
	for _, o := range orgs {
		out.Orgs = append(out.Orgs, api.SingleSignOnOrg{Slug: o.Slug, Name: o.Name, StartUrl: ssoStartURL(&o, email, safeNext(in.Body.Next))})
	}
	return out, nil
}

func (s IdentityAPI) RequestPasswordReset(ctx context.Context, in api.RequestPasswordResetRequestObject) (api.RequestPasswordResetResponseObject, error) {
	if !s.Auth().App.MailOn() {
		return nil, store.NoSuch("this server sends no mail, so it can't email a link: ask whoever runs it to reset your password")
	}
	if in.Body == nil {
		return nil, say.New(`send {"email": "…"}`)
	}
	email, lang := in.Body.Email, request.LanguageOf(requestFrom(ctx))
	s.Auth().App.Background(func() { s.Auth().sendReset(email, lang) })
	return api.RequestPasswordReset202Response{}, nil
}

var errLinkUsed = request.Typed{Status: http.StatusGone, Kind: api.ProblemTypeLinkUsed, Text: identity.ErrBadLink}

func (s IdentityAPI) GetPasswordReset(_ context.Context, in api.GetPasswordResetRequestObject) (api.GetPasswordResetResponseObject, error) {
	u, err := s.Store.PasswordTokenUser(in.Token)
	if err != nil {
		return nil, errLinkUsed
	}
	return api.GetPasswordReset200JSONResponse{Email: u.Email}, nil
}

func (s IdentityAPI) ResetPassword(ctx context.Context, in api.ResetPasswordRequestObject) (api.ResetPasswordResponseObject, error) {
	if in.Body == nil {
		return nil, say.New(`send {"password": "…"}`)
	}
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	err := s.Store.RedeemPasswordToken(in.Token, in.Body.Password)
	if errors.Is(err, identity.ErrBadLink) {
		return nil, errLinkUsed
	}
	if err != nil {
		return nil, err
	}
	return api.ResetPassword204Response{}, nil
}

func signedOutCookie() *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true}
}

// IdentityAPI is the operations on who someone is: signing in and out, their own
// account, an organisation's members, keys and single sign-on.
type IdentityAPI struct {
	Store *identity.IdentityStore
	SSO   *identity.SSOStore
	// Auth is built for each call, as the app is configured then.
	Auth func() *Auth
}
