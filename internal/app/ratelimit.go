package app

import (
	"math"
	"net/http"
	"strconv"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/ratelimit"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
)

// A browser loads several things at once on each page, and a person clicks faster than
// a script polls, so members get more.
var (
	keyRate    = ratelimit.Limit{PerSecond: 100, Burst: 1000}
	memberRate = ratelimit.Limit{PerSecond: 200, Burst: 2000}
)

func keyBucket(k *store.APIKey) string { return "key\x00" + strconv.FormatInt(k.ID, 10) }
func userBucket(u *store.User) string  { return "user\x00" + strconv.FormatInt(u.ID, 10) }

// limited lets the request on, or refuses it for the whole seconds Retry-After takes.
func (a *App) limited(w http.ResponseWriter, r *http.Request, who string, limit ratelimit.Limit) bool {
	wait := a.rates.Take(who, limit)
	if wait <= 0 {
		return true
	}
	seconds := int(math.Ceil(wait.Seconds()))
	apiFail(w, r, request.Typed{Status: http.StatusTooManyRequests, Kind: api.ProblemTypeThrottled, Text: say.Errorf("too many requests: try again in %d seconds", seconds), Retry: seconds})
	return false
}
