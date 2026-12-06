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
