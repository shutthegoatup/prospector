package identity

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/shutthegoatup/prospector/internal/slicesx"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

func meOut(u *store.User, m *store.Membership) api.Me {
	return api.Me{UserId: u.ID, Name: u.Name, Email: u.Email, Role: api.MeRole(m.Role), HasPassword: u.HasPassword(),
		CallerName: m.CallerName, Signature: m.Signature, Language: u.Language}
}

func (s IdentityAPI) GetMe(ctx context.Context, _ api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	q, err := request.Someone(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetMe200JSONResponse(meOut(q.User, q.Member)), nil
}

func (s IdentityAPI) ChangeMe(ctx context.Context, in api.ChangeMeRequestObject) (api.ChangeMeResponseObject, error) {
	q, err := request.Someone(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil {
		return nil, say.New("send what changes, such as {\"signature\": \"Ada\"}")
	}
	m, u := *q.Member, *q.User
	if lang := in.Body.Language; lang != nil && *lang != u.Language {
		if *lang != "" && !request.Speaks(*lang) {
			return nil, say.Errorf("Prospector isn't translated into %q", *lang)
		}
		if err := s.Store.SetLanguage(ctx, u.ID, *lang); err != nil {
			return nil, err
		}
		u.Language = *lang
	}
	if in.Body.CallerName != nil || in.Body.Signature != nil {
		request.Put(&m.CallerName, in.Body.CallerName)
		request.Put(&m.Signature, in.Body.Signature)
		if err := s.Store.SaveVoice(ctx, q.Org.ID, q.User.ID, m.CallerName, m.Signature); err != nil {
			return nil, err
		}
		m.CallerName, m.Signature = strings.TrimSpace(m.CallerName), strings.TrimSpace(m.Signature)
	}
	return api.ChangeMe200JSONResponse(meOut(&u, &m)), nil
}

// passwordChangedResponse carries the device cookie the new password vouches for.
type passwordChangedResponse struct{ device *http.Cookie }

func (p passwordChangedResponse) VisitChangeMyPasswordResponse(w http.ResponseWriter) error {
	if p.device != nil {
		http.SetCookie(w, p.device)
	}
	return api.ChangeMyPassword200JSONResponse{Message: passwordChanged}.VisitChangeMyPasswordResponse(w)
}

func (s IdentityAPI) ChangeMyPassword(ctx context.Context, in api.ChangeMyPasswordRequestObject) (api.ChangeMyPasswordResponseObject, error) {
	q, err := request.Someone(ctx)
	if err != nil {
		return nil, err
	}
	if in.Body == nil {
		return nil, say.New("send the current password and the new one: {\"current\": \"…\", \"new\": \"…\"}")
	}
	device, wait, err := s.Auth.passwordChange(request.RequestFrom(ctx), q.User, in.Body.Current, in.Body.New)
	if wait > 0 {
		return nil, request.Throttled(wait)
	}
	if err != nil {
		return nil, err
	}
	return passwordChangedResponse{device}, nil
}

func memberOut(m Member) api.Member {
	areas := []api.MemberAreas{}
	for _, ar := range Areas {
		if m.Works(ar.Name) {
			areas = append(areas, api.MemberAreas(ar.Name))
		}
	}
	return api.Member{UserId: m.UserID, Name: m.Name, Email: m.Email, Role: api.MemberRole(m.Role), Areas: areas}
}

func (s IdentityAPI) ListMembers(ctx context.Context, in api.ListMembersRequestObject) (api.ListMembersResponseObject, error) {
	all, err := s.Store.Members(ctx, request.ReqFrom(ctx).Org.ID)
	if err != nil {
		return nil, err
	}
	page, next, err := paging.ListPage(all, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListMembers200JSONResponse{Headers: api.ListMembers200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = slicesx.Map(page, memberOut), next
	return out, nil
}

func (s IdentityAPI) member(ctx context.Context, org, user int64) (api.Member, error) {
	all, err := s.Store.Members(ctx, org)
	if err != nil {
		return api.Member{}, err
	}
	i := slices.IndexFunc(all, func(m Member) bool { return m.UserID == user })
	if i < 0 {
		return api.Member{}, store.NoSuch("that person isn't in this organisation")
	}
	return memberOut(all[i]), nil
}

func (s IdentityAPI) AddMember(ctx context.Context, in api.AddMemberRequestObject) (api.AddMemberResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("say who: {\"email\": \"…\"}")
	}
	msg, err := s.Auth.addMember(ctx, request.ReqFrom(ctx), memberIn{Email: in.Body.Email, Name: in.Body.Name, Role: string(in.Body.Role)})
	if err != nil {
		return nil, err
	}
	return api.AddMember201JSONResponse{Message: msg}, nil
}

func (s IdentityAPI) ChangeMember(ctx context.Context, in api.ChangeMemberRequestObject) (api.ChangeMemberResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("send what changes, such as {\"role\": \"owner\"} or {\"areas\": [\"sales\"]}")
	}
	org := request.ReqFrom(ctx).Org.ID
	if _, err := s.member(ctx, org, in.User); err != nil {
		return nil, err
	}
	if in.Body.Role != "" {
		if err := s.Store.SetRole(ctx, org, in.User, string(in.Body.Role), request.ReqFrom(ctx).Actor()); err != nil {
			return nil, err
		}
	}
	if in.Body.Areas != nil {
		areas := []string{}
		for _, ar := range *in.Body.Areas {
			areas = append(areas, string(ar))
		}
		if err := s.Store.SetAreas(ctx, org, in.User, areas); err != nil {
			return nil, err
		}
	}
	m, err := s.member(ctx, org, in.User)
	if err != nil {
		return nil, err
	}
	return api.ChangeMember200JSONResponse(m), nil
}

func (s IdentityAPI) RemoveMember(ctx context.Context, in api.RemoveMemberRequestObject) (api.RemoveMemberResponseObject, error) {
	q := request.ReqFrom(ctx)
	if _, err := s.Store.RemoveMember(ctx, q.Org.ID, in.User, q.Actor()); err != nil {
		return nil, err
	}
	return api.RemoveMember204Response{}, nil
}

func (s IdentityAPI) ssoOut(ctx context.Context, org int64) (api.SSO, error) {
	c, err := s.SSO.SSO(ctx, org)
	if err != nil {
		return api.SSO{}, err
	}
	out := api.SSO{Issuer: c.Issuer, ClientId: c.ClientID, HasClientSecret: c.ClientSecret != "", Required: c.Required, AutoJoin: c.AutoJoin,
		Sealing: s.Store.Keyring != nil}
	if s.Auth.Base != "" {
		out.RedirectUri = s.Auth.callbackURL()
	}
	return out, nil
}

func domainOut(d store.SSODomain) api.SSODomain {
	return api.SSODomain{Domain: d.Domain, Record: d.Record(), Token: d.Token, VerifiedAt: d.VerifiedAt}
}

func (s IdentityAPI) GetSSO(ctx context.Context, _ api.GetSSORequestObject) (api.GetSSOResponseObject, error) {
	out, err := s.ssoOut(ctx, request.ReqFrom(ctx).Org.ID)
	if err != nil {
		return nil, err
	}
	return api.GetSSO200JSONResponse(out), nil
}

func (s IdentityAPI) SaveSSO(ctx context.Context, in api.SaveSSORequestObject) (api.SaveSSOResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("send the provider: {\"issuer\": \"https://login.example.com\", \"client_id\": \"…\", \"client_secret\": \"…\"}, or an empty issuer to turn it off")
	}
	q, b := request.ReqFrom(ctx), in.Body
	if err := s.Auth.saveSSO(ctx, q, ssoIn{Issuer: b.Issuer, ClientID: b.ClientId, Secret: b.ClientSecret, Required: b.Required, AutoJoin: b.AutoJoin}); err != nil {
		return nil, err
	}
	out, err := s.ssoOut(ctx, q.Org.ID)
	if err != nil {
		return nil, err
	}
	return api.SaveSSO200JSONResponse(out), nil
}

func (s IdentityAPI) ListSSODomains(ctx context.Context, in api.ListSSODomainsRequestObject) (api.ListSSODomainsResponseObject, error) {
	c, err := s.SSO.SSO(ctx, request.ReqFrom(ctx).Org.ID)
	if err != nil {
		return nil, err
	}
	page, next, err := paging.ListPage(c.Domains, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListSSODomains200JSONResponse{Headers: api.ListSSODomains200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = slicesx.Map(page, domainOut), next
	return out, nil
}

func (s IdentityAPI) AddSSODomain(ctx context.Context, in api.AddSSODomainRequestObject) (api.AddSSODomainResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("say which: {\"domain\": \"example.com\"}")
	}
	q := request.ReqFrom(ctx)
	d, err := s.Auth.addSSODomain(ctx, q.Org.ID, in.Body.Domain, q.Actor())
	if err != nil {
		return nil, err
	}
	return api.AddSSODomain201JSONResponse(domainOut(*d)), nil
}

func (s IdentityAPI) RemoveSSODomain(ctx context.Context, in api.RemoveSSODomainRequestObject) (api.RemoveSSODomainResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.Auth.removeSSODomain(ctx, q.Org.ID, in.Domain, q.Actor()); err != nil {
		return nil, err
	}
	return api.RemoveSSODomain204Response{}, nil
}

func (s IdentityAPI) VerifySSODomain(ctx context.Context, in api.VerifySSODomainRequestObject) (api.VerifySSODomainResponseObject, error) {
	q := request.ReqFrom(ctx)
	d, err := s.Auth.verifySSODomain(ctx, q.Org.ID, in.Domain, q.Actor())
	if err != nil {
		return nil, err
	}
	return api.VerifySSODomain200JSONResponse(domainOut(*d)), nil
}
