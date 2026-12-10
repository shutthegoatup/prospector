package marketing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

const (
	// sendEach is how many of one campaign's mails go in one round, and SendEvery how
	// often a round runs: about ninety a minute, a pace a mail server takes kindly.
	sendEach  = 30
	SendEvery = 20 * time.Second
	// FailuresToPause is how many sends in a row may fail to reach the mail server
	// before the campaign waits for someone to look.
	FailuresToPause = 3
	// campaignDailyCap is how many campaign mails one organisation sends in a day, and
	// roundBudget how long one campaign's round may take.
	campaignDailyCap = 2000
	roundBudget      = time.Minute
)

var (
	errCampaignMail       = say.New("a campaign goes through your organisation's own mail server, so an owner sets one in Settings first; the server's own is for sign-in mail")
	errCampaignSubmission = say.New("a campaign goes through a mail server you sign in to, with a username and password, on port 587, 465 or 2525; not straight to a recipient's server on port 25")
)

// Sender sends the campaigns being sent, a round at a time as drover hands it their
// jobs, through each organisation's own mail server.
type Sender struct {
	Campaigns *OutreachStore
	Contacts  *crm.CRMStore
	Send      mailer.SendFunc
	// Base is the server's public address, which unsubscribe links are on, and Linkable
	// whether a link to it can be handed to someone else to follow.
	Base     string
	Linkable bool
}

// MailServer is the organisation's own mail server, or nil. Never the server's
// fallback: anyone can make an organisation, and the host's mail isn't theirs to send
// marketing through. It is built from the one row read here, so a server removed
// meanwhile can't turn into the host's. And it must be a submission server signed in
// to: one on port 25 with no sign-in would have this host deliver straight to anyone's
// mail exchanger, as a relay.
func (s *Sender) MailServer(ctx context.Context, org int64) (*mailer.Server, error) {
	m, err := s.Campaigns.Identity.OrgMail(ctx, org)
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

// Sendable is why a campaign can't be sent from this server for this organisation.
func (s *Sender) Sendable(ctx context.Context, o *store.Org) error {
	via, err := s.MailServer(ctx, o.ID)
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

// SendCampaignMail is a campaign's job: a round of its mail, up to sendEach, then again
// SendEvery later, for as long as it is being sent or paused. It ends once the campaign
// is sent or cancelled. A round first gives up on mail the round before was cut off
// while sending, so no one is mailed twice.
func (s *Sender) SendCampaignMail(ctx context.Context, j *drover.Job[store.RowJob]) error {
	c, err := s.Campaigns.Campaign(ctx, j.Data.Org, j.Data.ID)
	if _, gone := errors.AsType[store.NotFound](err); gone {
		return nil
	}
	// A database that fails a round is tried again next round, as sendSome's own
	// failures are, so only rounds cut short (a crash, a panic) spend the job's attempts.
	if !logged(err) {
		return drover.Snooze(SendEvery)
	}
	if !logged(s.Campaigns.GiveUpCutOffMail(ctx, c.OrgID, c.ID)) {
		return drover.Snooze(SendEvery)
	}
	if c.Status == CampaignSending {
		s.sendSome(ctx, *c, time.Now())
		if c, err = s.Campaigns.Campaign(context.WithoutCancel(ctx), c.OrgID, c.ID); !logged(err) {
			return drover.Snooze(SendEvery)
		}
	}
	switch {
	case c.Status != CampaignSending && c.Status != CampaignPaused:
		return nil
	case ctx.Err() != nil:
		return context.Cause(ctx)
	}
	return drover.Snooze(SendEvery)
}

// PauseFaultedCampaign pauses a campaign whose job drover gave up on, its rounds cut
// short every time, for someone to look at; resuming it starts another. One resumed
// meanwhile has that other job already, and is left going.
func (s *Sender) PauseFaultedCampaign(ctx context.Context, j *drover.Job[store.RowJob]) error {
	return s.Campaigns.PauseFaultedCampaign(context.WithoutCancel(ctx), j.Data.Org, j.Data.ID, "sending it kept failing on the server; resume it to try again")
}

// logged is whether the store's call went through, logging it when it didn't.
func logged(err error) bool {
	if err != nil {
		log.Printf("database: %v", err)
	}
	return err == nil
}

func (s *Sender) sendSome(ctx context.Context, c store.Campaign, now time.Time) {
	o, err := s.Campaigns.Identity.OrgByID(ctx, c.OrgID)
	if err != nil {
		log.Printf("campaign %d: %v", c.ID, err)
		return
	}
	if err := s.Sendable(ctx, o); err != nil {
		s.pauseCampaign(ctx, c, err.Error())
		return
	}
	via, err := s.MailServer(ctx, o.ID)
	if err != nil || via == nil {
		s.pauseCampaign(ctx, c, errCampaignMail.Error())
		return
	}
	gate, err := s.Campaigns.MailGate(ctx, o)
	if err != nil {
		log.Printf("campaign %d: %v", c.ID, err)
		return
	}
	var customers map[int64]bool
	if c.Kind == store.KindService {
		ids, err := s.Campaigns.CustomerCompanies(ctx, o.ID)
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
	today, err := s.Campaigns.MailSentSince(ctx, o.ID, now.Add(-24*time.Hour))
	if !logged(err) {
		return
	}
	started := time.Now()
	for range min(sendEach, max(0, campaignDailyCap-int(today))) {
		if ctx.Err() != nil || time.Since(started) > roundBudget {
			return
		}
		r, err := s.Campaigns.NextQueued(ctx, c.OrgID, c.ID)
		if !logged(err) {
			return
		}
		if r == nil {
			logged(s.Campaigns.FinishIfDone(ctx, c.OrgID, c.ID))
			return
		}
		if !s.SendOne(ctx, o, c, via, gate, customers, *r) {
			return
		}
	}
}

// SendOne checks one queued mail, claims it and sends it. The claim is where it is
// decided: it holds only while the row is still queued to the address that was checked,
// so an erasure or a cancel that lands first leaves nothing to send. It reports whether
// the round should go on: not once the mail server can't be reached, nor once the
// campaign stops.
func (s *Sender) SendOne(ctx context.Context, o *store.Org, c store.Campaign, via *mailer.Server, gate *MailGate, customers map[int64]bool, r store.CampaignRecipient) bool {
	skip := func(reason string) bool { return logged(s.Campaigns.SkipMail(ctx, o.ID, r.ID, reason)) }
	// A claimed mail isn't cut short when the server is asked to stop: nobody would know
	// whether it went. One still going when the process exits is given up as unknown.
	claimed := context.WithoutCancel(ctx)
	settle := func(status, reason string) bool {
		return logged(s.Campaigns.SettleMail(claimed, o.ID, r.ID, status, reason))
	}
	// Stopped since the round began: this one stays with the rest.
	if now, err := s.Campaigns.Campaign(ctx, o.ID, c.ID); !logged(err) || now.Status != CampaignSending {
		return false
	}
	// Checked again as it goes: someone may have unsubscribed since it was sent.
	var link string
	var who store.Contact
	found := false
	if r.ContactID != nil {
		read, err := s.Contacts.ContactByID(ctx, o.ID, *r.ContactID)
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
		because, known := LeftOutBecause(why)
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
		if token, err = s.Campaigns.UnsubscribeLink(ctx, o.ID, r.Address); err != nil {
			log.Printf("campaign %d: %v", c.ID, err)
			return false
		}
		unsubscribe = s.Base + "/u/" + token
		body = foot + "You are getting this because you are in touch with " + o.Name + ". To stop these mails: " + unsubscribe + "\n"
	}
	// The link is made before the claim, so an erasure landing any time after deletes it;
	// one made after the claim could outlast an erasure and keep its address.
	if took, err := s.Campaigns.ClaimMail(ctx, o.ID, r.ID, r.Address); !logged(err) || !took {
		s.Campaigns.DropUnsubscribeLink(ctx, token)
		return err == nil
	}
	sendCtx, cancel := context.WithTimeout(claimed, mailer.SendLimit)
	defer cancel()
	sendErr := s.Send(sendCtx, *via, mailer.Message{To: r.Address, Subject: c.Subject, Body: body, Unsubscribe: unsubscribe})
	switch {
	case sendErr == nil:
		logged(s.Campaigns.CampaignWent(claimed, o.ID, c.ID))
		return settle(MailSent, "")
	case errors.Is(sendErr, mailer.ErrRefusedRecipient):
		// One refused address is that address; several in a row is the server refusing
		// the campaign, which pauses it before the whole list is used up.
		s.Campaigns.DropUnsubscribeLink(claimed, token)
		log.Printf("campaign %d: %v", c.ID, sendErr)
		settled := settle(MailFailed, "the mail server refused this address")
		return s.failedToSend(claimed, c) && settled
	case errors.Is(sendErr, mailer.ErrUnsent):
		// Nothing went, so it waits for the next round, and the round stops: the server
		// is likely to refuse the next one too.
		s.Campaigns.DropUnsubscribeLink(claimed, token)
		log.Printf("campaign %d: %v", c.ID, sendErr)
		settle(MailQueued, "")
		s.failedToSend(claimed, c)
		return false
	default:
		log.Printf("campaign %d: %v", c.ID, sendErr)
		settled := settle(MailUnknown, "the mail server didn't confirm it while it was being sent, so it may have gone")
		return s.failedToSend(claimed, c) && settled
	}
}

// failedToSend counts a send that didn't plainly go, and pauses the campaign after
// several in a row. It reports whether the campaign is still sending.
func (s *Sender) failedToSend(ctx context.Context, c store.Campaign) bool {
	if failures, err := s.Campaigns.CampaignFailed(ctx, c.OrgID, c.ID); logged(err) && failures >= FailuresToPause {
		s.pauseCampaign(ctx, c, "the mail server couldn't be reached, refused, or didn't confirm several mails in a row")
		return false
	}
	return true
}

func (s *Sender) pauseCampaign(ctx context.Context, c store.Campaign, why string) {
	logged(s.Campaigns.PauseCampaign(ctx, c.OrgID, c.ID, why))
}
