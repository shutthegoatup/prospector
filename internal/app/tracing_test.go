package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shutthegoatup/prospector/internal/tracing"
)

func spanRecorder() (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	exp := tracetest.NewInMemoryExporter()
	return sdktrace.NewTracerProvider(sdktrace.WithSyncer(tracing.Redacting(exp))), exp
}

func TestARequestsSpanIsNamedByItsRouteAndCarriesNoTokenOrQuery(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	tp, exp := spanRecorder()
	srv := httptest.NewServer(New(s, Config{Tracer: tp}).Routes())
	defer srv.Close()

	for _, path := range []string{"/c/tok-SECRET-123?x=query-SECRET", "/o/acme/api/v1/companies?q=query-SECRET"} {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	// A change's request is handed on as a copy, so it is named the same way.
	res, err := http.PostForm(srv.URL+"/u/tok-SECRET-456", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if err := tp.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}

	names := map[string]bool{}
	for _, sp := range exp.GetSpans() {
		names[sp.Name] = true
		all := fmt.Sprintf("%s %v %v %v %v", sp.Name, sp.Attributes, sp.Events, sp.Links, sp.Status)
		for _, secret := range []string{"tok-SECRET", "query-SECRET"} {
			if strings.Contains(all, secret) {
				t.Errorf("%q is in a span: %s", secret, all)
			}
		}
	}
	if !names["GET /c/{token}"] || !names["GET /o/{org}/api/v1/companies"] || !names["POST /u/{token}"] {
		t.Errorf("the requests' spans aren't named by their routes: %v", names)
	}
}

func TestARequestsQueriesAreChildrenOfItsSpanAndHoldNoBoundValues(t *testing.T) {
	t.Parallel()
	tp, exp := spanRecorder()
	// Queries outside a span, as the setting up here is, aren't traced.
	s := tracedStore(t, tp)
	o := mustOrg(t, s, "acme")
	key := keySecret(s.CreateKey(t.Context(), o.ID, "reader", []string{"read"}, "Ada Lovelace"))
	srv := httptest.NewServer(New(s, Config{Tracer: tp}).Routes())
	defer srv.Close()

	// The search's words are bound to its query, as it gives them: lower case.
	if code, body := asKey(t, http.MethodGet, srv.URL+"/o/acme/api/v1/companies?q=bound-secret", key, nil); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if err := tp.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}

	spans := exp.GetSpans()
	var queries []tracetest.SpanStub
	for _, sp := range spans {
		if sp.SpanKind == trace.SpanKindClient {
			queries = append(queries, sp)
		}
	}
	if len(queries) == 0 {
		t.Fatalf("no query was traced: %+v", spans)
	}
	for _, q := range queries {
		if !underARequest(spans, q) {
			t.Errorf("the query %q isn't under the request", queryText(q))
		}
		if all := fmt.Sprintf("%s %v %v", q.Name, q.Attributes, q.Status); strings.Contains(all, "bound-secret") {
			t.Errorf("a value bound to the query is in its span: %s", all)
		}
	}
}

func TestAnAgentsToolCallIsTracedWithItsQueries(t *testing.T) {
	t.Parallel()
	tp, exp := spanRecorder()
	// Queries outside a span, as the setting up here is, aren't traced.
	s := tracedStore(t, tp)
	o := mustOrg(t, s, "alpha")
	key := keySecret(s.CreateKey(t.Context(), o.ID, "claude", []string{"read"}, "Ada Lovelace"))
	srv := httptest.NewServer(New(s, Config{Tracer: tp}).Routes())
	// Before the session's own cleanup, which closes its stream, so this runs after it.
	t.Cleanup(srv.Close)

	session := mcpSession(t, srv.URL, key)
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": "harbour"}}); err != nil {
		t.Fatal(err)
	}
	if err := tp.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}

	// A call on the session is run under the session's ctx, not the POST that carried
	// it, so it has a span of its own.
	spans := exp.GetSpans()
	searched := false
	for _, sp := range spans {
		if sp.SpanKind != trace.SpanKindClient || !strings.Contains(queryText(sp), "companies") {
			continue
		}
		searched = true
		if call, ok := requestOf(spans, sp); !ok || call.Name != "tools/call search" {
			t.Errorf("the search tool's query isn't under its call: %q", call.Name)
		}
	}
	if !searched {
		t.Error("the search tool's query wasn't traced")
	}
}

func queryText(sp tracetest.SpanStub) string {
	for _, kv := range sp.Attributes {
		if kv.Key == "db.query.text" {
			return kv.Value.AsString()
		}
	}
	return ""
}

func underARequest(spans []tracetest.SpanStub, sp tracetest.SpanStub) bool {
	_, ok := requestOf(spans, sp)
	return ok
}

// requestOf is the request or call sp descends from. A query's span may sit under
// another of the driver's, as an execution under its statement's.
func requestOf(spans []tracetest.SpanStub, sp tracetest.SpanStub) (tracetest.SpanStub, bool) {
	byID := map[trace.SpanID]tracetest.SpanStub{}
	for _, one := range spans {
		byID[one.SpanContext.SpanID()] = one
	}
	for sp.Parent.IsValid() {
		parent, ok := byID[sp.Parent.SpanID()]
		if !ok || parent.SpanContext.TraceID() != sp.SpanContext.TraceID() {
			return tracetest.SpanStub{}, false
		}
		if parent.SpanKind == trace.SpanKindServer {
			return parent, true
		}
		sp = parent
	}
	return tracetest.SpanStub{}, false
}

// TestAFailedQuerySpanSaysNothingOfWhatItWasGiven: Postgres quotes a value it couldn't
// read, and names the key a duplicate had, in what it says back.
func TestAFailedQuerySpanSaysNothingOfWhatItWasGiven(t *testing.T) {
	t.Parallel()
	tp, exp := spanRecorder()
	s := tracedStore(t, tp)
	ctx, span := tp.Tracer("test").Start(t.Context(), "work")
	if err := s.DB.WithContext(ctx).Exec("select ?::bigint", "unreadable-SECRET").Error; err == nil || !strings.Contains(err.Error(), "unreadable-SECRET") {
		t.Fatalf("Postgres didn't quote the value, so this test shows nothing: %v", err)
	}
	for range 2 {
		_ = s.DB.WithContext(ctx).Exec("insert into orgs (slug, name) values (?, 'Dup')", "duplicate-SECRET").Error
	}
	span.End()

	failed := 0
	for _, sp := range exp.GetSpans() {
		if sp.SpanKind != trace.SpanKindClient {
			continue
		}
		if sp.Status.Code == codes.Error {
			failed++
		}
		all := fmt.Sprintf("%s %v %v %v", sp.Name, sp.Attributes, sp.Events, sp.Status)
		for _, secret := range []string{"unreadable-SECRET", "duplicate-SECRET"} {
			if strings.Contains(all, secret) {
				t.Errorf("%q is in a failed query's span: %s", secret, all)
			}
		}
	}
	if failed < 2 {
		t.Errorf("the failed queries' spans don't say they failed: %+v", exp.GetSpans())
	}
}

func TestAChangeIsMadeThoughItsCallerHasGone(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	key := keySecret(s.CreateKey(t.Context(), o.ID, "scout", []string{"read", "research:write"}, "Ada Lovelace"))
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(gone, http.MethodPost, "/o/alpha/api/v1/companies", strings.NewReader(`{"name": "Larkmoor Yachts", "domain": "larkmoor.example"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	New(s, Config{}).Routes().ServeHTTP(w, req)
	if w.Code != http.StatusCreated && w.Code != http.StatusOK {
		t.Fatalf("a change whose caller went away wasn't made: %d %s", w.Code, w.Body)
	}
}

func TestAChangeFinishesOnceBegunAndAReadStopsWithItsCaller(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		method, path string
		finished     bool
	}{
		{http.MethodGet, "/o/acme/api/v1/companies", false},
		{http.MethodHead, "/o/acme/api/v1/companies", false},
		{http.MethodPost, "/o/acme/api/v1/companies", true},
		{http.MethodPatch, "/o/acme/api/v1/companies/1", true},
		{http.MethodDelete, "/o/acme/api/v1/companies/1", true},
		{http.MethodPost, "/hooks/postmark", true},
		{http.MethodGet, "/login/callback", true},
		{http.MethodPost, "/o/acme/mcp", false},
	} {
		if got := finishedOnceBegun(httptest.NewRequest(c.method, c.path, nil)); got != c.finished {
			t.Errorf("%s %s: finished once begun is %v", c.method, c.path, got)
		}
	}
}
