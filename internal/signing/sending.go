package signing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Sending an agreement and having it signed. Every change of state is a conditional
// update on the state it leaves, inside a transaction that first locks the agreement's
// row (store.LockAgreement), so two signers, a void and the sealing loop can't step on
// each other. Each change also goes in the company's history, and from there to the
// organisation's webhooks, in the same transaction.

const (
	agreementDaysDefault = 14
	agreementDaysMost    = 60
	// resendsADay bounds how many times a day a member can have a signer's link sent again.
	resendsADay = 5
)

// The refusals a signer meets while an agreement is out, which a client acts on by
// reading the agreement again.
var (
	ErrNotSent      = say.New("this agreement isn't out for signature")
	ErrNotYourTurn  = say.New("it isn't your turn to sign this agreement yet")
	ErrAlreadyDone  = say.New("you have already signed or declined this agreement")
	ErrExpiredToSig = say.New("the time to sign this agreement has run out")
)

// SendIn is what sending says to the signers.
type SendIn struct {
	Subject, Message string
	Days             int
}

// sendable is why a draft can't go out: anything missing from it, anyone on it who
// can't be mailed, any text the seal couldn't draw.
func (s *AgreementStore) sendable(ctx context.Context, o *store.Org, a *store.Agreement, sentBy string) error {
	missingParts, err := s.Readiness(ctx, o.ID, *a)
	if err != nil {
		return err
	}
	if len(missingParts) > 0 {
		return say.Errorf("it isn't ready to send: %s", missingParts[0])
	}
	for _, text := range []string{o.Name, a.Name, sentBy} {
		if err := drawable(text); err != nil {
			return err
		}
	}
	parties, err := s.AgreementRecipients(ctx, o.ID, a.ID)
	if err != nil {
		return err
	}
	for _, r := range parties {
		if r.ContactID != nil {
			var c store.Contact
			if err := s.InOrg(ctx, o.ID).Where("id = ?", *r.ContactID).First(&c).Error; err != nil {
				return store.Missing(err, "no contact %d", *r.ContactID)
			}
			if err := signable(o, a.CompanyID, c); err != nil {
				return say.Errorf("%s can't be sent it: %s", r.Name, err)
			}
		}
		if err := drawable(r.Name); err != nil {
			return err
		}
	}
	return s.TrySeal(ctx, o, a.ID)
}

// SendAgreement sends a draft for signature: who it goes to is frozen, the first group
// of signers (or every signer, when they sign in any order) is due, and their mail is
// queued.
func (s *AgreementStore) SendAgreement(ctx context.Context, o *store.Org, id int64, in SendIn, user *store.User, actor string) (*store.Agreement, error) {
	a, err := s.Agreement(ctx, o.ID, id)
	if err != nil {
		return nil, err
	}
	if a.Status != store.AgreementDraft {
		return nil, errNotDraft
	}
	if in.Days == 0 {
		in.Days = agreementDaysDefault
	}
	if in.Days < 1 || in.Days > agreementDaysMost {
		return nil, say.Errorf("an agreement can be open for signing for 1 to %d days", agreementDaysMost)
	}
	in.Subject = strings.Join(strings.Fields(in.Subject), " ")
	if in.Subject == "" {
		in.Subject = a.Name
	}
	if utf8.RuneCountInString(in.Subject) > 200 || utf8.RuneCountInString(in.Message) > 2000 {
		return nil, say.New("a subject is 200 characters at most and a message 2,000")
	}
	checked, err := draftPrint(s.DB.WithContext(ctx), o.ID, a)
	if err != nil {
		return nil, err
	}
	if err := s.sendable(ctx, o, a, actor); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	ends := now.AddDate(0, 0, in.Days)
	var userID int64
	if user != nil {
		userID = user.ID
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		a, err = store.LockAgreement(tx, o.ID, id)
		if err != nil {
			return err
		}
		if a.Status != store.AgreementDraft {
			return errNotDraft
		}
		// What was checked is what goes: a change that landed between the checks and the
		// lock sends nothing.
		if got, err := draftPrint(tx, o.ID, a); err != nil || got != checked {
			return errors.Join(err, say.New("it changed while it was being sent: check it and send it again"))
		}
		parties, err := recipientsIn(tx, o.ID, id)
		if err != nil {
			return err
		}
		first := firstGroup(parties)
		for _, p := range parties {
			status := ""
			if p.Role == RecipientSigner {
				status = store.SignerWaiting
				if !a.InOrder || p.Position == first {
					status = store.SignerDue
				}
			}
			if err := tx.Model(&store.AgreementRecipient{}).Where("org_id = ? and id = ?", o.ID, p.ID).
				Updates(map[string]any{"sent_name": p.Name, "sent_email": p.Email, "status": status}).Error; err != nil {
				return err
			}
			if status == store.SignerDue {
				if err := store.QueueAgreementMail(tx, *a, p.AgreementRecipient, store.MailLink); err != nil {
					return err
				}
			}
		}
		if err := tx.Model(&store.Agreement{}).Where("org_id = ? and id = ? and status = ?", o.ID, id, store.AgreementDraft).Updates(map[string]any{
			"status": store.AgreementSent, "sent_at": now, "sent_by": actor, "sent_by_user": userID, "sent_org": o.Name,
			"expires_at": ends, "subject": in.Subject, "message": strings.TrimSpace(in.Message), "updated_by": actor,
		}).Error; err != nil {
			return err
		}
		if _, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: o.ID, AgreementID: id, Round: a.Round, At: now, Kind: store.EventSent, Actor: actor,
			Detail: fmt.Sprintf("Sent by %s to %d signers, open until %s", actor, countSigners(parties), ends.Format("2 Jan 2006"))}); err != nil {
			return err
		}
		return s.Log(tx, o.ID, 0, &a.CompanyID, actor, store.ActAgreementSend, &a.Name)
	})
	if err != nil {
		return nil, err
	}
	return s.Agreement(ctx, o.ID, id)
}

// firstGroup is the place in the order of the first signers due: signers who share a
// place sign together.
func firstGroup(parties []Party) int {
	first := 0
	for _, p := range parties {
		if p.Role == RecipientSigner && (first == 0 || p.Position < first) {
			first = p.Position
		}
	}
	return first
}

// draftPrint is everything about a draft that sending checks: its document, who it goes
// to and in what order, and its fields.
func draftPrint(db *gorm.DB, org int64, a *store.Agreement) (string, error) {
	var parties []store.AgreementRecipient
	if err := db.Where("org_id = ? and agreement_id = ?", org, a.ID).Order("id").Find(&parties).Error; err != nil {
		return "", err
	}
	var fields []store.AgreementField
	if err := db.Where("org_id = ? and agreement_id = ?", org, a.ID).Order("id").Find(&fields).Error; err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%v|%s\n", a.FileHash, a.InOrder, a.Name)
	for _, p := range parties {
		var contact, user int64
		if p.ContactID != nil {
			contact = *p.ContactID
		}
		if p.UserID != nil {
			user = *p.UserID
		}
		fmt.Fprintf(&b, "%d %d %s %d %d\n", p.ID, p.Position, p.Role, contact, user)
	}
	for _, f := range fields {
		fmt.Fprintf(&b, "%d %d %d %s %g %g %g %g %q\n", f.ID, f.RecipientID, f.Page, f.Kind, f.X, f.Y, f.W, f.H, f.Label)
	}
	return hashBytes([]byte(b.String())), nil
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func countSigners(ps []Party) int {
	n := 0
	for _, p := range ps {
		if p.Role == RecipientSigner {
			n++
		}
	}
	return n
}

// recipientsIn are an agreement's recipients with who they are now, read on db (inside a
// transaction where it matters). A contact's name is the person alone, as the app shows
// them everywhere: what a contact's record holds can carry their title after it
// ("Ada Brook, Head of Operations"), and sending freezes this as their name on the record.
func recipientsIn(db *gorm.DB, org, id int64) ([]Party, error) {
	out := []Party{}
	err := db.Table("agreement_recipients").
		Select("agreement_recipients.*, coalesce(users.name, nullif(contacts.person, ''), contacts.first, '') as name, coalesce(users.email, contacts.email, '') as email").
		Joins("left join contacts on contacts.id = agreement_recipients.contact_id and contacts.org_id = agreement_recipients.org_id").
		Joins("left join users on users.id = agreement_recipients.user_id").
		Where("agreement_recipients.org_id = ? and agreement_recipients.agreement_id = ?", org, id).
		Order("case when agreement_recipients.role = 'signer' then 0 else 1 end, agreement_recipients.position, agreement_recipients.id").
		Scan(&out).Error
	for i := range out {
		out[i].Email = strings.TrimSpace(out[i].Email)
		if out[i].UserID == nil {
			out[i].Name = strings.TrimSpace(store.NameCut.Split(out[i].Name, 2)[0])
		}
	}
	return out, err
}

// SignIn is what a signer gives when they sign: the name they type, that they agree to
// sign electronically, and what they filled in, by field.
type SignIn struct {
	Typed   string
	Consent bool
	Values  map[int64]string
}

// Who is where a signature or a decline came from, for the record.
type Who struct {
	IP, Browser, Via, Actor string
}

// sign records one recipient's signature on a sent agreement, and moves it on: the next
// group of signers becomes due, or, with nobody left, it goes to be sealed.
func (s *AgreementStore) sign(ctx context.Context, org, id, recipient int64, in SignIn, who Who) (*store.Agreement, error) {
	typed := strings.Join(strings.Fields(in.Typed), " ")
	switch {
	case !in.Consent:
		return nil, say.New("tick to agree to sign electronically first")
	case typed == "":
		return nil, say.New("type your full name to sign")
	case utf8.RuneCountInString(typed) > 120:
		return nil, say.New("a name is 120 characters at most")
	}
	if err := drawable(typed); err != nil {
		return nil, say.Errorf("your name: %s", err)
	}
	var a *store.Agreement
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if a, err = store.LockAgreement(tx, org, id); err != nil {
			return err
		}
		if err := openToSign(a); err != nil {
			return err
		}
		var r store.AgreementRecipient
		if err := tx.Where("org_id = ? and agreement_id = ? and id = ?", org, id, recipient).First(&r).Error; err != nil {
			return store.Missing(err, "no recipient %d on agreement %d", recipient, id)
		}
		switch r.Status {
		case store.SignerDue:
		case store.SignerWaiting:
			return ErrNotYourTurn
		default:
			return ErrAlreadyDone
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		var fields []store.AgreementField
		if err := tx.Where("org_id = ? and agreement_id = ? and round = ? and recipient_id = ?", org, id, a.Round, r.ID).Find(&fields).Error; err != nil {
			return err
		}
		for _, f := range fields {
			value, err := fieldValue(f, typed, in.Values[f.ID], now)
			if err != nil {
				return err
			}
			if err := tx.Model(&store.AgreementField{}).Where("org_id = ? and id = ?", org, f.ID).Update("value", value).Error; err != nil {
				return err
			}
		}
		res := tx.Model(&store.AgreementRecipient{}).Where("org_id = ? and id = ? and status = ?", org, r.ID, store.SignerDue).
			Updates(map[string]any{"status": store.SignerSigned, "signed_at": now, "typed_name": typed, "signed_via": who.Via})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrAlreadyDone
		}
		rid := r.ID
		for _, e := range []store.AgreementEvent{
			{Kind: store.EventConsented, Detail: r.SentName + " agreed to sign electronically, in the wording below"},
			{Kind: store.EventSigned, Detail: fmt.Sprintf("Signed by %s as %q", r.SentName, typed)},
		} {
			e.OrgID, e.AgreementID, e.Round, e.At, e.Actor, e.RecipientID, e.IP, e.UserAgent = org, id, a.Round, now, who.Actor, &rid, who.IP, who.Browser
			if _, err := store.RecordAgreementEvent(tx, e); err != nil {
				return err
			}
		}
		if err := s.Log(tx, org, contactOf(r), &a.CompanyID, who.Actor, store.ActAgreementSign, &a.Name); err != nil {
			return err
		}
		return moveOn(tx, a)
	})
	return a, err
}

// contactOf is the person a recipient stands for, so their history goes with them
// (erasing them takes it), or 0 for a member.
func contactOf(r store.AgreementRecipient) int64 {
	if r.ContactID != nil {
		return *r.ContactID
	}
	return 0
}

// moveOn makes the next group of signers due once the one before has all signed, or
// sends the agreement to be sealed once nobody is left to sign. Signers who share a
// place in the order sign together.
func moveOn(tx *gorm.DB, a *store.Agreement) error {
	var rest []store.AgreementRecipient
	if err := tx.Where("org_id = ? and agreement_id = ? and role = ? and status in ?", a.OrgID, a.ID, RecipientSigner, []string{store.SignerWaiting, store.SignerDue}).
		Order("position, id").Find(&rest).Error; err != nil {
		return err
	}
	if len(rest) == 0 {
		return tx.Model(&store.Agreement{}).Where("org_id = ? and id = ? and status = ?", a.OrgID, a.ID, store.AgreementSent).Update("status", store.AgreementSealing).Error
	}
	if slices.ContainsFunc(rest, func(r store.AgreementRecipient) bool { return r.Status == store.SignerDue }) {
		return nil
	}
	for _, next := range rest {
		if next.Position != rest[0].Position {
			break
		}
		if err := tx.Model(&store.AgreementRecipient{}).Where("org_id = ? and id = ? and status = ?", a.OrgID, next.ID, store.SignerWaiting).
			Update("status", store.SignerDue).Error; err != nil {
			return err
		}
		if err := store.QueueAgreementMail(tx, *a, next, store.MailLink); err != nil {
			return err
		}
	}
	return nil
}

// openToSign is whether an agreement can be signed now.
func openToSign(a *store.Agreement) error {
	if a.Status != store.AgreementSent {
		return ErrNotSent
	}
	if a.ExpiresAt != nil && time.Now().After(*a.ExpiresAt) {
		return ErrExpiredToSig
	}
	return nil
}

// fieldValue is what a field shows once its signer signs: their typed name in a
// signature, its initials, the day, or what they filled in.
func fieldValue(f store.AgreementField, typed, given string, now time.Time) (string, error) {
	switch f.Kind {
	case "signature", "name":
		return typed, nil
	case "initials":
		return initialsOf(typed), nil
	case "date":
		return now.Format("2 Jan 2006"), nil
	case "tick":
		if given == "" {
			return "", nil
		}
		return "✓", nil
	}
	given = strings.Join(strings.Fields(given), " ")
	switch {
	case given == "":
		return "", say.Errorf("fill in %q", orElse(f.Label, "the text field"))
	case utf8.RuneCountInString(given) > 200:
		return "", say.Errorf("%q is 200 characters at most", orElse(f.Label, "a text field"))
	}
	if err := drawable(given); err != nil {
		return "", err
	}
	return given, nil
}

func initialsOf(name string) string {
	var out []rune
	for word := range strings.FieldsSeq(name) {
		r, _ := utf8.DecodeRuneInString(word)
		if unicode.IsLetter(r) {
			out = append(out, unicode.ToUpper(r))
		}
	}
	return string(out)
}

// decline records a signer turning an agreement down: it ends, and the sender hears.
func (s *AgreementStore) decline(ctx context.Context, org, id, recipient int64, reason string, who Who) (*store.Agreement, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 1000 {
		return nil, say.New("a reason is 1,000 characters at most")
	}
	var a *store.Agreement
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if a, err = store.LockAgreement(tx, org, id); err != nil {
			return err
		}
		if err := openToSign(a); err != nil {
			return err
		}
		// Waiting as well as due: someone whose turn hasn't come can't sign yet, but can say
		// now that they won't, rather than make everyone before them sign for nothing.
		res := tx.Model(&store.AgreementRecipient{}).Where("org_id = ? and agreement_id = ? and id = ? and status in ?", org, id, recipient, []string{store.SignerDue, store.SignerWaiting}).
			Updates(map[string]any{"status": store.SignerDeclined, "decline_reason": reason})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrAlreadyDone
		}
		if err := tx.Model(&store.Agreement{}).Where("org_id = ? and id = ? and status = ?", org, id, store.AgreementSent).Update("status", store.AgreementDeclined).Error; err != nil {
			return err
		}
		var r store.AgreementRecipient
		if err := tx.Where("org_id = ? and id = ?", org, recipient).First(&r).Error; err != nil {
			return err
		}
		rid := r.ID
		if _, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: org, AgreementID: id, Round: a.Round, Kind: store.EventDeclined, Actor: who.Actor, RecipientID: &rid,
			Detail: "Declined by " + r.SentName, IP: who.IP, UserAgent: who.Browser}); err != nil {
			return err
		}
		if err := s.Log(tx, org, contactOf(r), &a.CompanyID, who.Actor, store.ActAgreementDecline, &a.Name); err != nil {
			return err
		}
		return store.QueueAgreementMail(tx, *a, r, store.MailDeclined)
	})
	if err != nil {
		return nil, err
	}
	return s.Agreement(ctx, org, id)
}

// VoidAgreement withdraws a sent agreement: nobody can sign it, and those already sent
// it hear so.
func (s *AgreementStore) VoidAgreement(ctx context.Context, org, id int64, reason, actor string) (*store.Agreement, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 1000 {
		return nil, say.New("a reason is 1,000 characters at most")
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		a, err := store.LockAgreement(tx, org, id)
		if err != nil {
			return err
		}
		switch {
		case a.Status == store.AgreementSent:
		// Once everyone has signed it can be withdrawn only if sealing has failed, so one
		// that can't be sealed isn't stuck for good.
		case a.Status == store.AgreementSealing && a.SealProblem != "":
		case a.Status == store.AgreementSealing:
			return say.New("everyone has signed: it is being sealed, and can't be withdrawn")
		default:
			return ErrNotSent
		}
		res := tx.Model(&store.Agreement{}).Where("org_id = ? and id = ? and status = ?", org, id, a.Status).Updates(map[string]any{"status": store.AgreementVoided, "updated_by": actor})
		if res.Error != nil || res.RowsAffected == 0 {
			return errors.Join(res.Error, ErrNotSent)
		}
		detail := "Withdrawn by " + actor
		if reason != "" {
			detail += ": " + reason
		}
		if _, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: org, AgreementID: id, Round: a.Round, Kind: store.EventVoided, Actor: actor, Detail: detail}); err != nil {
			return err
		}
		if err := s.Log(tx, org, 0, &a.CompanyID, actor, store.ActAgreementVoid, &a.Name); err != nil {
			return err
		}
		return store.TellMailed(tx, *a, store.MailVoided)
	})
	if err != nil {
		return nil, err
	}
	return s.Agreement(ctx, org, id)
}

// MemberSign is a member signing their own place on an agreement, signed in: only the
// member the place is for, never another, an owner included.
func (s *AgreementStore) MemberSign(ctx context.Context, o *store.Org, id int64, u *store.User, in SignIn, from Who) (*store.Agreement, error) {
	var rec store.AgreementRecipient
	if err := s.InOrg(ctx, o.ID).Where("agreement_id = ? and user_id = ? and role = ?", id, u.ID, RecipientSigner).First(&rec).Error; err != nil {
		return nil, store.Missing(err, "no place on agreement %d is yours to sign", id)
	}
	return s.sign(ctx, o.ID, id, rec.ID, in, Who{IP: from.IP, Browser: from.Browser, Via: "typed name · Prospector sign-in", Actor: u.Name})
}

// MemberDecline is a member declining their own place.
func (s *AgreementStore) MemberDecline(ctx context.Context, o *store.Org, id int64, u *store.User, reason string, from Who) (*store.Agreement, error) {
	var rec store.AgreementRecipient
	if err := s.InOrg(ctx, o.ID).Where("agreement_id = ? and user_id = ? and role = ?", id, u.ID, RecipientSigner).First(&rec).Error; err != nil {
		return nil, store.Missing(err, "no place on agreement %d is yours to sign", id)
	}
	return s.decline(ctx, o.ID, id, rec.ID, reason, Who{IP: from.IP, Browser: from.Browser, Actor: u.Name})
}

// ResendLink queues a signer's link again, when the first didn't arrive: not within five
// minutes of the last, and five times a day at most.
func (s *AgreementStore) ResendLink(ctx context.Context, org, id, recipient int64, actor string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		a, err := store.LockAgreement(tx, org, id)
		if err != nil {
			return err
		}
		if err := openToSign(a); err != nil {
			return err
		}
		var r store.AgreementRecipient
		if err := tx.Where("org_id = ? and agreement_id = ? and id = ? and status = ?", org, id, recipient, store.SignerDue).First(&r).Error; err != nil {
			return store.Missing(err, "that person isn't due to sign this agreement")
		}
		var recent, today int64
		if err := tx.Model(&store.AgreementMail{}).Where("org_id = ? and recipient_id = ? and kind = ? and created_at > ?", org, r.ID, store.MailLink, time.Now().Add(-5*time.Minute)).
			Count(&recent).Error; err != nil {
			return err
		}
		if recent > 0 {
			return say.New("a link went to them in the last five minutes: give it a little longer")
		}
		if err := tx.Model(&store.AgreementMail{}).Where("org_id = ? and recipient_id = ? and kind = ? and created_at > ?", org, r.ID, store.MailLink, time.Now().Add(-24*time.Hour)).
			Count(&today).Error; err != nil {
			return err
		}
		// The first link, sent with the agreement, doesn't count against the day's resends.
		if today > resendsADay {
			return say.Errorf("a link has gone to them %d times today: try again tomorrow", resendsADay)
		}
		return store.QueueAgreementMail(tx, *a, r, store.MailLink)
	})
}

// ExpireAgreements ends, across organisations, agreements whose time to sign ran out.
func (s *AgreementStore) ExpireAgreements(ctx context.Context, now time.Time) error {
	var due []store.Agreement
	if err := s.DB.WithContext(ctx).Where("status = ? and expires_at < ?", store.AgreementSent, now).Find(&due).Error; err != nil {
		return err
	}
	for _, a := range due {
		err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			locked, err := store.LockAgreement(tx, a.OrgID, a.ID)
			if err != nil || locked.Status != store.AgreementSent {
				return err
			}
			if err := tx.Model(&store.Agreement{}).Where("org_id = ? and id = ? and status = ?", a.OrgID, a.ID, store.AgreementSent).Update("status", store.AgreementExpired).Error; err != nil {
				return err
			}
			if _, err := store.RecordAgreementEvent(tx, store.AgreementEvent{OrgID: a.OrgID, AgreementID: a.ID, Round: a.Round, Kind: store.EventExpired, Detail: "The time to sign ran out"}); err != nil {
				return err
			}
			return s.Log(tx, a.OrgID, 0, &a.CompanyID, "Prospector", store.ActAgreementExpire, &a.Name)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
