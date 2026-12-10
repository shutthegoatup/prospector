package app

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/drover"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// signingSite is campaignSite's organisation with an agreement sent to Hannah and Tom at
// Larkmoor Yachts, who share the first place and so sign together, and its link mails
// sent by a round of the signing worker.
type signingSite struct {
	app    *App
	s      *Store
	o      *store.Org
	srv    string
	member *http.Client
	box    *postbox
	a      *store.Agreement
	worker *signing.Worker
}

func newSigningSite(t *testing.T) *signingSite {
	t.Helper()
	app, s, o, campaigns, member, box := campaignSite(t)
	srv := strings.TrimSuffix(campaigns, "/o/alpha/api/v1/campaigns")
	hannah := contactAt(t, s, o, "hannah@larkmoor.example")
	tom := contactAt(t, s, o, "tom@larkmoor.example")
	a := must(s.AddAgreement(t.Context(), o.ID, *hannah.CompanyID, "Pilot terms", "Ada Lovelace"))
	must(s.PutAgreementFile(t.Context(), o.ID, a.ID, "terms.pdf", testPDF(2, ""), "Ada Lovelace"))
	var fields []store.AgreementField
	for i, c := range []*store.Contact{hannah, tom} {
		r := must(s.AddRecipient(t.Context(), o, a.ID, signing.RecipientSigner, &c.ID, nil, "Ada Lovelace"))
		if err := s.DB.Model(&store.AgreementRecipient{}).Where("id = ?", r.ID).Update("position", 1).Error; err != nil {
			t.Fatal(err)
		}
		fields = append(fields, store.AgreementField{RecipientID: r.ID, Page: 1, Kind: "signature", X: 0.1, Y: 0.1 + 0.2*float64(i), W: 0.3, H: 0.05})
	}
	must(s.PutAgreementFields(t.Context(), o.ID, a.ID, fields))
	ada := must(s.UserByEmail(t.Context(), "ada@example.com"))
	a = must(s.SendAgreement(t.Context(), o, a.ID, signing.SendIn{}, ada, "Ada Lovelace"))
	x := &signingSite{app: app, s: s, o: o, srv: srv, member: member, box: box, a: a, worker: app.signer}
	x.round(t)
	return x
}

// round is the signing worker's upkeep, then the mail due now sent.
func (x *signingSite) round(t *testing.T) {
	t.Helper()
	x.worker.Upkeep(t.Context())
	mailDue(t, x.s, x.worker, 0)
}

var signerLinkIn = regexp.MustCompile(`/s/([A-Za-z0-9_-]{20,})`)

// contactAt is the organisation's contact at an address.
func contactAt(t *testing.T, s *Store, o *store.Org, email string) *store.Contact {
	t.Helper()
	var c store.Contact
	if err := s.DB.Where("org_id = ? and email = ?", o.ID, email).First(&c).Error; err != nil {
		t.Fatal(err)
	}
	return &c
}

// everyScope is every scope a key can hold.
func everyScope() []string {
	var out []string
	for _, sc := range identity.Scopes {
		out = append(out, sc.Name)
	}
	return out
}

func mustKeyPair(t *testing.T, s *Store, o *store.Org) *x509.Certificate {
	t.Helper()
	_, cert, err := s.SealKey(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// mailTo is the last mail that went to an address.
func (x *signingSite) mailTo(t *testing.T, to string) mailer.Message {
	t.Helper()
	x.box.mu.Lock()
	defer x.box.mu.Unlock()
	for _, m := range slices.Backward(x.box.sent) {
		if m.To == to {
			return m
		}
	}
	t.Fatalf("nothing went to %s", to)
	return mailer.Message{}
}

// linkFor is the token in the last link mailed to an address.
func (x *signingSite) linkFor(t *testing.T, to string) string {
	t.Helper()
	m := signerLinkIn.FindStringSubmatch(x.mailTo(t, to).Body)
	if m == nil {
		t.Fatalf("no link in the mail to %s", to)
	}
	return m[1]
}

// open opens a link in a new browser, as its page does.
func (x *signingSite) open(t *testing.T, link string) (*http.Client, map[string]any) {
	t.Helper()
	b := freshBrowser()
	res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/open", map[string]string{"link": link})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("opening the link: %s", res.Status)
	}
	return b, jsonOf(t, res)
}

// prove asks for a code in browser b and gives back the one mailed to to.
func (x *signingSite) prove(t *testing.T, b *http.Client, to string) map[string]any {
	t.Helper()
	if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/code", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("asking for a code: %s", res.Status)
	}
	subject := x.mailTo(t, to).Subject
	code := subject[strings.LastIndex(subject, " ")+1:]
	res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/code/check", map[string]string{"code": code})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("giving the code back: %s", res.Status)
	}
	return jsonOf(t, res)
}

func jsonOf(t *testing.T, res *http.Response) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		t.Fatalf("%s: %v", res.Status, err)
	}
	return v
}

func TestASentAgreementIsSignedSealedAndSentThroughItsLinks(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	for _, to := range []string{"hannah@larkmoor.example", "tom@larkmoor.example"} {
		b, opened := x.open(t, x.linkFor(t, to))
		if opened["proven"] != false || opened["name"] != nil || len(opened["fields"].([]any)) != 0 || opened["state"] != "sign" {
			t.Fatalf("before the code, the page shows more than who asks: %v", opened)
		}
		if p := problemOf(t, asBrowser(t, b, "GET", x.srv+"/s/api/v1/document", nil)); p.Type != api.ProblemTypeCodeNeeded || p.Status != http.StatusForbidden {
			t.Fatalf("the document before the code: %+v", p)
		}
		proven := x.prove(t, b, to)
		if proven["proven"] != true || len(proven["fields"].([]any)) != 1 || len(proven["signers"].([]any)) != 2 {
			t.Fatalf("after the code: %v", proven)
		}
		res := asBrowser(t, b, "GET", x.srv+"/s/api/v1/document", nil)
		doc, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK || !strings.HasPrefix(string(doc), "%PDF-") {
			t.Fatalf("the document: %s", res.Status)
		}
		res = asBrowser(t, b, "POST", x.srv+"/s/api/v1/sign", map[string]any{"typed_name": "Signed Here", "consent": true})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("signing: %s", res.Status)
		}
		if got := jsonOf(t, res)["state"]; got != "signed" && got != "sealing" {
			t.Fatalf("after signing: %v", got)
		}
		if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/sign", map[string]any{"typed_name": "Signed Again", "consent": true}); res.StatusCode != http.StatusConflict {
			t.Fatalf("signing twice: %s", res.Status)
		}
	}
	if got := must(x.s.Agreement(t.Context(), x.o.ID, x.a.ID)).Status; got != store.AgreementSealing {
		t.Fatalf("with both signed: %s", got)
	}
	// The worker seals it and mails everyone the copy in one round.
	x.round(t)
	done := must(x.s.Agreement(t.Context(), x.o.ID, x.a.ID))
	if done.Status != store.AgreementCompleted || done.SealedHash == "" {
		t.Fatalf("after the worker's round: %+v", done)
	}
	copyMail := x.mailTo(t, "hannah@larkmoor.example")
	if !strings.HasPrefix(copyMail.Subject, "Signed: ") || copyMail.ReplyTo != "ada@example.com" {
		t.Fatalf("the copy's mail: %+v", copyMail)
	}
	b, _ := x.open(t, x.linkFor(t, "hannah@larkmoor.example"))
	if got := x.prove(t, b, "hannah@larkmoor.example")["state"]; got != "completed" {
		t.Fatalf("the copy's page: %v", got)
	}
	res := asBrowser(t, b, "GET", x.srv+"/s/api/v1/sealed", nil)
	sealed, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Disposition"), "terms (signed).pdf") {
		t.Fatalf("the sealed copy: %s %q", res.Status, res.Header.Get("Content-Disposition"))
	}
	cert := mustKeyPair(t, x.s, x.o)
	if err := signing.CheckSeal(sealed, cert); err != nil {
		t.Fatalf("the sealed copy doesn't check: %v", err)
	}
}

func TestAForwardedLinkOpensNothingWithoutItsCode(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	link := x.linkFor(t, "hannah@larkmoor.example")
	hannah, _ := x.open(t, link)
	x.prove(t, hannah, "hannah@larkmoor.example")
	// Someone else holding the same link has a session of their own, which sees nothing.
	other, opened := x.open(t, link)
	if opened["proven"] != false || opened["message"] != nil {
		t.Fatalf("a forwarded link: %v", opened)
	}
	for _, try := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/s/api/v1/document", nil},
		{"POST", "/s/api/v1/sign", map[string]any{"typed_name": "Mallory", "consent": true}},
		{"POST", "/s/api/v1/decline", map[string]any{"reason": "Mallory"}},
		{"GET", "/s/api/v1/sealed", nil},
	} {
		if p := problemOf(t, asBrowser(t, other, try.method, x.srv+try.path, try.body)); p.Type != api.ProblemTypeCodeNeeded {
			t.Errorf("%s %s with a forwarded link: %+v", try.method, try.path, p)
		}
	}
}

func TestTheSigningAPITakesNoKeyOrMemberSession(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	secret, _, err := x.s.CreateKey(t.Context(), x.o.ID, "every scope", everyScope(), "Ada Lovelace")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		name   string
		client *http.Client
		header []string
	}{{"a member's session", x.member, nil}, {"a key", freshBrowser(), []string{"Authorization", "Bearer " + secret}}} {
		if p := problemOf(t, asBrowser(t, b.client, "GET", x.srv+"/s/api/v1/signing", nil, b.header...)); p.Type != api.ProblemTypeSignerOut || p.Status != http.StatusUnauthorized {
			t.Errorf("%s on the signing API: %+v", b.name, p)
		}
	}
	// And a signer's session opens nothing of the organisation's.
	b, _ := x.open(t, x.linkFor(t, "hannah@larkmoor.example"))
	x.prove(t, b, "hannah@larkmoor.example")
	if res := asBrowser(t, b, "GET", x.srv+"/o/alpha/api/v1/agreements", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a signer on the organisation's API: %s", res.Status)
	}
}

func TestALinkThatOpensNothingSaysSo(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	res := asBrowser(t, freshBrowser(), "POST", x.srv+"/s/api/v1/open", map[string]string{"link": "never-made-never-made-never"})
	if p := problemOf(t, res); p.Type != api.ProblemTypeLinkUsed || p.Status != http.StatusGone {
		t.Fatalf("a link never made: %+v", p)
	}
	page := asBrowser(t, freshBrowser(), "GET", x.srv+"/s/never-made", nil)
	body, _ := io.ReadAll(page.Body)
	if page.StatusCode != http.StatusOK || !strings.Contains(string(body), `data-page="{&quot;page&quot;:&quot;sign&quot;`) ||
		page.Header.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(page.Header.Get("Content-Security-Policy"), "wasm-unsafe-eval") ||
		page.Header.Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("a signer's page: %s %v", page.Status, page.Header)
	}
}

func TestASignersCodeIsHeldBackOverHTTP(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	b, _ := x.open(t, x.linkFor(t, "hannah@larkmoor.example"))
	if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/code", nil); res.StatusCode != http.StatusOK {
		t.Fatal(res.Status)
	}
	res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/code", nil)
	if p := problemOf(t, res); p.Type != api.ProblemTypeThrottled || res.Header.Get("Retry-After") != "60" {
		t.Fatalf("a second code at once: %+v %q", p, res.Header.Get("Retry-After"))
	}
	if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/code/check", map[string]string{"code": "000000"}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("a wrong code: %s", res.Status)
	}
	// A mail server that won't take the code says so, without its own words.
	x.box.answer = func(string) error { return errors.New("550 secret relay detail") }
	if err := x.s.DB.Model(&store.SignerLink{}).Where("org_id = ?", x.o.ID).Update("code_sent_at", time.Now().Add(-2*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	res = asBrowser(t, b, "POST", x.srv+"/s/api/v1/code", nil)
	if p := problemOf(t, res); p.Status != http.StatusBadGateway || strings.Contains(p.Detail, "secret") {
		t.Fatalf("a code the mail server refused: %+v", p)
	}
}

// Nobody signed in may send the signing API more than a little, or open links and ask
// for codes faster than now and then from one address.
func TestTheSigningAPIIsHeldToLittleAndSeldom(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	huge := map[string]string{"link": strings.Repeat("x", 100<<10)}
	if res := asBrowser(t, freshBrowser(), "POST", x.srv+"/s/api/v1/open", huge); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("a body far past the limit: %s", res.Status)
	}
	// The same store served with the rates on, as serve has them.
	clock := time.Now()
	limited := httptest.NewServer(New(x.s, Config{Base: testSite, RateLimit: true, Clock: func() time.Time { return clock }}).Routes())
	t.Cleanup(limited.Close)
	link := x.linkFor(t, "hannah@larkmoor.example")
	var last *http.Response
	for range signerRate.Burst + 1 {
		last = asBrowser(t, freshBrowser(), "POST", limited.URL+"/s/api/v1/open", map[string]string{"link": link})
	}
	if p := problemOf(t, last); p.Status != http.StatusTooManyRequests || p.Type != api.ProblemTypeThrottled || last.Header.Get("Retry-After") == "" {
		t.Fatalf("opening a link again and again from one address: %+v", p)
	}
	// What a signer does once in, reading and signing, isn't held to it.
	if res := asBrowser(t, freshBrowser(), "GET", limited.URL+"/s/api/v1/signing", nil); res.StatusCode == http.StatusTooManyRequests {
		t.Fatalf("reading one's signing was held back: %s", res.Status)
	}
}

func TestADeclineReachesTheSender(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	b, _ := x.open(t, x.linkFor(t, "tom@larkmoor.example"))
	x.prove(t, b, "tom@larkmoor.example")
	res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/decline", map[string]string{"reason": "Not this quarter."})
	if got := jsonOf(t, res)["state"]; got != "declined" {
		t.Fatalf("after declining: %v", got)
	}
	x.round(t)
	m := x.mailTo(t, "ada@example.com")
	if !strings.HasPrefix(m.Subject, "Declined: ") || !strings.Contains(m.Body, "> Not this quarter.") {
		t.Fatalf("the sender's mail: %+v", m)
	}
	// Hannah, sent it too, finds it ended.
	hannah, _ := x.open(t, x.linkFor(t, "hannah@larkmoor.example"))
	if got := jsonOf(t, asBrowser(t, hannah, "GET", x.srv+"/s/api/v1/signing", nil))["state"]; got != "declined" {
		t.Fatalf("for another signer: %v", got)
	}
	if res := asBrowser(t, hannah, "POST", x.srv+"/s/api/v1/code", nil); res.StatusCode != http.StatusGone {
		t.Fatalf("a code for a declined agreement: %s", res.Status)
	}
}

func TestAWithdrawnOrExpiredAgreementCantBeSigned(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	b, _ := x.open(t, x.linkFor(t, "hannah@larkmoor.example"))
	x.prove(t, b, "hannah@larkmoor.example")
	if err := x.s.DB.Model(&store.Agreement{}).Where("id = ?", x.a.ID).Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if got := jsonOf(t, asBrowser(t, b, "GET", x.srv+"/s/api/v1/signing", nil))["state"]; got != "expired" {
		t.Fatalf("once its time ran out: %v", got)
	}
	if res := asBrowser(t, b, "POST", x.srv+"/s/api/v1/sign", map[string]any{"typed_name": "Hannah Pryce", "consent": true}); res.StatusCode != http.StatusConflict {
		t.Fatalf("signing once its time ran out: %s", res.Status)
	}

	y := newSigningSite(t)
	c, _ := y.open(t, y.linkFor(t, "hannah@larkmoor.example"))
	y.prove(t, c, "hannah@larkmoor.example")
	must(y.s.VoidAgreement(t.Context(), y.o.ID, y.a.ID, "", "Ada Lovelace"))
	if got := jsonOf(t, asBrowser(t, c, "GET", y.srv+"/s/api/v1/signing", nil))["state"]; got != "voided" {
		t.Fatalf("once withdrawn: %v", got)
	}
	if res := asBrowser(t, c, "POST", y.srv+"/s/api/v1/sign", map[string]any{"typed_name": "Hannah Pryce", "consent": true}); res.StatusCode != http.StatusGone {
		t.Fatalf("signing once withdrawn: %s", res.Status)
	}
	y.round(t)
	if m := y.mailTo(t, "hannah@larkmoor.example"); !strings.HasPrefix(m.Subject, "Withdrawn: ") {
		t.Fatalf("those sent it hear: %+v", m)
	}
}

func TestTheWorkerTriesMailAgainLater(t *testing.T) {
	t.Parallel()
	app, s, o, _, _, box := campaignSite(t)
	hannah := contactAt(t, s, o, "hannah@larkmoor.example")
	a := must(s.AddAgreement(t.Context(), o.ID, *hannah.CompanyID, "Pilot terms", "Ada Lovelace"))
	must(s.PutAgreementFile(t.Context(), o.ID, a.ID, "terms.pdf", testPDF(1, ""), "Ada Lovelace"))
	r := must(s.AddRecipient(t.Context(), o, a.ID, signing.RecipientSigner, &hannah.ID, nil, "Ada Lovelace"))
	must(s.PutAgreementFields(t.Context(), o.ID, a.ID, []store.AgreementField{{RecipientID: r.ID, Page: 1, Kind: "signature", X: 0.1, Y: 0.1, W: 0.3, H: 0.05}}))
	must(s.SendAgreement(t.Context(), o, a.ID, signing.SendIn{}, must(s.UserByEmail(t.Context(), "ada@example.com")), "Ada Lovelace"))
	now := time.Now()
	w := app.signer
	w.Now = func() time.Time { return now }
	box.answer = func(string) error { return fmt.Errorf("%w: 451 try later", mailer.ErrUnsent) }
	mailDue(t, s, w, 0)
	var m store.AgreementMail
	if err := s.DB.Where("org_id = ? and recipient_id = ?", o.ID, r.ID).First(&m).Error; err != nil {
		t.Fatal(err)
	}
	if m.Status != store.MailQueued || m.Tries != 1 || !m.NextAt.After(now) {
		t.Fatalf("after a refusal: %+v", m)
	}
	box.answer = nil
	mailDue(t, s, w, 0)
	if len(box.to()) != 0 {
		t.Fatalf("sent before its time: %v", box.to())
	}
	// Its job run early, as after a server stopped as it put it off, it waits its time.
	if err := w.SendMail(t.Context(), &drover.Job[store.RowJob]{Data: store.RowJob{Org: o.ID, ID: m.ID}}); !errors.As(err, new(*drover.SnoozeError)) || len(box.to()) != 0 {
		t.Fatalf("run early: %v, sent %v", err, box.to())
	}
	now = now.Add(3 * time.Minute)
	mailDue(t, s, w, 3*time.Minute)
	if got := box.to(); len(got) != 1 || got[0] != "hannah@larkmoor.example" {
		t.Fatalf("once its time came: %v", got)
	}
}

// TestAMailThatKeepsFailingIsGivenUp: refused every time, a mail is given up after its
// tries, each further off, and the agreement says why.
func TestAMailThatKeepsFailingIsGivenUp(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	x.box.answer = func(string) error { return fmt.Errorf("%w: 451 try later", mailer.ErrUnsent) }
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"days": 10}); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, body)
	}
	for i := range 10 {
		later := time.Duration(i) * 5 * time.Hour
		x.worker.Now = func() time.Time { return time.Now().Add(later) }
		mailDue(t, x.s, x.worker, later)
	}
	var mails []store.AgreementMail
	if err := x.s.DB.Where("org_id = ?", x.o.ID).Find(&mails).Error; err != nil || len(mails) == 0 {
		t.Fatal(err, len(mails))
	}
	for _, m := range mails {
		if m.Status != store.MailFailed || m.Tries != 8 || !strings.Contains(m.Error, "451") {
			t.Fatalf("after failing every time: %+v", m)
		}
	}
	if len(x.box.to()) != 0 {
		t.Fatalf("sent: %v", x.box.to())
	}
}

// TestAMailWhoseAttemptsAreAllCutOffIsGivenUp: attempts that never get as far as
// recording how they went run out; the mail is given up, and a signer's link cut off as
// it went is marked as one that may have gone.
func TestAMailWhoseAttemptsAreAllCutOffIsGivenUp(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"days": 10}); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, body)
	}
	var link store.AgreementMail
	if err := x.s.DB.Where("org_id = ? and kind = ?", x.o.ID, store.MailLink).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	cut := []worked{{store.QueueMails, func(context.Context, *drover.RawJob) error { panic("cut off") }, 1},
		{store.QueueMailsDead, store.RowWork(x.worker.GiveUpMail), 1}}
	for i := range 20 {
		workDue(t, x.s, time.Duration(i+1)*48*time.Hour, cut)
	}
	if err := x.s.DB.First(&link, link.ID).Error; err != nil {
		t.Fatal(err)
	}
	if link.Status != store.MailFailed || link.Error == "" || len(x.box.to()) != 0 {
		t.Fatalf("after every attempt was cut off: %+v", link)
	}
	// One cut off mid-send is given up as maybe sent, never sent again.
	if err := x.s.DB.Model(&link).Updates(map[string]any{"status": store.MailSending, "error": ""}).Error; err != nil {
		t.Fatal(err)
	}
	if err := x.worker.GiveUpMail(t.Context(), &drover.Job[store.RowJob]{Data: store.RowJob{Org: x.o.ID, ID: link.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := x.s.DB.First(&link, link.ID).Error; err != nil || link.Status != store.MailFailed || link.Error != signing.MaybeSent.Error() {
		t.Fatalf("given up mid-send: %+v %v", link, err)
	}
}

// TestMailQueuedBeforeDroverIsSent: mail an older release queued, or was sending when it
// stopped, has no job; the pass at start gives each one, and each goes as it would have:
// a queued mail, and a notice cut off mid-send, are sent; a link cut off isn't.
func TestMailQueuedBeforeDroverIsSent(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"days": 10}); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, body)
	}
	if err := x.s.DB.Exec("delete from drover.job").Error; err != nil {
		t.Fatal(err)
	}
	var queued []store.AgreementMail
	if err := x.s.DB.Where("org_id = ?", x.o.ID).Order("id").Find(&queued).Error; err != nil || len(queued) == 0 {
		t.Fatal(err, len(queued))
	}
	// Claimed before that release stopped, long enough ago that nothing is still sending them.
	claimed := time.Now().Add(-time.Hour)
	cutLink := store.AgreementMail{OrgID: x.o.ID, AgreementID: x.a.ID, RecipientID: queued[0].RecipientID, Kind: store.MailLink, Status: store.MailSending, NextAt: claimed}
	cutNotice := store.AgreementMail{OrgID: x.o.ID, AgreementID: x.a.ID, RecipientID: queued[0].RecipientID, Kind: store.MailVoided, Status: store.MailSending, NextAt: claimed}
	for _, m := range []*store.AgreementMail{&cutLink, &cutNotice} {
		if err := x.s.DB.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := x.s.QueuePendingAgreementMail(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.round(t)
	read := func(m store.AgreementMail) store.AgreementMail {
		if err := x.s.DB.First(&m, m.ID).Error; err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, m := range queued {
		if got := read(m); got.Status != store.MailSent {
			t.Fatalf("queued before: %+v", got)
		}
	}
	if got := read(cutNotice); got.Status != store.MailSent {
		t.Fatalf("a notice cut off: %+v", got)
	}
	if got := read(cutLink); got.Status != store.MailFailed || got.Error != signing.MaybeSent.Error() {
		t.Fatalf("a link cut off: %+v", got)
	}
	// Asked again, as at the next start, nothing goes twice.
	sent := len(x.box.to())
	if err := x.s.QueuePendingAgreementMail(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.round(t)
	if len(x.box.to()) != sent {
		t.Fatalf("%d mails after asking again, %d before", len(x.box.to()), sent)
	}
}

func TestSealingIsTriedAgainUntilItWorks(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	for _, to := range []string{"hannah@larkmoor.example", "tom@larkmoor.example"} {
		b, _ := x.open(t, x.linkFor(t, to))
		x.prove(t, b, to)
		asBrowser(t, b, "POST", x.srv+"/s/api/v1/sign", map[string]any{"typed_name": "Signed Here", "consent": true})
	}
	// With its document unreadable for a moment, sealing fails and says why.
	var file store.AgreementFile
	if err := x.s.DB.Where("agreement_id = ?", x.a.ID).First(&file).Error; err != nil {
		t.Fatal(err)
	}
	if err := x.s.DB.Model(&store.AgreementFile{}).Where("agreement_id = ?", x.a.ID).Update("data", []byte("not a pdf")).Error; err != nil {
		t.Fatal(err)
	}
	x.round(t)
	held := must(x.s.Agreement(t.Context(), x.o.ID, x.a.ID))
	if held.Status != store.AgreementSealing || held.SealProblem == "" {
		t.Fatalf("a seal that failed: %+v", held)
	}
	if err := x.s.DB.Model(&store.AgreementFile{}).Where("agreement_id = ?", x.a.ID).Update("data", file.Data).Error; err != nil {
		t.Fatal(err)
	}
	// It isn't tried again at once: a minute on, it is.
	x.round(t)
	if again := must(x.s.Agreement(t.Context(), x.o.ID, x.a.ID)); again.Status != store.AgreementSealing {
		t.Fatalf("tried again straight away: %+v", again)
	}
	x.worker.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	x.round(t)
	if done := must(x.s.Agreement(t.Context(), x.o.ID, x.a.ID)); done.Status != store.AgreementCompleted || done.SealProblem != "" {
		t.Fatalf("tried again: %+v", done)
	}
}

// A server that stopped while sending a link may have had it taken: the link isn't sent
// a second time, unrecorded, but marked for a member to send again. A notice is.
func TestALinkCutOffWhileSendingIsntSentTwice(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	var links []store.AgreementMail
	if err := x.s.DB.Where("org_id = ? and kind = ?", x.o.ID, store.MailLink).Order("id").Find(&links).Error; err != nil || len(links) != 2 {
		t.Fatal(err, len(links))
	}
	// Hannah's link, and a notice to Tom.
	link := links[0]
	notice := store.AgreementMail{OrgID: x.o.ID, AgreementID: x.a.ID, RecipientID: links[1].RecipientID, Kind: store.MailVoided}
	if err := x.s.DB.Create(&notice).Error; err != nil {
		t.Fatal(err)
	}
	if err := x.s.DB.Model(&store.AgreementMail{}).Where("id in ?", []int64{link.ID, notice.ID}).
		Updates(map[string]any{"status": store.MailSending, "next_at": time.Now().Add(-time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	sent := len(x.box.to())
	// drover hands each job over again, as it does once a lease runs out.
	for _, m := range []store.AgreementMail{link, notice} {
		if err := x.worker.SendMail(t.Context(), &drover.Job[store.RowJob]{Data: store.RowJob{Org: x.o.ID, ID: m.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.s.DB.First(&link, link.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := x.s.DB.First(&notice, notice.ID).Error; err != nil {
		t.Fatal(err)
	}
	if link.Status != store.MailFailed || link.Error != signing.MaybeSent.Error() || notice.Status != store.MailSent || len(x.box.to()) != sent+1 {
		t.Fatalf("after a stop mid-send: link %s %q, notice %s, %d sent", link.Status, link.Error, notice.Status, len(x.box.to())-sent)
	}
	problems := must(x.s.MailProblems(t.Context(), x.o.ID, x.a.ID))
	if problems[link.RecipientID] == nil {
		t.Fatal("the agreement doesn't show the link may not have gone")
	}
}

func TestASignersPageIsInTheirOrganisationsLanguage(t *testing.T) {
	t.Parallel()
	x := newSigningSite(t)
	x.o.Settings.CustomerLanguage = "de"
	if err := x.s.SaveOrg(t.Context(), x.o); err != nil {
		t.Fatal(err)
	}
	link := x.linkFor(t, "hannah@larkmoor.example")
	page := asBrowser(t, freshBrowser(), "GET", x.srv+"/s/"+link, nil)
	body, _ := io.ReadAll(page.Body)
	if !strings.Contains(string(body), `<html lang="de">`) {
		t.Fatalf("the page for a German-speaking organisation's link: %.200s", body)
	}
	b, _ := x.open(t, link)
	res := asBrowser(t, b, "GET", x.srv+"/s/api/v1/document", nil)
	if res.Header.Get("Content-Language") != "de" {
		t.Fatalf("a refusal's language: %q", res.Header.Get("Content-Language"))
	}
	// A browser that asks for English still gets it.
	en := asBrowser(t, freshBrowser(), "GET", x.srv+"/s/"+link, nil, "Accept-Language", "en-GB")
	body, _ = io.ReadAll(en.Body)
	if !strings.Contains(string(body), `<html lang="en-GB">`) {
		t.Fatalf("a browser asking for English: %.200s", body)
	}
}

// A signer's link whose send fails once the mail server may have taken it is never sent
// again: it is given up as maybe sent, for a member to send again.
func TestALinkThatMayHaveGoneIsntSentAgain(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	x.box.answer = func(string) error { return errors.New("the connection dropped as the message went") }
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"days": 10}); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, body)
	}
	for i := range 3 {
		mailDue(t, x.s, x.worker, time.Duration(i)*time.Hour)
	}
	var link store.AgreementMail
	if err := x.s.DB.Where("org_id = ? and kind = ?", x.o.ID, store.MailLink).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.Status != store.MailFailed || link.Error != signing.MaybeSent.Error() || link.Tries != 1 {
		t.Fatalf("a link that may have gone: %+v", link)
	}
}

// A mail claimed by an attempt that may still be sending it, as one drover gave up on or
// a release before drover, waits for that attempt rather than treating it as cut off;
// and a late failure from that attempt doesn't undo what came of the mail meanwhile.
func TestAMailBeingSentElsewhereIsLeftToIt(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"days": 10}); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, body)
	}
	var link store.AgreementMail
	if err := x.s.DB.Where("org_id = ? and kind = ?", x.o.ID, store.MailLink).First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if err := x.s.DB.Model(&link).Updates(map[string]any{"status": store.MailSending, "next_at": time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	job := &drover.Job[store.RowJob]{Data: store.RowJob{Org: x.o.ID, ID: link.ID}}
	if err := x.worker.SendMail(t.Context(), job); !errors.As(err, new(*drover.SnoozeError)) || len(x.box.to()) != 0 {
		t.Fatalf("claimed a moment ago: %v, sent %v", err, x.box.to())
	}
	if err := x.s.DB.First(&link, link.ID).Error; err != nil || link.Status != store.MailSending {
		t.Fatalf("claimed a moment ago, it should be left sending: %+v %v", link, err)
	}
	// Settled meanwhile (here given up on), a late failure from the first attempt leaves it so.
	if err := x.worker.GiveUpMail(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	link.Tries++
	if still, err := x.s.AgreementMailFailed(t.Context(), link, store.MailQueued, time.Now(), errors.New("late")); err != nil || still {
		t.Fatalf("a late failure: %v %v", still, err)
	}
	if err := x.s.DB.First(&link, link.ID).Error; err != nil || link.Status != store.MailFailed || link.Error != signing.MaybeSent.Error() {
		t.Fatalf("after a late failure: %+v %v", link, err)
	}
}

// A mail left waiting with its job finished, as when giving it up failed, gets a job
// again from the next carry-over round, and goes.
func TestAMailWhoseJobFinishedWithoutItIsPickedUpAgain(t *testing.T) {
	t.Parallel()
	x := draftSite(t)
	if code, body := call(t, x.member, "POST", x.agreementURL("/send"), "application/json", map[string]any{"days": 10}); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, body)
	}
	x.round(t)
	sent := len(x.box.to())
	var notice store.AgreementMail
	if err := x.s.DB.Where("org_id = ? and status = ?", x.o.ID, store.MailSent).First(&notice).Error; err != nil {
		t.Fatal(err)
	}
	// As if its job had finished and left it waiting.
	if err := x.s.DB.Model(&notice).Updates(map[string]any{"status": store.MailQueued, "next_at": time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := x.s.QueuePendingAgreementMail(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.round(t)
	if err := x.s.DB.First(&notice, notice.ID).Error; err != nil || notice.Status != store.MailSent || len(x.box.to()) != sent+1 {
		t.Fatalf("picked up again: %+v, %d sent", notice, len(x.box.to())-sent)
	}
}
