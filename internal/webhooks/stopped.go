package webhooks

import (
	"strconv"
	"strings"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Why an endpoint stopped is kept as one of these, and said in the reader's language
// when it is shown.
const (
	stoppedBy   = "by:"         // an owner stopped it; their name follows
	stoppedGone = "gone"        // it answered 410 Gone
	unanswered  = "unanswered:" // nothing was taken in the delivery window; the last status follows
)

// stoppedIn says why an endpoint stopped, kept as one of the reasons above, in lang. One
// kept before the reasons were is shown as it was.
func stoppedIn(kept, lang string) string {
	switch {
	case kept == "":
		return ""
	case kept == stoppedGone:
		return say.New("it answered 410 Gone").In(lang)
	case strings.HasPrefix(kept, stoppedBy):
		return say.Errorf("stopped by %s", strings.TrimPrefix(kept, stoppedBy)).In(lang)
	case strings.HasPrefix(kept, unanswered):
		days := int(store.DeliveryWindow.Hours() / 24)
		if code, _ := strconv.Atoi(strings.TrimPrefix(kept, unanswered)); code != 0 {
			return say.Errorf("nothing was taken for %d days; it last answered %d", days, code).In(lang)
		}
		return say.Errorf("nothing was taken for %d days; it couldn't be reached", days).In(lang)
	}
	return kept
}
