package app

import (
	"fmt"
	"net/mail"
	"strings"

	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Operators are the addresses of the people who run this server, from
// PROSPECTOR_OPERATORS. Being one owes nothing to any organisation: it is the host's
// say, checked against the signed-in account on each call.
type Operators map[string]bool

// ParseOperators reads a list of addresses separated by commas. Anything that isn't
// one bare address stops the server, as a typo would otherwise lock its operator out
// or let in someone it didn't mean.
func ParseOperators(list string) (Operators, error) {
	ops := Operators{}
	if strings.TrimSpace(list) == "" {
		return ops, nil
	}
	for entry := range strings.SplitSeq(list, ",") {
		entry = strings.TrimSpace(entry)
		a, err := mail.ParseAddress(entry)
		if err != nil || a.Name != "" || a.Address != entry || !strings.Contains(store.AddressDomain(entry), ".") {
			return nil, fmt.Errorf("PROSPECTOR_OPERATORS should be addresses separated by commas, such as ops@example.com, not %q", entry)
		}
		ops[store.EmailKey(entry)] = true
	}
	return ops, nil
}

// Operator is whether q is one of the server's operators: signed in as a person, not
// a key, on a session no one organisation's sign-on limits, to an account whose
// address is listed and has been proved. An organisation's owner can give someone an
// account with a first password, so the address alone isn't enough.
func (o Operators) Operator(q *request.Req) bool {
	if q == nil || q.Key != nil || q.User == nil || q.Session == nil || q.Session.Limited {
		return false
	}
	u := q.User
	return u.EmailProvedAt != nil && !u.MustChangePassword && o[store.EmailKey(u.Email)]
}
