package app

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/shutthegoatup/mayi"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/access"
	"github.com/shutthegoatup/prospector/internal/apidoc"
	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/privacy"
	"github.com/shutthegoatup/prospector/internal/tickets"
)

// A write the spec adds without saying which action it is would be taken for a read.
func TestEveryAPIWriteNamesItsAction(t *testing.T) {
	t.Parallel()
	spec, err := api.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		if !strings.HasPrefix(path, "/o/{org}/") {
			continue
		}
		for method, op := range item.Operations() {
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			named[name] = true
			action, listed := opAction[name]
			if method != http.MethodGet && !listed {
				t.Errorf("%s %s changes something but isn't in opsOf", method, path)
			}
			if a := actionOf(name).Access(); method == http.MethodGet && a != mayi.Read && a != mayi.Exempt {
				t.Errorf("%s %s reads, but its action %s is held as a change", method, path, action.Name())
			}
			if owners := slices.ContainsFunc(apidoc.OpScopes(op), identity.OwnersOnly); owners != (access.WhoMay(actionOf(name)) == access.Owner) {
				t.Errorf("%s %s: its scope is owners' alone: %v, unlike its action %s", method, path, owners, actionOf(name).Name())
			}
		}
	}
	for a, ops := range opsOf {
		for _, op := range ops {
			if !named[op] || opAction[op] != a {
				t.Errorf("%s is listed under %s but isn't an operation of its own", op, a.Name())
			}
		}
	}
}

func TestEachAreaChangesOnlyItsOwnWork(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	grace := mustUser(t, s, o, "grace@example.com", "Grace Hopper", "member")
	asGrace := signInAs(t, srv, "grace@example.com", "correct horse battery")
	c := repliedPerson(t, s, o, "Hannah Pryce")
	help := must(s.AddEnquiry(t.Context(), o.ID, "form", tickets.EnquiryIn{Kind: "support", Name: "Edsger Dijkstra", Email: "edsger@eindhoven.example", Message: "Colours look pale on phones"}))
	base := srv.URL + "/o/alpha/"
	sales := func(cl *http.Client) (int, string) {
		code, body := call(t, cl, "PATCH", base+"api/v1/contacts/"+itoa(c.ID), "application/json", map[string]any{"call_notes": "rang twice"})
		if code == http.StatusNoContent {
			code = http.StatusOK
		}
		return code, body
	}
	deal := func(cl *http.Client) (int, string) {
		return call(t, cl, "POST", base+"api/v1/deals", "application/json", map[string]any{"contact": c.ID, "kind": "renewal"})
	}
	support := func(cl *http.Client) (int, string) {
		return call(t, cl, "PATCH", base+"api/v1/enquiries/"+itoa(help.ID), "application/json", map[string]any{"owner": "Grace Hopper"})
	}
	reads := func(cl *http.Client, who string) {
		t.Helper()
		for _, p := range []string{"today", "research", "conversations", "companies", "enquiries", "subscriptions", "onboarding", "api/v1/today", "api/v1/research", "api/v1/conversations", "api/v1/companies", "api/v1/subscriptions", "api/v1/onboardings", "api/v1/deals", "api/v1/enquiries"} {
			if code, _ := call(t, cl, "GET", base+p, "", nil); code != http.StatusOK {
				t.Errorf("%s can't read %s: %d", who, p, code)
			}
		}
	}
	areas := func(to ...string) {
		t.Helper()
		if code, body := call(t, ada, "PATCH", base+"api/v1/members/"+itoa(grace.ID), "application/json", map[string]any{"areas": append([]string{}, to...)}); code != http.StatusOK {
			t.Fatalf("set areas %v: %d %s", to, code, body)
		}
	}

	if m := must(s.Membership(t.Context(), o.ID, grace.ID)); m.Areas != "sales support" {
		t.Fatalf("someone added to a team starts with %q, want every area", m.Areas)
	}
	if code, _ := call(t, asGrace, "PATCH", base+"api/v1/members/"+itoa(grace.ID), "application/json", map[string]any{"areas": []string{"sales"}}); code != http.StatusForbidden {
		t.Fatalf("a member changed their own areas: %d", code)
	}

	// The Team list reads what each member works on; the sidebar says it to them.
	works := func(want []string, work string) {
		t.Helper()
		_, body := call(t, ada, "GET", base+"api/v1/members?limit=200", "", nil)
		var team struct{ Items []api.Member }
		json.Unmarshal([]byte(body), &team)
		var got []string
		for _, m := range team.Items {
			if m.UserId == grace.ID {
				for _, ar := range m.Areas {
					got = append(got, string(ar))
				}
			}
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("the Team list says Grace works on %v, want %v", got, want)
		}
		_, body = call(t, asGrace, "GET", base+"api/v1/nav", "", nil)
		var n api.Nav
		if json.Unmarshal([]byte(body), &n) != nil || n.Work != work {
			t.Errorf("Grace's sidebar says %q, want %q", n.Work, work)
		}
	}
	areas("support")
	works([]string{"support"}, "member · support")
	task := func(cl *http.Client) (int, string) {
		return call(t, cl, "POST", base+"api/v1/tasks", "application/json", map[string]any{"title": "Yachts", "brief": "Yacht builders."})
	}
	for name, try := range map[string]func(*http.Client) (int, string){"a contact's notes": sales, "a deal": deal, "a task": task} {
		if code, body := try(asGrace); code != http.StatusForbidden || !strings.Contains(body, "Team list") {
			t.Errorf("support changed %s: %d %s", name, code, body)
		}
	}
	if code, body := support(asGrace); code != http.StatusOK {
		t.Errorf("support can't take an enquiry: %d %s", code, body)
	}
	reads(asGrace, "support")

	areas("sales")
	if code, _ := support(asGrace); code != http.StatusForbidden {
		t.Errorf("sales took an enquiry: %d", code)
	}
	if code, body := sales(asGrace); code != http.StatusOK {
		t.Errorf("sales can't change a contact: %d %s", code, body)
	}
	if code, body := deal(asGrace); code != http.StatusCreated {
		t.Errorf("sales can't start a deal: %d %s", code, body)
	}
	if code, body := task(asGrace); code != http.StatusCreated {
		t.Errorf("sales can't start a task: %d %s", code, body)
	}

	areas()
	works(nil, "member · reads only")
	for name, try := range map[string]func(*http.Client) (int, string){"sales": sales, "support": support} {
		if code, _ := try(asGrace); code != http.StatusForbidden {
			t.Errorf("someone with no area did %s work: %d", name, code)
		}
	}
	reads(asGrace, "someone with no area")
	converse := func(cl *http.Client) (int, string) {
		return call(t, cl, "POST", base+"api/v1/enquiries/"+itoa(help.ID)+"/conversation", "application/json", map[string]any{})
	}
	if code, _ := converse(asGrace); code != http.StatusForbidden {
		t.Errorf("someone with no area put an enquiry's sender on the board: %d", code)
	}
	areas("support")
	if code, body := converse(asGrace); code >= 300 {
		t.Errorf("support can't hand an enquiry's sender to sales: %d %s", code, body)
	}

	if code, body := support(ada); code != http.StatusOK {
		t.Errorf("an owner is held to an area: %d %s", code, body)
	}
	key, _, _ := s.CreateKey(t.Context(), o.ID, "bot", []string{"read", "pipeline:write"}, "test")
	bearer := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("Authorization", "Bearer "+key)
		return http.DefaultTransport.RoundTrip(r)
	})}
	if code, body := support(bearer); code != http.StatusOK {
		t.Errorf("a key is held to an area rather than its scopes: %d %s", code, body)
	}

	if code, _ := call(t, ada, "PATCH", base+"api/v1/members/"+itoa(grace.ID), "application/json", map[string]any{"areas": []string{"marketing"}}); code != http.StatusBadRequest {
		t.Errorf("an unknown area was accepted: %d", code)
	}
	outsider := must(s.CreateUser(t.Context(), "carol@example.com", "Carol Outsider", "correct horse battery"))
	if code, _ := call(t, ada, "PATCH", base+"api/v1/members/"+itoa(outsider.ID), "application/json", map[string]any{"areas": []string{"sales"}}); code != http.StatusNotFound {
		t.Errorf("someone outside the organisation was given an area: %d", code)
	}
	if err := s.SetAreas(t.Context(), o.ID, grace.ID, []string{"support"}); err != nil {
		t.Fatal(err)
	}
	if got := must(s.ExportOrg(t.Context(), o.ID, "Ada Lovelace")); !strings.Contains(strings.Join(memberAreas(got), ","), "support") {
		t.Errorf("the organisation's export doesn't say what people work on: %v", memberAreas(got))
	}
}

func memberAreas(e *privacy.OrgExport) []string {
	var out []string
	for _, m := range e.Members {
		out = append(out, m.Email+"="+m.Areas)
	}
	return out
}
