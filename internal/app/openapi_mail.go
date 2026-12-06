package app

import (
	"context"
	"net/url"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
)

func mailOut(v MailView) api.MailServer {
	return api.MailServer{Host: v.Host, Port: v.Port, Username: v.Username, Sender: v.Sender, HasPassword: v.HasPassword, SiteMail: v.SiteMail}
}

func (s apiServer) mailServerOut(ctx context.Context, org int64) api.MailServer {
	out := mailOut(s.a.mailView(ctx, org))
	out.HasBounceHook = s.a.s.HasBounceHook(ctx, org)
	return out
}

func (s apiServer) GetMailServer(ctx context.Context, _ api.GetMailServerRequestObject) (api.GetMailServerResponseObject, error) {
	return api.GetMailServer200JSONResponse(s.mailServerOut(ctx, request.ReqFrom(ctx).Org.ID)), nil
}

func (s apiServer) MakeBounceHook(ctx context.Context, _ api.MakeBounceHookRequestObject) (api.MakeBounceHookResponseObject, error) {
	base := s.a.secureBase()
	if base == nil {
		return nil, say.New("Postmark needs this server's public https address (PROSPECTOR_URL) to post to") //nolint:staticcheck // Postmark is a name
	}
	org := request.ReqFrom(ctx).Org
	secret, err := s.a.s.NewBounceHook(ctx, org.ID, request.ReqFrom(ctx).Actor())
	if err != nil {
		return nil, err
	}
	hook := *base
	hook.Path, hook.User = "/hooks/postmark", url.UserPassword(org.Slug, secret)
	return api.MakeBounceHook200JSONResponse{Url: hook.String(), Username: org.Slug, Password: secret}, nil
}

func (s apiServer) DropBounceHook(ctx context.Context, _ api.DropBounceHookRequestObject) (api.DropBounceHookResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.a.s.DropBounceHook(ctx, q.Org.ID, q.Actor()); err != nil {
		return nil, err
	}
	return api.DropBounceHook204Response{}, nil
}

func (s apiServer) SaveMailServer(ctx context.Context, in api.SaveMailServerRequestObject) (api.SaveMailServerResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("send the server: {\"host\": \"smtp.example.com\", \"port\": 587, …}, or an empty host for none")
	}
	org := request.ReqFrom(ctx).Org.ID
	b := in.Body
	if _, err := s.a.saveMail(ctx, org, mailIn{Host: b.Host, Port: b.Port, Username: b.Username, Password: b.Password, Sender: b.Sender}, request.ReqFrom(ctx).Actor()); err != nil {
		return nil, err
	}
	return api.SaveMailServer200JSONResponse(s.mailServerOut(ctx, org)), nil
}

func (s apiServer) TestMailServer(ctx context.Context, _ api.TestMailServerRequestObject) (api.TestMailServerResponseObject, error) {
	q, err := request.Someone(ctx)
	if err != nil {
		return nil, err
	}
	msg, err := s.a.testMail(ctx, q)
	if err != nil {
		return nil, err
	}
	return api.TestMailServer200JSONResponse{Message: msg}, nil
}
