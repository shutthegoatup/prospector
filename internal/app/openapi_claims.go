package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// claimHolder is who a claim is kept for: the member, or the key, since two members
// can share a name.
func claimHolder(q *request.Req) string {
	if q.Key != nil {
		return "key:" + strconv.FormatInt(q.Key.ID, 10)
	}
	return "user:" + strconv.FormatInt(q.User.ID, 10)
}

func claimOut(c store.OutreachClaim, holder string) api.OutreachClaim {
	return api.OutreachClaim{Id: c.ID, CompanyId: c.CompanyID, OfferingId: c.OfferingID, By: c.Actor, Mine: c.Holder == holder, Since: c.ClaimedAt, Until: c.ExpiresAt}
}

func (s apiServer) ClaimCompany(ctx context.Context, in api.ClaimCompanyRequestObject) (api.ClaimCompanyResponseObject, error) {
	q := request.ReqFrom(ctx)
	c, err := s.ResearchAPI.Records.ContactByID(q.Org.ID, in.Body.ContactId)
	if err != nil {
		return nil, err
	}
	if c.CompanyID == nil {
		return nil, say.New("someone with no company can't be claimed")
	}
	holder := claimHolder(q)
	claim, taken, err := s.ResearchAPI.Records.ClaimCompany(q.Org.ID, *c.CompanyID, c.OfferingID, holder, q.Actor(), in.Body.TakeOver, time.Now())
	if err != nil {
		return nil, err
	}
	if !taken {
		return nil, request.Typed{Status: http.StatusConflict, Kind: api.ProblemTypeClaimed, Text: say.Errorf("%s is working this company", store.AgentName(claim.Actor))}
	}
	return api.ClaimCompany200JSONResponse(claimOut(claim, holder)), nil
}

func (s apiServer) LetGoOfClaim(ctx context.Context, in api.LetGoOfClaimRequestObject) (api.LetGoOfClaimResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.ResearchAPI.Records.LetGoOfClaim(q.Org.ID, in.Id, claimHolder(q)); err != nil {
		return nil, err
	}
	return api.LetGoOfClaim204Response{}, nil
}

func (s apiServer) MarkOutcome(ctx context.Context, in api.MarkOutcomeRequestObject) (api.MarkOutcomeResponseObject, error) {
	q := request.ReqFrom(ctx)
	err := s.ResearchAPI.Research.AgentMark(q.Org.ID, request.Worker(q), research.MarkIn{ContactID: in.Body.ContactId, Step: string(in.Body.Step), Date: in.Body.Date, Note: in.Body.Note, FromCard: string(in.Body.FromCard)})
	if marked, ok := errors.AsType[crm.AlreadyMarked](err); ok {
		return nil, request.Typed{Status: http.StatusConflict, Kind: api.ProblemTypeAlreadyMarked, Text: marked.Text}
	}
	if err != nil {
		return nil, err
	}
	if c, err := s.ResearchAPI.Records.ContactByID(q.Org.ID, in.Body.ContactId); err == nil && c.CompanyID != nil {
		if err := s.ResearchAPI.Records.ClaimDone(q.Org.ID, *c.CompanyID, c.OfferingID, claimHolder(q)); err != nil {
			return nil, err
		}
	}
	return api.MarkOutcome200JSONResponse{Ok: true}, nil
}

// withClaims puts on each card who is working its company for its offering, and who for
// others, then moves those someone else has to the bottom. A conversation's next step
// is its deal owner's, so it is never claimed.
func (a *App) withClaims(q *request.Req, cards []Card, now time.Time) error {
	claims, err := a.s.LiveClaims(q.Org.ID, now)
	if err != nil {
		return err
	}
	offerings, err := a.s.Offerings(q.Org.ID)
	if err != nil {
		return err
	}
	names := map[int64]string{}
	for _, o := range offerings {
		names[o.ID] = o.Name
	}
	holder := claimHolder(q)
	byCompany := map[int64][]store.OutreachClaim{}
	for _, c := range claims {
		byCompany[c.CompanyID] = append(byCompany[c.CompanyID], c)
	}
	for i := range cards {
		c := &cards[i]
		c.Offering = names[c.OfferingID]
		if c.Step == "next" || c.CompanyID == nil {
			continue
		}
		for _, cl := range byCompany[*c.CompanyID] {
			switch {
			case cl.OfferingID == c.OfferingID:
				out := claimOut(cl, holder)
				c.Claim = &out
			case cl.Holder != holder:
				c.Elsewhere = append(c.Elsewhere, api.ClaimElsewhere{By: cl.Actor, Offering: names[cl.OfferingID]})
			}
		}
	}
	othersLast(cards)
	return nil
}
