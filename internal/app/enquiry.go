package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tickets"
)

const (
	enquiryBodyLimit = 64 << 10
)

const (
	enquiriesPerSender = 5
	enquiriesPerOrg    = 300
	enquiryWindow      = time.Hour
)

// enquiryGuard bounds what the open form route will store. Behind a proxy every
// request shares an address, so it counts per sender email and per organisation.
type enquiryGuard struct {
	mu   sync.Mutex
	seen map[string]*enquiryCount
	now  func() time.Time
}

type enquiryCount struct {
	n     int
	since time.Time
}

func (g *enquiryGuard) allow(key string, limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if g.now != nil {
		now = g.now()
	}
	if len(g.seen) >= maxTracked {
		for k, c := range g.seen {
			if now.Sub(c.since) > enquiryWindow {
				delete(g.seen, k)
			}
		}
	}
	c := g.seen[key]
	if c == nil && len(g.seen) >= maxTracked {
		return false
	}
	if c == nil || now.Sub(c.since) > enquiryWindow {
		if g.seen == nil {
			g.seen = map[string]*enquiryCount{}
		}
		c = &enquiryCount{since: now}
		g.seen[key] = c
	}
	c.n++
	return c.n <= limit
}

const intakePattern = "/o/{org}/intake"

// intake takes enquiries from an organisation's own sites' forms.
type intake struct {
	Store *tickets.EnquiryStore
	Orgs  *identity.IdentityStore
	Fail  func(w http.ResponseWriter, r *http.Request, err error, code int)
	Guard *enquiryGuard
}

// intakeOrigin answers for a site allowed to post this organisation's enquiries, and
// refuses any other. A browser enforces it; anything else could claim an origin, which
// is why the route can only add enquiries and is bounded by enquiryGuard.
func (in intake) origin(w http.ResponseWriter, r *http.Request) *store.Org {
	origin := r.Header.Get("Origin")
	org, err := in.Orgs.OrgBySlug(r.PathValue("org"))
	if err != nil || origin == "" || !org.Settings.TakesEnquiriesFrom(origin) {
		http.Error(w, "this site isn't set up to send enquiries here", http.StatusForbidden)
		return nil
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Add("Vary", "Origin")
	return org
}

func (in intake) preflight(w http.ResponseWriter, r *http.Request) {
	if in.origin(w, r) == nil {
		return
	}
	w.Header().Set("Access-Control-Allow-Methods", "POST")
	w.Header().Set("Access-Control-Allow-Headers", "content-type")
	w.Header().Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

func (in intake) post(w http.ResponseWriter, r *http.Request) {
	org := in.origin(w, r)
	if org == nil {
		return
	}
	var e tickets.EnquiryIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, enquiryBodyLimit)).Decode(&e); err != nil {
		in.Fail(w, r, say.New("the enquiry couldn't be read"), http.StatusBadRequest)
		return
	}
	e.Site = r.Header.Get("Origin")
	orgKey := fmt.Sprintf("%d", org.ID)
	if !in.Guard.allow(orgKey+"\x00"+identity.LoginKey(e.Email), enquiriesPerSender) || !in.Guard.allow(orgKey, enquiriesPerOrg) {
		// The longest it can be: the count starts again an hour after its first enquiry.
		w.Header().Set("Retry-After", strconv.Itoa(int(enquiryWindow.Seconds())))
		http.Error(w, "too many enquiries just now; please email us instead", http.StatusTooManyRequests)
		return
	}
	if _, err := in.Store.AddEnquiry(org.ID, "form", e); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, tickets.ErrEnquiryEmail) {
			code = http.StatusBadRequest
		}
		in.Fail(w, r, err, code)
		return
	}
	w.Header().Set("content-type", "application/json")
	if err := json.NewEncoder(w).Encode(struct {
		OK bool `json:"ok"`
	}{true}); err != nil {
		log.Print(err)
	}
}
