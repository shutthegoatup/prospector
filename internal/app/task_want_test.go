package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/prospecting"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/store"
)

// Find asks for about so many companies: the searches list shows how far it has got
// and how many wait for review, and agents are told the number.
func TestASearchAsksForAboutSoManyCompanies(t *testing.T) {
	t.Parallel()
	s, o, srv, ada := signedIn(t)
	for _, want := range []int{-1, 501} {
		if code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/tasks", "application/json",
			map[string]any{"title": "", "brief": "Yacht builders.", "want": want}); code != http.StatusBadRequest {
			t.Errorf("asking for %d companies: %d %s", want, code, body)
		}
	}
	code, body := call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/tasks", "application/json",
		map[string]any{"title": "", "brief": "Yacht builders with a configurator.", "want": 3})
	var made api.TaskStarted
	if code != http.StatusCreated || json.Unmarshal([]byte(body), &made) != nil || made.Want != 3 {
		t.Fatalf("asking for about 3: %d %s", code, body)
	}

	scout := store.Actor{Name: "agent:scout", KeyID: 1}
	must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Larkmoor Yachts", Domain: "larkmoor.example", Task: made.Id}))
	kept := must(s.AgentAddCompany(t.Context(), o.ID, scout, research.AddCompanyIn{Name: "Halvard Marine", Domain: "halvard.example", Task: made.Id}))
	if err := s.SetCompanyStage(t.Context(), o.ID, kept.ID, prospecting.CompanyQualified, "A", "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}

	_, list := call(t, ada, "GET", srv.URL+"/o/alpha/api/v1/tasks", "", nil)
	var tasks api.ListTasks200JSONResponse
	if err := json.Unmarshal([]byte(list), &tasks.Body); err != nil || len(tasks.Body.Items) != 1 {
		t.Fatalf("the searches: %v %s", err, list)
	}
	got := tasks.Body.Items[0]
	if got.Want != 3 || got.Found.Companies != 2 || got.ToReview != 1 {
		t.Errorf("the search should be 2 of about 3, 1 to review: %s", list)
	}

	brief := must(s.AgentTask(t.Context(), o.ID, scout, made.Id, paging.Page{}))
	if brief.Want != 3 || brief.Review != 1 {
		t.Errorf("an agent should be told the number and what waits: want %d, to review %d", brief.Want, brief.Review)
	}

	// Without a number, a search gives agents none.
	code, body = call(t, ada, "POST", srv.URL+"/o/alpha/api/v1/tasks", "application/json", map[string]any{"title": "", "brief": "Caravan makers."})
	var plain api.TaskStarted
	if code != http.StatusCreated || json.Unmarshal([]byte(body), &plain) != nil || plain.Want != 0 {
		t.Fatalf("a search with no number: %d %s", code, body)
	}
	if out, _ := json.Marshal(must(s.AgentTask(t.Context(), o.ID, scout, plain.Id, paging.Page{})).TaskBrief); strings.Contains(string(out), `"want"`) {
		t.Errorf("an agent is given a number nobody asked for: %s", out)
	}
}
