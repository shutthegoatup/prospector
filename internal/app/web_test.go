package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/agents"
)

// fakeWeb is a SearXNG instance and the pages its results point to.
type fakeWeb struct {
	srv     *httptest.Server
	queries []string
	// search answers a search; nil is the results below.
	search func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeWeb(t *testing.T, trusting *fakeEndpoint) *fakeWeb {
	t.Helper()
	f := &fakeWeb{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /search", func(w http.ResponseWriter, r *http.Request) {
		f.queries = append(f.queries, r.URL.RawQuery)
		if f.search != nil && f.search(w, r) {
			return
		}
		if r.URL.Query().Get("format") != "json" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"query":%q,"results":[{"url":"%s/larkmoor","title":"Larkmoor Yachts – build your boat","content":"Configure a day cruiser online.","engine":"duckduckgo"},`+
			`{"url":"%s/other","title":"Another yard","content":"","engine":"bing"}]}`, r.URL.Query().Get("q"), f.srv.URL, f.srv.URL)
	})
	mux.HandleFunc("GET /larkmoor", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/larkmoor/build", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /larkmoor/build", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Build your Larkmoor</title><style>body{color:red}</style>
<script>ignore("this")</script></head><body><header><a href="/">Home</a></header>
<h1>Day cruiser configurator</h1><p>Choose a hull, an engine   and a colour.</p><p>Larkmoor employs 40 people in Lymington.</p>
<a href="/contact#team">Contact the team</a><noscript>Turn on scripts</noscript></body></html>`)
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	if trusting != nil {
		trusting.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs.AddCert(f.srv.Certificate())
	}
	return f
}

func TestAnAgentSearchesAndReadsTheWebWithNoPaidService(t *testing.T) {
	t.Parallel()
	fake := newFakeEndpoint(t)
	web := newFakeWeb(t, fake)
	r := newRunSetup(t, fake)
	r.a.runs.PageClient = fake.srv.Client()
	c := must(r.s.AgentByID(t.Context(), r.o.ID, r.agent))
	saved := must(r.a.runs.SaveAgent(context.Background(), r.o.ID, agents.AgentSettingsIn{ID: c.ID, Name: c.Name, BaseURL: c.BaseURL, Model: c.Model,
		SearchURL: web.srv.URL}, "Ada Lovelace"))
	if saved.SearchURL != web.srv.URL || saved.Problem != "" {
		t.Fatalf("an agent given a SearXNG instance, with no tool server: %+v", saved)
	}

	page := web.srv.URL + "/larkmoor/build"
	fake.chat = func(n int, body map[string]any) (int, string) {
		switch n {
		case 0:
			return 200, chatTools("web_search", `{"query":"yacht configurator"}`)
		case 1:
			return 200, chatTools("fetch_page", fmt.Sprintf(`{"url":%q}`, web.srv.URL+"/larkmoor"))
		case 2:
			return 200, chatTools(
				"add_company", fmt.Sprintf(`{"name":"Larkmoor Yachts","facts":[{"field":"size","value":"40 staff","source_url":%q}]}`, page),
				"add_fact", `{"company":"Larkmoor Yachts","field":"hq","value":"Lymington","source_url":"https://made-up.example/about"}`)
		}
		return 200, chatTools("finish_request", fmt.Sprintf(`{"request":%d}`, r.brief))
	}
	run := r.finished(t, must(r.a.runs.StartRun(t.Context(), r.o.ID, r.task.ID, r.agent, "Ada Lovelace")).ID)
	if run.Status != agents.RunFinished || run.Added != 1 {
		t.Fatalf("a run on free search: %+v", run)
	}
	facts := must(r.s.Facts(t.Context(), r.o.ID, must(r.s.CompanyRef(t.Context(), r.o.ID, "Larkmoor Yachts")).ID))
	if len(facts) != 1 || facts[0].SourceURL != page {
		t.Fatalf("only the fact from the page the agent read should be stored: %+v", facts)
	}
	fake.mu.Lock()
	first := fmt.Sprint(fake.bodies[0]["tools"])
	fake.mu.Unlock()
	if !strings.Contains(first, "web_search") || !strings.Contains(first, "fetch_page") {
		t.Fatalf("the model should be offered both web tools: %s", first)
	}
}

func TestASearchThatDoesntAnswerIsReportedOnSave(t *testing.T) {
	t.Parallel()
	fake := newFakeEndpoint(t)
	web := newFakeWeb(t, fake)
	r := newRunSetup(t, fake)
	c := must(r.s.AgentByID(t.Context(), r.o.ID, r.agent))
	web.search = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(http.StatusForbidden); return true }
	saved := must(r.a.runs.SaveAgent(context.Background(), r.o.ID, agents.AgentSettingsIn{ID: c.ID, Name: c.Name, BaseURL: c.BaseURL, Model: c.Model,
		SearchURL: web.srv.URL}, "Ada Lovelace"))
	if !strings.Contains(saved.Problem, "Search:") || !strings.Contains(saved.Problem, "search.formats") || saved.SearchURL != web.srv.URL {
		t.Fatalf("a search that won't answer in JSON should be saved and reported: %+v", saved)
	}
	if _, err := r.a.runs.SaveAgent(context.Background(), r.o.ID, agents.AgentSettingsIn{ID: c.ID, Name: c.Name, BaseURL: c.BaseURL, Model: c.Model,
		SearchURL: "ftp://searx.example"}, "Ada Lovelace"); err == nil {
		t.Fatal("a search address that isn't https was taken")
	}
}
