package tickets

import (
	"fmt"
	"testing"
)

func TestEnquiryGuardStaysBounded(t *testing.T) {
	t.Parallel()
	var g EnquiryGuard
	for i := range maxTracked {
		if !g.allow(fmt.Sprint("sender ", i), EnquiriesPerSender) {
			t.Fatalf("sender %d was refused", i)
		}
	}
	if g.allow("one more", EnquiriesPerSender) || len(g.seen) != maxTracked {
		t.Errorf("the guard tracks %d senders, past its limit of %d", len(g.seen), maxTracked)
	}
	if !g.allow("sender 0", EnquiriesPerSender) {
		t.Error("a sender already tracked was refused")
	}
}
