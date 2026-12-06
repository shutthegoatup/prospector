package research

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// ClaimHolder is who a claim is kept for: the member, or the key, since two members
// can share a name.
func ClaimHolder(q *request.Req) string {
	if q.Key != nil {
		return "key:" + strconv.FormatInt(q.Key.ID, 10)
	}
	return "user:" + strconv.FormatInt(q.User.ID, 10)
}

func ClaimOut(c store.OutreachClaim, holder string) api.OutreachClaim {
	return api.OutreachClaim{Id: c.ID, CompanyId: c.CompanyID, OfferingId: c.OfferingID, By: c.Actor, Mine: c.Holder == holder, Since: c.ClaimedAt, Until: c.ExpiresAt}
}

func (s ResearchAPI) ClaimCompany(ctx context.Context, in api.ClaimCompanyRequestObject) (api.ClaimCompanyResponseObject, error) {
	q := request.ReqFrom(ctx)
	c, err := s.Records.ContactByID(ctx, q.Org.ID, in.Body.ContactId)
	if err != nil {
		return nil, err
	}
	if c.CompanyID == nil {
		return nil, say.New("someone with no company can't be claimed")
	}
	holder := ClaimHolder(q)
	claim, taken, err := s.Records.ClaimCompany(ctx, q.Org.ID, *c.CompanyID, c.OfferingID, holder, q.Actor(), in.Body.TakeOver, time.Now())
	if err != nil {
		return nil, err
	}
	if !taken {
		return nil, request.Typed{Status: http.StatusConflict, Kind: api.ProblemTypeClaimed, Text: say.Errorf("%s is working this company", store.AgentName(claim.Actor))}
	}
	return api.ClaimCompany200JSONResponse(ClaimOut(claim, holder)), nil
}

func (s ResearchAPI) LetGoOfClaim(ctx context.Context, in api.LetGoOfClaimRequestObject) (api.LetGoOfClaimResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.Records.LetGoOfClaim(ctx, q.Org.ID, in.Id, ClaimHolder(q)); err != nil {
		return nil, err
	}
	return api.LetGoOfClaim204Response{}, nil
}

func (s ResearchAPI) MarkOutcome(ctx context.Context, in api.MarkOutcomeRequestObject) (api.MarkOutcomeResponseObject, error) {
	q := request.ReqFrom(ctx)
	err := s.Research.AgentMark(ctx, q.Org.ID, request.Worker(q), MarkIn{ContactID: in.Body.ContactId, Step: string(in.Body.Step), Date: in.Body.Date, Note: in.Body.Note, FromCard: string(in.Body.FromCard)})
	if marked, ok := errors.AsType[crm.AlreadyMarked](err); ok {
		return nil, request.Typed{Status: http.StatusConflict, Kind: api.ProblemTypeAlreadyMarked, Text: marked.Text}
	}
	if err != nil {
		return nil, err
	}
	if c, err := s.Records.ContactByID(ctx, q.Org.ID, in.Body.ContactId); err == nil && c.CompanyID != nil {
		if err := s.Records.ClaimDone(ctx, q.Org.ID, *c.CompanyID, c.OfferingID, ClaimHolder(q)); err != nil {
			return nil, err
		}
	}
	return api.MarkOutcome200JSONResponse{Ok: true}, nil
}
