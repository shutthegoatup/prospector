package identity

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/shutthegoatup/billing/entitlement"
	"golang.org/x/oauth2"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Auth signs people in: by password, through a provider the whole deployment offers, or
// through an organisation's own, and lets them in again by mail when they can't.
type Auth struct {
	Store *IdentityStore
	SSO   *SSOStore
	// Base is PROSPECTOR_URL, empty when the operator hasn't said.
	Base   string
	Social []SocialWay
	// Outbound reaches sign-in providers, and TXT reads a domain's DNS; nil means the
	// guarded client and the system resolver.
	Outbound *http.Client
	TXT      func(ctx context.Context, name string) ([]string, error)
	// Logins and IdPs outlive a request, so the app keeps them.
	Logins *LoginGuard
	IdPs   *IdPCache
	App    AuthApp
}

// AuthApp is what signing in asks of the app: its session cookie, its pages and its mail.
type AuthApp interface {
	Secure(r *http.Request) bool
	Session(r *http.Request) (*store.Session, *store.User)
	SessionCookie(r *http.Request, token string) *http.Cookie
	EndSession(r *http.Request)
	SignInProblem(w http.ResponseWriter, r *http.Request, next string, code int, problem say.Sayer)
	Sentence(err error) say.Sayer
	MailOn() bool
	SiteMail() *mailer.Server
	MailFor(ctx context.Context, org int64) (*mailer.Server, error)
	Deliver(ctx context.Context, via mailer.Server, m mailer.Message) error
	Background(f func())
}

var GoogleIssuer = "https://accounts.google.com"

// SocialWay is a sign-in the whole deployment offers, registered once by whoever runs it.
type SocialWay struct {
	Key, Label, Issuer string
	Plain, ManyTenants bool
	ClientID, Secret   string
}

func (way SocialWay) spec() store.IdpSpec {
	return store.IdpSpec{Issuer: way.Issuer, ClientID: way.ClientID, Secret: way.Secret, Plain: way.Plain, ManyTenants: way.ManyTenants}
}

var socialWays = []SocialWay{
	{Key: "google", Label: "Google", Issuer: GoogleIssuer},
	{Key: "microsoft", Label: "Microsoft", Issuer: "https://login.microsoftonline.com/common/v2.0", ManyTenants: true},
	{Key: "linkedin", Label: "LinkedIn", Issuer: "https://www.linkedin.com/oauth", Plain: true},
}

// SocialFromEnv reads PROSPECTOR_<PROVIDER>_CLIENT_ID and _CLIENT_SECRET.
func SocialFromEnv(getenv func(string) string) ([]SocialWay, error) {
	var out []SocialWay
	for _, way := range socialWays {
		name := "PROSPECTOR_" + strings.ToUpper(way.Key) + "_CLIENT_"
		way.ClientID, way.Secret = getenv(name+"ID"), getenv(name+"SECRET")
		if (way.ClientID == "") != (way.Secret == "") {
			return nil, say.Errorf("%sID and %sSECRET go together: one is set without the other", name, name)
		}
		if way.ClientID != "" {
			out = append(out, way)
		}
	}
	return out, nil
}

func (a *Auth) callbackURL() string { return a.Base + "/login/callback" }

func (a *Auth) LoginWith(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	for _, way := range a.Social {
		if way.Key != r.PathValue("way") {
			continue
		}
		p, err := a.idp(r.Context(), way.spec())
		if err != nil {
			log.Printf("sign-in with %s: %v", way.Key, err)
			a.App.SignInProblem(w, r, next, http.StatusBadGateway, say.Errorf("%s couldn't be reached. Try again, or sign in another way.", way.Label))
			return
		}
		a.beginAttempt(w, r, p, attempt{Way: way.Key, Next: next})
		return
	}
	http.NotFound(w, r)
}

// SSOPageURL is where a member is sent when an organisation requires its sign-on. It
// is the page, which offers the provider as a link, and not the provider itself: going
// there has to be the person's own click.
func SSOPageURL(org *store.Org, email, next string) string {
	return "/login/sso?" + url.Values{"org": {org.Slug}, "email": {email}, "next": {next}}.Encode()
}

// askedCookie marks a browser that has seen the single sign-on page. It is Strict, so
// it travels with a click on that page and not with a link from another site: nobody
// can be walked through a provider of somebody else's choosing, and into the account
// it names, by a link alone.
const askedCookie = "sso-asked"

func (a *Auth) askedCookie(r *http.Request) *http.Cookie {
	return &http.Cookie{Name: askedCookie, Value: "1", Path: "/login/sso", MaxAge: 600, HttpOnly: true,
		Secure: a.App.Secure(r), SameSite: http.SameSiteStrictMode}
}

func ssoStartURL(org *store.Org, email, next string) string {
	return "/login/sso/start?" + url.Values{"org": {org.Slug}, "email": {email}, "next": {next}}.Encode()
}

// SSOStart sends somebody to an organisation's provider, only from the page that
// offered it and only for an address that provider may speak for.
func (a *Auth) SSOStart(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if _, err := r.Cookie(askedCookie); err != nil {
		http.Redirect(w, r, "/login/sso?"+url.Values{"email": {query.Get("email")}, "next": {query.Get("next")}}.Encode(), http.StatusSeeOther)
		return
	}
	email := store.EmailKey(query.Get("email"))
	org, err := a.Store.OrgBySlug(r.Context(), query.Get("org"))
	var sso *store.SSO
	if err == nil {
		sso, err = a.SSO.SSO(r.Context(), org.ID)
	}
	if a.Base == "" || err != nil || !sso.On() || !sso.Proves(email) {
		a.App.SignInProblem(w, r, query.Get("next"), http.StatusBadRequest, say.New("That organisation has no single sign-on for that address."))
		return
	}
	spec, err := a.Store.Keyring.IdpSpec(sso)
	if err != nil {
		log.Printf("single sign-on for %s: %v", org.Slug, err)
		a.App.SignInProblem(w, r, query.Get("next"), http.StatusServiceUnavailable, unopenable(org))
		return
	}
	p, err := a.idp(r.Context(), spec)
	if err != nil {
		log.Printf("single sign-on for %s: %v", org.Slug, err)
		a.App.SignInProblem(w, r, query.Get("next"), http.StatusBadGateway, say.Errorf("%s's sign-in couldn't be reached. Try again shortly.", org.Name))
		return
	}
	a.beginAttempt(w, r, p, attempt{Way: "sso", Org: org.ID, Next: query.Get("next")}, oauth2.SetAuthURLParam("login_hint", email))
}

// unopenable is what people are told when a connection's kept secret can't be opened.
// It isn't an outage, and trying again won't help: the server needs its key back, or
// an owner has to type the secret again.
func unopenable(org *store.Org) *say.Text {
	return say.Errorf("%s's single sign-on isn't working here, and trying again won't help. Tell one of its owners, or whoever runs this server.", org.Name)
}

func (a *Auth) LoginCallback(w http.ResponseWriter, r *http.Request) {
	att, err := a.resumeAttempt(w, r)
	if err != nil {
		a.App.SignInProblem(w, r, "", http.StatusBadRequest, a.App.Sentence(err))
		return
	}
	refuse := func(err error) {
		log.Printf("sign-in through %s refused: %v", att.Way, err)
		var problem say.Sayer = say.New("That sign-in couldn't be completed. Try again, or sign in another way.")
		for _, known := range []error{ErrNoAccount, ErrUnvouched, ErrElsewhere, ErrNotMember, errWrongDomain, errDisowned} {
			if errors.Is(err, known) {
				problem = a.App.Sentence(err)
			}
		}
		a.App.SignInProblem(w, r, att.Next, http.StatusForbidden, problem)
	}
	if att.Way == "sso" {
		a.finishSSO(w, r, att, refuse)
		return
	}
	for _, way := range a.Social {
		if way.Key != att.Way {
			continue
		}
		p, err := a.idp(r.Context(), way.spec())
		if err != nil {
			refuse(err)
			return
		}
		who, err := p.finish(r.Context(), att, r.URL.Query())
		if err != nil {
			refuse(err)
			return
		}
		u, err := a.SSO.SocialUser(r.Context(), who)
		if err != nil {
			refuse(err)
			return
		}
		token, err := a.Store.NewSession(r.Context(), u.ID, 0)
		if err != nil {
			refuse(err)
			return
		}
		http.SetCookie(w, a.App.SessionCookie(r, token))
		http.Redirect(w, r, SafeNext(att.Next), http.StatusSeeOther)
		return
	}
	refuse(errNotStartedHere)
}

var (
	errWrongDomain = say.New("that address isn't at a domain this organisation has shown is its own")
	errDisowned    = say.New("the organisation's provider says that address hasn't been verified")
)

func (a *Auth) finishSSO(w http.ResponseWriter, r *http.Request, att attempt, refuse func(error)) {
	org, err := a.Store.OrgByID(r.Context(), att.Org)
	if err != nil {
		refuse(err)
		return
	}
	sso, err := a.SSO.SSO(r.Context(), org.ID)
	if err != nil || !sso.On() {
		refuse(errors.Join(err, say.New("the organisation's single sign-on is off")))
		return
	}
	spec, err := a.Store.Keyring.IdpSpec(sso)
	if err != nil {
		log.Printf("single sign-on for %s: %v", org.Slug, err)
		a.App.SignInProblem(w, r, att.Next, http.StatusServiceUnavailable, unopenable(org))
		return
	}
	p, err := a.idp(r.Context(), spec)
	if err != nil {
		refuse(err)
		return
	}
	who, err := p.finish(r.Context(), att, r.URL.Query())
	if err != nil {
		refuse(err)
		return
	}
	email := who.Email
	// Entra sends no email for an account without a mailbox, and names it by sign-in address.
	if email == "" && strings.Contains(who.Username, "@") {
		email = who.Username
	}
	switch {
	case who.Disowned:
		err = errDisowned
	case !sso.Proves(email):
		err = errWrongDomain
	// Anyone can open a Google account under an address they read mail at; hd says
	// the organisation's own Workspace holds this one.
	case who.Issuer == GoogleIssuer && who.HostedBy != store.AddressDomain(email):
		err = errWrongDomain
	}
	if err != nil {
		refuse(err)
		return
	}
	u, err := a.SSO.SSOUser(r.Context(), org, sso, who, email)
	if d, full := errors.AsType[*entitlement.Denial](err); full && d.Reason() == entitlement.ReasonQuota {
		_, free, _ := d.Limit()
		a.App.SignInProblem(w, r, att.Next, http.StatusForbidden,
			say.Errorf("%[2]s has no seat for you yet: its %[1]d free seats are taken. Ask one of its owners to start paying for more in Settings.", free, org.Name))
		return
	}
	if err != nil {
		refuse(err)
		return
	}
	// A browser already signed in as this person keeps its session and gains the proof.
	if sess, current := a.App.Session(r); current != nil && current.ID == u.ID {
		err = a.Store.AddProof(r.Context(), sess, org.ID)
	} else {
		var token string
		if token, err = a.Store.NewSession(r.Context(), u.ID, org.ID); err == nil {
			http.SetCookie(w, a.App.SessionCookie(r, token))
		}
	}
	if err != nil {
		refuse(err)
		return
	}
	next := SafeNext(att.Next)
	if !strings.HasPrefix(next, "/o/"+org.Slug+"/") {
		m, _ := a.Store.Membership(r.Context(), org.ID, u.ID)
		next = "/o/" + org.Slug + "/" + Landing(m)
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// SSORequired is whether this member must come through the organisation's own sign-in
// and hasn't. Owners keep their password, so a broken provider can be put right.
func (a *Auth) SSORequired(ctx context.Context, org *store.Org, u *store.User, m *store.Membership, sess *store.Session) bool {
	if m.Role == "owner" || sess.Proves(org.ID) {
		return false
	}
	if required, err := a.SSO.RequiresSSO(ctx, org.ID); err != nil || !required {
		return false
	}
	sso, err := a.SSO.SSO(ctx, org.ID)
	return err == nil && sso.On() && sso.Proves(u.Email)
}

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// checkIssuer catches the mistakes an owner can make typing an issuer in.
func checkIssuer(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return say.Errorf("an issuer looks like https://login.example.com, not %q", raw)
	}
	if first, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/"); strings.EqualFold(u.Hostname(), "login.microsoftonline.com") &&
		(first == "common" || first == "organizations" || first == "consumers") {
		return say.New("that is Microsoft's sign-in for every tenant, so it pins nobody to yours: use https://login.microsoftonline.com/<your tenant id>/v2.0")
	}
	return nil
}

type ssoIn struct {
	Issuer   string `json:"issuer"`
	ClientID string `json:"client_id"`
	Secret   string `json:"client_secret"`
	Required bool   `json:"required"`
	AutoJoin bool   `json:"auto_join"`
}

func (a *Auth) saveSSO(ctx context.Context, q *request.Req, in ssoIn) error {
	sso, err := a.SSO.SSO(ctx, q.Org.ID)
	if err != nil {
		return err
	}
	c := store.SSOConnection{OrgID: q.Org.ID, Issuer: strings.TrimSpace(in.Issuer), ClientID: strings.TrimSpace(in.ClientID),
		Required: in.Required, AutoJoin: in.AutoJoin}
	if c.Issuer == "" {
		return a.SSO.SaveSSO(ctx, &store.SSOConnection{OrgID: q.Org.ID}, q.Actor())
	}
	secret := strings.TrimSpace(in.Secret)
	switch {
	case secret != "" && a.Store.Keyring == nil:
		return fmt.Errorf("a client secret is kept sealed, and %w", store.ErrNoKeys)
	case secret != "":
		// Sealed here, where it is known to have been typed: one that happens to look
		// sealed already would otherwise be stored as it came.
		if c.ClientSecret, err = a.Store.Keyring.Seal(secret); err != nil {
			return err
		}
	// The kept secret belongs to the provider and client it was typed for, and goes to
	// no other. It stays as stored and unopened, so the rest can be changed on a server
	// with no key, or with a key that no longer opens it.
	case c.Issuer == sso.Issuer && c.ClientID == sso.ClientID:
		c.ClientSecret = sso.ClientSecret
		// But nobody is made to depend on a sign-in that can't work.
		if _, oerr := a.Store.Keyring.Open(c.ClientSecret); oerr != nil && ((c.Required && !sso.Required) || (c.AutoJoin && !sso.AutoJoin)) {
			return say.New("this server can't open the kept client secret, so single sign-on isn't working here: type the secret again before requiring it or letting people join")
		}
	}
	verified := false
	for _, d := range sso.Domains {
		verified = verified || d.VerifiedAt != nil
	}
	switch {
	case a.Base == "":
		err = say.New("single sign-on needs PROSPECTOR_URL set to this app's address, so the provider knows where to send people back")
	case c.ClientID == "" || c.ClientSecret == "":
		err = say.New("the provider's client ID and client secret are both needed, and the secret again when the issuer or client ID changes")
	case (c.Required || c.AutoJoin) && !verified:
		err = say.New("verify a domain first: requiring single sign-on, or letting people join, applies to addresses at your verified domains")
	default:
		err = checkIssuer(c.Issuer)
	}
	if err == nil {
		// Reading the provider now catches a mistyped issuer before anyone is sent to it.
		// Discovery sends no secret.
		if _, derr := a.probe(ctx, store.IdpSpec{Issuer: c.Issuer, ClientID: c.ClientID}); errors.Is(derr, errManyTenants) {
			err = derr
		} else if derr != nil {
			err = request.Elsewhere{Err: fmt.Errorf("that issuer couldn't be read, so nothing was saved: %w", derr)}
		}
	}
	if err != nil {
		return err
	}
	return a.SSO.SaveSSO(ctx, &c, q.Actor())
}

func (a *Auth) addSSODomain(ctx context.Context, org int64, raw, actor string) (*store.SSODomain, error) {
	domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "@")
	if !domainRe.MatchString(domain) {
		return nil, say.Errorf("a domain looks like example.com, not %q", raw)
	}
	return a.SSO.AddSSODomain(ctx, org, domain, actor)
}

func (a *Auth) removeSSODomain(ctx context.Context, org int64, domain, actor string) error {
	sso, err := a.SSO.SSO(ctx, org)
	if err != nil {
		return err
	}
	others := 0
	for _, d := range sso.Domains {
		if d.VerifiedAt != nil && d.Domain != domain {
			others++
		}
	}
	if others == 0 && (sso.Required || sso.AutoJoin) {
		return say.New("that is the last verified domain: stop requiring single sign-on and letting people join first")
	}
	return a.SSO.RemoveSSODomain(ctx, org, domain, actor)
}

func (a *Auth) lookupTXT(ctx context.Context, name string) ([]string, error) {
	if a.TXT != nil {
		return a.TXT(ctx, name)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupTXT(ctx, name)
}

func (a *Auth) verifySSODomain(ctx context.Context, org int64, domain, actor string) (*store.SSODomain, error) {
	d, err := a.SSO.SSODomain(ctx, org, domain)
	if err != nil {
		return nil, err
	}
	records, _ := a.lookupTXT(ctx, d.Record())
	for _, record := range records {
		if strings.TrimSpace(record) == d.Token {
			now := time.Now()
			if err := a.SSO.VerifySSODomain(ctx, org, d.ID, now, actor); err != nil {
				return nil, err
			}
			d.VerifiedAt = &now
			return d, nil
		}
	}
	return nil, say.Errorf("no TXT record at %s holds the value yet: DNS changes can take a while to show", d.Record())
}
