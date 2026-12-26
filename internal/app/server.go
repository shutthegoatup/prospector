// Package app is Prospector's server: the wiring between the products, set up from a Config.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shutthegoatup/drover"
	"github.com/shutthegoatup/mayi"
	"go.opentelemetry.io/otel/trace"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/cleantext"
	"github.com/shutthegoatup/prospector/internal/egress"
	"github.com/shutthegoatup/prospector/internal/hooks"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/onboarding"
	"github.com/shutthegoatup/prospector/internal/ratelimit"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/seats"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tickets"
	"github.com/shutthegoatup/prospector/internal/today"
	"github.com/shutthegoatup/prospector/internal/tracing"
	"github.com/shutthegoatup/prospector/internal/webhooks"
)

type App struct {
	s         *Store
	mu        sync.Mutex
	mcp       map[int64]builtMCP
	logins    identity.LoginGuard
	enquiries tickets.EnquiryGuard
	rates     ratelimit.Guard
	idps      identity.IdPCache

	// How it is set up, from Config.
	operators                       Operators
	base, frontOrg, securityContact string
	mail                            *mailer.Server
	social                          []identity.SocialWay
	send                            mailer.SendFunc
	later                           func(func())
	sleep                           func(ctx context.Context, d time.Duration) error
	outbound, hookClient            *http.Client
	txt                             func(ctx context.Context, name string) ([]string, error)
	vendorClient                    *http.Client
	vendorBase                      string
	readLimit, writeLimit           time.Duration
	maxBody                         int64
	tracer                          trace.TracerProvider

	// The parts, built once by New.
	auth       *identity.Auth
	runs       *agents.Runner
	sender     *marketing.Sender
	customers  onboarding.CustomerPages
	enrichment *research.Enrichment
	today      today.TodayAPI
	// deliverer sends webhooks, as drover hands it their jobs, and signer agreements'
	// mail and seals; serve starts them, so a test's App sends only what it asks for.
	deliverer *webhooks.Deliverer
	signer    *signing.Worker
	// jobs is drover, which fires serve's sweeps and hands out its queues' jobs; nil
	// works none.
	jobs *drover.Client
	// seats charges for members through Stripe; nil charges nothing.
	seats *seats.Billing
	// checker says what anyone may do, to the API and to the pages that ask.
	checker *mayi.Checker
	// evaluations is the checker as a page asks it.
	evaluations http.Handler

	// sending counts the mail still on its way out, which stopping waits for.
	sending sync.WaitGroup
	// loops are serve's background rounds, which stopping waits for.
	loops sync.WaitGroup
}

// Config is how a server is set up: what the operator says, and what tests stand in.
type Config struct {
	// Base is the address people reach the app at, when the operator has said: then
	// links and the cookie's Secure mark don't depend on what a proxy forwards.
	Base string
	// FrontOrg is the organisation the front page's form sends enquiries to; empty is no form.
	FrontOrg string
	// SecurityContact is security.txt's Contact; empty serves no security.txt.
	SecurityContact string
	// Mail is the app's own server, for password resets and invitations; nil is none.
	Mail   *mailer.Server
	Social []identity.SocialWay
	// RateLimit turns the rate guard on; off, tests can make as many requests as they need.
	RateLimit bool
	// Tracer traces each request; nil traces none.
	Tracer trace.TracerProvider
	// Jobs is drover, on the store's database, for serve's background work.
	Jobs *drover.Client
	// Seats charges for members past the free ones through Stripe; nil charges nothing.
	Seats *seats.Config
	// Operators are the addresses of whoever runs the server; see Operators.
	Operators Operators

	// The rest stand in for the real thing in tests; zero is the real thing.
	// Send and Later stand in for SMTP and for a goroutine.
	Send  mailer.SendFunc
	Later func(func())
	// Sleep stands in for waiting, and Clock for the time the rate guard reads.
	Sleep func(ctx context.Context, d time.Duration) error
	Clock func() time.Time
	// Outbound reaches sign-in providers, and TXT reads a domain's DNS: the guarded
	// client and the system resolver.
	Outbound *http.Client
	TXT      func(ctx context.Context, name string) ([]string, error)
	// HookClient reaches webhook endpoints: internal/egress's.
	HookClient *http.Client
	// VendorClient and VendorBase stand in for enrichment vendors: a client, and an
	// address every vendor is reached at in place of its own.
	VendorClient *http.Client
	VendorBase   string
	// How long a request's body may take to arrive, and its answer to be written:
	// bodyLimit and answerLimit.
	ReadLimit, WriteLimit time.Duration
	// MaxBody is the most any request may send: bodyCeiling.
	MaxBody int64
	// SeatsAPI is where Stripe is reached in place of its own address.
	SeatsAPI string
}

// New is the app over a store, set up as cfg says, with each of its parts built.
func New(s *Store, cfg Config) *App {
	a := &App{s: s, rates: ratelimit.Guard{On: cfg.RateLimit, Now: cfg.Clock},
		base: cfg.Base, frontOrg: cfg.FrontOrg, securityContact: cfg.SecurityContact, mail: cfg.Mail, social: cfg.Social,
		send: cfg.Send, later: cfg.Later, sleep: cfg.Sleep, outbound: cfg.Outbound, txt: cfg.TXT, hookClient: cfg.HookClient,
		vendorClient: cfg.VendorClient, vendorBase: cfg.VendorBase, readLimit: cfg.ReadLimit, writeLimit: cfg.WriteLimit, maxBody: cfg.MaxBody, tracer: cfg.Tracer, jobs: cfg.Jobs}
	a.operators = cfg.Operators
	if cfg.Seats != nil {
		s.Charged = true
		a.seats = seats.New(*cfg.Seats, &s.SeatStore, a.base)
		if cfg.SeatsAPI != "" {
			a.seats.Stripe.BaseURL, a.seats.Stripe.HTTPClient = cfg.SeatsAPI, nil
		}
	}
	a.checker = newChecker(s)
	a.evaluations = evaluations(a.checker)
	a.auth = &identity.Auth{Store: &s.IdentityStore, SSO: &s.SSOStore, Base: a.base, Social: a.social, Outbound: a.outbound, TXT: a.txt,
		Logins: &a.logins, IdPs: &a.idps, App: a}
	a.runs = &agents.Runner{Store: &s.AgentStore, Orgs: &s.IdentityStore, App: a}
	a.sender = &marketing.Sender{Campaigns: &s.OutreachStore, Contacts: &s.CRMStore, Send: a.Deliver,
		Base: a.base, Linkable: a.secureBase() != nil}
	a.customers = onboarding.CustomerPages{Store: &s.CustomerStore, App: a, Base: a.base, Render: a.customerRender}
	a.enrichment = &research.Enrichment{Research: &s.ResearchStore, Client: a.vendorClient, VendorBase: a.vendorBase}
	a.today = today.TodayAPI{Contacts: &s.CRMStore, Tasks: &s.ResearchStore, MailChecks: &s.OutreachStore, Deals: &s.DealStore,
		Renewals: &s.SubscriptionStore, Inbox: &s.EnquiryStore, Handovers: &s.OnboardingStore}
	a.deliverer = &webhooks.Deliverer{Store: &s.WebhookStore, Client: a.hookHTTP(), Base: a.base}
	a.signer = &signing.Worker{Store: &s.AgreementStore, Mail: a.mail, Base: a.base,
		Send: func(ctx context.Context, via mailer.Server, m mailer.Message) error { return a.Deliver(ctx, via, m) }}
	return a
}

const (
	// bodyLimit lets the largest import through on a slow link and drops a client
	// that trickles a body in.
	bodyLimit = 5 * time.Minute
	// answerLimit drops a client that never reads its answer.
	answerLimit = 2 * time.Minute
	// bodyCeiling is the most any request may send, an agent's write being the
	// largest. Routes that take less hold their bodies to less.
	bodyCeiling = agentBodyLimit
)

// bound holds this request alone to a size and to deadlines. The server has no read or
// write timeout of its own, because those would also cut an agent's MCP stream, which
// stays open. A request with no body gets no read deadline: there is nothing to wait
// for, and on an idle connection an expired one would be taken for the client hanging
// up. A read stops working once its answer could no longer be written; a change is
// finished once begun (finishedOnceBegun).
func (a *App) bound(w http.ResponseWriter, r *http.Request) (*http.Request, context.CancelFunc) {
	rc := http.NewResponseController(w)
	read, write, most := a.readLimit, a.writeLimit, a.maxBody
	if read == 0 {
		read = bodyLimit
	}
	if write == 0 {
		write = answerLimit
	}
	if most == 0 {
		most = bodyCeiling
	}
	r.Body = http.MaxBytesReader(w, r.Body, most)
	if r.ContentLength != 0 {
		_ = rc.SetReadDeadline(time.Now().Add(read))
	}
	_ = rc.SetWriteDeadline(time.Now().Add(write))
	if finishedOnceBegun(r) {
		return r.WithContext(context.WithoutCancel(r.Context())), func() {}
	}
	if agentStream(r) {
		return r, func() {}
	}
	ctx, cancel := context.WithTimeout(r.Context(), write)
	return r.WithContext(ctx), cancel
}

// agentStream is whether r is to an agent's MCP route, whose stream stays open until
// the agent goes.
func agentStream(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/mcp") }

// finishedOnceBegun is whether a request goes on when its caller goes away: one that
// changes something, which may mail someone, call a vendor or take a webhook before it
// records that it did, and the sign-in callback, which spends the provider's code. Its
// queries keep the request's trace but aren't cancelled with it. A read is. So is an
// MCP request, whose stream the SDK holds open until its caller goes; the calls on it
// are finished once begun by traceCalls.
func finishedOnceBegun(r *http.Request) bool {
	switch {
	case agentStream(r):
		return false
	case r.Method == http.MethodGet && r.URL.Path == "/login/callback":
		return true
	}
	return r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
}

// streaming lifts the answer deadline for a route whose answer stays open. It sits
// behind the key check, so only a request that has shown a key is left unbounded.
func streaming(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		next.ServeHTTP(w, r)
	}
}

func reqOf(r *http.Request) *request.Req { return r.Context().Value(request.ReqKey{}).(*request.Req) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("content-type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Print(err)
	}
}

// fail answers a browser with what went wrong, in its language, as text that
// problemPage makes a page of.
func fail(w http.ResponseWriter, r *http.Request, err error, code int) {
	code, text := telling("a browser's request", err, code)
	http.Error(w, text.In(request.LanguageOf(r)), code)
}

func (a *App) Secure(r *http.Request) bool {
	return strings.HasPrefix(a.base, "https://") || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// publicURL checks PROSPECTOR_URL: a scheme and host, nothing after.
func publicURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("PROSPECTOR_URL should look like https://prospector.example.com, not %q", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// hookHTTP reaches webhook endpoints: only public addresses, unless a test stands in.
func (a *App) hookHTTP() *http.Client {
	if a.hookClient != nil {
		return a.hookClient
	}
	return egress.Client(egress.Options{Timeout: 20 * time.Second})
}

// hookProviders are the services that post to /hooks/{name}.
func (a *App) hookProviders() map[string]hooks.Provider {
	p := map[string]hooks.Provider{marketing.Postmark: marketing.PostmarkHook{Mail: &a.s.OutreachStore}}
	if a.seats != nil {
		p[seats.Provider] = seats.Hook{Billing: a.seats}
	}
	return p
}

// noted is whether the store's call went through, logging it when it didn't.
func noted(err error) bool {
	if err != nil {
		log.Printf("database: %v", err)
	}
	return err == nil
}

// secureBase is PROSPECTOR_URL when a link to it can be handed to someone else to call:
// https, or plain http on this host, which browsers treat as secure too, so a server run
// for tests can make its own links. Nil when there is none.
func (a *App) secureBase() *url.URL { return secureAddress(a.base) }

func secureAddress(base string) *url.URL {
	u, err := url.Parse(base)
	if base == "" || err != nil {
		return nil
	}
	if u.Scheme == "https" {
		return u
	}
	if ip, err := netip.ParseAddr(u.Hostname()); u.Scheme == "http" && (u.Hostname() == "localhost" || err == nil && ip.IsLoopback()) {
		return u
	}
	return nil
}

func (a *App) Session(r *http.Request) (*store.Session, *store.User) {
	c, err := r.Cookie(identity.SessionCookie)
	if err != nil {
		return nil, nil
	}
	sess, u, err := a.s.SessionFor(r.Context(), c.Value)
	if err != nil {
		return nil, nil
	}
	return sess, u
}

func (a *App) sessionUser(r *http.Request) *store.User {
	_, u := a.Session(r)
	return u
}

func (a *App) SessionCookie(r *http.Request, token string) *http.Cookie {
	return &http.Cookie{Name: identity.SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: a.Secure(r),
		SameSite: http.SameSiteLaxMode, Expires: time.Now().Add(identity.SessionLife)}
}

// member resolves the signed-in user and, for /o/{org}/ routes, their membership.
func (a *App) member(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// A page is sent where it can go on; an API caller is told, with a type to act on.
		refuse := func(status int, kind api.ProblemType, text *say.Text, to string) {
			switch {
			case request.ForAPI(r):
				request.WriteTyped(w, r, status, kind, text)
			case r.Method == http.MethodGet:
				http.Redirect(w, r, to, http.StatusSeeOther)
			default:
				http.Error(w, text.Error(), status)
			}
		}
		signedOut := func(kind api.ProblemType) {
			refuse(http.StatusUnauthorized, kind, say.New("signed out"), "/login?next="+url.QueryEscape(r.URL.RequestURI()))
		}
		sess, u := a.Session(r)
		if u == nil {
			signedOut(api.ProblemTypeSignedOut)
			return
		}
		// Someone still on a password their inviter saw can only go and choose their own.
		if u.MustChangePassword && r.URL.Path != "/password" {
			refuse(http.StatusForbidden, api.ProblemTypeMustChangePassword, say.New("choose your own password first"), "/password")
			return
		}
		q := &request.Req{User: u, Session: sess}
		orgs, _ := a.s.OrgsFor(r.Context(), u.ID)
		for _, o := range orgs {
			if sess.Opens(o.ID) {
				q.Orgs = append(q.Orgs, o)
			}
		}
		if slug := r.PathValue("org"); slug != "" {
			org, err := a.s.OrgBySlug(r.Context(), slug)
			var m *store.Membership
			if err == nil {
				m, err = a.s.Membership(r.Context(), org.ID, u.ID)
			}
			if err != nil {
				request.RefuseAs(w, r, http.StatusNotFound, "no organisation "+slug+" of yours")
				return
			}
			// A session another organisation's provider began is no sign-in here.
			if !sess.Opens(org.ID) {
				signedOut(api.ProblemTypeSessionLimited)
				return
			}
			if a.auth.SSORequired(r.Context(), org, u, m, sess) {
				refuse(http.StatusForbidden, api.ProblemTypeSsoRequired, say.Errorf("%s requires its single sign-on: reload the page to go through it", org.Name),
					identity.SSOPageURL(org, u.Email, r.URL.RequestURI()))
				return
			}
			q.Org, q.Member = org, m
		}
		if request.ForAPI(r) && !a.limited(w, r, userBucket(u), memberRate) {
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), request.ReqKey{}, q)))
	}
}

// agent authenticates an API key for the organisation in the URL and checks its scope.
func (a *App) agent(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			challenge(w, r, http.StatusUnauthorized, "", "", say.New("an API key is needed: Authorization: Bearer pk_…"))
			return
		}
		k, err := a.s.KeyFor(r.Context(), strings.TrimSpace(secret))
		if err != nil {
			challenge(w, r, http.StatusUnauthorized, "invalid_token", "", say.New("unknown or revoked API key"))
			return
		}
		org, err := a.s.OrgBySlug(r.Context(), r.PathValue("org"))
		if err != nil || org.ID != k.OrgID {
			request.WriteProblem(w, r, http.StatusForbidden, say.New("this key belongs to another organisation"))
			return
		}
		if scope != "" && !k.Has(scope) {
			challenge(w, r, http.StatusForbidden, "insufficient_scope", scope, say.Errorf("this key lacks the %s scope", scope))
			return
		}
		if !a.limited(w, r, keyBucket(k), keyRate) {
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), request.ReqKey{}, &request.Req{Org: org, Key: k})))
	}
}

// contentPolicy lets pages load only what this app serves, so text that slipped past
// escaping still couldn't run and nothing is fetched from anywhere else. Styles also
// allow inline attributes, which templ writes.
const contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"font-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// pdfPolicy is the policy where pdf.js draws a document: it decodes JPEG 2000 images
// with WebAssembly, which compiling needs allowed. Evaluating script still isn't.
var pdfPolicy = strings.Replace(contentPolicy, "script-src 'self';", "script-src 'self' 'wasm-unsafe-eval';", 1)

func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprintln(w, "ok") })
	mux.Handle("GET /assets/", assetHandler())
	a.signInRoutes(mux)
	mux.HandleFunc("GET /login/with/{way}", func(w http.ResponseWriter, r *http.Request) { a.auth.LoginWith(w, r) })
	mux.HandleFunc("GET /login/sso/start", func(w http.ResponseWriter, r *http.Request) { a.auth.SSOStart(w, r) })
	mux.HandleFunc("GET /login/callback", func(w http.ResponseWriter, r *http.Request) { a.auth.LoginCallback(w, r) })
	mux.HandleFunc("GET /u/{token}", a.unsubscribePage)
	mux.HandleFunc("POST /u/{token}", a.unsubscribe)
	mux.HandleFunc("POST /hooks/{provider}", hooks.Handler(a.hookProviders(), &a.s.ReceiptStore))
	// A customer's pages are made per request, so they see the server as it is set up then.
	customer := func(h func(onboarding.CustomerPages, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h(a.customers, w, r) }
	}
	mux.HandleFunc("GET /c", customer(onboarding.CustomerPages.Page))
	mux.HandleFunc("POST /c/leave", customer(onboarding.CustomerPages.Leave))
	mux.HandleFunc("POST /c/steps/{id}/done", customer(func(p onboarding.CustomerPages, w http.ResponseWriter, r *http.Request) { p.Step(true)(w, r) }))
	mux.HandleFunc("POST /c/steps/{id}/undone", customer(func(p onboarding.CustomerPages, w http.ResponseWriter, r *http.Request) { p.Step(false)(w, r) }))
	mux.HandleFunc("GET /c/{token}", customer(onboarding.CustomerPages.LinkPage))
	mux.HandleFunc("POST /c/{token}", customer(onboarding.CustomerPages.Open))
	mux.HandleFunc("POST /c/{token}/again", customer(onboarding.CustomerPages.Again))
	mux.HandleFunc("GET /{$}", a.front)
	mux.HandleFunc("GET /api", a.apiDocPage)
	mux.HandleFunc("GET /api/problems/{name}", a.apiProblem())

	mux.HandleFunc("GET /o/{org}/{$}", a.member(func(w http.ResponseWriter, r *http.Request) {
		q := reqOf(r)
		http.Redirect(w, r, q.Base()+identity.Landing(q.Member), http.StatusSeeOther)
	}))
	a.appRoutes(mux)
	enquiries := tickets.Intake{Store: &a.s.EnquiryStore, Orgs: &a.s.IdentityStore, Fail: fail, Guard: &a.enquiries}
	mux.HandleFunc("OPTIONS "+tickets.IntakePattern, enquiries.Preflight)
	mux.HandleFunc("POST "+tickets.IntakePattern, enquiries.Post)

	a.apiRoutes(mux)
	a.routeAPI(mux)
	a.routeSigning(mux)
	a.wellKnownRoutes(mux)

	sameOrigin := http.NewCrossOriginProtection()
	// Enquiry forms live on other sites. The route checks the origin against the
	// organisation's own list, and reads no session.
	sameOrigin.AddInsecureBypassPattern("POST " + tickets.IntakePattern)
	// A mail provider asks to unsubscribe from its own servers, and a webmail page may
	// ask from its own origin. The link's secret is what gives the right, and all it
	// can do is stop mail.
	sameOrigin.AddInsecureBypassPattern("POST /u/{token}")
	if a.base != "" {
		// Behind a proxy that rewrites Host, an older browser's Origin wouldn't match it.
		if err := sameOrigin.AddTrustedOrigin(a.base); err != nil {
			log.Print(err)
		}
	}
	routed := tracing.Routed(mux)
	return tracing.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, cancel := a.bound(w, r)
		defer cancel()
		// A webhook is verified over its body as it came; hooks cleans it once it is.
		if !strings.HasPrefix(r.URL.Path, "/hooks/") && !cleantext.Request(r) {
			request.RefuseAs(w, r, http.StatusNotFound, "404 page not found")
			return
		}
		if request.WantsPage(r) {
			page := &problemPage{ResponseWriter: w, r: r}
			defer page.finish()
			w = page
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", contentPolicy)
		// Pages and answers hold people's details: a browser shouldn't keep them for the
		// back button after signing out, nor anything in between. Assets set their own.
		w.Header().Set("Cache-Control", "no-store")
		if a.Secure(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		// A browser says where a request came from. One from another site is refused, which
		// also covers the sign-in and sign-out forms that the JSON rule below can't. Agents
		// and the CLI send neither header and carry a key, so they pass.
		if !request.HasKey(r) {
			if err := sameOrigin.Check(r); err != nil {
				request.RefuseAs(w, r, http.StatusForbidden, "this request came from another site")
				return
			}
		}
		// Signed-in browsers send cookies; a cross-site form can't send JSON without a
		// CORS preflight, which only the enquiry route answers, and only for the sites an
		// organisation lists. The signed-out forms and the API key routes are exempt.
		if r.Method == http.MethodPost && !signedOutForm(r.URL.Path) &&
			!request.HasKey(r) && !strings.HasPrefix(r.Header.Get("content-type"), "application/json") {
			request.RefuseAs(w, r, http.StatusUnsupportedMediaType, "POST bodies must be application/json")
			return
		}
		routed.ServeHTTP(w, r)
	}), a.tracer)
}

// signedOutForm is a plain HTML form somebody with no session posts.
func signedOutForm(path string) bool {
	return strings.HasPrefix(path, "/c/") || strings.HasPrefix(path, "/u/")
}

// signInRoutes serve the React app's sign-in pages, each only where it can work.
func (a *App) signInRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", a.shell)
	mux.HandleFunc("GET /forgot", func(w http.ResponseWriter, r *http.Request) {
		if !a.MailOn() {
			http.NotFound(w, r)
			return
		}
		a.shell(w, r)
	})
	mux.HandleFunc("GET /reset/{token}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.s.PasswordTokenUser(r.Context(), r.PathValue("token")); err != nil {
			fail(w, r, identity.ErrBadLink, http.StatusGone)
			return
		}
		a.shell(w, r)
	})
	mux.HandleFunc("GET /login/sso", func(w http.ResponseWriter, r *http.Request) {
		if a.base == "" {
			http.NotFound(w, r)
			return
		}
		a.shell(w, r)
	})
	// Where a new member lands until they have chosen a password; everyone else changes
	// theirs in Settings.
	// The operator page's calls are each refused to anyone else; the page itself is the shell.
	mux.HandleFunc("GET /operator", a.member(a.shell))
	mux.HandleFunc("GET /password", a.member(func(w http.ResponseWriter, r *http.Request) {
		if !reqOf(r).User.MustChangePassword {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		a.shell(w, r)
	}))
}

func (a *App) EndSession(r *http.Request) {
	if c, err := r.Cookie(identity.SessionCookie); err == nil {
		if err := a.s.Logout(r.Context(), c.Value); err != nil {
			log.Print("signing out: ", err)
		}
	}
}

// front is the one page a signed-out visitor sees besides the sign-in form.
func (a *App) front(w http.ResponseWriter, r *http.Request) {
	if a.sessionUser(r) != nil {
		a.member(a.home)(w, r)
		return
	}
	a.frontPage(w, r)
}

// frontIntake is where the front page's form posts, and the origin a browser must be
// on for it. The intake route answers only the sites an organisation lists, so until
// this address is among them there is no form.
func (a *App) frontIntake(r *http.Request) (intake, origin string) {
	if a.frontOrg == "" {
		return "", ""
	}
	origin = identity.BrowserOrigin(a.baseURL(r))
	org, err := a.s.OrgBySlug(r.Context(), a.frontOrg)
	if err != nil || !org.Settings.TakesEnquiriesFrom(origin) {
		return "", ""
	}
	return "/o/" + org.Slug + "/intake", origin
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	q := reqOf(r)
	if len(q.Orgs) > 0 {
		m, _ := a.s.Membership(r.Context(), q.Orgs[0].ID, q.User.ID)
		http.Redirect(w, r, "/o/"+q.Orgs[0].Slug+"/"+identity.Landing(m), http.StatusSeeOther)
		return
	}
	if a.operators.Operator(q) {
		http.Redirect(w, r, "/operator", http.StatusSeeOther)
		return
	}
	// A session an organisation's provider began, whose day has run out, opens nothing.
	if q.Session.Limited {
		http.Redirect(w, r, "/login/sso?"+url.Values{"email": {q.User.Email}}.Encode(), http.StatusSeeOther)
		return
	}
	writeShell(w, request.LanguageOf(r), http.StatusOK, map[string]string{"page": "start"}, "Start an organisation at /api/v1/orgs.\n")
}

// serve starts even with no users: every page needs a sign-in, so nobody gets in
// until `prospector user add` has run against the same database.
func serve(ctx context.Context, a *App, addr string) error {
	if users, err := a.s.Users(ctx); noted(err) && users == 0 {
		log.Print("no users yet: create one with `prospector user add <email> <name>`")
	}
	if a.base == "" && len(a.social) > 0 {
		return say.New("signing in with Google, Microsoft or LinkedIn needs PROSPECTOR_URL: it is where the provider sends people back")
	}
	if a.base == "" && !strings.HasPrefix(addr, "127.0.0.1:") && !strings.HasPrefix(addr, "localhost:") {
		log.Print("PROSPECTOR_URL isn't set: the session cookie is marked Secure only when a proxy sends X-Forwarded-Proto: https")
	}
	if a.mail != nil && a.base == "" {
		log.Print("PROSPECTOR_URL isn't set: mail is off, because an emailed link needs the address to point at")
	}
	if a.jobs != nil {
		if err := a.scheduleSweeps(ctx); err != nil {
			return err
		}
		a.carryOver(ctx)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("listening on http://%s", addr)
	// A release is installed by stopping this process, so every merge sends one of these.
	asked, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	// Asked once, it stops listening for signals, so asking again stops it at once.
	context.AfterFunc(asked, stop)
	a.startWorkers(asked)
	return a.serveUntil(asked, ln, stopWithin)
}

// startWorkers sets serve's background work going until ctx ends; serveUntil waits for it.
func (a *App) startWorkers(ctx context.Context) {
	a.runs.Begin(ctx)
	if a.jobs != nil {
		a.workJobs(ctx)
	}
}

// stopWithin is how long requests in hand, mail on its way out and background work
// are given to finish. An agent's MCP stream never finishes by itself, so it is cut
// when this runs out.
const stopWithin = 10 * time.Second

// serveUntil answers requests until asked is done, then takes no new ones and lets
// those in hand finish.
func (a *App) serveUntil(asked context.Context, ln net.Listener, within time.Duration) error {
	srv := &http.Server{Handler: a.Routes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-asked.Done():
	}
	log.Print("stopping: finishing the requests in hand")
	grace, cancel := context.WithTimeout(context.WithoutCancel(asked), within)
	defer cancel()
	if err := srv.Shutdown(grace); err != nil {
		_ = srv.Close()
	}
	finished := make(chan struct{})
	go func() {
		a.loops.Wait()
		a.sending.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-grace.Done():
		log.Print("stopped with work still in hand")
	}
	return nil
}
