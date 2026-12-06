package crm

import (
	"context"
	"strings"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/request"
)

func (s CRMAPI) DraftPerson(ctx context.Context, in api.DraftPersonRequestObject) (api.DraftPersonResponseObject, error) {
	p := in.Params
	name, role, company := ParseLinkedIn(p.Name, p.Headline)
	if p.Company != "" {
		company = p.Company
	}
	return api.DraftPerson200JSONResponse{Linkedin: strings.SplitN(p.Url, "?", 2)[0], Name: name, Title: role, Company: company,
		Bookmarklet: bookmarklet(request.SiteFrom(ctx), request.ReqFrom(ctx), "add")}, nil
}

// bookmarklet sends the LinkedIn profile you're looking at to the add form. It reads only
// the page's title and headline, on your click.
func bookmarklet(site string, q *request.Req, page string) string {
	base := site + q.Base() + page + "?popup=1"
	return `javascript:(()=>{const h=(document.querySelector('.text-body-medium')||{}).innerText||'';` +
		`window.open('` + base + `&url='+encodeURIComponent(location.href)+'&name='+encodeURIComponent(document.title)+'&headline='+encodeURIComponent(h),'prospect','width=520,height=760')})()`
}
