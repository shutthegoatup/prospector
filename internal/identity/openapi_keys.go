package identity

import (
	"context"
	"strings"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/slicesx"
	"github.com/shutthegoatup/prospector/internal/store"
)

func keyOut(k store.APIKey) api.APIKey {
	return api.APIKey{Id: k.ID, Name: k.Name, Prefix: k.Prefix, Scopes: strings.Fields(k.Scopes), CreatedBy: k.CreatedBy,
		CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt, Builtin: k.Prefix == store.BuiltinPrefix}
}

func (s IdentityAPI) ListKeys(ctx context.Context, in api.ListKeysRequestObject) (api.ListKeysResponseObject, error) {
	keys, err := s.Store.Keys(ctx, request.ReqFrom(ctx).Org.ID)
	if err != nil {
		return nil, err
	}
	keys, next, err := paging.ListPage(keys, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListKeys200JSONResponse{Headers: api.ListKeys200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = slicesx.Map(keys, keyOut), next
	return out, nil
}

func (s IdentityAPI) keyByID(ctx context.Context, org, id int64) (api.APIKey, error) {
	keys, err := s.Store.Keys(ctx, org)
	if err != nil {
		return api.APIKey{}, err
	}
	for _, k := range keys {
		if k.ID == id {
			return keyOut(k), nil
		}
	}
	return api.APIKey{}, store.Missing(nil, "no key %d in this organisation", id)
}

func (s IdentityAPI) CreateKey(ctx context.Context, in api.CreateKeyRequestObject) (api.CreateKeyResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("send the key's name and scopes")
	}
	q := request.ReqFrom(ctx)
	secret, k, err := s.Store.CreateKey(ctx, q.Org.ID, in.Body.Name, in.Body.Scopes, q.Actor())
	if err != nil {
		return nil, err
	}
	return api.CreateKey201JSONResponse{Key: keyOut(*k), Secret: secret, Message: "Copy this key now; it isn't shown again: " + secret}, nil
}

func (s IdentityAPI) ChangeKey(ctx context.Context, in api.ChangeKeyRequestObject) (api.ChangeKeyResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("send the key's scopes")
	}
	org := request.ReqFrom(ctx).Org.ID
	if err := s.Store.SetKeyScopes(ctx, org, in.Id, in.Body.Scopes, request.ReqFrom(ctx).Actor()); err != nil {
		return nil, err
	}
	k, err := s.keyByID(ctx, org, in.Id)
	if err != nil {
		return nil, err
	}
	return api.ChangeKey200JSONResponse{Key: k, Message: "Saved ✓ Agents connected over MCP have to reconnect."}, nil
}

func (s IdentityAPI) RevokeKey(ctx context.Context, in api.RevokeKeyRequestObject) (api.RevokeKeyResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.Store.RevokeKey(ctx, q.Org.ID, in.Id, q.Actor()); err != nil {
		return nil, err
	}
	return api.RevokeKey204Response{}, nil
}
