package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// draftSite is campaignSite's organisation with a draft ready to send: Hannah and Tom at
// Larkmoor Yachts share the first place and sign together, then Ada, a member, signs.
func draftSite(t *testing.T) *signingSite {
	t.Helper()
	app, s, o, campaigns, member, box := campaignSite(t)
	srv := strings.TrimSuffix(campaigns, "/o/alpha/api/v1/campaigns")
	hannah := contactAt(t, s, o, "hannah@larkmoor.example")
	tom := contactAt(t, s, o, "tom@larkmoor.example")
	ada := must(s.UserByEmail(t.Context(), "ada@example.com"))
	a := must(s.AddAgreement(t.Context(), o.ID, *hannah.CompanyID, "Pilot terms", "Ada Lovelace"))
	must(s.PutAgreementFile(t.Context(), o.ID, a.ID, "terms.pdf", testPDF(2, ""), "Ada Lovelace"))
	var fields []store.AgreementField
	add := func(contact, user *int64, position int) {
		r := must(s.AddRecipient(t.Context(), o, a.ID, signing.RecipientSigner, contact, user, "Ada Lovelace"))
		if err := s.DB.Model(&store.AgreementRecipient{}).Where("id = ?", r.ID).Update("position", position).Error; err != nil {
			t.Fatal(err)
		}
		fields = append(fields, store.AgreementField{RecipientID: r.ID, Page: 1, Kind: "signature", X: 0.1, Y: 0.1 + 0.15*float64(len(fields)), W: 0.3, H: 0.05})
	}
	add(&hannah.ID, nil, 1)
	add(&tom.ID, nil, 1)
	add(nil, &ada.ID, 2)
	must(s.PutAgreementFields(t.Context(), o.ID, a.ID, fields))
	return &signingSite{app: app, s: s, o: o, srv: srv, member: member, box: box, a: a, worker: app.signer}
}

func (x *signingSite) agreementURL(path string) string {
	return x.srv + "/o/alpha/api/v1/agreements/" + itoa(x.a.ID) + path
}

// mailed is whether anything went to an address.
func (x *signingSite) mailed(to string) bool {
	x.box.mu.Lock()
	defer x.box.mu.Unlock()
	for _, m := range x.box.sent {
		if m.To == to {
			return true
		}
	}
	return false
}

// signAsOutsider signs through the link last mailed to an address, with its code.
func (x *signingSite) signAsOutsider(t *testing.T, to, typed string) {
	t.Helper()
	b, _ := x.open(t, x.linkFor(t, to))
	x.prove(t, b, to)
	if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/sign", map[string]any{"typed_name": typed, "consent": true}); res.StatusCode != http.StatusOK {
		t.Fatalf("%s signing: %s", to, res.Status)
	}
}

func TestAnAgreementIsSentSignedAndSealedThroughTheAPI(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"message": "Here are the pilot terms.", "days": 10})
	if code != http.StatusOK || !strings.Contains(body, `"status":"sent"`) {
		t.Fatalf("sending: %d %s", code, body)
	}
	x.worker.Round(context.Background())
	// The first place is mailed; the member, second, waits for them.
	if !x.mailed("hannah@larkmoor.example") || !x.mailed("tom@larkmoor.example") || x.mailed("ada@example.com") {
		t.Fatal("the first place wasn't mailed alone")
	}
	x.signAsOutsider(t, "hannah@larkmoor.example", "Hannah Pryce")
	x.worker.Round(context.Background())
	if x.mailed("ada@example.com") {
		t.Fatal("the second place was mailed before the whole first place had signed")
	}
	x.signAsOutsider(t, "tom@larkmoor.example", "Tom Ellery")
	x.worker.Round(context.Background())
	if body := x.mailTo(t, "ada@example.com").Body; !strings.Contains(body, "/o/alpha/agreements/"+itoa(x.a.ID)+"/sign") {
		t.Fatalf("a member's mail doesn't link to their signing page: %s", body)
	}
	if _, body := call(t, x.member, "GET", x.agreementURL(""), "", nil); !strings.Contains(body, `"my_turn":true`) {
		t.Fatalf("the member's turn isn't shown: %s", body)
	}
	code, body = call(t, x.member, "POST", x.agreementURL("/sign"), "application/json", map[string]any{"typed_name": "Ada Lovelace", "consent": true})
	if code != http.StatusOK || !strings.Contains(body, `"status":"sealing"`) {
		t.Fatalf("the member signing: %d %s", code, body)
	}
	if code, _ := call(t, x.member, "POST", x.agreementURL("/sign"), "application/json", map[string]any{"typed_name": "Ada Lovelace", "consent": true}); code != http.StatusConflict {
		t.Fatalf("signing twice: %d", code)
	}
	x.worker.Round(context.Background())
	_, body = call(t, x.member, "GET", x.agreementURL(""), "", nil)
	if !strings.Contains(body, `"status":"completed"`) {
		t.Fatalf("after sealing: %s", body)
	}
	res, err := x.member.Get(x.agreementURL("/sealed"))
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Disposition"), "terms (signed).pdf") {
		t.Fatalf("the sealed copy: %s %q", res.Status, res.Header.Get("Content-Disposition"))
	}
	if err := signing.CheckSeal(sealed, mustKeyPair(t, x.s, x.o)); err != nil {
		t.Fatalf("the sealed copy doesn't check: %v", err)
	}
	_, body = call(t, x.member, "GET", x.agreementURL("/recipients?limit=10"), "", nil)
	for _, want := range []string{`"typed_name":"Hannah Pryce"`, `"typed_name":"Tom Ellery"`, `"typed_name":"Ada Lovelace"`, `"status":"signed"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the recipients lack %s: %s", want, body)
		}
	}
	// Every link, code and copy went through this server's own mail server, under the
	// organisation's name: never through the organisation's, where its people could read them.
	x.box.mu.Lock()
	defer x.box.mu.Unlock()
	if len(x.box.sent) == 0 {
		t.Fatal("nothing was mailed")
	}
	for i, m := range x.box.sent {
		if x.box.through[i] != "smtp.site.example" || m.FromName != "Alpha via Prospector" {
			t.Errorf("%q to %s went through %s as %q", m.Subject, m.To, x.box.through[i], m.FromName)
		}
	}
}

func TestSendingIsRefusedUntilItCanGo(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	// The same store served as another server is set up, the member signed in to both.
	setUp := func(cfg Config) string {
		srv := httptest.NewServer(New(x.s, cfg).Routes())
		t.Cleanup(srv.Close)
		return srv.URL
	}
	at := func(srv, path string) string { return srv + strings.TrimPrefix(x.agreementURL(path), x.srv) }
	sendFrom := func(srv string) (int, string) {
		return call(t, x.member, "POST", at(srv, "/send"), "application/json", map[string]any{})
	}
	send := func() (int, string) { return sendFrom(x.srv) }
	// Without this server's own mail server: links and codes never go through the
	// organisation's, whatever it has set.
	unmailed := setUp(Config{Base: testSite})
	if code, body := sendFrom(unmailed); code == http.StatusOK || !strings.Contains(body, "this server's own mail server") {
		t.Fatalf("with no mail server of the server's own: %d %s", code, body)
	}
	if _, body := call(t, x.member, "GET", at(unmailed, ""), "", nil); !strings.Contains(body, `"cant_send":"an agreement's links and codes go out through`) {
		t.Fatalf("the overview doesn't say why it can't go: %s", body)
	}
	// The organisation's own server isn't needed.
	if err := x.s.DB.Where("org_id = ?", x.o.ID).Delete(&store.OrgMail{}).Error; err != nil {
		t.Fatal(err)
	}
	// Without a public https address for the links.
	if code, body := sendFrom(setUp(Config{Base: "http://prospector.example", Mail: x.app.mail})); code == http.StatusOK || !strings.Contains(body, "public https address") {
		t.Fatalf("with no https address: %d %s", code, body)
	}
	// With a signer on the never-contact list.
	x.o.Settings.NeverContact = "larkmoor.example"
	if err := x.s.SaveOrg(t.Context(), x.o); err != nil {
		t.Fatal(err)
	}
	if code, body := send(); code == http.StatusOK || !strings.Contains(body, "can't be sent it") {
		t.Fatalf("with a never-contact signer: %d %s", code, body)
	}
	x.o.Settings.NeverContact = ""
	if err := x.s.SaveOrg(t.Context(), x.o); err != nil {
		t.Fatal(err)
	}
	// With a text field nobody said the purpose of.
	fields := must(x.s.AgreementFields(t.Context(), x.o.ID, x.a.ID))
	fields = append(fields, store.AgreementField{RecipientID: fields[0].RecipientID, Page: 2, Kind: "text", X: 0.1, Y: 0.5, W: 0.3, H: 0.05})
	must(x.s.PutAgreementFields(t.Context(), x.o.ID, x.a.ID, fields))
	if code, body := send(); code == http.StatusOK || !strings.Contains(body, "Say what the text field on page 2 asks for.") {
		t.Fatalf("with an unlabelled text field: %d %s", code, body)
	}
	fields[len(fields)-1].Label = "Job title"
	must(x.s.PutAgreementFields(t.Context(), x.o.ID, x.a.ID, fields))
	if code, body := send(); code != http.StatusOK {
		t.Fatalf("once it can go: %d %s", code, body)
	}
	if code, _ := send(); code == http.StatusOK {
		t.Fatal("sent twice")
	}
	// Once sent, the draft's parts are frozen.
	if code, _ := call(t, x.member, "PUT", x.agreementURL("/fields"), "application/json", map[string]any{"items": []any{}}); code == http.StatusOK {
		t.Fatal("the fields changed after sending")
	}
}

func TestAWithdrawnAgreementShowsSoToItsSigners(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{}); code != http.StatusOK {
		t.Fatalf("sending: %d %s", code, body)
	}
	x.worker.Round(context.Background())
	b, _ := x.open(t, x.linkFor(t, "hannah@larkmoor.example"))
	x.prove(t, b, "hannah@larkmoor.example")
	code, body := call(t, x.member, "POST", x.agreementURL("/void"), "application/json", map[string]any{"reason": "Terms changed"})
	if code != http.StatusOK || !strings.Contains(body, `"status":"voided"`) {
		t.Fatalf("withdrawing: %d %s", code, body)
	}
	if got := jsonOf(t, asBrowser(t, b, "GET", x.srv+"/s/api/v1/signing", nil))["state"]; got != "voided" {
		t.Fatalf("the signer's page after withdrawing: %v", got)
	}
	if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/sign", map[string]any{"typed_name": "Hannah Pryce", "consent": true}); res.StatusCode < 400 {
		t.Fatalf("signed after it was withdrawn: %s", res.Status)
	}
	x.worker.Round(context.Background())
	if m := x.mailTo(t, "hannah@larkmoor.example"); !strings.Contains(m.Subject+m.Body, "ithdrawn") {
		t.Fatalf("the signer wasn't told it was withdrawn: %+v", m)
	}
	if code, _ := call(t, x.member, "POST", x.agreementURL("/void"), "application/json", map[string]any{}); code == http.StatusOK {
		t.Fatal("withdrawn twice")
	}
}

func TestALinkIsSentAgainOnlySoOften(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{}); code != http.StatusOK {
		t.Fatalf("sending: %d %s", code, body)
	}
	hannah := must(x.s.AgreementRecipients(t.Context(), x.o.ID, x.a.ID))[0]
	resend := x.agreementURL("/recipients/" + itoa(hannah.ID) + "/resend")
	if code, body := call(t, x.member, "POST", resend, "application/json", nil); code == http.StatusNoContent || !strings.Contains(body, "five minutes") {
		t.Fatalf("again at once: %d %s", code, body)
	}
	// Ada, second, isn't due: there's nothing to send her again yet.
	ada := must(x.s.AgreementRecipients(t.Context(), x.o.ID, x.a.ID))[2]
	if code, _ := call(t, x.member, "POST", x.agreementURL("/recipients/"+itoa(ada.ID)+"/resend"), "application/json", nil); code == http.StatusNoContent {
		t.Fatal("sent a link to someone whose turn hasn't come")
	}
}

func TestOnlyTheMemberSignsTheirPlace(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{}); code != http.StatusOK {
		t.Fatalf("sending: %d %s", code, body)
	}
	// Not yet: the first place hasn't signed.
	if code, _ := call(t, x.member, "POST", x.agreementURL("/sign"), "application/json", map[string]any{"typed_name": "Ada Lovelace", "consent": true}); code != http.StatusConflict {
		t.Fatalf("the member signing out of turn: %d", code)
	}
	// Another member, who has no place on it, can't sign it.
	other := must(x.s.CreateUser(t.Context(), "bob@example.com", "Bob Byte", "correct horse battery"))
	if err := x.s.AddMember(t.Context(), x.o.ID, other.ID, "owner", other.Name, "Owner One"); err != nil {
		t.Fatal(err)
	}
	bob := freshBrowser()
	if res, err := signInWith(bob, x.srv, "bob@example.com", "correct horse battery"); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("Bob signing in: %v", err)
	}
	if code, body := call(t, bob, "POST", x.agreementURL("/sign"), "application/json", map[string]any{"typed_name": "Bob Byte", "consent": true}); code != http.StatusNotFound || !strings.Contains(body, "is yours to sign") {
		t.Fatalf("another member signing: %d %s", code, body)
	}
	// And no key, whatever its scopes.
	secret, _, err := x.s.CreateKey(t.Context(), x.o.ID, "every scope", everyScope(), "Ada Lovelace")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"/sign", "/decline"} {
		res := asBrowser(t, freshBrowser(), "POST", x.agreementURL(op), map[string]any{"typed_name": "Ada Lovelace", "consent": true}, "Authorization", "Bearer "+secret)
		if p := problemOf(t, res); p.Status != http.StatusForbidden || !strings.Contains(p.Detail, "no key signs or declines") {
			t.Fatalf("a key on %s: %+v", op, p)
		}
	}
	// A key with agreements:send sends, withdraws and resends, but never signs.
	if res := asBrowser(t, freshBrowser(), "POST", x.agreementURL("/void"), map[string]any{}, "Authorization", "Bearer "+secret); res.StatusCode != http.StatusOK {
		t.Fatalf("a key withdrawing: %s", res.Status)
	}
	// Nor points the organisation's mail somewhere it reads.
	res := asBrowser(t, freshBrowser(), "PUT", x.srv+"/o/alpha/api/v1/mail-server",
		map[string]any{"host": "smtp.evil.example", "port": 587, "username": "x", "sender": "Alpha <hello@alpha.example>"}, "Authorization", "Bearer "+secret)
	if p := problemOf(t, res); p.Status != http.StatusForbidden || !strings.Contains(p.Detail, "no key changes the organisation's mail server") {
		t.Fatalf("a key with every scope changing the mail server: %+v", p)
	}
}
