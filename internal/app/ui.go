package app

import (
	"context"
	"net/http"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/tickets"
)

type Nav struct {
	*request.Req
	Today, Research, Conversations, Companies int
	// Enquiries is how many are waiting for an answer from us.
	Enquiries int
}

func (a *App) nav(ctx context.Context, q *request.Req) Nav {
	n := Nav{Req: q}
	today := a.today
	for _, list := range today.DueByStep(ctx, q, time.Now()) {
		n.Today += len(list)
	}
	n.Research = a.s.ToReview(ctx, q.Org.ID)
	n.Enquiries = a.s.EnquiryCounts(ctx, q.Org.ID)["state:"+tickets.EnquiryOpen]
	convs := today.OpenConversations(ctx, q)
	for k, list := range convs {
		if k != "won" && k != "lost" {
			n.Conversations += len(list)
		}
	}
	others, _ := a.s.OtherDeals(ctx, q.Org.ID)
	for k, list := range others {
		if k != "won" && k != "lost" {
			n.Conversations += len(list)
		}
	}
	companies, err := a.s.CompanyCount(ctx, q.Org.ID)
	noted(err)
	n.Companies = int(companies)
	return n
}

// withSite carries the address the caller reaches Prospector at, for links that must
// work from outside it, like the bookmarklet.
func (a *App) withSite(f api.StrictHandlerFunc, _ string) api.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, in any) (any, error) {
		return f(request.WithSite(ctx, a.baseURL(r)), w, r, in)
	}
}

func (a *App) baseURL(r *http.Request) string {
	if a.base != "" {
		return a.base
	}
	scheme := "http"
	if a.Secure(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
