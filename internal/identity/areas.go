package identity

import "github.com/shutthegoatup/prospector/internal/store"

const (
	AreaSales   = "sales"
	AreaSupport = "support"
)

// Areas split a team's work. Everyone reads everything; changing something takes
// its area, and an owner has every area.
var Areas = []struct{ Name, What string }{
	{AreaSales, "research, outreach, deals and tasks for agents"},
	{AreaSupport, "enquiries and their replies, subscriptions and onboarding"},
}

// Landing is the page someone starts on: Today is outreach, so someone who works only
// in support starts on what is theirs to answer.
func Landing(m *store.Membership) string {
	if !m.Works(AreaSales) && m.Works(AreaSupport) {
		return "enquiries"
	}
	return "today"
}
