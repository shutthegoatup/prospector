package app

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/api"
)

// TestAnOwnerSendsAnEndpointATest: signed, said back, and not kept with the deliveries.
func TestAnOwnerSendsAnEndpointATest(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	u := must(s.CreateUser(t.Context(), "ada@example.com", "Ada Lovelace", "correct horse battery"))
	if err := s.AddMember(t.Context(), o.ID, u.ID, "owner", u.Name, "Owner One"); err != nil {
		t.Fatal(err)
	}
	rcv := newHookReceiver(t)
	e, _, _ := hooked(t, s, o, rcv, "contact.added")
	srv := httptest.NewServer(New(s, Config{HookClient: rcv.srv.Client()}).Routes())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	ada := &http.Client{Jar: jar}
	if res, err := signInWith(ada, srv.URL, "ada@example.com", "correct horse battery"); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("sign in: %v", err)
	}
	test := srv.URL + "/o/alpha/api/v1/webhooks/" + itoa(e.ID) + "/test"
	code, body := call(t, ada, "POST", test, "application/json", nil)
	var got api.WebhookTested
	_ = json.Unmarshal([]byte(body), &got)
	if code != http.StatusOK || !got.Taken || got.Code != http.StatusNoContent {
		t.Fatalf("a test: %d %s", code, body)
	}
	if len(rcv.got) != 1 || !strings.HasPrefix(rcv.got[0].Header.Get("webhook-id"), "msg_test_") || !strings.HasPrefix(rcv.got[0].Header.Get("webhook-signature"), "v1,") ||
		!strings.Contains(string(rcv.bodies[0]), `"type":"webhook.test"`) {
		t.Fatalf("sent: %v %s", rcv.got, rcv.bodies)
	}
	rcv.status = http.StatusUnauthorized
	code, body = call(t, ada, "POST", test, "application/json", nil)
	_ = json.Unmarshal([]byte(body), &got)
	if code != http.StatusOK || got.Taken || got.Code != http.StatusUnauthorized {
		t.Fatalf("a test refused: %d %s", code, body)
	}
	if d := deliveriesOf(t, s, o.ID); len(d) != 0 {
		t.Fatalf("a test was kept with the deliveries: %+v", d)
	}
	// No key sends one, whatever its scopes.
	secret, _ := must2(s.CreateKey(t.Context(), o.ID, "owner-ish", []string{"read", "agents:configure"}, "test"))
	if code, _ := asKey(t, "POST", test, secret, nil); code != http.StatusForbidden {
		t.Fatalf("a key sent a test: %d", code)
	}
}
