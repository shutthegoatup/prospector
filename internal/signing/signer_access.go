package signing

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"mime"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Someone outside the organisation signs from a link mailed to the address the agreement
// was sent to. The link only says who they are meant to be: each browser opens a session
// from it, and the session does nothing until it is given a code mailed to that same
// address. Nothing about what they may see comes from their request: the session names a
// link, the link a recipient, the recipient one agreement. Links, sessions and codes are
// only ever stored as hashes.

const (
	// sessionUnproven is how long a browser has to enter a code; sessionProven how long it
	// stays able to sign once it has.
	sessionUnproven = 30 * time.Minute
	sessionProven   = 24 * time.Hour
	codeLife        = 10 * time.Minute
	codeTries       = 5
	codeGap         = time.Minute
	codesADay       = 10
	// CopyLife is how long the link to a sealed copy lasts.
	CopyLife = 90 * 24 * time.Hour
)

var (
	// ErrNoSigning is a link or session that opens nothing.
	ErrNoSigning = say.New("that link doesn't open anything: it may have run out or been withdrawn")
	// ErrCodeTooSoon and ErrCodesToday are a code asked for within codeGap of the last,
	// and one more than a link may have in a day.
	ErrCodeTooSoon = say.New("a code went a moment ago: give it a minute, then ask again")
	ErrCodesToday  = say.New("that's as many codes as can go in a day: try again tomorrow")
	// ErrCodeNotSent is a code the mail server didn't take; nothing was kept.
	ErrCodeNotSent = say.New("the code couldn't be emailed just now: try again in a moment")
	// ErrCodeFirst is a session yet to give back the code mailed to it.
	ErrCodeFirst = say.New("enter the code we emailed you first")
	// ConsentText is SigningConsent, for a signer to read in their own language; the
	// certificate keeps it in English.
	ConsentText = say.New(SigningConsent)
)

// CodeGap is how long to wait between codes, and SessionProven how long a browser that
// gave its code stays able to sign.
const (
	CodeGap       = codeGap
	SessionProven = sessionProven
)

// SealedName is the Content-Disposition a sealed copy downloads with.
func SealedName(ag *store.Agreement) string {
	name := strings.TrimSuffix(strings.TrimSuffix(ag.FileName, ".pdf"), ".PDF")
	return mime.FormatMediaType("attachment", map[string]string{"filename": FileName(name + " (signed).pdf")})
}

// NewSignerLink makes a link for a recipient, inside the transaction that mails it,
// returning its token, which is never stored.
func NewSignerLink(tx *gorm.DB, a store.Agreement, r store.AgreementRecipient, until time.Time) (string, error) {
	token := store.RandomToken(24)
	return token, tx.Create(&store.SignerLink{OrgID: a.OrgID, AgreementID: a.ID, RecipientID: r.ID, TokenHash: store.HashToken(token), ExpiresAt: until}).Error
}

// Signing is everything one browser's session stands on.
type Signing struct {
	Session   store.SignerSession
	Link      store.SignerLink
	Recipient store.AgreementRecipient
	Agreement store.Agreement
	Org       store.Org
}

func (s *AgreementStore) signingFor(ctx context.Context, sess store.SignerSession) (*Signing, error) {
	g := Signing{Session: sess}
	if err := s.DB.WithContext(ctx).First(&g.Link, sess.LinkID).Error; err != nil || g.Link.OrgID != sess.OrgID || time.Now().After(g.Link.ExpiresAt) {
		return nil, ErrNoSigning
	}
	if err := s.InOrg(ctx, g.Link.OrgID).Where("id = ?", g.Link.RecipientID).First(&g.Recipient).Error; err != nil || g.Recipient.Erased {
		return nil, ErrNoSigning
	}
	if err := s.InOrg(ctx, g.Link.OrgID).Where("id = ?", g.Link.AgreementID).First(&g.Agreement).Error; err != nil {
		return nil, ErrNoSigning
	}
	if err := s.DB.WithContext(ctx).First(&g.Org, g.Link.OrgID).Error; err != nil {
		return nil, ErrNoSigning
	}
	return &g, nil
}

// OpenSigning starts a session in a browser from a mailed link, across organisations:
// the link's token is all there is to go on. Opening it does nothing else: mail scanners
// open links too.
func (s *AgreementStore) OpenSigning(ctx context.Context, link, current string) (string, *Signing, error) {
	var l store.SignerLink
	if err := s.DB.WithContext(ctx).Where("token_hash = ?", store.HashToken(link)).First(&l).Error; err != nil {
		return "", nil, ErrNoSigning
	}
	// A browser that has already given its code for this person keeps its session: opening
	// the link again doesn't make them ask for another.
	if g, err := s.SigningBySession(ctx, current); err == nil && g.Session.Proven && g.Link.RecipientID == l.RecipientID {
		return current, g, nil
	}
	token := store.RandomToken(24)
	sess := store.SignerSession{OrgID: l.OrgID, LinkID: l.ID, TokenHash: store.HashToken(token), ExpiresAt: time.Now().Add(sessionUnproven)}
	g, err := s.signingFor(ctx, sess)
	if err != nil {
		return "", nil, err
	}
	if err := s.DB.WithContext(ctx).Create(&sess).Error; err != nil {
		return "", nil, err
	}
	g.Session = sess
	return token, g, nil
}

// LinkOrg is, across organisations, the organisation a mailed link is from, so its page
// can be in the language that organisation speaks to its customers. It opens nothing
// and records nothing.
func (s *AgreementStore) LinkOrg(ctx context.Context, link string) (*store.Org, error) {
	var l store.SignerLink
	if link == "" || s.DB.WithContext(ctx).Where("token_hash = ? and expires_at > ?", store.HashToken(link), time.Now()).First(&l).Error != nil {
		return nil, ErrNoSigning
	}
	var o store.Org
	if err := s.DB.WithContext(ctx).First(&o, l.OrgID).Error; err != nil {
		return nil, ErrNoSigning
	}
	return &o, nil
}

// SigningBySession is, across organisations, the session a browser's cookie names, if
// it hasn't run out.
func (s *AgreementStore) SigningBySession(ctx context.Context, token string) (*Signing, error) {
	if token == "" {
		return nil, ErrNoSigning
	}
	var sess store.SignerSession
	if err := s.DB.WithContext(ctx).Where("token_hash = ? and expires_at > ?", store.HashToken(token), time.Now()).First(&sess).Error; err != nil {
		return nil, ErrNoSigning
	}
	return s.signingFor(ctx, sess)
}

// SigningCode makes a code for a session to give back, and mails it with send. A session
// has one live code; codes go a minute apart from a link, whichever browser asks, and ten
// a day from it.
func (s *AgreementStore) SigningCode(ctx context.Context, g *Signing, token, ip, browser string, send func(to, code string) error) (code string, err error) {
	if err := codesFor(g); err != nil {
		return "", err
	}
	now := time.Now()
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	code = fmt.Sprintf("%06d", n.Int64())
	// The minute between codes and the day's ten are both the link's, claimed together by
	// one update that only one of two requests at once can make: opening the link in one
	// browser after another doesn't send codes any faster, or more of them.
	day := now.UTC().Format(time.DateOnly)
	res := s.InOrg(ctx, g.Org.ID).Model(&store.SignerLink{}).
		Where("id = ? and (code_sent_at is null or code_sent_at < ?) and not (codes_on = ? and codes >= ?)", g.Link.ID, now.Add(-codeGap), day, codesADay).
		Updates(map[string]any{"codes": gorm.Expr("case when codes_on = ? then codes + 1 else 1 end", day), "codes_on": day, "code_sent_at": now})
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 {
		var l store.SignerLink
		if err := s.InOrg(ctx, g.Org.ID).Where("id = ?", g.Link.ID).First(&l).Error; err != nil {
			return "", err
		}
		if l.CodesOn == day && l.Codes >= codesADay {
			return "", ErrCodesToday
		}
		return "", ErrCodeTooSoon
	}
	if err := s.InOrg(ctx, g.Org.ID).Model(&store.SignerSession{}).Where("id = ?", g.Session.ID).Updates(map[string]any{
		"code_hash": codeHash(token, code), "code_expires": now.Add(codeLife), "code_tries": 0, "code_sent_at": now,
	}).Error; err != nil {
		return "", err
	}
	// The record says a code went only once the mail server has taken it. One that didn't
	// go leaves nothing to enter, isn't counted against the day, and doesn't hold the next back.
	if send != nil {
		if err := send(g.Recipient.SentEmail, code); err != nil {
			_ = store.Logged(s.InOrg(ctx, g.Org.ID).Model(&store.SignerSession{}).Where("id = ?", g.Session.ID).Updates(map[string]any{"code_hash": "", "code_sent_at": nil}))
			_ = store.Logged(s.InOrg(ctx, g.Org.ID).Model(&store.SignerLink{}).Where("id = ? and codes_on = ? and codes > 0", g.Link.ID, day).
				Updates(map[string]any{"codes": gorm.Expr("codes - 1"), "code_sent_at": nil}))
			return "", errors.Join(ErrCodeNotSent, err)
		}
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := store.LockAgreement(tx, g.Org.ID, g.Agreement.ID); err != nil {
			return err
		}
		if err := tx.Model(&store.SignerSession{}).Where("org_id = ? and id = ?", g.Org.ID, g.Session.ID).Update("opened", true).Error; err != nil {
			return err
		}
		rid := g.Recipient.ID
		if !g.Session.Opened {
			if _, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: g.Org.ID, AgreementID: g.Agreement.ID, Round: g.Agreement.Round, Kind: store.EventOpened,
				RecipientID: &rid, Detail: "Link opened by " + g.Recipient.SentName, IP: ip, UserAgent: browser}); err != nil {
				return err
			}
		}
		_, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: g.Org.ID, AgreementID: g.Agreement.ID, Round: g.Agreement.Round, Kind: store.EventCodeSent,
			RecipientID: &rid, Detail: "Code emailed to " + g.Recipient.SentEmail, IP: ip, UserAgent: browser})
		return err
	})
	return code, err
}

// codeHash keys a code by its session's secret, which is only ever stored hashed itself:
// six digits alone would be found from their hash in moments.
func codeHash(session, code string) string { return store.HashToken(session + ":" + code) }

// ProveSigning checks a code a browser gives back. Five wrong tries end that code; with
// ten codes a day from a link, that is fifty guesses a day at a million codes. Wrong
// guesses never end the link itself, which would let whoever had a forwarded copy of it
// lock out the person it was sent to.
func (s *AgreementStore) ProveSigning(ctx context.Context, g *Signing, token, code, ip, browser string) error {
	if err := codesFor(g); err != nil {
		return err
	}
	code = strings.TrimSpace(code)
	sess := g.Session
	// A try is claimed before the code is compared, so tries made at once still count
	// one each: the sixth finds none left, whichever arrived first.
	res := s.InOrg(ctx, g.Org.ID).Model(&store.SignerSession{}).Where("id = ? and code_hash <> '' and code_expires > ? and code_tries < ?", sess.ID, time.Now(), codeTries).
		Update("code_tries", gorm.Expr("code_tries + 1"))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return say.New("that code has run out: ask for a new one")
	}
	if err := s.InOrg(ctx, g.Org.ID).Where("id = ?", sess.ID).First(&sess).Error; err != nil {
		return err
	}
	rid := g.Recipient.ID
	if subtle.ConstantTimeCompare([]byte(codeHash(token, code)), []byte(sess.CodeHash)) != 1 {
		return say.New("that isn't the code: check the latest email")
	}
	until := time.Now().Add(sessionProven)
	if g.Agreement.ExpiresAt != nil && g.Agreement.Status == store.AgreementSent && g.Agreement.ExpiresAt.Before(until) {
		until = *g.Agreement.ExpiresAt
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := store.LockAgreement(tx, g.Org.ID, g.Agreement.ID); err != nil {
			return err
		}
		res := tx.Model(&store.SignerSession{}).Where("org_id = ? and id = ? and code_hash = ?", g.Org.ID, sess.ID, sess.CodeHash).
			Updates(map[string]any{"proven": true, "code_hash": "", "expires_at": until})
		if res.Error != nil || res.RowsAffected == 0 {
			return errors.Join(res.Error, say.New("that code has been used"))
		}
		_, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: g.Org.ID, AgreementID: g.Agreement.ID, Round: g.Agreement.Round, Kind: store.EventCodeEntered,
			RecipientID: &rid, Detail: g.Recipient.SentName + " entered the emailed code", IP: ip, UserAgent: browser})
		return err
	})
}

// codesFor is whether a code may be asked for or given back at all: only while the
// agreement can still be signed, or once it is sealed, for its copy. A withdrawn,
// declined or expired agreement opens nothing more.
func codesFor(g *Signing) error {
	switch g.Agreement.Status {
	case store.AgreementSent:
		if g.Agreement.ExpiresAt != nil && time.Now().After(*g.Agreement.ExpiresAt) {
			return ErrExpiredToSig
		}
		return nil
	case store.AgreementSealing, store.AgreementCompleted:
		return nil
	}
	return ErrNoSigning
}

// proven is a session that has given its code back.
func proven(g *Signing) error {
	if !g.Session.Proven {
		return ErrCodeFirst
	}
	return codesFor(g)
}

// SignerSigns is an outsider signing through their proven session.
func (s *AgreementStore) SignerSigns(ctx context.Context, g *Signing, in SignIn, from Who) (*store.Agreement, error) {
	if err := proven(g); err != nil {
		return nil, err
	}
	return s.sign(ctx, g.Org.ID, g.Agreement.ID, g.Recipient.ID, in, Who{IP: from.IP, Browser: from.Browser, Via: "typed name · code emailed by Prospector", Actor: g.Recipient.SentName})
}

// SignerDeclines is an outsider declining through their proven session.
func (s *AgreementStore) SignerDeclines(ctx context.Context, g *Signing, reason string, from Who) (*store.Agreement, error) {
	if err := proven(g); err != nil {
		return nil, err
	}
	return s.decline(ctx, g.Org.ID, g.Agreement.ID, g.Recipient.ID, reason, Who{IP: from.IP, Browser: from.Browser, Actor: g.Recipient.SentName})
}

// SignerDocument is the document as sent, for a proven session: the first time from a
// browser is recorded.
func (s *AgreementStore) SignerDocument(ctx context.Context, g *Signing, from Who) (*store.Agreement, []byte, error) {
	if err := proven(g); err != nil {
		return nil, nil, err
	}
	a, data, err := s.AgreementDocument(ctx, g.Org.ID, g.Agreement.ID)
	if err != nil || g.Session.Downloaded {
		return a, data, err
	}
	rid := g.Recipient.ID
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := store.LockAgreement(tx, g.Org.ID, g.Agreement.ID); err != nil {
			return err
		}
		if err := tx.Model(&store.SignerSession{}).Where("org_id = ? and id = ?", g.Org.ID, g.Session.ID).Update("downloaded", true).Error; err != nil {
			return err
		}
		_, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: g.Org.ID, AgreementID: g.Agreement.ID, Round: g.Agreement.Round, Kind: store.EventDownloaded,
			RecipientID: &rid, Detail: "Document opened by " + g.Recipient.SentName, IP: from.IP, UserAgent: from.Browser})
		return err
	})
	return a, data, err
}

// SealedDocument is a completed agreement's sealed PDF, checked against its hash.
func (s *AgreementStore) SealedDocument(ctx context.Context, org, id int64) (*store.Agreement, []byte, error) {
	a, err := s.Agreement(ctx, org, id)
	if err != nil {
		return nil, nil, err
	}
	if a.Status != store.AgreementCompleted {
		return nil, nil, store.NoSuch("agreement %d hasn't been sealed", id)
	}
	var sealedCopy store.AgreementSealed
	if err := s.InOrg(ctx, org).Where("agreement_id = ?", id).First(&sealedCopy).Error; err != nil {
		return nil, nil, store.Missing(err, "agreement %d has no sealed copy", id)
	}
	if hashBytes(sealedCopy.Data) != a.SealedHash {
		return nil, nil, fmt.Errorf("agreement %d's sealed copy: %w", id, ErrTampered)
	}
	return a, sealedCopy.Data, nil
}

// Masked is an address with most of its local part hidden, to show whom a code went to.
func Masked(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return email
	}
	r := []rune(local)
	return string(r[0]) + strings.Repeat("•", max(len(r)-1, 2)) + "@" + domain
}

// SigningView is who signs a session's agreement, in order, and the places on it that
// are the session's signer's own.
func (s *AgreementStore) SigningView(ctx context.Context, g *Signing) (signers []store.AgreementRecipient, fields []store.AgreementField, err error) {
	if err := s.InOrg(ctx, g.Org.ID).Where("agreement_id = ? and role = ?", g.Agreement.ID, RecipientSigner).Order("position, id").Find(&signers).Error; err != nil {
		return nil, nil, err
	}
	err = s.InOrg(ctx, g.Org.ID).Where("agreement_id = ? and round = ? and recipient_id = ?", g.Agreement.ID, g.Agreement.Round, g.Recipient.ID).Order("page, y, x, id").Find(&fields).Error
	return signers, fields, err
}
