package crm_test

import (
	"testing"

	"github.com/shutthegoatup/prospector/internal/crm"
)

func TestParseLinkedIn(t *testing.T) {
	t.Parallel()
	name, role, company := crm.ParseLinkedIn("(3) Hannah Pryce | LinkedIn", "Head of Marketing at Larkmoor Yachts | Boats")
	if name != "Hannah Pryce" || role != "Head of Marketing" || company != "Larkmoor Yachts" {
		t.Fatalf("got %q %q %q", name, role, company)
	}
}
