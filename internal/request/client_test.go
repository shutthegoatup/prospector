package request

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestABrowserIsNamedNotQuoted(t *testing.T) {
	t.Parallel()
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15":    "Safari on macOS",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36 Edg/126.0": "Edge on Windows",
		"Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0":                                                "Firefox on Linux",
		// What a certificate couldn't draw, or a reader shouldn't see, never gets through.
		"\x00\u202e" + strings.Repeat("𓀀", 5000) + "<script>": "a browser",
		"": "a browser",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("User-Agent", ua)
		if got := Browser(r); got != want {
			t.Errorf("%.40q: %q, want %q", ua, got, want)
		}
	}
}

func TestAnAddressIsTakenFromAProxyOnlyNearby(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ remote, forwarded, want string }{
		{"203.0.113.7:4000", "198.51.100.9", "203.0.113.7"},
		{"127.0.0.1:4000", "198.51.100.9", "198.51.100.9"},
		{"10.0.0.2:4000", "192.0.2.1, 198.51.100.9", "198.51.100.9"},
		{"10.0.0.2:4000", "not an address", "10.0.0.2"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", c.forwarded)
		if got := ClientIP(r); got != c.want {
			t.Errorf("from %s, forwarded for %q: %q, want %q", c.remote, c.forwarded, got, c.want)
		}
	}
}

// A proxy that adds a line of its own, rather than joining the client's, still gives the
// address it saw: the client's own line, first, is only a claim.
func TestTheLastForwardedLineIsTheProxys(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.2:4000"
	r.Header.Add("X-Forwarded-For", "192.0.2.66")
	r.Header.Add("X-Forwarded-For", "198.51.100.9")
	if got := ClientIP(r); got != "198.51.100.9" {
		t.Errorf("two forwarded lines: %q, want the proxy's 198.51.100.9", got)
	}
}
