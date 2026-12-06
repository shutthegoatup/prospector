package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestFullBucketsAreForgottenToMakeRoom(t *testing.T) {
	t.Parallel()
	limit := Limit{PerSecond: 100, Burst: 1000}
	clock := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	g := &Guard{On: true, Now: func() time.Time { return clock }}
	for i := range maxTracked {
		g.Take(fmt.Sprint(i), limit)
	}
	if len(g.buckets) != maxTracked {
		t.Fatalf("%d buckets, want %d", len(g.buckets), maxTracked)
	}
	clock = clock.Add(time.Minute)
	g.Take("newcomer", limit)
	if len(g.buckets) != 1 || g.buckets["newcomer"] == nil {
		t.Fatalf("buckets that filled up again should make room: %d left", len(g.buckets))
	}
}
