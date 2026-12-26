package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shutthegoatup/billing/entitlement"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
)

// openWhenLocked are the calls an organisation can make whatever its standing: paying
// and its card, fewer members, its data and its people's rights, stopping what is going
// and a key that got out, and what the app needs to reach them.
var openWhenLocked = map[string]bool{
	"GetSeats": true, "OpenSeatsCard": true, "OpenSeatsBilling": true,
	"ListMembers": true, "RemoveMember": true,
	"ExportOrg": true, "ExportPerson": true, "ErasePerson": true, "AddSuppression": true,
	"StopRun": true, "CancelCampaign": true, "RevokeKey": true,
	"GetNav": true, "GetMe": true, "ChangeMyPassword": true,
}

// openWhenReadOnly are the changes, beyond openWhenLocked, that an organisation can make
// while it can be read: each person's own settings.
var openWhenReadOnly = map[string]bool{"ChangeMe": true}

// changePlan are the calls that take out or change what the organisation pays for,
// which a standing blocking changes refuses (Kill Bill's blockChange) and one blocking
// only writes allows, since paying is the way out of it.
var changePlan = map[string]bool{"StartSeats": true}

// seatStanding refuses a call the organisation's standing doesn't allow.
func (a *App) seatStanding(f api.StrictHandlerFunc, op string) api.StrictHandlerFunc {
	if openWhenLocked[op] {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, in any) (any, error) {
		q, _ := ctx.Value(request.ReqKey{}).(*request.Req)
		if q != nil && q.Org != nil {
			access := entitlement.Write
			switch {
			case changePlan[op]:
				access = entitlement.Change
			case r.Method == http.MethodGet || r.Method == http.MethodHead || openWhenReadOnly[op]:
				access = entitlement.Read
			}
			if err := a.s.CheckAccess(ctx, q.Org.ID, access); err != nil {
				return nil, err
			}
		}
		return f(ctx, w, r, in)
	}
}

// readTools are the agent tools that change nothing. A tool not listed is held to be a
// change.
var readTools = map[string]bool{"guidance": true, "search": true, "get_company": true, "list_due": true, "list_tasks": true, "get_task": true}

func (a *App) seatStandingCalls(org int64) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch p := req.GetParams().(type) {
			case *mcp.CallToolParamsRaw:
				access := entitlement.Write
				if readTools[p.Name] {
					access = entitlement.Read
				}
				if err := a.s.CheckAccess(ctx, org, access); err != nil {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: standingSaid("tool "+p.Name, err).Error()}}}, nil
				}
			case *mcp.GetPromptParams:
				// A prompt carries the organisation's data, a task's brief, so it is a read.
				if err := a.s.CheckAccess(ctx, org, entitlement.Read); err != nil {
					return nil, errors.New(standingSaid("prompt "+p.Name, err).Error())
				}
			}
			return next(ctx, method, req)
		}
	}
}

// standingSaid is what an agent is told of a refusal from CheckAccess.
func standingSaid(what string, err error) say.Sayer {
	if _, ok := errors.AsType[*entitlement.Denial](err); ok {
		return request.StandingText(err)
	}
	_, text := telling(what, err, statusOf(err))
	return text
}
