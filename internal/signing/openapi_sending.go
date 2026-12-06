package signing

import (
	"bytes"
	"context"

	"github.com/shutthegoatup/prospector/api"

	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
)

// whoFrom is where a member's signature or decline came from, for the record.
func whoFrom(ctx context.Context) Who {
	r := request.RequestFrom(ctx)
	return Who{IP: request.ClientIP(r), Browser: request.Browser(r)}
}

func (s SigningAPI) SendAgreement(ctx context.Context, in api.SendAgreementRequestObject) (api.SendAgreementResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("send {} to send it with the usual subject and 14 days")
	}
	q := request.ReqFrom(ctx)
	if err := s.App.CanSendAgreements(q.Org); err != nil {
		return nil, err
	}
	a, err := s.Store.SendAgreement(ctx, q.Org, in.Id, SendIn{Subject: in.Body.Subject, Message: in.Body.Message, Days: in.Body.Days}, q.User, q.Actor())
	if err != nil {
		return nil, err
	}
	return api.SendAgreement200JSONResponse(AgreementOut(*a)), nil
}

func (s SigningAPI) VoidAgreement(ctx context.Context, in api.VoidAgreementRequestObject) (api.VoidAgreementResponseObject, error) {
	reason := ""
	if in.Body != nil {
		reason = in.Body.Reason
	}
	q := request.ReqFrom(ctx)
	a, err := s.Store.VoidAgreement(ctx, q.Org.ID, in.Id, reason, q.Actor())
	if err != nil {
		return nil, err
	}
	return api.VoidAgreement200JSONResponse(AgreementOut(*a)), nil
}

func (s SigningAPI) ResendAgreementLink(ctx context.Context, in api.ResendAgreementLinkRequestObject) (api.ResendAgreementLinkResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.App.CanSendAgreements(q.Org); err != nil {
		return nil, err
	}
	if err := s.Store.ResendLink(ctx, q.Org.ID, in.Id, in.Recipient, q.Actor()); err != nil {
		return nil, err
	}
	return api.ResendAgreementLink204Response{}, nil
}

// member is the signed-in member asking: these operations are never a key's, and the
// scope check already refuses one (keyless), so there is always a person.
func member(ctx context.Context) (*request.Req, error) {
	q := request.ReqFrom(ctx)
	if q.User == nil || q.Key != nil {
		return nil, request.Refused{Text: say.New("only the member it is for signs, signed in; never a key")}
	}
	return q, nil
}

func (s SigningAPI) SignAgreementAsMember(ctx context.Context, in api.SignAgreementAsMemberRequestObject) (api.SignAgreementAsMemberResponseObject, error) {
	if in.Body == nil {
		return nil, say.New(`send {"typed_name": …, "consent": true}`)
	}
	q, err := member(ctx)
	if err != nil {
		return nil, err
	}
	sign := SignIn{Typed: in.Body.TypedName, Consent: in.Body.Consent, Values: map[int64]string{}}
	for _, v := range in.Body.Values {
		sign.Values[v.Field] = v.Value
	}
	if _, err := s.Store.MemberSign(ctx, q.Org, in.Id, q.User, sign, whoFrom(ctx)); err != nil {
		return nil, err
	}
	a, err := s.Store.Agreement(ctx, q.Org.ID, in.Id)
	if err != nil {
		return nil, err
	}
	return api.SignAgreementAsMember200JSONResponse(AgreementOut(*a)), nil
}

func (s SigningAPI) DeclineAgreementAsMember(ctx context.Context, in api.DeclineAgreementAsMemberRequestObject) (api.DeclineAgreementAsMemberResponseObject, error) {
	q, err := member(ctx)
	if err != nil {
		return nil, err
	}
	reason := ""
	if in.Body != nil {
		reason = in.Body.Reason
	}
	if _, err := s.Store.MemberDecline(ctx, q.Org, in.Id, q.User, reason, whoFrom(ctx)); err != nil {
		return nil, err
	}
	a, err := s.Store.Agreement(ctx, q.Org.ID, in.Id)
	if err != nil {
		return nil, err
	}
	return api.DeclineAgreementAsMember200JSONResponse(AgreementOut(*a)), nil
}

func (s SigningAPI) GetSealedAgreement(ctx context.Context, in api.GetSealedAgreementRequestObject) (api.GetSealedAgreementResponseObject, error) {
	a, data, err := s.Store.SealedDocument(ctx, request.ReqFrom(ctx).Org.ID, in.Id)
	if err != nil {
		return nil, err
	}
	return api.GetSealedAgreement200ApplicationpdfResponse{Body: bytes.NewReader(data), ContentLength: int64(len(data)),
		Headers: api.GetSealedAgreement200ResponseHeaders{ContentDisposition: SealedName(a)}}, nil
}
