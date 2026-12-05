package app

import (
	"net/http"
	"time"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tickets"
)

type Nav struct {
	*request.Req
	Today, Research, Conversations, Companies int
	// Enquiries is how many are waiting for an answer from us.
	Enquiries int
}

// conversations are the organisation's, read once a request.
func (a *App) conversations(q *request.Req) map[string][]store.Contact {
	if q.OpenConversations == nil {
		q.OpenConversations, _ = a.s.Conversations(q.Org.ID)
	}
	return q.OpenConversations
}

func (a *App) dueByStep(q *request.Req, now time.Time) map[string][]store.Contact {
	if q.DueByStep != nil {
		return q.DueByStep
	}
	out := map[string][]store.Contact{}
	q.DueByStep = out
	for _, s := range Steps {
		if s.Key == "next" {
			continue
		}
		out[s.Key], _ = a.s.Due(q.Org.ID, s.Key, now, q.Org.Settings)
	}
	convs := a.conversations(q)
	day := now.Format(time.DateOnly)
	for _, list := range convs {
		for _, c := range list {
			if NeedsNextStep(c, day) {
				out["next"] = append(out["next"], c)
			}
		}
	}
	return out
}

func (a *App) nav(q *request.Req) Nav {
	n := Nav{Req: q}
	for _, list := range a.dueByStep(q, time.Now()) {
		n.Today += len(list)
	}
	n.Research = a.s.ToReview(q.Org.ID)
	n.Enquiries = a.s.EnquiryCounts(q.Org.ID)["state:"+tickets.EnquiryOpen]
	convs := a.conversations(q)
	for k, list := range convs {
		if k != "won" && k != "lost" {
			n.Conversations += len(list)
		}
	}
	others, _ := a.s.OtherDeals(q.Org.ID)
	for k, list := range others {
		if k != "won" && k != "lost" {
			n.Conversations += len(list)
		}
	}
	companies, err := a.s.CompanyCount(q.Org.ID)
	noted(err)
	n.Companies = int(companies)
	return n
}

// TodayData is the work Today points to on other pages, and the last seven days.
type TodayData struct {
	// Review is the companies waiting in Research.
	Review int
	// Deals are the renewals and other further deals with no next step, or one that's due.
	Deals int
	// Subs are the subscriptions with a day to cancel by, a renewal or an end coming soon.
	Subs int
	// Enquiries are the ones nobody has answered yet.
	Enquiries int
	// Steps are the onboarding steps late or due today, ours and the customers alike.
	Steps int
	Week  crm.Stats
}

// todayElsewhere is the work Today points to on other pages, and the last seven days.
func (a *App) todayElsewhere(org int64, now time.Time, d *TodayData) error {
	d.Review, d.Week = a.s.ToReview(org), a.s.Week(org, now)
	others, err := a.s.OtherDeals(org)
	if err != nil {
		return err
	}
	for _, list := range others {
		for _, o := range list {
			if o.NeedsNextStep(now.Format(time.DateOnly)) {
				d.Deals++
			}
		}
	}
	subs, err := a.s.Subscriptions(org, 0, now.Format(time.DateOnly))
	if err != nil {
		return err
	}
	d.Enquiries = a.s.EnquiryCounts(org)["state:"+tickets.EnquiryOpen]
	onboard, err := a.s.Onboardings(org, 0, now.Format(time.DateOnly))
	if err != nil {
		return err
	}
	for _, ob := range onboard {
		d.Steps += ob.Late + ob.DueToday
	}
	for _, sub := range subs {
		if sub.Soon(now.Format(time.DateOnly)) {
			d.Subs++
		}
	}
	return nil
}

// bookmarklet sends the LinkedIn profile you're looking at to the add form. It reads only
// the page's title and headline, on your click.
func bookmarklet(site string, q *request.Req, page string) string {
	base := site + q.Base() + page + "?popup=1"
	return `javascript:(()=>{const h=(document.querySelector('.text-body-medium')||{}).innerText||'';` +
		`window.open('` + base + `&url='+encodeURIComponent(location.href)+'&name='+encodeURIComponent(document.title)+'&headline='+encodeURIComponent(h),'prospect','width=520,height=760')})()`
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
