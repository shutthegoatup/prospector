package crm

import (
	"strings"

	"github.com/nyaruka/phonenumbers/v2"

	"github.com/shutthegoatup/prospector/internal/store"
)

// DeadAddress is the first of an email field's addresses whose domain takes no mail.
func DeadAddress(email string, noMail map[string]bool) string {
	for _, e := range store.EmailRe.FindAllString(strings.ToLower(email), -1) {
		if noMail[store.AddressDomain(e)] {
			return e
		}
	}
	return ""
}

// roleBoxes are local parts that reach whoever reads a shared inbox, not one person.
var roleBoxes = map[string]bool{"info": true, "hello": true, "contact": true, "sales": true, "enquiries": true,
	"inquiries": true, "office": true, "admin": true, "support": true, "help": true, "team": true, "mail": true,
	"marketing": true, "press": true, "media": true, "hr": true, "jobs": true, "careers": true, "accounts": true,
	"billing": true, "reception": true, "noreply": true, "no-reply": true, "webmaster": true, "general": true}

func RoleAddress(email string) string {
	for _, e := range store.EmailRe.FindAllString(strings.ToLower(email), -1) {
		if local, _, _ := strings.Cut(e, "@"); roleBoxes[local] {
			return e
		}
	}
	return ""
}

// PhoneLooksWrong is a first number written in full that no country uses. One without
// a country code can't be judged, so it isn't.
func PhoneLooksWrong(phone string) bool {
	first := strings.TrimSpace(strings.SplitN(phone, "/", 2)[0])
	if !strings.HasPrefix(first, "+") {
		return false
	}
	n, err := phonenumbers.Parse(first, "")
	return err != nil || !phonenumbers.IsValidNumber(n)
}
