package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/marketing"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

const (
	// sendEach is how many of one campaign's mails go in one round, and sendEvery how
	// often a round runs: about ninety a minute, a pace a mail server takes kindly.
	sendEach  = 30
	sendEvery = 20 * time.Second
	// claimStale is when a mail claimed and never settled is given up as unknown.
	claimStale = 10 * time.Minute
	// failuresToPause is how many sends in a row may fail to reach the mail server
	// before the campaign waits for someone to look.
	failuresToPause = 3
	// campaignDailyCap is how many campaign mails one organisation sends in a day, and
	// roundBudget how long one campaign's round may take.
	campaignDailyCap = 2000
	roundBudget      = time.Minute
)

var (
	errCampaignMail       = say.New("a campaign goes through your organisation's own mail server, so an owner sets one in Settings first; the server's own is for sign-in mail")
	errCampaignSubmission = say.New("a campaign goes through a mail server you sign in to, with a username and password, on port 587, 465 or 2525; not straight to a recipient's server on port 25")
)

// campaignSender sends the campaigns being sent, a round at a time, through each
// organisation's own mail server.
type campaignSender struct {
	Campaigns *marketing.OutreachStore
	Contacts  *crm.CRMStore
	Send      mailer.SendFunc
	// Base is the server's public address, which unsubscribe links are on, and Linkable
	// whether a link to it can be handed to someone else to follow.
	Base     string
	Linkable bool
	// Sleep stands in for waiting in tests; nil is the clock.
	Sleep func(ctx context.Context, d time.Duration) error
}

// campaignMail is the organisation's own mail server, or nil. Never the server's
// fallback: anyone can make an organisation, and the host's mail isn't theirs to send
// marketing through. It is built from the one row read here, so a server removed
// meanwhile can't turn into the host's. And it must be a submission server signed in
// to: one on port 25 with no sign-in would have this host deliver straight to anyone's
// mail exchanger, as a relay.
func (s *campaignSender) campaignMail(org int64) (*mailer.Server, error) {
	m, err := s.Campaigns.Identity.OrgMail(org)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if m.Username == "" || m.Port == 25 {
		return nil, errCampaignSubmission
	}
	via := &mailer.Server{Host: m.Host, Port: m.Port, Username: m.Username, From: m.Sender}
	if m.Password != "" {
		if via.Password, err = s.Campaigns.Keyring.Open(m.Password); err != nil {
			return nil, fmt.Errorf("this organisation's mail password can't be read: %w", err)
		}
	}
	return via, nil
}

// sender is the campaign sender as this server is now set up: it holds nothing of its
// own, so tests that change the App after building it are still heard.
func (a *App) sender() *campaignSender {
	return &campaignSender{Campaigns: &a.s.OutreachStore, Contacts: &a.s.CRMStore, Send: a.Deliver,
		Base: a.base, Linkable: a.secureBase() != nil, Sleep: a.sleep}
}

// Sendable is why a campaign can't be sent from this server for this organisation.
func (a *App) Sendable(o *store.Org) error { return a.sender().Sendable(o) }

// Sendable is why a campaign can't be sent from this server for this organisation.
func (s *campaignSender) Sendable(o *store.Org) error {
	via, err := s.campaignMail(o.ID)
	if err != nil {
		return err
	}
	if via == nil {
		return errCampaignMail
	}
	if !s.Linkable {
		return say.New("a campaign's unsubscribe link needs this server's public https address (PROSPECTOR_URL)")
	}
	if strings.TrimSpace(o.Settings.PostalAddress) == "" {
		return say.New("a campaign has to say where you can be written to: an owner sets the postal address in Settings")
	}
	return nil
}

// keepSending runs a round of every campaign being sent, as long as the server runs.
func (s *campaignSender) keepSending(ctx context.Context, every time.Duration) {
	for {
		s.sendRound(ctx, time.Now())
		if s.pause(ctx, every) != nil {
			return
		}
	}
}

// sendRound gives up on mails claimed too long ago, then sends up to sendEach of each
// campaign that is going. It is safe beside another server doing the same.
func (s *campaignSender) sendRound(ctx context.Context, now time.Time) {
	noted(s.Campaigns.FreeStaleMail(now.Add(-claimStale)))
	going, err := s.Campaigns.CampaignsSending()
	if !noted(err) {
		return
	}
	for _, c := range going {
		s.sendSome(ctx, c, now)
	}
}

func (s *campaignSender) pause(ctx context.Context, d time.Duration) error {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// noted is stored for what the store answers with.
func noted(err error) bool {
	if err != nil {
		log.Printf("database: %v", err)
	}
	return err == nil
}

func (s *campaignSender) sendSome(ctx context.Context, c store.Campaign, now time.Time) {
	o, err := s.Campaigns.Identity.OrgByID(c.OrgID)
	if err != nil {
		log.Printf("campaign %d: %v", c.ID, err)
		return
	}
	if err := s.Sendable(o); err != nil {
		s.pauseCampaign(c, err.Error())
		return
	}
	via, err := s.campaignMail(o.ID)
	if err != nil || via == nil {
		s.pauseCampaign(c, errCampaignMail.Error())
		return
	}
	gate, err := s.Campaigns.MailGate(o)
	if err != nil {
		log.Printf("campaign %d: %v", c.ID, err)
		return
	}
	var customers map[int64]bool
	if c.Kind == store.KindService {
		ids, err := s.Campaigns.CustomerCompanies(o.ID)
		if err != nil {
			log.Printf("campaign %d: %v", c.ID, err)
			return
		}
		customers = make(map[int64]bool, len(ids))
		for _, id := range ids {
			customers[id] = true
		}
	}
	// One organisation's day, and one round's time, are bounded: a host carries many,
	// and a mail server that hangs mustn't hold up the rest.
	today, err := s.Campaigns.MailSentSince(o.ID, now.Add(-24*time.Hour))
	if !noted(err) {
		return
	}
	started := time.Now()
	for range min(sendEach, max(0, campaignDailyCap-int(today))) {
		if ctx.Err() != nil || time.Since(started) > roundBudget {
			return
		}
		r, err := s.Campaigns.NextQueued(c.OrgID, c.ID)
		if !noted(err) {
			return
		}
		if r == nil {
			noted(s.Campaigns.FinishIfDone(c.OrgID, c.ID))
			return
		}
		if !s.sendOne(ctx, o, c, via, gate, customers, *r) {
			return
		}
	}
}

// sendOne checks one queued mail, claims it and sends it. The claim is where it is
// decided: it holds only while the row is still queued to the address that was checked,
// so an erasure or a cancel that lands first leaves nothing to send. It reports whether
// the round should go on: not once the mail server can't be reached, nor once the
// campaign stops.
func (s *campaignSender) sendOne(ctx context.Context, o *store.Org, c store.Campaign, via *mailer.Server, gate *marketing.MailGate, customers map[int64]bool, r store.CampaignRecipient) bool {
	skip := func(reason string) bool { return noted(s.Campaigns.SkipMail(o.ID, r.ID, reason)) }
	settle := func(status, reason string) bool { return noted(s.Campaigns.SettleMail(o.ID, r.ID, status, reason)) }
	// Stopped since the round began: this one stays with the rest.
	if now, err := s.Campaigns.Campaign(o.ID, c.ID); !noted(err) || now.Status != marketing.CampaignSending {
		return false
	}
	// Checked again as it goes: someone may have unsubscribed since it was sent.
	var link string
	var who store.Contact
	found := false
	if r.ContactID != nil {
		read, err := s.Contacts.ContactByID(o.ID, *r.ContactID)
		var gone store.NotFound
		if err != nil && !errors.As(err, &gone) && c.Kind == store.KindService {
			log.Printf("campaign %d: checking a mail: %v", c.ID, err)
			return false
		}
		if err == nil {
			who, found, link = *read, true, store.Deref(read.Linkedin)
		}
	}
	// A service notice passes the list not to be mailed only because they are a customer,
	// so that is checked again too: a subscription may have ended since it was queued.
	if c.Kind == store.KindService && (!found || who.Status == store.ContactSuggested || who.Declined != nil ||
		who.CompanyID == nil || !customers[*who.CompanyID]) {
		return skip("no longer a customer")
	}
	// An address made unreadable since it was queued, as erasure does, is nobody's.
	if _, err := store.BareAddress(r.Address); err != nil {
		return skip("no longer one email address")
	}
	if why := gate.WhyFor(c.Kind, r.Address, link); why != nil {
		because, known := marketing.LeftOutBecause(why)
		if !known {
			log.Printf("campaign %d: checking a mail: %v", c.ID, why)
			return false
		}
		return skip(because.Error())
	}
	foot := c.Body + "\n\n-- \n" + o.Name + "\n" + strings.TrimSpace(o.Settings.PostalAddress) + "\n\n"
	var token, unsubscribe, body string
	if c.Kind == store.KindService {
		// About what they have, so not something to unsubscribe from: the foot says why it came.
		body = foot + "You are getting this as a customer of " + o.Name + ": it is about the service you have with them, so it reaches you even if you unsubscribed from their marketing.\n"
	} else {
		var err error
		if token, err = s.Campaigns.UnsubscribeLink(o.ID, r.Address); err != nil {
			log.Printf("campaign %d: %v", c.ID, err)
			return false
		}
		unsubscribe = s.Base + "/u/" + token
		body = foot + "You are getting this because you are in touch with " + o.Name + ". To stop these mails: " + unsubscribe + "\n"
	}
	// The link is made before the claim, so an erasure landing any time after deletes it;
	// one made after the claim could outlast an erasure and keep its address.
	if claimed, err := s.Campaigns.ClaimMail(o.ID, r.ID, r.Address); !noted(err) || !claimed {
		s.Campaigns.DropUnsubscribeLink(token)
		return err == nil
	}
	// A claimed mail isn't cut short when the server is asked to stop: nobody would know
	// whether it went. One still going when the process exits is given up as unknown.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mailer.SendLimit)
	defer cancel()
	sendErr := s.Send(sendCtx, *via, mailer.Message{To: r.Address, Subject: c.Subject, Body: body, Unsubscribe: unsubscribe})
	switch {
	case sendErr == nil:
		noted(s.Campaigns.CampaignWent(o.ID, c.ID))
		return settle(marketing.MailSent, "")
	case errors.Is(sendErr, mailer.ErrRefusedRecipient):
		// One refused address is that address; several in a row is the server refusing
		// the campaign, which pauses it before the whole list is used up.
		s.Campaigns.DropUnsubscribeLink(token)
		log.Printf("campaign %d: %v", c.ID, sendErr)
		settled := settle(marketing.MailFailed, "the mail server refused this address")
		return s.failedToSend(c) && settled
	case errors.Is(sendErr, mailer.ErrUnsent):
		// Nothing went, so it waits for the next round, and the round stops: the server
		// is likely to refuse the next one too.
		s.Campaigns.DropUnsubscribeLink(token)
		log.Printf("campaign %d: %v", c.ID, sendErr)
		settle(marketing.MailQueued, "")
		s.failedToSend(c)
		return false
	default:
		log.Printf("campaign %d: %v", c.ID, sendErr)
		settled := settle(marketing.MailUnknown, "the mail server didn't confirm it while it was being sent, so it may have gone")
		return s.failedToSend(c) && settled
	}
}

// failedToSend counts a send that didn't plainly go, and pauses the campaign after
// several in a row. It reports whether the campaign is still sending.
func (s *campaignSender) failedToSend(c store.Campaign) bool {
	if failures, err := s.Campaigns.CampaignFailed(c.OrgID, c.ID); noted(err) && failures >= failuresToPause {
		s.pauseCampaign(c, "the mail server couldn't be reached, refused, or didn't confirm several mails in a row")
		return false
	}
	return true
}

func (s *campaignSender) pauseCampaign(c store.Campaign, why string) {
	noted(s.Campaigns.PauseCampaign(c.OrgID, c.ID, why))
}
