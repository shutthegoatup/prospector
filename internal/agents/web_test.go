package agents

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shutthegoatup/prospector/internal/store"
)

// fakeWeb is a SearXNG instance and the pages its results point to.
type fakeWeb struct {
	srv     *httptest.Server
	queries []string
	// search answers a search; nil is the results below.
	search func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeWeb(t *testing.T) *fakeWeb {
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
	mux.HandleFunc("GET /busy", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	mux.HandleFunc("GET /latin1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		w.Write([]byte("<html><body><p>Caf\xe9 Alo\xefs, Z\xfcrich</p><svg class=\"i\"/><p>after the icon</p></body></html>"))
	})
	mux.HandleFunc("GET /brochure.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write([]byte("%PDF-1.7"))
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func TestWebSearchAsksSearXNGForJSON(t *testing.T) {
	t.Parallel()
	web := newFakeWeb(t)
	a := &Runner{Client: web.srv.Client()}
	got, err := a.webSearch(context.Background(), web.srv.URL+"/", "yacht configurator", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "1. Larkmoor Yachts – build your boat\n   "+web.srv.URL+"/larkmoor\n   Configure a day cruiser online.") || !strings.Contains(got, "2. Another yard") {
		t.Fatalf("search results as the model reads them:\n%s", got)
	}
	if q := web.queries[0]; !strings.Contains(q, "format=json") || !strings.Contains(q, "pageno=2") || !strings.Contains(q, "q=yacht+configurator") {
		t.Fatalf("what SearXNG was asked: %s", q)
	}

	web.search = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(http.StatusForbidden); return true }
	if _, err := a.webSearch(context.Background(), web.srv.URL, "x", 0); err == nil || !strings.Contains(err.Error(), "search.formats") {
		t.Fatalf("an instance without JSON should say how to turn it on: %v", err)
	}
	web.search = func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	}
	if _, err := a.webSearch(context.Background(), web.srv.URL, "x", 0); err == nil || !strings.Contains(err.Error(), "Too Many Requests") {
		t.Fatalf("a limited instance should be waited out like any limit: %v", err)
	}

	// A search that finds nothing doesn't repeat the query, which would vouch for an
	// address typed into it.
	web.search = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"results":[]}`))
		return true
	}
	if got, err := a.webSearch(context.Background(), web.srv.URL, "https://made-up.example/about", 0); err != nil || strings.Contains(got, "made-up") {
		t.Fatalf("no results: %q %v", got, err)
	}
}

func TestFetchPageReadsWhatABrowserWouldShow(t *testing.T) {
	web := newFakeWeb(t)
	a := &Runner{PageClient: web.srv.Client()}
	got, err := a.fetchPage(context.Background(), web.srv.URL+"/larkmoor")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Address: " + web.srv.URL + "/larkmoor/build", "Title: Build your Larkmoor", "Day cruiser configurator",
		"Choose a hull, an engine and a colour.", "Larkmoor employs 40 people", "- Contact the team: " + web.srv.URL + "/contact"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the page should have %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"ignore(", "color:red", "Turn on scripts", "#team"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("the page shouldn't have %q:\n%s", unwanted, got)
		}
	}
	if _, err := a.fetchPage(context.Background(), web.srv.URL+"/brochure.pdf"); err == nil || !strings.Contains(err.Error(), "application/pdf") {
		t.Fatalf("a PDF: %v", err)
	}
	for _, bad := range []string{"", "file:///etc/passwd", "ftp://example.com/x", "larkmoor.example"} {
		if _, err := a.fetchPage(context.Background(), bad); err == nil {
			t.Fatalf("%q was fetched", bad)
		}
	}
	// Pages are never read from this machine's network, even where the operator lets
	// owners point endpoints at it: a page can send the model anywhere.
	t.Setenv("PROSPECTOR_AGENT_ALLOW_PRIVATE", "1")
	if _, err := (&Runner{}).fetchPage(context.Background(), "http://127.0.0.1:1/"); err == nil || !strings.Contains(err.Error(), "public address") {
		t.Fatalf("a private address: %v", err)
	}
	// A site limiting robots is an ordinary failure for the model, not a wait for the run.
	if _, err := a.fetchPage(context.Background(), web.srv.URL+"/busy"); err == nil || strings.Contains(err.Error(), "Too Many Requests") {
		t.Fatalf("a busy site: %v", err)
	}
	// What a page is in, it says; the model reads it as text.
	got, err = a.fetchPage(context.Background(), web.srv.URL+"/latin1")
	if err != nil || !strings.Contains(got, "Café Aloïs, Zürich") || !strings.Contains(got, "after the icon") {
		t.Fatalf("a Latin-1 page with a self-closing svg: %v\n%s", err, got)
	}
}

func toolNames(defs []toolDef) string {
	var out []string
	for _, d := range defs {
		out = append(out, d.Function.Name)
	}
	return strings.Join(out, " ")
}

// A tool server's own web_search keeps working for an agent with no SearXNG: the name
// is the built-in one's only when the built-in is what was offered.
func TestAToolServersWebSearchIsntTakenOver(t *testing.T) {
	t.Parallel()
	server := mcp.NewServer(&mcp.Implementation{Name: "gateway", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: webSearchTool, Description: "The gateway's search."},
		func(ctx context.Context, req *mcp.CallToolRequest, in map[string]any) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "1. From the gateway https://found.example/page"}}}, nil, nil
		})
	clientSide, serverSide := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverSide, nil); err != nil {
		t.Fatal(err)
	}
	ext, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	agent := &store.Agent{}
	ts := &turnState{runner: &Runner{}, run: &store.AgentRun{}, agent: agent, ext: ext, seen: map[string]bool{},
		offered: map[string]bool{webSearchTool: true}, builtin: map[string]bool{}}
	for _, d := range webTools(agent) {
		ts.builtin[d.Function.Name] = true
	}
	got, err := ts.call(context.Background(), webSearchTool, `{"query":"yachts"}`)
	if err != nil || !strings.Contains(got, "From the gateway") {
		t.Fatalf("the gateway's web_search: %q %v", got, err)
	}
}

func TestAnAgentWithNoSearchOnlyReadsPages(t *testing.T) {
	t.Parallel()
	if names := toolNames(webTools(&store.Agent{})); names != fetchPageTool {
		t.Fatalf("an agent with no search: %s", names)
	}
}
