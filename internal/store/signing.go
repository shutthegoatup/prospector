package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Where an agreement and each of its recipients stand once it is sent. Every move is a
// conditional update on the state it leaves, inside a transaction that first locks the
// agreement's row, so two signers, a void and the sealing loop can't step on each other.
const (
	AgreementDraft = "draft"
	AgreementSent  = "sent"
	// AgreementSealing has every signature and is being sealed; the rest are where it ended.
	AgreementSealing   = "sealing"
	AgreementCompleted = "completed"
	AgreementDeclined  = "declined"
	AgreementVoided    = "voided"
	AgreementExpired   = "expired"

	SignerWaiting  = "waiting"
	SignerDue      = "due"
	SignerSigned   = "signed"
	SignerDeclined = "declined"
)

// The kinds of thing an agreement's record holds.
const (
	EventSent         = "sent"
	EventLinkSent     = "link_sent"
	EventOpened       = "opened"
	EventCodeSent     = "code_sent"
	EventCodeEntered  = "code_entered"
	EventCodeWrong    = "code_wrong"
	EventDownloaded   = "downloaded"
	EventConsented    = "consented"
	EventSigned       = "signed"
	EventDeclined     = "declined"
	EventChangesAsked = "changes_asked"
	EventVoided       = "voided"
	EventExpired      = "expired"
	EventSealed       = "sealed"
	EventCopySent     = "copy_sent"
)

// The mail an agreement sends, and where each stands in its queue.
const (
	MailLink      = "link"      // a signer's link to sign, or a member's to the app
	MailCompleted = "completed" // the sealed copy, to every signer and copy
	MailVoided    = "voided"    // withdrawn, to signers already sent it
	MailDeclined  = "declined"  // to the sender, when a signer declines

	MailQueued  = "queued"
	MailSending = "sending"
	MailSent    = "sent"
	MailFailed  = "failed"
)

// SignerLink is a mailed link, stored as its hash. Signers' links last as long as the
// agreement is open; those sent with the sealed copy, 90 days.
type SignerLink struct {
	ID          int64     `gorm:"primaryKey"`
	OrgID       int64     `gorm:"index;not null"`
	AgreementID int64     `gorm:"index;not null"`
	RecipientID int64     `gorm:"index;not null"`
	TokenHash   string    `gorm:"uniqueIndex;not null"`
	ExpiresAt   time.Time `gorm:"not null"`
	// Codes is how many codes have been mailed from this link on the day CodesOn: a link
	// sent again starts afresh, so someone who wastes one link's codes can't lock its signer out.
	Codes   int    `gorm:"not null;default:0"`
	CodesOn string `gorm:"not null;default:''"`
	// CodeSentAt is when this link last had a code mailed, whichever browser asked: codes
	// go a minute apart from a link, so opening it again and again sends nothing faster.
	CodeSentAt *time.Time
	CreatedAt  time.Time
}

// SignerSession is one browser a link was opened in, stored as its cookie's hash. Proven
// is set once it has given the code mailed for it.
type SignerSession struct {
	ID          int64     `gorm:"primaryKey"`
	OrgID       int64     `gorm:"index;not null"`
	LinkID      int64     `gorm:"index;not null"`
	TokenHash   string    `gorm:"uniqueIndex;not null"`
	ExpiresAt   time.Time `gorm:"not null"`
	Proven      bool      `gorm:"not null;default:false"`
	CodeHash    string    `gorm:"not null;default:''"`
	CodeExpires *time.Time
	CodeTries   int `gorm:"not null;default:0"`
	CodeSentAt  *time.Time
	Opened      bool `gorm:"not null;default:false"`
	Downloaded  bool `gorm:"not null;default:false"`
	CreatedAt   time.Time
}

// AgreementMail is one mail an agreement sends, queued with its job in the transaction
// that calls for it, and sent as drover hands the job over. What the record says
// was sent is what the server took; a link's token is made as its mail goes, so none is
// ever stored but as a hash.
type AgreementMail struct {
	ID          int64  `gorm:"primaryKey"`
	OrgID       int64  `gorm:"index;not null"`
	AgreementID int64  `gorm:"index;not null"`
	RecipientID int64  `gorm:"index;not null;default:0"`
	Kind        string `gorm:"not null;default:''"`
	Status      string `gorm:"index;not null;default:'queued'"`
	Tries       int    `gorm:"not null;default:0"`
	// NextAt is when a mail put off is tried again, or, while it is being sent, when it
	// was claimed.
	NextAt    time.Time `gorm:"not null"`
	Error     string    `gorm:"not null;default:''"`
	CreatedAt time.Time
	SentAt    *time.Time
}

// LockAgreement takes the agreement's row for the rest of the transaction.
func LockAgreement(tx *gorm.DB, org, id int64) (*Agreement, error) {
	var a Agreement
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("org_id = ? and id = ?", org, id).First(&a).Error; err != nil {
		return nil, Missing(err, "no agreement %d", id)
	}
	return &a, nil
}

// AgreementEventHash is the SHA-256 of everything an event says, the hash before it included.
func AgreementEventHash(e AgreementEvent) string {
	recipient := int64(0)
	if e.RecipientID != nil {
		recipient = *e.RecipientID
	}
	// A fixed list in a fixed order: what is hashed can't change with how the struct does.
	b, _ := json.Marshal([]string{
		strconv.FormatInt(e.OrgID, 10), strconv.FormatInt(e.AgreementID, 10), strconv.Itoa(e.Round),
		e.At.UTC().Format(time.RFC3339Nano), e.Kind, e.Actor, strconv.FormatInt(recipient, 10),
		e.Detail, e.IP, e.UserAgent, e.Prev,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// RecordAgreementEvent adds an event after the last one on its agreement, inside the
// transaction that made it happen, which has the agreement locked.
func RecordAgreementEvent(tx *gorm.DB, e AgreementEvent) (*AgreementEvent, error) {
	var last AgreementEvent
	err := tx.Where("org_id = ? and agreement_id = ?", e.OrgID, e.AgreementID).Order("id desc").Limit(1).Find(&last).Error
	if err != nil {
		return nil, err
	}
	e.ID, e.Prev = 0, last.Hash
	// Microseconds are what every database keeps, so the time hashed is the time read back.
	e.At = e.At.UTC().Truncate(time.Microsecond)
	if e.At.IsZero() {
		e.At = time.Now().UTC().Truncate(time.Microsecond)
	}
	e.Hash = AgreementEventHash(e)
	if err := tx.Create(&e).Error; err != nil {
		return nil, fmt.Errorf("recording what happened to agreement %d: %w", e.AgreementID, err)
	}
	return &e, nil
}

// QueueAgreementMail queues a mail of a kind to one recipient of an agreement.
func QueueAgreementMail(tx *gorm.DB, a Agreement, r AgreementRecipient, kind string) error {
	m := AgreementMail{OrgID: a.OrgID, AgreementID: a.ID, RecipientID: r.ID, Kind: kind, Status: MailQueued, NextAt: time.Now()}
	if err := tx.Create(&m).Error; err != nil {
		return err
	}
	return SendJobs(tx, AgreementMailJob(m.OrgID, m.ID, time.Time{}))
}

// AgreementMailJob is the job that sends one agreement mail, at a time of its own or now.
// A mail has one job at a time: asked for again while that is unfinished, it is a
// duplicate; once it has finished, without settling the mail, the mail gets another.
func AgreementMailJob(org, id int64, at time.Time) drover.Message {
	opts := []drover.SendOption{drover.UniqueWhileUnfinished("agreement-mail:" + strconv.FormatInt(id, 10))}
	if !at.IsZero() {
		opts = append(opts, drover.At(at))
	}
	return drover.Message{Queue: QueueMails, Data: RowJob{Org: org, ID: id}, Options: opts}
}

// TellMailed queues a mail of a kind to every signer already sent the agreement.
func TellMailed(tx *gorm.DB, a Agreement, kind string) error {
	var mailed []AgreementRecipient
	if err := tx.Where("org_id = ? and agreement_id = ? and role = ? and status <> ? and erased = ?", a.OrgID, a.ID, "signer", SignerWaiting, false).
		Find(&mailed).Error; err != nil {
		return err
	}
	for _, r := range mailed {
		if err := QueueAgreementMail(tx, a, r, kind); err != nil {
			return err
		}
	}
	return nil
}

// VoidSent withdraws an agreement that is out for signature, for why, inside the
// caller's transaction: nobody can sign it, those already sent it hear so, and the
// company's history says so. One no longer out is left as it is.
func VoidSent(tx *gorm.DB, org, id int64, why, actor string) error {
	a, err := LockAgreement(tx, org, id)
	if err != nil {
		return err
	}
	if a.Status != AgreementSent {
		return nil
	}
	if err := tx.Model(&Agreement{}).Where("id = ? and status = ?", a.ID, AgreementSent).Updates(map[string]any{"status": AgreementVoided, "updated_by": actor}).Error; err != nil {
		return err
	}
	if _, err := RecordAgreementEvent(tx, AgreementEvent{OrgID: org, AgreementID: a.ID, Round: a.Round, Kind: EventVoided, Actor: actor, Detail: why}); err != nil {
		return err
	}
	if err := Record(tx, &Event{OrgID: org, CompanyID: &a.CompanyID, User: actor, Action: ActAgreementVoid.String(), Value: &a.Name, At: time.Now()}); err != nil {
		return err
	}
	return TellMailed(tx, *a, MailVoided)
}
