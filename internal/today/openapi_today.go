package today

import (
	"context"
	"time"

	"github.com/shutthegoatup/prospector/internal/slicesx"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/onboarding"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/sales"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tickets"
)

// TodayAPI is the day's work: who is due at each step, and what waits on other pages.
type TodayAPI struct {
	Contacts   *crm.CRMStore
	Tasks      *research.ResearchStore
	MailChecks *marketing.OutreachStore
	Deals      *sales.DealStore
	Renewals   *sales.SubscriptionStore
	Inbox      *tickets.EnquiryStore
	Handovers  *onboarding.OnboardingStore
}

// OpenConversations are the organisation's, read once a request.
func (t TodayAPI) OpenConversations(ctx context.Context, q *request.Req) map[string][]store.Contact {
	if q.OpenConversations == nil {
		q.OpenConversations, _ = t.Contacts.Conversations(ctx, q.Org.ID)
	}
	return q.OpenConversations
}

// DueByStep is who is due at each of Today's steps, read once a request.
func (t TodayAPI) DueByStep(ctx context.Context, q *request.Req, now time.Time) map[string][]store.Contact {
	if q.DueByStep != nil {
		return q.DueByStep
	}
	out := map[string][]store.Contact{}
	q.DueByStep = out
	for _, s := range Steps {
		if s.Key == "next" {
			continue
		}
		out[s.Key], _ = t.Contacts.Due(ctx, q.Org.ID, s.Key, now, q.Org.Settings)
	}
	convs := t.OpenConversations(ctx, q)
	day := now.Format(time.DateOnly)
	for _, list := range convs {
		for _, c := range list {
			if crm.NeedsNextStep(c, day) {
				out["next"] = append(out["next"], c)
			}
		}
	}
	return out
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
func (t TodayAPI) todayElsewhere(ctx context.Context, org int64, now time.Time, d *TodayData) error {
	d.Review, d.Week = t.Tasks.ToReview(ctx, org), t.Contacts.Week(ctx, org, now)
	others, err := t.Deals.OtherDeals(ctx, org)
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
	subs, err := t.Renewals.Subscriptions(ctx, org, 0, now.Format(time.DateOnly))
	if err != nil {
		return err
	}
	d.Enquiries = t.Inbox.EnquiryCounts(ctx, org)["state:"+tickets.EnquiryOpen]
	onboard, err := t.Handovers.Onboardings(ctx, org, 0, now.Format(time.DateOnly))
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

// voiceOf is who calls and signs for whoever asks. A key is nobody's, so its scripts
// keep the placeholder and its emails go unsigned.
func voiceOf(q *request.Req) request.Voice {
	if q.Member == nil || q.User == nil {
		return request.Voice{Org: q.Org.Name, Pitch: q.Org.Settings.WithDefaults().Pitch}
	}
	return q.Voice()
}

// todayVoice is voiceOf with each of the organisation's offerings' pitches, which a
// call card uses for a company found for one of them.
func (t TodayAPI) todayVoice(ctx context.Context, q *request.Req) (request.Voice, error) {
	voice := voiceOf(q)
	offerings, err := t.Tasks.Offerings(ctx, q.Org.ID)
	if err != nil {
		return voice, err
	}
	voice.Pitches = map[int64]string{}
	for _, o := range offerings {
		voice.Pitches[o.ID] = o.Pitch
	}
	return voice, nil
}

func cardMeta(c Card) say.Sayer {
	switch c.Step {
	case "call":
		return callMeta(c)
	case "accepted":
		return acceptedMeta(c)
	case "next":
		return nextMeta(c.Contact)
	case "email", "followup":
		return emailMeta(c)
	}
	return say.Nothing
}

// dueCardOut is a card as the API sends it, its words in lang.
func dueCardOut(c Card, lang string) api.DueCard {
	out := api.DueCard{Id: c.ID, Step: api.DueCardStep(c.Step), Name: c.Name, Title: c.Title, Company: store.Deref(c.Maker), Fit: store.Deref(c.Fit),
		DraftBy: c.DraftBy, Held: c.Held, State: api.DueCardState(c.State), Next: c.Next, People: []api.DuePerson{}, Badges: []api.DueBadge{},
		Meta: cardMeta(c).In(lang), Text: c.Text, Copy: c.Copy, OpenUrl: profileHref(c.Contact), OpenLabel: openLabel(c.Contact).In(lang),
		Number: c.Number, Tel: c.Tel, About: c.About, Script: []api.ScriptLine{}, Email: store.Deref(c.Email), Phone: store.Deref(c.Phone),
		Linkedin: store.Deref(c.Linkedin), Tz: store.Deref(c.Tz), CallNotes: store.Deref(c.CallNotes), Flags: store.Deref(c.Flags), Sources: slicesx.NonNil(c.SourceList),
		Stage: c.Stage, NextStep: c.NextStep, NextDate: store.Deref(c.NextDate), Offering: c.Offering, Claim: c.Claim, Elsewhere: slicesx.NonNil(c.Elsewhere)}
	if c.CompanyID != nil {
		out.CompanyId = *c.CompanyID
	}
	for _, p := range c.People {
		out.People = append(out.People, api.DuePerson{Name: p.Name, Title: p.Title})
	}
	for _, b := range c.Badges {
		out.Badges = append(out.Badges, api.DueBadge{Text: b.Text.In(lang), State: api.DueBadgeState(b.State)})
	}
	for _, l := range c.Script {
		out.Script = append(out.Script, api.ScriptLine{Cue: l.Cue.In(lang), Say: l.Say.In(lang)})
	}
	return out
}

func (t TodayAPI) ListToday(ctx context.Context, in api.ListTodayRequestObject) (api.ListTodayResponseObject, error) {
	q := request.ReqFrom(ctx)
	now := time.Now()
	voice, err := t.todayVoice(ctx, q)
	if err != nil {
		return nil, err
	}
	cards, counts := Today(t.DueByStep(ctx, q, now), voice, now, t.MailChecks.NoMailDomains(ctx))
	if err := t.withClaims(ctx, q, cards, now); err != nil {
		return nil, err
	}
	filter := string(in.Params.Step)
	if filter != "" && !in.Params.Step.Valid() {
		return nil, say.New("step is call, accepted, email, followup, linkedin or next")
	}
	var shown []Card
	later := 0
	for _, c := range cards {
		if c.Step == "call" && c.State != "ok" {
			later++
		}
		if filter == "" || filter == c.Step {
			shown = append(shown, c)
		}
	}
	page, next, err := paging.ListPage(shown, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(page))
	for i, c := range page {
		ids[i] = c.ID
	}
	marks := t.Tasks.AgentMarks(ctx, q.Org.ID, ids)
	out := api.ListToday200JSONResponse{Headers: api.ListToday200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = []api.DueCard{}, next
	out.Body.Counts, out.Body.Total, out.Body.Shown, out.Body.LaterCalls = counts, len(cards), len(shown), later
	for _, c := range page {
		c.AgentMarks = marks[c.ID]
		out.Body.Items = append(out.Body.Items, dueCardOut(c, request.LanguageOf(request.RequestFrom(ctx))))
	}
	return out, nil
}

func (t TodayAPI) GetTodaySummary(ctx context.Context, _ api.GetTodaySummaryRequestObject) (api.GetTodaySummaryResponseObject, error) {
	var d TodayData
	if err := t.todayElsewhere(ctx, request.ReqFrom(ctx).Org.ID, time.Now(), &d); err != nil {
		return nil, err
	}
	return api.GetTodaySummary200JSONResponse{Enquiries: d.Enquiries, Deals: d.Deals, Subscriptions: d.Subs, OnboardingSteps: d.Steps, Review: d.Review,
		Week: api.Week{Touches: d.Week.Touches, Replies: d.Week.Replies, Meetings: d.Week.Meetings, Researched: d.Week.Researched}}, nil
}

// dealStages are a deal's stages as the status line names them.
var dealStages = map[string]*say.Text{
	"replied": say.New("replied"), "meeting": say.New("meeting"), "proposal": say.New("proposal"), "won": say.New("won"), "lost": say.New("lost"),
}

func nextMeta(c store.Contact) say.Sayer {
	var st say.Sayer = dealStages["replied"]
	if s, ok := dealStages[c.Stage]; ok {
		st = s
	} else if c.Stage != "" {
		st = say.New(c.Stage)
	}
	if c.NextStep == "" {
		return say.Errorf("In conversation · %s · replied %s · no next step yet", st, store.Deref(c.Replied))
	}
	return say.Errorf("In conversation · %s · replied %s · due %s", st, store.Deref(c.Replied), store.Deref(c.NextDate))
}

func callMeta(c Card) say.Sayer {
	var s say.Sayer = say.New("Not on LinkedIn yet")
	if c.LinkedinAdded != nil {
		s = say.Errorf("Added on LinkedIn %s%s", *c.LinkedinAdded, markedBy(c, "linkedin"))
	}
	if c.EmailSent != nil {
		s = say.Errorf("%s · emailed %s%s", s, *c.EmailSent, markedBy(c, "email"))
	}
	return s
}

// markedBy is who marked a step done, when it wasn't a member, in brackets after it.
func markedBy(c Card, step string) say.Sayer {
	if a := c.AgentMarks[step]; a != "" {
		return say.Errorf(" (%s)", actorLabel(a))
	}
	return say.Nothing
}

func acceptedMeta(c Card) say.Sayer {
	if store.Deref(c.Message) == "" {
		return say.Errorf("Accepted %s%s · LinkedIn message (none written yet, so this is the email; edit it down)", store.Deref(c.Accepted), markedBy(c, "accepted"))
	}
	return say.Errorf("Accepted %s%s · LinkedIn message", store.Deref(c.Accepted), markedBy(c, "accepted"))
}

func emailMeta(c Card) say.Sayer {
	if c.Step == "email" {
		return say.Errorf("Subject: %s · added %s%s", store.Deref(c.Subject), store.Deref(c.LinkedinAdded), markedBy(c, "linkedin"))
	}
	return say.Errorf("added %s%s", store.Deref(c.LinkedinAdded), markedBy(c, "linkedin"))
}

// withClaims puts on each card who is working its company for its offering, and who for
// others, then moves those someone else has to the bottom. A conversation's next step
// is its deal owner's, so it is never claimed.
func (t TodayAPI) withClaims(ctx context.Context, q *request.Req, cards []Card, now time.Time) error {
	claims, err := t.Contacts.LiveClaims(ctx, q.Org.ID, now)
	if err != nil {
		return err
	}
	offerings, err := t.Tasks.Offerings(ctx, q.Org.ID)
	if err != nil {
		return err
	}
	names := map[int64]string{}
	for _, o := range offerings {
		names[o.ID] = o.Name
	}
	holder := research.ClaimHolder(q)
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
				out := research.ClaimOut(cl, holder)
				c.Claim = &out
			case cl.Holder != holder:
				c.Elsewhere = append(c.Elsewhere, api.ClaimElsewhere{By: cl.Actor, Offering: names[cl.OfferingID]})
			}
		}
	}
	othersLast(cards)
	return nil
}
