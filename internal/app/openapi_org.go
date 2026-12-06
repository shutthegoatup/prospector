package app

import (
	"context"
	"net/http"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/slicesx"
)

func (s apiServer) ListNeverContactCovers(ctx context.Context, in api.ListNeverContactCoversRequestObject) (api.ListNeverContactCoversResponseObject, error) {
	o, err := s.a.s.OrgBySlug(ctx, request.ReqFrom(ctx).Org.Slug)
	if err != nil {
		return nil, err
	}
	all := s.a.s.NeverContactCovers(ctx, o)
	page, next, err := paging.ListPage(all, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListNeverContactCovers200JSONResponse{Headers: api.ListNeverContactCovers200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor, out.Body.Total = slicesx.NonNil(page), next, len(all)
	return out, nil
}

// exportResponse writes the export as it is, rather than through a map of it.
type exportResponse struct{ out *privacy.OrgExport }

func (e exportResponse) VisitExportOrgResponse(w http.ResponseWriter) error {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, e.out)
	return nil
}

func (s apiServer) ExportOrg(ctx context.Context, _ api.ExportOrgRequestObject) (api.ExportOrgResponseObject, error) {
	q := request.ReqFrom(ctx)
	out, err := s.a.s.ExportOrg(ctx, q.Org.ID, q.Actor())
	if err != nil {
		return nil, err
	}
	return exportResponse{out}, nil
}
