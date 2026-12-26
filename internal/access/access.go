// Package access is what anyone may be asked to do in an organisation, as a mayi
// catalogue, and which of its members may.
package access

import (
	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Org is the type of resource every action is done to, named by its slug.
const Org = "org"

// Who is which members may do an action: owners alone, anyone given the area, or, for "",
// any member. An owner may do everything.
type Who string

const (
	Owner   Who = "owner"
	Sales   Who = identity.AreaSales
	Support Who = identity.AreaSupport
	AnyArea Who = store.AreaAny
	Member  Who = ""
)

// Catalogue is every action. The front end's copy, web/src/mayi.gen.ts, is written from it.
var Catalogue = mayi.NewCatalogue()

var who = map[mayi.Action]Who{}

func action(name string, by Who, access mayi.Access, opts ...mayi.ActionOption) mayi.Action {
	a := Catalogue.Action(name, Org, access, opts...)
	who[a] = by
	return a
}

// Members is the limit adding a member counts against.
var Members = Catalogue.Limit("members")

// An Exempt action is done whatever the organisation's standing: paying and its card,
// fewer members, its data and its people's rights, stopping what is going and a key that
// got out, and what the app needs to reach them.
var (
	Read = action("org.read", Member, mayi.Read)
	// Enter is what a page needs before it can show anything, a locked organisation's included.
	Enter = action("org.enter", Member, mayi.Exempt)

	ChangeSales   = action("sales.change", Sales, mayi.Write)
	ChangeSupport = action("support.change", Support, mayi.Write)
	// ChangeEither is work either area does, as where one hands over to the other.
	ChangeEither   = action("either.change", AnyArea, mayi.Write)
	StopRun        = action("runs.stop", Sales, mayi.Exempt)
	CancelCampaign = action("campaigns.cancel", Sales, mayi.Exempt)
	Suppress       = action("suppressions.add", AnyArea, mayi.Exempt)

	ConfigureAgents = action("agents.configure", Owner, mayi.Write)
	ReadWebhooks    = action("webhooks.read", Owner, mayi.Read)
	RevokeKey       = action("keys.revoke", Owner, mayi.Exempt)
	DeleteEnquiry   = action("enquiries.delete", Owner, mayi.Write)
	ChangeSettings  = action("settings.change", Owner, mayi.Write)
	ReadMail        = action("mail.read", Owner, mayi.Read)
	ConfigureMail   = action("mail.configure", Owner, mayi.Write)
	ReadSSO         = action("sso.read", Owner, mayi.Read)
	ConfigureSSO    = action("sso.configure", Owner, mayi.Write)
	PersonRights    = action("people.privacy", Owner, mayi.Exempt)
	ExportOrg       = action("org.export", Owner, mayi.Exempt)

	ChangeMember = action("members.change", Owner, mayi.Write)
	RemoveMember = action("members.remove", Owner, mayi.Exempt)
	InviteMember = action("members.invite", Owner, mayi.Write, mayi.Consumes(Members))

	PayForSeats = action("seats.pay", Owner, mayi.Exempt)
	StartSeats  = action("seats.start", Owner, mayi.Change)
	// AddSeat is asked besides InviteMember for a member past the free ones, who changes
	// what the organisation pays for.
	AddSeat = action("seats.add", Owner, mayi.Change)
)

// WhoMay is which members may do a.
func WhoMay(a mayi.Action) Who { return who[a] }

// May is whether m's role and areas let them do a, whatever the organisation's standing.
func May(m *store.Membership, a mayi.Action) bool {
	if m == nil {
		return false
	}
	by, declared := who[a]
	if by == Owner {
		return m.Role == "owner"
	}
	return declared && m.Works(string(by))
}
