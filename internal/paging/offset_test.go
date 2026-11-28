package paging

import "testing"

func TestAnOffsetCursorCountsTheRowsBeforeIt(t *testing.T) {
	p := Page{Limit: 10}
	if from, err := p.Offset(); err != nil || from != 0 {
		t.Fatalf("the start is %d, %v", from, err)
	}
	next := p.NextOffset(0, 25)
	if from, err := (Page{Limit: 10, Cursor: next}).Offset(); err != nil || from != 10 {
		t.Fatalf("after the first page: %d, %v", from, err)
	}
	if got := p.NextOffset(20, 25); got != "" {
		t.Fatalf("the last page has a next: %q", got)
	}
	if got := p.NextOffset(10, 20); got != "" {
		t.Fatalf("a page ending on the last row has a next: %q", got)
	}
}
