package signing

import (
	"context"
	"fmt"
	"time"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// What a loop beside the server does for signing: send the mail agreements queue, seal
// those everyone has signed, end those whose time ran out, and tidy spent links. The
// loop itself, and writing each mail, belong to the server; these are its queries.

// MailProblems are, by recipient, why the latest mail an agreement queued for them
// hasn't gone: still being tried again, or given up on.
func (s *AgreementStore) MailProblems(ctx context.Context, org, id int64) (map[int64]*say.Text, error) {
	var mails []store.AgreementMail
	if err := s.InOrg(ctx, org).Where("agreement_id = ?", id).Order("id").Find(&mails).Error; err != nil {
		return nil, err
	}
	out := map[int64]*say.Text{}
	for _, m := range mails {
		if m.Status == store.MailSent || m.Tries == 0 {
			delete(out, m.RecipientID)
			continue
		}
		why := say.Errorf("not sent yet: %s", m.Error)
		if m.Status == store.MailFailed {
			why = say.Errorf("couldn't be sent: %s", m.Error)
		}
		out[m.RecipientID] = why
	}
	return out, nil
}

// sendingFor is how long a mail claimed for sending is left to whoever claimed it: an
// attempt drover has since given up on, or a release before drover, may still be
// talking to the mail server until mailer.SendLimit cuts it off.
const sendingFor = 2 * mailer.SendLimit

// StartAgreementMail claims a queued mail due by now for an attempt at sending it, and
// says what to send; nil when there is nothing to, with how long to wait for one put off
// till later, as when its job ran early, or one claimed by another attempt that may
// still be sending it. One claimed longer ago than that was cut off: a notice is sent
// again, as a second copy does no harm, but a signer's link is given up (MaybeSent), as
// the mail server may have taken it.
func (s *AgreementStore) StartAgreementMail(ctx context.Context, org, id int64, now time.Time) (*store.AgreementMail, time.Duration, error) {
	var m store.AgreementMail
	var wait time.Duration
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("org_id = ? and id = ?", org, id).Limit(1).Find(&m)
		if res.Error != nil || res.RowsAffected == 0 {
			m = store.AgreementMail{}
			return res.Error
		}
		switch {
		case m.Status == store.MailQueued && m.NextAt.After(now):
			wait, m = m.NextAt.Sub(now), store.AgreementMail{}
		case m.Status == store.MailSending && m.NextAt.Add(sendingFor).After(now):
			wait, m = m.NextAt.Add(sendingFor).Sub(now), store.AgreementMail{}
		case m.Status == store.MailQueued:
			// NextAt is when it was claimed while it is being sent, as a release before
			// drover read it.
			m.Status, m.NextAt = store.MailSending, now
			return tx.Model(&m).Updates(map[string]any{"status": store.MailSending, "next_at": now}).Error
		case m.Status == store.MailSending && m.Kind == store.MailLink:
			err := tx.Model(&m).Updates(map[string]any{"status": store.MailFailed, "error": MaybeSent.Error(), "tries": gorm.Expr("tries + 1")}).Error
			m = store.AgreementMail{}
			return err
		case m.Status != store.MailSending:
			m = store.AgreementMail{}
		default:
			m.NextAt = now
			return tx.Model(&m).Update("next_at", now).Error
		}
		return nil
	})
	if err != nil || m.ID == 0 {
		return nil, wait, err
	}
	return &m, 0, nil
}

// cutShort is why a mail whose job drover gave up on, every attempt cut off before it
// recorded how it went, isn't sent.
var cutShort = say.New("every attempt to send it was cut off")

// DropAgreementMail gives up on a mail still to be sent whose attempts ran out without
// one recording how it went. A signer's link cut off as it was sent may have gone.
func (s *AgreementStore) DropAgreementMail(ctx context.Context, org, id int64) error {
	if err := s.InOrg(ctx, org).Model(&store.AgreementMail{}).Where("id = ? and status = ? and kind = ?", id, store.MailSending, store.MailLink).
		Updates(map[string]any{"status": store.MailFailed, "error": MaybeSent.Error()}).Error; err != nil {
		return err
	}
	return s.InOrg(ctx, org).Model(&store.AgreementMail{}).Where("id = ? and status in ?", id, []string{store.MailQueued, store.MailSending}).
		Updates(map[string]any{"status": store.MailFailed, "error": cutShort.Error()}).Error
}

// QueuePendingAgreementMail sends a job, in every organisation, for each mail still to be
// sent, due when the mail was: those queued before agreement mail went through drover,
// and any whose job has finished or gone without settling it. One with a job still to
// finish is left alone.
func (s *AgreementStore) QueuePendingAgreementMail(ctx context.Context) error {
	var pending []store.AgreementMail
	return s.DB.WithContext(ctx).Select("id, org_id, status, next_at").Where("status in ?", []string{store.MailQueued, store.MailSending}).
		FindInBatches(&pending, 500, func(*gorm.DB, int) error {
			msgs := make([]drover.Message, len(pending))
			for i, m := range pending {
				at := m.NextAt
				if m.Status == store.MailSending {
					at = m.NextAt.Add(sendingFor)
				}
				msgs[i] = store.AgreementMailJob(m.OrgID, m.ID, at)
			}
			return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return store.SendJobs(tx, msgs...) })
		}).Error
}

// AgreementMailFailed puts a mail being sent back to be tried again at next, or gives up
// on it, and says whether it was still being sent: one settled meanwhile, by a later
// attempt or by giving up on it, is left as it is.
func (s *AgreementStore) AgreementMailFailed(ctx context.Context, m store.AgreementMail, status string, next time.Time, why error) (bool, error) {
	res := s.InOrg(ctx, m.OrgID).Model(&store.AgreementMail{}).Where("id = ? and status = ?", m.ID, store.MailSending).
		Updates(map[string]any{"status": status, "tries": m.Tries, "next_at": next, "error": why.Error()})
	return res.RowsAffected > 0, res.Error
}

// MailRecipient is whom a queued mail is about.
func (s *AgreementStore) MailRecipient(ctx context.Context, m store.AgreementMail) (*store.AgreementRecipient, error) {
	var r store.AgreementRecipient
	return &r, s.InOrg(ctx, m.OrgID).Where("id = ?", m.RecipientID).First(&r).Error
}

// MaybeSent is why a signer's link mail an attempt cut off was sending isn't sent again:
// the mail server may have taken it before the record of that was lost, and a second
// link would go out unrecorded. A member sends it again, on purpose, if it never came.
var MaybeSent = say.New("the server stopped while sending it, so it may have gone: send the link again if it didn't arrive")

// TidySigning, across organisations, forgets signer sessions and links spent a day ago:
// they open nothing, and what they did is in the agreement's record.
func (s *AgreementStore) TidySigning(ctx context.Context, now time.Time) {
	_ = store.Logged(s.DB.WithContext(ctx).Where("expires_at < ?", now.Add(-24*time.Hour)).Delete(&store.SignerSession{}))
	_ = store.Logged(s.DB.WithContext(ctx).Where("expires_at < ?", now.Add(-24*time.Hour)).Delete(&store.SignerLink{}))
}

// AgreementsSealing are, across organisations, the agreements everyone has signed.
func (s *AgreementStore) AgreementsSealing(ctx context.Context) ([]store.Agreement, error) {
	var out []store.Agreement
	return out, s.DB.WithContext(ctx).Where("status = ?", store.AgreementSealing).Find(&out).Error
}

// NoteSealProblem keeps why sealing an agreement failed, to show while it is tried again.
func (s *AgreementStore) NoteSealProblem(ctx context.Context, ag store.Agreement, why error) {
	_ = store.Logged(s.InOrg(ctx, ag.OrgID).Model(&store.Agreement{}).Where("id = ? and status = ?", ag.ID, store.AgreementSealing).Update("seal_problem", why.Error()))
}

// SealSigned seals an agreement everyone has signed: fields filled in from what each
// signer gave, the certificate drawn from its record, then sealed and kept, and the
// sealed copy queued to everyone on it.
func (s *AgreementStore) SealSigned(ctx context.Context, o *store.Org, ag store.Agreement) error {
	_, doc, err := s.AgreementDocument(ctx, o.ID, ag.ID)
	if err != nil {
		return err
	}
	fields, err := s.AgreementFields(ctx, o.ID, ag.ID)
	if err != nil {
		return err
	}
	stamps := make([]Stamp, 0, len(fields))
	for _, f := range fields {
		stamps = append(stamps, Stamp{Page: f.Page, X: f.X, Y: f.Y, W: f.W, H: f.H, Kind: f.Kind, Value: f.Value})
	}
	c, err := s.CertificateFor(ctx, o, ag)
	if err != nil {
		return err
	}
	out, err := s.SealDocument(ctx, o, doc, stamps, *c)
	if err != nil {
		return err
	}
	return s.KeepSealed(ctx, o, ag, out)
}

// KeepSealed keeps a sealed copy, completes its agreement and queues the copy to everyone
// on it, unless something else moved the agreement on meanwhile: sealing happens once.
// The sealed PDF's own hash can't be printed inside it, so it is kept on the agreement
// and in its record's last event; the certificate in it carries the original's.
func (s *AgreementStore) KeepSealed(ctx context.Context, o *store.Org, ag store.Agreement, out *Sealed) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := store.LockAgreement(tx, o.ID, ag.ID)
		if err != nil {
			return err
		}
		if locked.Status != store.AgreementSealing {
			return nil
		}
		if err := tx.Create(&store.AgreementSealed{AgreementID: ag.ID, OrgID: o.ID, Data: out.PDF}).Error; err != nil {
			return err
		}
		now := time.Now().UTC()
		if err := tx.Model(&store.Agreement{}).Where("org_id = ? and id = ? and status = ?", o.ID, ag.ID, store.AgreementSealing).
			Updates(map[string]any{"status": store.AgreementCompleted, "sealed_hash": out.Hash, "completed_at": now, "seal_problem": ""}).Error; err != nil {
			return err
		}
		if _, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: o.ID, AgreementID: ag.ID, Round: ag.Round, At: now, Kind: store.EventSealed,
			Detail: "Sealed, SHA-256 " + out.Hash}); err != nil {
			return err
		}
		if err := s.Log(tx, o.ID, 0, &ag.CompanyID, "Prospector", store.ActAgreementComplete, &ag.Name); err != nil {
			return err
		}
		var everyone []store.AgreementRecipient
		if err := tx.Where("org_id = ? and agreement_id = ? and erased = ?", o.ID, ag.ID, false).Find(&everyone).Error; err != nil {
			return err
		}
		for _, r := range everyone {
			if err := store.QueueAgreementMail(tx, *locked, r, store.MailCompleted); err != nil {
				return err
			}
		}
		return nil
	})
}

// printed are the kinds of event a certificate shows; the rest stay in the record.
var printed = map[string]bool{store.EventSent: true, store.EventLinkSent: true, store.EventCodeEntered: true, store.EventConsented: true,
	store.EventSigned: true, store.EventDeclined: true, store.EventVoided: true}

// CertificateFor draws a signed agreement's certificate from its record: what was frozen
// when it was sent, and its events. Nothing on it is typed in afterwards, and it is in
// English whatever language the signers read the agreement in.
func (s *AgreementStore) CertificateFor(ctx context.Context, o *store.Org, ag store.Agreement) (*Certificate, error) {
	events, err := s.AgreementEvents(ctx, o.ID, ag.ID)
	if err != nil {
		return nil, err
	}
	var parties []store.AgreementRecipient
	if err := s.InOrg(ctx, o.ID).Where("agreement_id = ? and role = ?", ag.ID, RecipientSigner).Order("position, id").Find(&parties).Error; err != nil {
		return nil, err
	}
	pages, err := s.agreementPages(ctx, o.ID, &ag)
	if err != nil {
		return nil, err
	}
	c := &Certificate{Org: ag.SentOrg, Agreement: ag.Name, Ref: fmt.Sprintf("AGR-%04d", ag.ID), Pages: pages, SentBy: ag.SentBy, CompletedAt: time.Now().UTC(),
		Rounds: []CertificateRound{{N: ag.Round, Hash: ag.FileHash, Outcome: "signed by everyone"}}, Consent: SigningConsent}
	if ag.SentAt != nil {
		c.SentAt = *ag.SentAt
	}
	signedFrom := map[int64]store.AgreementEvent{}
	for _, e := range events {
		if e.Kind == store.EventSigned && e.RecipientID != nil {
			signedFrom[*e.RecipientID] = e
		}
		if printed[e.Kind] && e.Round == ag.Round {
			c.Events = append(c.Events, CertificateEvent{At: e.At, Text: e.Detail})
		}
	}
	for _, r := range parties {
		e := signedFrom[r.ID]
		signer := CertificateSigner{Name: r.SentName, Email: r.SentEmail, Via: r.SignedVia, Typed: r.TypedName, IP: e.IP, Browser: e.UserAgent}
		if r.SignedAt != nil {
			signer.SignedAt = *r.SignedAt
		}
		c.Signers = append(c.Signers, signer)
	}
	if len(events) > 0 {
		c.LastEvent = events[len(events)-1].Hash
	}
	return c, nil
}
