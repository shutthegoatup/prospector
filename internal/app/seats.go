package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shutthegoatup/mayi"
	"github.com/shutthegoatup/mayi/authzen"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
)

// newChecker answers every check from the request asking it: who they are and their
// organisation, which is the only one anything is known of.
func newChecker(s *Store) *mayi.Checker {
	return mayi.New(access.Catalogue, mayi.Sources{
		Tenants: func(ctx context.Context, resources []mayi.Resource) ([]mayi.Tenant, error) {
			org := request.ReqFrom(ctx).Org
			tenants := make([]mayi.Tenant, len(resources))
			for i, r := range resources {
				if org != nil && r == orgResource(org.Slug) {
					tenants[i] = mayi.Tenant(strconv.FormatInt(org.ID, 10))
				}
			}
			return tenants, nil
		},
		Permissions: func(ctx context.Context, queries []mayi.Located) ([]mayi.Permission, error) {
			q := request.ReqFrom(ctx)
			asking, someone := subjectOf(q)
			out := make([]mayi.Permission, len(queries))
			for i, l := range queries {
				out[i] = mayi.NotPermitted
				// What a key may do its scopes have said already, for the operation or the tool.
				if l.Tenant != "" && someone && l.Subject == asking && (q.Key != nil || access.May(q.Member, l.Action)) {
					out[i] = mayi.Permitted
				}
			}
			return out, nil
		},
		Standing: func(ctx context.Context, t mayi.Tenant) (mayi.Standing, error) {
			org, err := strconv.ParseInt(string(t), 10, 64)
			if err != nil {
				return mayi.Standing{}, err
			}
			st, err := s.SeatStanding(ctx, org)
			return st.Standing, err
		},
		Usage: func(ctx context.Context, t mayi.Tenant, _ []mayi.Limit) (map[mayi.Limit]mayi.Usage, error) {
			org, err := strconv.ParseInt(string(t), 10, 64)
			if err != nil {
				return nil, err
			}
			used, err := s.SeatUsage(ctx, org)
			return map[mayi.Limit]mayi.Usage{access.Members: used}, err
		},
	})
}

func orgResource(slug string) mayi.Resource { return mayi.Resource{Type: access.Org, ID: slug} }

// subjectOf is who q is, as a check names them, and false for no one.
func subjectOf(q *request.Req) (mayi.Subject, bool) {
	switch {
	case q.Key != nil:
		return mayi.Subject{Type: "key", ID: strconv.FormatInt(q.Key.ID, 10)}, true
	case q.User != nil:
		return mayi.Subject{Type: "user", ID: strconv.FormatInt(q.User.ID, 10)}, true
	}
	return mayi.Subject{}, false
}

// may is nil when whoever ctx's request is from may do action in its organisation.
func (a *App) may(ctx context.Context, action mayi.Action) error {
	q := request.ReqFrom(ctx)
	who, _ := subjectOf(q)
	return request.Allowed(a.checker.Check(ctx, mayi.Query{Subject: who, Action: action, Resource: orgResource(q.Org.Slug)}))
}

// mayCall refuses a call the organisation's standing doesn't allow.
func (a *App) mayCall(f api.StrictHandlerFunc, op string) api.StrictHandlerFunc {
	action := actionOf(op)
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, in any) (any, error) {
		if q, _ := ctx.Value(request.ReqKey{}).(*request.Req); q != nil && q.Org != nil {
			if err := a.may(ctx, action); err != nil {
				return nil, err
			}
		}
		return f(ctx, w, r, in)
	}
}

// readTools are the agent tools that change nothing. A tool not listed is held to be a
// change.
var readTools = map[string]bool{"guidance": true, "search": true, "get_company": true, "list_due": true, "list_tasks": true, "get_task": true}

func (a *App) mayCallTools(q *request.Req) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			as := context.WithValue(ctx, request.ReqKey{}, q)
			switch p := req.GetParams().(type) {
			case *mcp.CallToolParamsRaw:
				action := access.ChangeSales
				if readTools[p.Name] {
					action = access.Read
				}
				if err := a.may(as, action); err != nil {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: refusalSaid("tool "+p.Name, err).Error()}}}, nil
				}
			case *mcp.GetPromptParams:
				// A prompt carries the organisation's data, a task's brief, so it is a read.
				if err := a.may(as, access.Read); err != nil {
					return nil, errors.New(refusalSaid("prompt "+p.Name, err).Error())
				}
			}
			return next(ctx, method, req)
		}
	}
}

// refusalSaid is what an agent is told of an error from may.
func refusalSaid(what string, err error) say.Sayer {
	if no, ok := errors.AsType[request.Refusal](err); ok && no.Reason() == mayi.ReasonStanding {
		return request.StandingText(no.Stage())
	}
	_, text := telling(what, err, statusOf(err))
	return text
}

// evaluations answers a page's checks as AuthZEN asks them, about the session's own person.
func evaluations(c *mayi.Checker) http.Handler {
	return authzen.NewServer(c, authzen.Session(func(r *http.Request) (mayi.Subject, bool) {
		return subjectOf(request.ReqFrom(r.Context()))
	})).Evaluations()
}

func (s apiServer) EvaluateAccess(ctx context.Context, in api.EvaluateAccessRequestObject) (api.EvaluateAccessResponseObject, error) {
	r := request.RequestFrom(ctx).Clone(ctx)
	r.Body = io.NopCloser(bytes.NewReader(*in.Body))
	return evaluated{s.a.evaluations, r}, nil
}

type evaluated struct {
	by http.Handler
	r  *http.Request
}

func (e evaluated) VisitEvaluateAccessResponse(w http.ResponseWriter) error {
	e.by.ServeHTTP(&problemWriter{ResponseWriter: w, r: e.r}, e.r)
	return nil
}

// problemWriter turns the plain text authzen refuses a request with into a Problem.
type problemWriter struct {
	http.ResponseWriter
	r      *http.Request
	status int
}

func (w *problemWriter) WriteHeader(status int) {
	if w.status = status; status < http.StatusBadRequest {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *problemWriter) Write(b []byte) (int, error) {
	if w.status < http.StatusBadRequest {
		return w.ResponseWriter.Write(b)
	}
	request.WriteProblem(w.ResponseWriter, w.r, w.status, say.New(strings.TrimSpace(string(b))))
	return len(b), nil
}
