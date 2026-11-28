package webhooks

import (
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/say"
)

// TestWhyAnEndpointStoppedIsSaidInTheReadersLanguage: kept as a reason, worded when it
// is read; one kept before reasons were is shown as it was.
func TestWhyAnEndpointStoppedIsSaidInTheReadersLanguage(t *testing.T) {
	say.Pseudo("en-XA")
	for kept, want := range map[string]string{
		stoppedBy + "Ada Lovelace": "stopped by Ada Lovelace",
		stoppedGone:                "it answered 410 Gone",
		unanswered + "503":         "nothing was taken for 3 days; it last answered 503",
		unanswered + "0":           "nothing was taken for 3 days; it couldn't be reached",
		"an old reason":            "an old reason",
		"":                         "",
	} {
		if got := stoppedIn(kept, say.Source); got != want {
			t.Errorf("%q said %q, want %q", kept, got, want)
		}
	}
	if got := stoppedIn(stoppedGone, "en-XA"); !strings.HasPrefix(got, "[") {
		t.Errorf("not said in the reader's language: %q", got)
	}
}
