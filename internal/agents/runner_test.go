package agents

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/research"
)

// A page a tool showed is recognised however the model cites it.
func TestAPageShownIsKnownHoweverItIsWritten(t *testing.T) {
	t.Parallel()
	ts := &turnState{seen: map[string]bool{}}
	ts.see(`See https://en.wikipedia.org/wiki/Acme_(company). And (https://larkmoor.example/team) and {"u":"https://x.example/a?b=1&c=2"}`)
	for _, u := range []string{"https://en.wikipedia.org/wiki/Acme_(company)", "https://larkmoor.example/team", "https://x.example/a?b=1&c=2"} {
		if !ts.seen[research.NormalURL(u)] {
			t.Errorf("a page shown wasn't recognised: %s (seen %v)", u, ts.seen)
		}
	}
}

// Limits and outages are waited out, a wrong key or model isn't, and the wait stops
// growing at five minutes.
func TestOnlyFailuresThatPassAreWaitedOut(t *testing.T) {
	t.Parallel()
	if !passing(&unreachable{errors.New("connection reset")}) || passing(errors.New("the endpoint said: unknown model")) ||
		!passing(&endpointError{Status: 429}) || passing(&endpointError{Status: 401}) {
		t.Fatal("what is waited out and what isn't")
	}
	if backoff(20) != 5*time.Minute {
		t.Fatalf("the back-off should stop growing at 5 minutes, got %s", backoff(20))
	}
}

func TestOnlyAToolServersPassingFailuresAreWaitedOut(t *testing.T) {
	t.Parallel()
	for msg, passes := range map[string]bool{
		`calling "initialize": rejected by transport: sending "initialize": Too Many Requests`: true,
		`sending "tools/list": Service Unavailable`:                                            true,
		`calling "initialize": rejected by transport: sending "initialize": Unauthorized`:      false,
		`sending "initialize": Not Found`:                                                      false,
	} {
		if toolsPassing(errors.New(msg)) != passes {
			t.Errorf("%q: waited out %v, want %v", msg, !passes, passes)
		}
	}
	if !toolsPassing(fmt.Errorf("listing: %w", context.DeadlineExceeded)) {
		t.Error("a tool server that is slow to answer should be waited out")
	}
}

func TestARoleAnAgentAddsMustCiteAPageItWasShown(t *testing.T) {
	t.Parallel()
	got := sources("add_role", map[string]any{"title": "Platform engineer", "source_url": "https://northwind.example/jobs/2"})
	if len(got) != 1 || got[0] != "https://northwind.example/jobs/2" {
		t.Fatalf("add_role's posting should be checked against the pages the run has seen: %v", got)
	}
}
