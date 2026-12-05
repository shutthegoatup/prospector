package identity

import (
	"sync"
	"time"

	"github.com/shutthegoatup/prospector/internal/store"
)

// hashSlots caps how many password hashes run at once, so a burst of sign-in
// attempts can't take every core.
var hashSlots = make(chan struct{}, HashesAtOnce)

// HashesAtOnce is how many password hashes run at once.
const HashesAtOnce = 4

const (
	FreeAttempts = 5
	MaxLoginWait = time.Minute
	forgetAfter  = 15 * time.Minute
	maxTracked   = 10000
)

// LoginGuard slows repeated failed sign-ins to one email. It is keyed on the email
// alone, known or not, because behind a proxy every request shares an address. That
// would let someone guessing at an address keep its owner waiting too, so a browser
// that has signed in before is counted on its own (see DeviceCookie).
type LoginGuard struct {
	mu    sync.Mutex
	fails map[string]*failure
	// Now is the clock, time.Now when nil.
	Now func() time.Time
}

type failure struct {
	n           int
	last, until time.Time
}

func (g *LoginGuard) clock() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// LoginKey is a hash so that a huge email field can't be held in memory.
func LoginKey(email string) string { return store.HashToken(store.EmailKey(email)) }

// loginWait doubles with each failure past the free ones, up to MaxLoginWait.
func loginWait(failures int) time.Duration {
	if failures < FreeAttempts {
		return 0
	}
	return min(MaxLoginWait, time.Second<<min(failures-FreeAttempts, 10))
}

// begin returns how long this attempt must wait, or 0 to let it through. Letting one
// through books the wait a failure would earn, so attempts made in parallel are refused.
func (g *LoginGuard) begin(email string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	f := g.fails[LoginKey(email)]
	if f == nil {
		return 0
	}
	now := g.clock()
	if now.Sub(f.last) > forgetAfter {
		f.n = 0
	}
	if wait := f.until.Sub(now); wait > 0 {
		return wait
	}
	f.until = now.Add(loginWait(f.n + 1))
	return 0
}

func (g *LoginGuard) record(email string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := LoginKey(email)
	if ok {
		delete(g.fails, key)
		return
	}
	now := g.clock()
	f := g.fails[key]
	if f == nil {
		if len(g.fails) >= maxTracked {
			g.dropIdle(now)
		}
		if len(g.fails) >= maxTracked {
			return
		}
		if g.fails == nil {
			g.fails = map[string]*failure{}
		}
		f = &failure{}
		g.fails[key] = f
	}
	f.n++
	f.last = now
	f.until = now.Add(loginWait(f.n))
}

// dropIdle makes room by forgetting emails that aren't being made to wait, which
// costs them nothing a new guesser doesn't already get.
func (g *LoginGuard) dropIdle(now time.Time) {
	for key, f := range g.fails {
		if !f.until.After(now) {
			delete(g.fails, key)
		}
	}
}

const (
	DeviceCookie = "device"
	deviceLife   = 365 * 24 * time.Hour
)

// A device token is what a browser keeps after signing in: a random value and its
// MAC under the account's password hash. Only this server can make one, it names
// nobody, and it stops working when the password changes. It isn't signed under the
// server's secret key: whoever can read the password hash could make one, but all it
// buys is being counted apart from other guessers, and a year of browsers would
// otherwise be forgotten the day a key is set.
func newDeviceToken(u *store.User) string {
	nonce := store.RandomToken(16)
	return nonce + "." + DeviceMAC(u, nonce)
}

func changeBucket(u *store.User) string { return "change\x00" + u.Email }
