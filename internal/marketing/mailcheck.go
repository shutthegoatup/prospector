package marketing

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

type MailAnswer int

const (
	MailAnswerUnknown MailAnswer = iota
	MailTaken
	MailRefused
)

const (
	mailTakenFor   = 30 * 24 * time.Hour
	MailRefusedFor = 7 * 24 * time.Hour
	mailLookupFor  = 5 * time.Second
)

func isNotFound(err error) bool {
	var dns *net.DNSError
	return errors.As(err, &dns) && dns.IsNotFound
}

// AskDNS follows RFC 5321 and 7505: a null MX refuses mail, and a domain with no MX
// but an address of its own takes it there.
func AskDNS(ctx context.Context, r store.MailDNS, domain string) MailAnswer {
	mx, err := r.LookupMX(ctx, domain)
	if err == nil && len(mx) > 0 {
		if len(mx) == 1 && strings.TrimSuffix(mx[0].Host, ".") == "" {
			return MailRefused
		}
		return MailTaken
	}
	if err != nil && !isNotFound(err) {
		return MailAnswerUnknown
	}
	if _, err := r.LookupHost(ctx, domain); err == nil {
		return MailTaken
	} else if isNotFound(err) {
		return MailRefused
	}
	return MailAnswerUnknown
}

func answerOf(takes bool) MailAnswer {
	if takes {
		return MailTaken
	}
	return MailRefused
}

// A domain that takes mail rarely stops; one that doesn't may be set up next week.

// KeepCheckingMail asks about the domains of addresses already here, a few each
// round, so people and imports get the same check agents do without waiting on DNS.
func KeepCheckingMail(ctx context.Context, s *OutreachStore, every time.Duration) {
	for {
		round, span := tracing.Round(ctx, "mail domains")
		s.CheckSomeMail(round, 100)
		span.End()
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
