package request

import (
	"net"
	"net/http"
	"strings"
)

// ClientIP is where a request came from: the connection's address, or what the proxy in
// front says when the connection is from the proxy itself, on this machine or the
// private network. A header from anywhere else is somebody's claim, not the address.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if last := net.ParseIP(strings.TrimSpace(hops[len(hops)-1])); last != nil {
			return last.String()
		}
	}
	if ip == nil {
		return ""
	}
	return ip.String()
}

// Browser is a browser's name and system in a few words, from what it says of itself:
// never the raw string, which anyone can make say anything, and which a certificate
// drawn from the record couldn't always print.
func Browser(r *http.Request) string {
	ua := r.UserAgent()
	name := "a browser"
	for _, b := range []struct{ token, name string }{{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"}} {
		if strings.Contains(ua, b.token) {
			name = b.name
			break
		}
	}
	for _, os := range []struct{ token, name string }{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Mac OS X", "macOS"}, {"Windows", "Windows"}, {"Linux", "Linux"}} {
		if strings.Contains(ua, os.token) {
			return name + " on " + os.name
		}
	}
	return name
}
