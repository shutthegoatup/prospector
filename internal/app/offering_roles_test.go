package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/prospecting"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/store"
)

func verdictFor(t *testing.T, s *Store, org, offering, company int64) store.Verdict {
	t.Helper()
	var v store.Verdict
	if err := s.InOrg(t.Context(), org).Where("offering_id = ? and company_id = ?", offering, company).First(&v).Error; err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEachRoleAtACompanyIsPursuedOrJunkedOnItsOwn(t *testing.T) {
	t.Parallel()
	s, o, srv, _ := signedIn(t)
	secret, _, err := s.CreateKey(t.Context(), o.ID, "robot", []string{"read", "research:write", "research:review"}, "Ada Lovelace")
	if err != nil {
		t.Fatal(err)
	}
	roles := must(s.AddOffering(t.Context(), o.ID, store.Offering{Name: "Contract roles", HasRoles: true}, "Ada"))
	cto := must(s.AddOffering(t.Context(), o.ID, store.Offering{Name: "Interim CTO"}, "Ada"))
	task := must(s.CreateTaskFor(t.Context(), o.ID, roles.ID, "", "Find contract roles", "Ada"))
	scout := store.Actor{Name: "agent:scout", KeyID: 3}
	north := must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Northwind Payments", Domain: "northwind.example", Task: task.ID}))
	lead := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: task.ID,
		Title: "Lead platform engineer (contract, 6 months)", SourceURL: "https://northwind.example/jobs/1", Details: "£700/day, outside IR35"}))
	plain := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: task.ID,
		Title: "Platform engineer (contract)", SourceURL: "https://northwind.example/jobs/2"}))
	if again := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: task.ID,
		Title: "Lead platform engineer", SourceURL: "https://northwind.example/jobs/1/"})); !again.Existed || again.ID != lead.ID {
		t.Fatalf("the same posting again should be the role already here: %+v", again)
	}
	if err := s.JudgeCompany(t.Context(), o.ID, cto.ID, north.ID, prospecting.CompanyRejected, "", "CTO hired in September", "Ada"); err != nil {
		t.Fatal(err)
	}

	base := srv.URL + "/o/alpha/api/v1"
	judge := func(id int64, body map[string]any) (int, string) {
		return asKey(t, "PATCH", base+"/roles/"+itoa(id), secret, body)
	}
	if code, body := judge(lead.ID, map[string]any{"stage": "pursued"}); code != http.StatusOK || !strings.Contains(body, `"stage":"pursued"`) {
		t.Fatalf("pursuing a role: %d %s", code, body)
	}
	if code, body := judge(plain.ID, map[string]any{"stage": "junked", "reason": "Inside IR35 after all"}); code != http.StatusOK {
		t.Fatalf("junking a role: %d %s", code, body)
	}
	if v := verdictFor(t, s, o.ID, roles.ID, north.ID); v.Stage != prospecting.CompanyQualified {
		t.Fatalf("one role pursued and one junked, the company should be qualified for the offering: %+v", v)
	}
	if v := verdictFor(t, s, o.ID, cto.ID, north.ID); v.Stage != prospecting.CompanyRejected {
		t.Fatalf("a role pursued for one offering changed the company's verdict for another: %+v", v)
	}
	if got := companyRow(t, s, o.ID, north.ID).Stage; got != prospecting.CompanyReview {
		t.Fatalf("judging roles changed the company's own stage to %s", got)
	}

	code, body := asKey(t, "GET", base+"/companies/"+itoa(north.ID)+"/roles", secret, nil)
	var listed struct{ Items []api.Role }
	if json.Unmarshal([]byte(body), &listed); code != http.StatusOK || len(listed.Items) != 2 ||
		listed.Items[1].Stage != api.RoleStageJunked || listed.Items[1].Reason != "Inside IR35 after all" || listed.Items[1].By != "agent:robot" {
		t.Fatalf("a company's roles, the junked one with who and why: %d %s", code, body)
	}
	_, page := queueAt(t, base+"/research?offering="+itoa(roles.ID)+"&filter=contact", secret)
	if len(page.Items) != 1 || len(page.Items[0].Roles) != 2 || page.Items[0].Roles[0].Details != "£700/day, outside IR35" {
		t.Fatalf("the offering's research should carry each company's roles: %+v", page)
	}
	if _, page := queueAt(t, base+"/research?offering="+itoa(cto.ID)+"&filter=rejected", secret); len(page.Items) != 1 || len(page.Items[0].Roles) != 0 {
		t.Fatalf("another offering's research shows roles that aren't its own: %+v", page)
	}

	// The agent is told what was junked, and can't bring it back.
	detail := must(s.AgentCompany(t.Context(), o.ID, scout, "Northwind Payments", paging.Page{}))
	if len(detail.Roles) != 2 || detail.Roles[1].Stage != research.RoleJunked || detail.Roles[1].Reason != "Inside IR35 after all" {
		t.Fatalf("get_company should list the roles with the junked one's reason: %+v", detail.Roles)
	}
	_, err = s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: task.ID,
		Title: "Platform engineer (contract)", SourceURL: "https://northwind.example/jobs/2"})
	var refused store.Conflict
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "Inside IR35 after all") {
		t.Fatalf("a junked role added again should be refused with why: %v", err)
	}

	// Putting it back, then junking every role, rules the company out for the offering.
	if code, body := judge(plain.ID, map[string]any{"stage": "review", "reason": "oops"}); code != http.StatusBadRequest {
		t.Fatalf("a reason for a role not junked: %d %s", code, body)
	}
	if code, body := judge(plain.ID, map[string]any{"stage": "review"}); code != http.StatusOK || strings.Contains(body, "Inside IR35") {
		t.Fatalf("putting a junked role back: %d %s", code, body)
	}
	for _, id := range []int64{lead.ID, plain.ID} {
		if code, body := judge(id, map[string]any{"stage": "junked"}); code != http.StatusOK {
			t.Fatalf("junking: %d %s", code, body)
		}
	}
	if v := verdictFor(t, s, o.ID, roles.ID, north.ID); v.Stage != prospecting.CompanyRejected || v.Reason != "every role junked" {
		t.Fatalf("every role junked, the company should be rejected for the offering: %+v", v)
	}
	code, body = asKey(t, "GET", base+"/companies/"+itoa(north.ID)+"/history", secret, nil)
	if code != http.StatusOK || !strings.Contains(body, "junked a role") || !strings.Contains(body, "added a role") {
		t.Fatalf("the company's history should say what was done to its roles: %d %s", code, body)
	}

	// A new role there is worth having, and brings the company back for review.
	fresh := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: itoa(north.ID), Task: task.ID,
		Title: "AWS landing zone engineer", SourceURL: "https://northwind.example/jobs/3"}))
	if fresh.Existed || fresh.Stage != research.RoleReview {
		t.Fatalf("a new role: %+v", fresh)
	}
	if v := verdictFor(t, s, o.ID, roles.ID, north.ID); v.Stage != prospecting.CompanyReview || v.Reason != "" {
		t.Fatalf("a new role at a company whose roles were all junked should bring it back to review: %+v", v)
	}
}

func TestANewRoleAtACompanyRuledOutIsANewFindForTheTask(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	roles := must(s.AddOffering(t.Context(), o.ID, store.Offering{Name: "Contract roles", HasRoles: true}, "Ada"))
	scout := store.Actor{Name: "agent:scout"}
	first := must(s.CreateTaskFor(t.Context(), o.ID, roles.ID, "", "Find contract roles", "Ada"))
	north := must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Northwind Payments", Task: first.ID}))
	old := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: first.ID,
		Title: "Platform engineer", SourceURL: "https://northwind.example/jobs/2"}))
	must(s.JudgeRole(t.Context(), o.ID, old.ID, research.RoleJunked, "", "Ada"))
	if err := s.SetTaskClosed(t.Context(), o.ID, first.ID, true, "Ada"); err != nil {
		t.Fatal(err)
	}

	next := must(s.CreateTaskFor(t.Context(), o.ID, roles.ID, "", "Find more contract roles", "Ada"))
	brief := must(s.AgentTask(t.Context(), o.ID, store.Actor{Name: "agent:scout", ReadOnly: true}, next.ID, paging.Page{}))
	if brief.Offering == nil || !brief.Offering.HasRoles || !strings.Contains(brief.Offering.Guidance, "add_role") ||
		strings.Contains(brief.Offering.Guidance, "skip one rejected") {
		t.Fatalf("an agent on a task for an offering with roles should be told to add each role: %+v", brief.Offering)
	}
	must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: next.ID,
		Title: "AWS landing zone engineer", SourceURL: "https://northwind.example/jobs/3"}))
	v := must(s.Task(t.Context(), o.ID, next.ID, time.Now()))
	if len(v.Companies) != 1 || v.Companies[0].ID != north.ID || len(v.LeftOut()) != 0 {
		t.Fatalf("a new role at a company whose roles were all junked should count as found, not left out: %+v left out %+v", v.Companies, v.LeftOut())
	}
}

func TestRolesAreKeptOnlyForAnOfferingThatHasThem(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	cto := must(s.AddOffering(t.Context(), o.ID, store.Offering{Name: "Interim CTO"}, "Ada"))
	north := must(s.AgentAddCompany(t.Context(), o.ID, store.Actor{Name: "agent:scout"}, research.AddCompanyIn{Name: "Northwind Payments"}))
	role := research.RoleIn{Title: "Interim CTO, 6 months"}
	for _, offering := range []int64{0, cto.ID} {
		var refused store.Conflict
		if _, err := s.AddRole(t.Context(), o.ID, offering, north.ID, role, "Ada"); !errors.As(err, &refused) {
			t.Fatalf("a role for offering %d, which has none: %v", offering, err)
		}
	}
	own := must(s.CreateTask(t.Context(), o.ID, "", "Find clients", "Ada"))
	if _, err := s.AgentAddRole(t.Context(), o.ID, store.Actor{Name: "agent:scout"}, research.AddRoleIn{Company: "Northwind Payments", Task: own.ID,
		Title: "Platform engineer", SourceURL: "https://northwind.example/jobs/2"}); err == nil {
		t.Fatal("add_role on a task for the organisation's own")
	}

	must(s.ChangeOffering(t.Context(), o.ID, cto.ID, func(o *store.Offering) { o.HasRoles = true }, "Ada"))
	if _, err := s.AddRole(t.Context(), o.ID, cto.ID, north.ID, research.RoleIn{Title: "x", SourceURL: "not a link"}, "Ada"); err == nil {
		t.Fatal("a role whose posting isn't a link")
	}
	added := must(s.AddRole(t.Context(), o.ID, cto.ID, north.ID, role, "Ada"))
	if _, err := s.AddRole(t.Context(), o.ID, cto.ID, north.ID, research.RoleIn{Title: "interim cto, 6 MONTHS"}, "Ada"); err == nil {
		t.Fatal("the same role twice, by its title")
	}
	if v := verdictFor(t, s, o.ID, cto.ID, north.ID); v.Stage != prospecting.CompanyReview {
		t.Fatalf("a role added by a person should put the company up for review for the offering: %+v", v)
	}
	var kept store.Conflict
	if _, err := s.ChangeOffering(t.Context(), o.ID, cto.ID, func(o *store.Offering) { o.HasRoles = false }, "Ada"); !errors.As(err, &kept) {
		t.Fatalf("turning roles off while it has some: %v", err)
	}
	beta := mustOrg(t, s, "beta")
	if _, err := s.JudgeRole(t.Context(), beta.ID, added.ID, research.RolePursued, "", "Grace"); err == nil {
		t.Fatal("another organisation judged a role")
	}
	if err := s.RemoveOffering(t.Context(), o.ID, cto.ID, "Ada"); err != nil {
		t.Fatal(err)
	}
	if left := must(s.Roles(t.Context(), o.ID, north.ID, nil)); len(left) != 0 {
		t.Fatalf("removing an offering left its roles: %+v", left)
	}
}

func TestANewRoleAtACompanyAlreadyPursuedWaitsForReview(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	roles := must(s.AddOffering(t.Context(), o.ID, store.Offering{Name: "Contract roles", HasRoles: true}, "Ada"))
	scout := store.Actor{Name: "agent:scout"}
	first := must(s.CreateTaskFor(t.Context(), o.ID, roles.ID, "", "Find contract roles", "Ada"))
	north := must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Northwind Payments", Task: first.ID}))
	lead := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: first.ID,
		Title: "Lead platform engineer", SourceURL: "https://northwind.example/jobs/1"}))
	must(s.JudgeRole(t.Context(), o.ID, lead.ID, research.RolePursued, "", "Ada"))
	if v := verdictFor(t, s, o.ID, roles.ID, north.ID); v.Stage != prospecting.CompanyQualified {
		t.Fatalf("a pursued role: %+v", v)
	}
	if err := s.SetTaskClosed(t.Context(), o.ID, first.ID, true, "Ada"); err != nil {
		t.Fatal(err)
	}

	next := must(s.CreateTaskFor(t.Context(), o.ID, roles.ID, "", "Find more contract roles", "Ada"))
	must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Northwind Payments", Task: next.ID}))
	fresh := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: next.ID,
		Title: "AWS landing zone engineer", SourceURL: "https://northwind.example/jobs/3"}))
	if v := verdictFor(t, s, o.ID, roles.ID, north.ID); v.Stage != prospecting.CompanyReview {
		t.Fatalf("a new role at a company already pursued should wait in review, or nobody is asked about it: %+v", v)
	}
	if n := s.ToReview(t.Context(), o.ID) - s.ResearchCount(t.Context(), o.ID, "review"); n != 1 {
		t.Fatalf("the new role's company should be counted as waiting for review: %d", n)
	}
	v := must(s.Task(t.Context(), o.ID, next.ID, time.Now()))
	if len(v.Companies) != 1 || len(v.LeftOut()) != 0 {
		t.Fatalf("a new role at a company already pursued is a find, not left out: %+v left out %+v", v.Companies, v.LeftOut())
	}
	must(s.JudgeRole(t.Context(), o.ID, fresh.ID, research.RoleJunked, "", "Ada"))
	if v := verdictFor(t, s, o.ID, roles.ID, north.ID); v.Stage != prospecting.CompanyQualified {
		t.Fatalf("the new role junked, the one pursued still stands: %+v", v)
	}
}

func TestAVerdictThatFollowsRolesIsntSetByHand(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	roles := must(s.AddOffering(t.Context(), o.ID, store.Offering{Name: "Contract roles", HasRoles: true}, "Ada"))
	scout := store.Actor{Name: "agent:scout"}
	task := must(s.CreateTaskFor(t.Context(), o.ID, roles.ID, "", "Find contract roles", "Ada"))
	north := must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Northwind Payments", Task: task.ID}))
	harbour := must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Harbour Analytics", Task: task.ID}))
	junked := must(s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: task.ID,
		Title: "Platform engineer (contract)", SourceURL: "https://northwind.example/jobs/2"}))
	must(s.JudgeRole(t.Context(), o.ID, junked.ID, research.RoleJunked, "Inside IR35", "Ada"))

	var refused store.Conflict
	if err := s.JudgeCompany(t.Context(), o.ID, roles.ID, north.ID, prospecting.CompanyQualified, "", "", "Ada"); !errors.As(err, &refused) {
		t.Fatalf("qualifying by hand a company whose roles decide: %v", err)
	}
	// The same role on a job board is still the junked one.
	_, err := s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Northwind Payments", Task: task.ID,
		Title: "platform  engineer (Contract)", SourceURL: "https://jobs.example/northwind/123?utm_source=feed"})
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "Inside IR35") {
		t.Fatalf("a junked role found on another page should still be refused: %v", err)
	}

	// Ruled out by a person, with no roles yet: an agent's new role doesn't undo that.
	if err := s.JudgeCompany(t.Context(), o.ID, roles.ID, harbour.ID, prospecting.CompanyRejected, "", "Never again", "Ada"); err != nil {
		t.Fatal(err)
	}
	_, err = s.AgentAddRole(t.Context(), o.ID, scout, research.AddRoleIn{Company: "Harbour Analytics", Task: task.ID,
		Title: "Data platform engineer", SourceURL: "https://harbour.example/jobs/1"})
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "Never again") {
		t.Fatalf("a role at a company a person rejected: %v", err)
	}
	if v := verdictFor(t, s, o.ID, roles.ID, harbour.ID); v.Stage != prospecting.CompanyRejected || v.Reason != "Never again" {
		t.Fatalf("a person's rejection was undone: %+v", v)
	}
}
