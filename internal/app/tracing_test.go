package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	if !names["GET /c/{token}"] || !names["GET /o/{org}/api/v1/companies"] {
		t.Errorf("the requests' spans aren't named by their routes: %v", names)
	}
}

func TestARequestsQueriesAreChildrenOfItsSpanAndHoldNoBoundValues(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "acme")
	key := keySecret(s.CreateKey(t.Context(), o.ID, "reader", []string{"read"}, "Ada Lovelace"))
	tp, exp := spanRecorder()
	if err := s.DB.Use(tracing.Gorm(tp)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(s, Config{Tracer: tp}).Routes())
	defer srv.Close()

	// The search's words are bound to its query, as it gives them: lower case.
	if code, body := asKey(t, http.MethodGet, srv.URL+"/o/acme/api/v1/companies?q=bound-secret", key, nil); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if err := tp.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}

	var server tracetest.SpanStub
	var queries []tracetest.SpanStub
	for _, sp := range exp.GetSpans() {
		switch sp.SpanKind { //nolint:exhaustive // Only the request and its queries are made here.
		case trace.SpanKindServer:
			server = sp
		case trace.SpanKindClient:
			queries = append(queries, sp)
		}
	}
	if len(queries) == 0 {
		t.Fatalf("no query was traced: %+v", exp.GetSpans())
	}
	for _, q := range queries {
		if q.Parent.SpanID() != server.SpanContext.SpanID() || q.SpanContext.TraceID() != server.SpanContext.TraceID() {
			t.Errorf("the query %q isn't the request's child", q.Name)
		}
		if all := fmt.Sprintf("%s %v %v", q.Name, q.Attributes, q.Status); strings.Contains(all, "bound-secret") {
			t.Errorf("a value bound to the query is in its span: %s", all)
		}
	}
}

func TestAnAgentsToolCallsAreTracedUnderItsRequests(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	o := mustOrg(t, s, "alpha")
	key := keySecret(s.CreateKey(t.Context(), o.ID, "claude", []string{"read"}, "Ada Lovelace"))
	tp, exp := spanRecorder()
	if err := s.DB.Use(tracing.Gorm(tp)); err != nil {
		t.Fatal(err)
	}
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

	server := map[trace.SpanID]bool{}
	for _, sp := range exp.GetSpans() {
		if sp.SpanKind == trace.SpanKindServer {
			server[sp.SpanContext.SpanID()] = true
		}
	}
	searched := false
	for _, sp := range exp.GetSpans() {
		if sp.SpanKind != trace.SpanKindClient {
			continue
		}
		// The session's stream is a request still open, so its span isn't recorded yet:
		// its queries have a parent all the same.
		if !sp.Parent.IsValid() {
			t.Errorf("the query %q is a trace of its own", sp.Name)
		}
		if sp.Name == "select companies" {
			searched = true
			if !server[sp.Parent.SpanID()] {
				t.Error("the search tool's query isn't the child of the request that called it")
			}
		}
	}
	if !searched {
		t.Error("the search tool's query wasn't traced")
	}
}
