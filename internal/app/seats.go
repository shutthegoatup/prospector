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

// standingExempt are the calls an organisation whose seats are no longer paid for can
// still make.
var standingExempt = map[string]bool{
	// Its ways back: fewer members, or paying.
	"RemoveMember": true, "StartSeats": true, "OpenSeatsCard": true, "OpenSeatsBilling": true,
	// Its data and the rights of the people in it, which don't wait on a bill.
	"ExportOrg": true, "ExportPerson": true, "ErasePerson": true, "AddSuppression": true,
	// Stopping what is already going, and a key that got out.
	"StopRun": true, "CancelCampaign": true, "RevokeKey": true,
	// Each person's own account.
	"ChangeMe": true, "ChangeMyPassword": true,
}

// seatStanding refuses a change to an organisation that seats.ReadOnly holds to reading.
func (a *App) seatStanding(f api.StrictHandlerFunc, op string) api.StrictHandlerFunc {
	if standingExempt[op] {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, in any) (any, error) {
		q, _ := ctx.Value(request.ReqKey{}).(*request.Req)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && q != nil && q.Org != nil {
			if err := a.s.CheckWrites(ctx, q.Org.ID); err != nil {
				return nil, err
			}
		}
		return f(ctx, w, r, in)
	}
}

// readTools are the agent tools that change nothing, which a read-only organisation's
// agents keep. A tool not listed is held to be a change.
var readTools = map[string]bool{"guidance": true, "search": true, "get_company": true, "list_due": true, "list_tasks": true, "get_task": true}

func (a *App) seatStandingCalls(org int64) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && !readTools[p.Name] {
				if err := a.s.CheckWrites(ctx, org); err != nil {
					var text say.Sayer = request.ReadOnly
					if _, ok := errors.AsType[*entitlement.Denial](err); !ok {
						_, text = telling("tool "+p.Name, err, statusOf(err))
					}
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text.Error()}}}, nil
				}
			}
			return next(ctx, method, req)
		}
	}
}
