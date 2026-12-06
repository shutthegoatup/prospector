package signing_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/shutthegoatup/prospector/internal/crm"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/sales"
	"github.com/shutthegoatup/prospector/internal/signing"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/storetest"
)

func TestMain(m *testing.M) {
	// A hash at the real cost takes tens of milliseconds, and the tests make members.
	identity.PasswordCost = bcrypt.MinCost
	storetest.Main(m)
}

// Store is signing's store and the areas its tests call on, put together as the server does.
type Store struct {
	*store.Core
	signing.AgreementStore
	crm.CRMStore
	identity.IdentityStore
	sales.DealStore
	privacy.PrivacyStore
}

func tempStore(t *testing.T) *Store {
	t.Helper()
	c := storetest.Core(t)
	s := &Store{Core: c, IdentityStore: identity.IdentityStore{Core: c}, DealStore: sales.DealStore{Core: c}}
	s.CRMStore = crm.CRMStore{Core: c, Sales: &s.DealStore}
	s.AgreementStore = signing.AgreementStore{Core: c, CRM: &s.CRMStore, Identity: &s.IdentityStore}
	s.PrivacyStore = privacy.PrivacyStore{Core: c, Identity: &s.IdentityStore, CRM: &s.CRMStore}
	return s
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// site is an organisation with a draft ready to send: Hannah at Larkmoor Yachts signs,
// and Ada, a member, sends it.
type site struct {
	s      *Store
	o      *store.Org
	ada    *store.User
	hannah *store.Contact
	a      *store.Agreement
	// signers are the recipients by name.
	signers map[string]store.AgreementRecipient
}

func newSite(t *testing.T) *site {
	t.Helper()
	return siteOn(t, tempStore(t), "alpha")
}

// siteOn is a site for an organisation slug on s, beside any others on it.
func siteOn(t *testing.T, s *Store, slug string) *site {
	t.Helper()
	o := must(s.CreateOrg(t.Context(), slug, strings.ToUpper(slug[:1])+slug[1:]))
	ada := must(s.CreateUser(t.Context(), "ada@"+slug+".example", "Ada Lovelace", "correct horse battery"))
	if err := s.AddMember(t.Context(), o.ID, ada.ID, "owner", "Ada Lovelace", "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	hannah := must(s.QuickAddPerson(t.Context(), o, crm.QuickAdd{Name: "Hannah Pryce", Title: "Head of Operations", Company: "Larkmoor Yachts", Email: "hannah@larkmoor.example"}, "Ada Lovelace"))
	a := must(s.AddAgreement(t.Context(), o.ID, *hannah.CompanyID, "Pilot terms", "Ada Lovelace"))
	must(s.PutAgreementFile(t.Context(), o.ID, a.ID, "terms.pdf", testPDF(2), "Ada Lovelace"))
	x := &site{s: s, o: o, ada: ada, hannah: hannah, a: a, signers: map[string]store.AgreementRecipient{}}
	x.addSigner(t, "Hannah Pryce", &hannah.ID, nil)
	return x
}

// addSigner puts a contact or member on the draft as a signer with a signature field.
func (x *site) addSigner(t *testing.T, name string, contact, member *int64) store.AgreementRecipient {
	t.Helper()
	r := must(x.s.AddRecipient(t.Context(), x.o, x.a.ID, signing.RecipientSigner, contact, member, "Ada Lovelace"))
	fields := must(x.s.AgreementFields(t.Context(), x.o.ID, x.a.ID))
	fields = append(fields, store.AgreementField{RecipientID: r.ID, Page: 1, Kind: "signature", X: 0.1, Y: 0.1 + 0.1*float64(len(fields)), W: 0.3, H: 0.05})
	must(x.s.PutAgreementFields(t.Context(), x.o.ID, x.a.ID, fields))
	x.signers[name] = *r
	return *r
}

// member makes a member of the organisation who signs too.
func (x *site) member(t *testing.T, email, name string) *store.User {
	t.Helper()
	u := must(x.s.CreateUser(t.Context(), email, name, "correct horse battery"))
	if err := x.s.AddMember(t.Context(), x.o.ID, u.ID, "member", name, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	x.addSigner(t, name, nil, &u.ID)
	return u
}

// place puts signers at places in the order, sharing a place where given the same one.
func (x *site) place(t *testing.T, places map[string]int) {
	t.Helper()
	for name, at := range places {
		if err := x.s.DB.Model(&store.AgreementRecipient{}).Where("id = ?", x.signers[name].ID).Update("position", at).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func (x *site) send(t *testing.T) *store.Agreement {
	t.Helper()
	return must(x.s.SendAgreement(t.Context(), x.o, x.a.ID, signing.SendIn{}, x.ada, "Ada Lovelace"))
}

// status is where a signer stands now.
func (x *site) status(t *testing.T, name string) string {
	t.Helper()
	var r store.AgreementRecipient
	if err := x.s.DB.First(&r, x.signers[name].ID).Error; err != nil {
		t.Fatal(err)
	}
	return r.Status
}

func (x *site) agreement(t *testing.T) *store.Agreement {
	t.Helper()
	return must(x.s.Agreement(t.Context(), x.o.ID, x.a.ID))
}

// mails are the kinds of mail queued for a signer.
func (x *site) mails(t *testing.T, name string) []string {
	t.Helper()
	var kinds []string
	if err := x.s.DB.Model(&store.AgreementMail{}).Where("recipient_id = ?", x.signers[name].ID).Order("id").Pluck("kind", &kinds).Error; err != nil {
		t.Fatal(err)
	}
	return kinds
}

// link mails a signer their link, as the mail loop does, and returns its token.
func (x *site) link(t *testing.T, name string) string {
	t.Helper()
	var token string
	err := x.s.DB.Transaction(func(tx *gorm.DB) (err error) {
		token, err = signing.NewSignerLink(tx, *x.agreement(t), x.signers[name], *x.agreement(t).ExpiresAt)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// prove opens a link in a new browser and gives back the code mailed for it.
func (x *site) prove(t *testing.T, link string) (string, *signing.Signing) {
	t.Helper()
	session, g := must2(x.s.OpenSigning(t.Context(), link, ""))
	code := must(x.s.SigningCode(t.Context(), g, session, "203.0.113.24", "Firefox on macOS", nil))
	if err := x.s.ProveSigning(t.Context(), must(x.s.SigningBySession(t.Context(), session)), session, code, "203.0.113.24", "Firefox on macOS"); err != nil {
		t.Fatal(err)
	}
	return session, must(x.s.SigningBySession(t.Context(), session))
}

var who = signing.Who{IP: "203.0.113.24", Browser: "Firefox on macOS"}

func signs(name string) signing.SignIn { return signing.SignIn{Typed: name, Consent: true} }

// testPDF is a well-formed PDF of blank A4 pages.
func testPDF(pages int) []byte { return pdfOf("1.7", make([]string, pages)...) }

// pdfOf is a PDF claiming version, with an A4 page for each entry of pages, carrying
// that entry's extra keys.
func pdfOf(version string, pages ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-" + version + "\n")
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	kids := ""
	for i := range pages {
		kids += fmt.Sprintf("%d 0 R ", 3+i)
	}
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, len(pages)))
	for _, extra := range pages {
		obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] " + extra + ">>")
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}
