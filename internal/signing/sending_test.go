package signing_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Sending freezes who it goes to, makes only the first signer due, mails them alone,
// and says so in the agreement's record and the company's history.
func TestSendingFreezesWhoItGoesTo(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.member(t, "grace@alpha.example", "Grace Hopper")
	a := x.send(t)
	if a.Status != store.AgreementSent || a.SentAt == nil || a.ExpiresAt == nil || a.SentBy != "Ada Lovelace" || a.Subject != "Pilot terms" {
		t.Fatalf("sent: %+v", a)
	}
	if got := x.status(t, "Hannah Pryce"); got != store.SignerDue {
		t.Errorf("Hannah, first in order: %s", got)
	}
	if got := x.status(t, "Grace Hopper"); got != store.SignerWaiting {
		t.Errorf("Grace, second: %s", got)
	}
	if got := x.mails(t, "Hannah Pryce"); !slices.Equal(got, []string{store.MailLink}) {
		t.Errorf("Hannah's mail: %v", got)
	}
	if got := x.mails(t, "Grace Hopper"); len(got) != 0 {
		t.Errorf("Grace was mailed before her turn: %v", got)
	}
	// Who it went to stays as it was sent, whatever happens to the person after.
	if err := x.s.DB.Model(&store.Contact{}).Where("id = ?", x.hannah.ID).Update("email", "h@elsewhere.example").Error; err != nil {
		t.Fatal(err)
	}
	var r store.AgreementRecipient
	if err := x.s.DB.First(&r, x.signers["Hannah Pryce"].ID).Error; err != nil || r.SentName != "Hannah Pryce" || r.SentEmail != "hannah@larkmoor.example" {
		t.Errorf("frozen: %+v (%v)", r, err)
	}
	events := must(x.s.AgreementEvents(t.Context(), x.o.ID, x.a.ID))
	if len(events) != 1 || events[0].Kind != store.EventSent {
		t.Errorf("record: %+v", events)
	}
	var history int64
	if err := x.s.DB.Model(&store.Event{}).Where("org_id = ? and action = ?", x.o.ID, store.ActAgreementSend.String()).Count(&history).Error; err != nil || history != 1 {
		t.Errorf("history entries for sending: %d (%v)", history, err)
	}
	// A sent agreement takes no more changes.
	if _, err := x.s.ChangeAgreement(t.Context(), x.o.ID, x.a.ID, new("Other terms"), nil, "Ada Lovelace"); err == nil {
		t.Error("a sent agreement was renamed")
	}
	if _, err := x.s.SendAgreement(t.Context(), x.o, x.a.ID, signing.SendIn{}, x.ada, "Ada Lovelace"); err == nil {
		t.Error("sent twice")
	}
}

// Signers who share a place in the order sign together; the next place is due once
// all of them have signed, and the agreement goes to be sealed after the last.
func TestSignersWhoShareAPlaceSignTogether(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	grace := x.member(t, "grace@alpha.example", "Grace Hopper")
	ada := x.member(t, "ada.signs@alpha.example", "Ada Byron")
	ann := x.member(t, "ann@alpha.example", "Ann Third")
	x.place(t, map[string]int{"Hannah Pryce": 1, "Grace Hopper": 1, "Ada Byron": 2, "Ann Third": 3})
	x.send(t)
	if x.status(t, "Hannah Pryce") != store.SignerDue || x.status(t, "Grace Hopper") != store.SignerDue || x.status(t, "Ada Byron") != store.SignerWaiting {
		t.Fatalf("after sending: %s %s %s", x.status(t, "Hannah Pryce"), x.status(t, "Grace Hopper"), x.status(t, "Ada Byron"))
	}
	must(x.s.MemberSign(t.Context(), x.o, x.a.ID, grace, signs("Grace Hopper"), who))
	if x.status(t, "Ada Byron") != store.SignerWaiting {
		t.Error("the next place became due before its group had all signed")
	}
	_, g := x.prove(t, x.link(t, "Hannah Pryce"))
	must(x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who))
	if x.status(t, "Ada Byron") != store.SignerDue || !slices.Equal(x.mails(t, "Ada Byron"), []string{store.MailLink}) {
		t.Errorf("the next place once its group signed: %s, mail %v", x.status(t, "Ada Byron"), x.mails(t, "Ada Byron"))
	}
	if x.status(t, "Ann Third") != store.SignerWaiting || len(x.mails(t, "Ann Third")) != 0 {
		t.Errorf("the place after next became due too: %s", x.status(t, "Ann Third"))
	}
	must(x.s.MemberSign(t.Context(), x.o, x.a.ID, ada, signs("Ada Byron"), who))
	if x.status(t, "Ann Third") != store.SignerDue {
		t.Errorf("the last place: %s", x.status(t, "Ann Third"))
	}
	must(x.s.MemberSign(t.Context(), x.o, x.a.ID, ann, signs("Ann Third"), who))
	if got := x.agreement(t).Status; got != store.AgreementSealing {
		t.Errorf("signed by everyone: %s", got)
	}
}

// Signers who sign in any order are all due at once.
func TestSignersInAnyOrderAreAllDue(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.member(t, "grace@alpha.example", "Grace Hopper")
	must(x.s.ChangeAgreement(t.Context(), x.o.ID, x.a.ID, nil, new(false), "Ada Lovelace"))
	x.send(t)
	for _, name := range []string{"Hannah Pryce", "Grace Hopper"} {
		if got := x.status(t, name); got != store.SignerDue {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A signer can't sign before their turn, twice, without consent or with no name.
func TestSigningIsRefusedOutOfTurnOrTwice(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	grace := x.member(t, "grace@alpha.example", "Grace Hopper")
	x.member(t, "ann@alpha.example", "Ann Third")
	x.send(t)
	if _, err := x.s.MemberSign(t.Context(), x.o, x.a.ID, grace, signs("Grace Hopper"), who); err == nil {
		t.Error("signed out of turn")
	}
	_, g := x.prove(t, x.link(t, "Hannah Pryce"))
	if _, err := x.s.SignerSigns(t.Context(), g, signing.SignIn{Typed: "Hannah Pryce"}, who); err == nil {
		t.Error("signed without agreeing to sign electronically")
	}
	if _, err := x.s.SignerSigns(t.Context(), g, signing.SignIn{Typed: "  ", Consent: true}, who); err == nil {
		t.Error("signed with no name")
	}
	must(x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who))
	if _, err := x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who); err == nil {
		t.Error("signed twice")
	}
	// Another member can't sign in Grace's place, an owner included.
	if _, err := x.s.MemberSign(t.Context(), x.o, x.a.ID, x.ada, signs("Ada Lovelace"), who); err == nil {
		t.Error("an owner signed for someone else")
	}
}

// A decline ends the agreement and tells the sender; nobody signs it after.
func TestADeclineEndsIt(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	grace := x.member(t, "grace@alpha.example", "Grace Hopper")
	must(x.s.ChangeAgreement(t.Context(), x.o.ID, x.a.ID, nil, new(false), "Ada Lovelace"))
	x.send(t)
	_, g := x.prove(t, x.link(t, "Hannah Pryce"))
	must(x.s.SignerDeclines(t.Context(), g, "Not these terms", who))
	if got := x.agreement(t).Status; got != store.AgreementDeclined {
		t.Errorf("declined: %s", got)
	}
	if got := x.mails(t, "Hannah Pryce"); !slices.Contains(got, store.MailDeclined) {
		t.Errorf("the sender wasn't told: %v", got)
	}
	if _, err := x.s.MemberSign(t.Context(), x.o, x.a.ID, grace, signs("Grace Hopper"), who); err == nil {
		t.Error("signed after a decline")
	}
}

// Withdrawing an agreement tells those already sent it, and nothing opens it after.
func TestAWithdrawnAgreementOpensNothingMore(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	link := x.link(t, "Hannah Pryce")
	proven, _ := x.prove(t, link)
	fresh, _ := must2(x.s.OpenSigning(t.Context(), link, ""))
	must(x.s.VoidAgreement(t.Context(), x.o.ID, x.a.ID, "Wrong terms", "Ada Lovelace"))
	if got := x.mails(t, "Hannah Pryce"); !slices.Equal(got, []string{store.MailLink, store.MailVoided}) {
		t.Errorf("mail: %v", got)
	}
	if _, err := x.s.SigningCode(t.Context(), must(x.s.SigningBySession(t.Context(), fresh)), fresh, "", "", nil); err == nil {
		t.Error("a code for a withdrawn agreement")
	}
	if _, _, err := x.s.SignerDocument(t.Context(), must(x.s.SigningBySession(t.Context(), proven)), who); err == nil {
		t.Error("the document of a withdrawn agreement")
	}
	if _, err := x.s.VoidAgreement(t.Context(), x.o.ID, x.a.ID, "", "Ada Lovelace"); err == nil {
		t.Error("withdrawn twice")
	}
}

// When the time to sign runs out nobody can sign, and the sweep ends it.
func TestTheTimeToSignRunsOut(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	_, g := x.prove(t, x.link(t, "Hannah Pryce"))
	if err := x.s.DB.Model(&store.Agreement{}).Where("id = ?", x.a.ID).Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	// The session was proven before the time ran out; signing reads the agreement afresh.
	if _, err := x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who); err == nil {
		t.Error("signed after the time ran out")
	}
	if err := x.s.ExpireAgreements(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := x.agreement(t).Status; got != store.AgreementExpired {
		t.Errorf("after the sweep: %s", got)
	}
	events := must(x.s.AgreementEvents(t.Context(), x.o.ID, x.a.ID))
	if events[len(events)-1].Kind != store.EventExpired {
		t.Errorf("record: %+v", events[len(events)-1])
	}
}

// A code is six digits mailed to the address the agreement went to, keyed to one
// browser: five wrong tries end it, wrong guesses never end the link, and only so many
// go out a day. Links, sessions and codes are stored only as hashes.
func TestASignersCodeCantBeGuessed(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	link := x.link(t, "Hannah Pryce")
	session, g := must2(x.s.OpenSigning(t.Context(), link, ""))
	var mailed, to string
	code := must(x.s.SigningCode(t.Context(), g, session, "", "", func(address, c string) error {
		to, mailed = address, c
		return nil
	}))
	if code != mailed || to != "hannah@larkmoor.example" || len(code) != 6 {
		t.Fatalf("mailed %q to %q, made %q", mailed, to, code)
	}
	var stored store.SignerSession
	if err := x.s.DB.Where("id = ?", g.Session.ID).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	var plain int64
	for _, secret := range []string{link, session, code} {
		var n int64
		if err := x.s.DB.Raw("select (select count(*) from signer_links where token_hash = ?) + (select count(*) from signer_sessions where token_hash = ? or code_hash = ?)", secret, secret, secret).
			Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		plain += n
	}
	if plain != 0 {
		t.Error("a link, session or code is stored as it is")
	}
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	for range 5 {
		if err := x.s.ProveSigning(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, wrong, "", ""); err == nil {
			t.Fatal("a wrong code was taken")
		}
	}
	if err := x.s.ProveSigning(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, code, "", ""); err == nil {
		t.Error("the right code was taken after five wrong ones")
	}
	// The link still opens, and a new code (a minute on) works.
	if err := x.s.DB.Model(&store.SignerLink{}).Where("id = ?", g.Link.ID).Update("code_sent_at", time.Now().Add(-2*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	code = must(x.s.SigningCode(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, "", "", nil))
	if err := x.s.ProveSigning(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, code, "", ""); err != nil {
		t.Errorf("a fresh code after wrong guesses: %v", err)
	}
	// Ten codes a day go from a link.
	other, og := must2(x.s.OpenSigning(t.Context(), link, ""))
	if err := x.s.DB.Model(&store.SignerLink{}).Where("id = ?", og.Link.ID).Updates(map[string]any{"codes": 10, "codes_on": time.Now().UTC().Format(time.DateOnly)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := x.s.SigningCode(t.Context(), og, other, "", "", nil); err == nil {
		t.Error("an eleventh code in a day")
	}
}

// Guesses made at once still count one each: no more than five land on a code.
func TestGuessesAtOnceStillCount(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	session, g := must2(x.s.OpenSigning(t.Context(), x.link(t, "Hannah Pryce"), ""))
	code := must(x.s.SigningCode(t.Context(), g, session, "", "", nil))
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_ = x.s.ProveSigning(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, wrong, "", "")
		})
	}
	wg.Wait()
	var sess store.SignerSession
	if err := x.s.DB.Where("id = ?", g.Session.ID).First(&sess).Error; err != nil || sess.CodeTries > 5 {
		t.Errorf("tries counted: %d (%v)", sess.CodeTries, err)
	}
}

// Opening the link again in a browser that gave its code keeps that session.
func TestOpeningTheLinkAgainKeepsTheSession(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	link := x.link(t, "Hannah Pryce")
	session, _ := x.prove(t, link)
	again, g := must2(x.s.OpenSigning(t.Context(), link, session))
	if again != session || !g.Session.Proven {
		t.Error("opening the link again started a new session")
	}
}

// A member can have a link sent again, but not within five minutes of the last, and not
// more than five times a day.
func TestALinkGoesAgainOnlySoOften(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	hannah := x.signers["Hannah Pryce"].ID
	if err := x.s.ResendLink(t.Context(), x.o.ID, x.a.ID, hannah, "Ada Lovelace"); err == nil {
		t.Error("a link went again straight after the first")
	}
	age := func() {
		if err := x.s.DB.Model(&store.AgreementMail{}).Where("recipient_id = ?", hannah).Update("created_at", time.Now().Add(-time.Hour)).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		age()
		if err := x.s.ResendLink(t.Context(), x.o.ID, x.a.ID, hannah, "Ada Lovelace"); err != nil {
			t.Fatalf("resend %d: %v", i+1, err)
		}
	}
	age()
	if err := x.s.ResendLink(t.Context(), x.o.ID, x.a.ID, hannah, "Ada Lovelace"); err == nil {
		t.Error("a sixth resend in a day")
	}
}

// Someone erased on their request while an agreement is out for them withdraws it; their
// part stays as its record, kept out of exports.
func TestErasingASignerWithdrawsItAndKeepsTheRecord(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	if err := x.s.ErasePerson(t.Context(), x.o.ID, x.hannah.ID, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if got := x.agreement(t).Status; got != store.AgreementVoided {
		t.Errorf("after erasing its signer: %s", got)
	}
	var r store.AgreementRecipient
	if err := x.s.DB.First(&r, x.signers["Hannah Pryce"].ID).Error; err != nil || !r.Erased || r.ContactID != nil || r.SentName != "Hannah Pryce" {
		t.Errorf("their part: %+v (%v)", r, err)
	}
	if _, err := x.s.AgreementEvents(t.Context(), x.o.ID, x.a.ID); err != nil {
		t.Errorf("the record after erasure: %v", err)
	}
}

// A member who leaves before they've signed takes the agreement with them.
func TestAMemberWhoLeavesBeforeSigningWithdrawsIt(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	grace := x.member(t, "grace@alpha.example", "Grace Hopper")
	x.send(t)
	must(x.s.RemoveMember(t.Context(), x.o.ID, grace.ID, "Ada Lovelace"))
	if got := x.agreement(t).Status; got != store.AgreementVoided {
		t.Errorf("after its signer left: %s", got)
	}
}

// The last signers of a group signing at once move it to be sealed once, and sealing it
// at once from two servers keeps one sealed copy and mails it once to each.
func TestTheLastSignersAtOnceSealItOnce(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	grace := x.member(t, "grace@alpha.example", "Grace Hopper")
	ann := x.member(t, "ann@alpha.example", "Ann Third")
	x.place(t, map[string]int{"Hannah Pryce": 1, "Grace Hopper": 2, "Ann Third": 2})
	x.send(t)
	_, g := x.prove(t, x.link(t, "Hannah Pryce"))
	must(x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, u := range []*store.User{grace, ann} {
		wg.Go(func() {
			_, err := x.s.MemberSign(t.Context(), x.o, x.a.ID, u, signs(u.Name), who)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("signing at once: %v", err)
		}
	}
	a := x.agreement(t)
	if a.Status != store.AgreementSealing {
		t.Fatalf("after the last signatures: %s", a.Status)
	}
	errs = make(chan error, 2)
	for range 2 {
		wg.Go(func() { errs <- x.s.SealSigned(t.Context(), x.o, *a) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("sealing at once: %v", err)
		}
	}
	var copies, sealedEvents int64
	if err := x.s.DB.Model(&store.AgreementSealed{}).Where("agreement_id = ?", x.a.ID).Count(&copies).Error; err != nil || copies != 1 {
		t.Errorf("sealed copies: %d (%v)", copies, err)
	}
	if err := x.s.DB.Model(&store.AgreementEvent{}).Where("agreement_id = ? and kind = ?", x.a.ID, store.EventSealed).Count(&sealedEvents).Error; err != nil || sealedEvents != 1 {
		t.Errorf("sealed events: %d (%v)", sealedEvents, err)
	}
	for _, name := range []string{"Hannah Pryce", "Grace Hopper", "Ann Third"} {
		if n := strings.Count(strings.Join(x.mails(t, name), " "), store.MailCompleted); n != 1 {
			t.Errorf("%s was sent the sealed copy %d times", name, n)
		}
	}
	if _, err := x.s.AgreementEvents(t.Context(), x.o.ID, x.a.ID); err != nil {
		t.Errorf("the record: %v", err)
	}
}

// The sealed copy is the document filled in, with a certificate drawn from the record
// that carries the original's SHA-256, sealed with the organisation's key; the sealed
// copy's own hash is kept on the agreement and in its last event.
func TestASignedAgreementIsSealedFromItsRecord(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	x.send(t)
	_, g := x.prove(t, x.link(t, "Hannah Pryce"))
	must(x.s.SignerSigns(t.Context(), g, signs("Hannah Pryce"), who))
	a := x.agreement(t)
	c := must(x.s.CertificateFor(t.Context(), x.o, *a))
	if len(c.Rounds) != 1 || c.Rounds[0].Hash != a.FileHash || len(c.Signers) != 1 || c.Signers[0].Typed != "Hannah Pryce" || c.Signers[0].IP != who.IP {
		t.Errorf("certificate: %+v", c)
	}
	if err := x.s.SealSigned(t.Context(), x.o, *a); err != nil {
		t.Fatal(err)
	}
	a, sealed := must2(x.s.SealedDocument(t.Context(), x.o.ID, x.a.ID))
	if a.Status != store.AgreementCompleted || a.CompletedAt == nil || a.SealedHash == "" {
		t.Fatalf("completed: %+v", a)
	}
	_, cert := must2(x.s.SealKey(t.Context(), x.o))
	if err := signing.CheckSeal(sealed, cert); err != nil {
		t.Errorf("the seal: %v", err)
	}
	events := must(x.s.AgreementEvents(t.Context(), x.o.ID, x.a.ID))
	if last := events[len(events)-1]; last.Kind != store.EventSealed || !strings.Contains(last.Detail, a.SealedHash) {
		t.Errorf("last event: %+v", last)
	}
	var completed int64
	if err := x.s.DB.Model(&store.Event{}).Where("org_id = ? and action = ?", x.o.ID, store.ActAgreementComplete.String()).Count(&completed).Error; err != nil || completed != 1 {
		t.Errorf("history: %d (%v)", completed, err)
	}
	// Changed afterwards, the sealed copy is refused.
	if err := x.s.DB.Model(&store.AgreementSealed{}).Where("agreement_id = ?", x.a.ID).Update("data", []byte("%PDF-1.7 not it")).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := x.s.SealedDocument(t.Context(), x.o.ID, x.a.ID); !errors.Is(err, signing.ErrTampered) {
		t.Errorf("a changed sealed copy: %v", err)
	}
}

// Whom a code went to is shown with most of the address hidden.
func TestAnAddressIsMaskedToShowWhereACodeWent(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"hannah@larkmoor.example": "h•••••@larkmoor.example", "jo@x.example": "j••@x.example", "nobody": "nobody"} {
		if got := signing.Masked(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// What can only be sealed when it is drawn is refused when it is sent: a sender's name
// the fonts can't show would leave a signed agreement unsealed.
func TestASenderWhoseNameCantBeDrawnCantSend(t *testing.T) {
	t.Parallel()
	x := newSite(t)
	if _, err := x.s.SendAgreement(t.Context(), x.o, x.a.ID, signing.SendIn{}, x.ada, "王小明"); err == nil {
		t.Error("sent by someone whose name can't be drawn")
	}
	if got := x.agreement(t).Status; got != store.AgreementDraft {
		t.Errorf("after a refused send: %s", got)
	}
}
