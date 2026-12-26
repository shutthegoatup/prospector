package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/apidoc"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/webhooks"

	"github.com/shutthegoatup/prospector/internal/slicesx"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/onboarding"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/sales"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/seats"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/specfilter"
	"github.com/shutthegoatup/prospector/internal/tickets"
	"github.com/shutthegoatup/prospector/internal/today"
)

// The API in api/openapi.yaml is the one way to do anything: the web app calls it with
// its session, agents and scripts with a key. api.gen.go is generated from the spec.

// apiServer implements the spec's operations.
type apiServer struct {
	a *App
	signing.SigningAPI
	sales.SalesAPI
	tickets.TicketsAPI
	onboarding.OnboardingAPI
	marketing.MarketingAPI
	crm.CRMAPI
	privacy.PrivacyAPI
	webhooks.WebhooksAPI
	research.ResearchAPI
	agents.AgentsAPI
	identity.IdentityAPI
	today.TodayAPI
	seats.SeatsAPI
}

// newAPIServer hands each product's operations the part of the store they use.
func newAPIServer(a *App) apiServer {
	return apiServer{a: a,
		ResearchAPI: research.ResearchAPI{Research: &a.s.ResearchStore, Finding: &a.s.ProspectingStore, Records: &a.s.CRMStore, Runs: a.runs, Enrichment: a.enrichment},
		Runner:      a.runs,
		PrivacyAPI:  privacy.PrivacyAPI{Store: &a.s.PrivacyStore},
		Endpoints:   &a.s.WebhookStore,
		Sender:      a.deliverer,
		CRMAPI:      crm.CRMAPI{Records: &a.s.CRMStore},
		SigningAPI:  signing.SigningAPI{Store: &a.s.AgreementStore, App: a},
		Enquiries:   &a.s.EnquiryStore, Mail: a,
		OnboardingAPI: onboarding.OnboardingAPI{Steps: &a.s.OnboardingStore, Customers: &a.s.CustomerStore, App: a},
		MarketingAPI:  marketing.MarketingAPI{Campaigns: &a.s.OutreachStore, Suppression: &a.s.SuppressionStore, App: a},
		Pipeline:      &a.s.DealStore, Subscriptions: &a.s.SubscriptionStore,
		People: &a.s.CRMStore, Onboarding: &a.s.OnboardingStore,
		IdentityAPI: identity.IdentityAPI{Store: &a.s.IdentityStore, SSO: &a.s.SSOStore, Auth: a.auth},
		TodayAPI:    a.today,
		Seats:       &a.s.SeatStore, Billing: a.seats,
	}
}

var _ api.StrictServerInterface = apiServer{}

// routeAPI puts the spec's operations on the mux, each behind who-is-asking and the
// scope its operation names.
func (a *App) routeAPI(mux *http.ServeMux) {
	spec, err := api.Routed()
	if err != nil {
		log.Fatalf("the API spec: %v", err)
	}
	scopes, account, keysOnly, agentOps := map[string][]string{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	opOf, operatorOps := map[string]string{}, map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			opOf[method+" "+path] = op.OperationID
			if s := apidoc.OpScopes(op); len(s) > 0 {
				scopes[op.OperationID] = s
				if !sessionAllowed(op) {
					keysOnly[method+" "+path], agentOps[op.OperationID] = true, true
				}
			}
			if slices.Contains(op.Tags, "account") {
				account[method+" "+path] = true
			}
			if slices.Contains(op.Tags, "operator") {
				operatorOps[op.OperationID] = true
			}
		}
	}
	doc, err := api.SpecJSON()
	if err != nil {
		log.Fatalf("the API spec: %v", err)
	}
	mux.HandleFunc("GET /api/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(doc)
	})

	strict := api.NewStrictHandlerWithOptions(newAPIServer(a), []api.StrictMiddlewareFunc{func(f api.StrictHandlerFunc, _ string) api.StrictHandlerFunc { return listURL(f) }, signing.Uploads(answerLimit), answerAfterBody(agentOps), a.seatStanding, withRequest, a.withSite}, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			// The agents' operations say it as the routes they came from did.
			if keysOnly[r.Pattern] {
				request.WriteProblem(w, r, http.StatusBadRequest, say.Errorf("bad request body: %s", err.Error()))
				return
			}
			request.WriteProblem(w, r, http.StatusBadRequest, say.New(err.Error()))
		},
		ResponseErrorHandlerFunc: apiFail,
	})
	var router api.ServeMux = mux
	if watchAPI != nil {
		router = watchAPI(mux)
	}
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseRouter: router,
		// The last runs first: a request is checked against the spec once its caller is known
		// and allowed to make it.
		Middlewares: []api.MiddlewareFunc{specfilter.Requests(spec, func(w http.ResponseWriter, r *http.Request, err error) {
			// The agents' operations say a body is bad as the routes they came from did.
			if keysOnly[r.Pattern] && isBodyRefusal(err) {
				request.WriteProblem(w, r, http.StatusBadRequest, say.Errorf("bad request body: %s", err.Error()))
				return
			}
			refuseBadRequest(w, r, err)
		}), a.apiScope(scopes, opOf, operatorOps), a.apiCaller(account, keysOnly), noEmptyLink},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			request.WriteProblem(w, r, http.StatusBadRequest, say.New(err.Error()))
		},
	})
}

// refuseBadRequest answers a request the spec refuses.
func refuseBadRequest(w http.ResponseWriter, r *http.Request, err error) {
	request.WriteProblem(w, r, http.StatusBadRequest, say.New(err.Error()))
}

func isBodyRefusal(err error) bool {
	var re *openapi3filter.RequestError
	return errors.As(err, &re) && re.RequestBody != nil
}

// answerAfterBody starts an agent operation's answer clock once its body is in, as
// the routes it came from did, so a slow upload doesn't use up the time to answer.
func answerAfterBody(ops map[string]bool) api.StrictMiddlewareFunc {
	return func(f api.StrictHandlerFunc, op string) api.StrictHandlerFunc {
		if !ops[op] {
			return f
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, in any) (any, error) {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(answerLimit))
			return f(ctx, w, r, in)
		}
	}
}

// agentBodyLimit is the most an agent's write may send.
const agentBodyLimit = 64 << 20

// watchAPI, when set, wraps the router the operations go on, so the tests can hold
// the spec to what the server really answers.
var watchAPI func(*http.ServeMux) api.ServeMux

// apiCaller works out who is asking: a key, or a signed-in member of the organisation.
// The account operations, named by route, are asked by whoever is there; those whose
// security names only a key are for keys alone.
func (a *App) apiCaller(account, keysOnly map[string]bool) api.MiddlewareFunc {
	return func(next http.Handler) http.Handler { return a.caller(account, keysOnly, next) }
}

func (a *App) caller(account, keysOnly map[string]bool, next http.Handler) http.Handler {
	member := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if request.HasKey(r) && r.PathValue("org") == "" {
			request.WriteProblem(w, r, http.StatusForbidden, say.New("a key belongs to one organisation and can't start another: sign in to do that"))
			return
		}
		if request.HasKey(r) || keysOnly[r.Pattern] {
			// What a key sends is held to what the routes it came from always took.
			if keysOnly[r.Pattern] {
				r.Body = http.MaxBytesReader(w, r.Body, agentBodyLimit)
			}
			a.agent("", next.ServeHTTP)(w, r)
			return
		}
		if _, u := a.Session(r); u == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="prospector"`)
			request.WriteTyped(w, r, http.StatusUnauthorized, api.ProblemTypeSignedOut, say.New("sign in, or send an API key: Authorization: Bearer pk_…"))
			return
		}
		a.member(next.ServeHTTP)(w, r)
	})
	anyone := a.accountCaller(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if account[r.Pattern] {
			anyone.ServeHTTP(w, r)
			return
		}
		member.ServeHTTP(w, r)
	})
}

// apiScope holds an operation to its scope: a key needs it granted; a member has everything
// but configuring, which needs an owner.
// It runs before the body is read, so a caller who may not make an operation hears that
// whatever they sent.
func (a *App) apiScope(scopes map[string][]string, opOf map[string]string, operatorOps map[string]bool) api.MiddlewareFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op := opOf[r.Pattern]
			q, need := request.ReqFrom(r.Context()), scopes[op]
			switch {
			// One that names no key scope is for people signed in, never a key.
			case q.Key != nil && (keyless[op] || len(need) == 0):
				refuseKeys(w, r, op)
				return
			// Running the server is the host's say alone, whatever anyone owns.
			case operatorOps[op] && !a.operators.Operator(q):
				request.WriteProblem(w, r, http.StatusForbidden, say.New("only whoever runs this server can do that"))
				return
			case q.Key != nil && !slices.ContainsFunc(need, q.Key.Has):
				challenge(w, r, http.StatusForbidden, "insufficient_scope", need[0], say.Errorf("this key lacks the %s scope", strings.Join(need, " or ")))
				return
			case q.Key == nil && slices.ContainsFunc(need, identity.OwnersOnly) && !q.Owner():
				request.WriteProblem(w, r, http.StatusForbidden, say.New("only an owner of this organisation can change that"))
				return
			case q.Key == nil && q.Org != nil && !q.Member.Works(opArea[op]):
				request.WriteProblem(w, r, http.StatusForbidden, areaRefusal(opArea[op]))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// sessionAllowed is whether a person signed in may make op, besides a key.
func sessionAllowed(op *openapi3.Operation) bool {
	if op.Security == nil {
		return true
	}
	for _, req := range *op.Security {
		if _, ok := req["session"]; ok {
			return true
		}
	}
	return false
}

func (s apiServer) ListRuns(ctx context.Context, in api.ListRunsRequestObject) (api.ListRunsResponseObject, error) {
	org := request.ReqFrom(ctx).Org.ID
	if _, err := s.a.s.TaskByID(ctx, org, in.Task); err != nil {
		return nil, err
	}
	runs, err := s.a.s.AgentRuns(ctx, org, in.Task, 0)
	if err != nil {
		return nil, err
	}
	runs, next, err := paging.ListPage(runs, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListRuns200JSONResponse{Headers: api.ListRuns200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = slicesx.Map(runs, research.RunOut), next
	return out, nil
}

// The account operations sign people in and out, so they are asked by whoever is there:
// signed in, signed out, or still to choose their own password. Only a key is refused.
func (a *App) accountCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if request.HasKey(r) {
			request.WriteProblem(w, r, http.StatusForbidden, say.New("a key can't sign in, sign out or change a password: a person does that in a browser"))
			return
		}
		// Anyone may send these, so none is let run to more than an address and a password need.
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		sess, u := a.Session(r)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), request.ReqKey{}, &request.Req{User: u, Session: sess})))
	})
}
