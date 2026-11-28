package marketing

import (
	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/store"
)

const (
	MailQueued    = "queued"
	MailSending   = "sending"
	MailSent      = "sent"
	MailFailed    = "failed"
	MailUnknown   = "unknown"
	MailSkipped   = "skipped"
	MailCancelled = "cancelled"
)

// stored is whether a query went through, logging it when it didn't.
func stored(res *gorm.DB) bool { return store.Logged(res) == nil }
