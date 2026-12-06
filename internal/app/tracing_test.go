package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/shutthegoatup/prospector/internal/tracing"
)

func spanRecorder() (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	exp := tracetest.NewInMemoryExporter()
	return sdktrace.NewTracerProvider(sdktrace.WithSyncer(tracing.Redacting(exp))), exp
}

func TestTracesNameTheRouteAndCarryNoTokenQueryOrBoundValue(t *testing.T) {
	t.Parallel()
	s := tempStore(t)
	tp, exp := spanRecorder()
	if err := s.DB.Use(tracing.Gorm(tp)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(s, Config{Tracer: tp}).Routes())
	defer srv.Close()

	for _, path := range []string{"/c/tok-SECRET-123?x=query-SECRET", "/o/acme/api/v1/companies?q=query-SECRET"} {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if _, err := s.OrgBySlug("bound-SECRET"); err == nil {
		t.Fatal("found an organisation nobody added")
	}
	if err := tp.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}

	names, queries := map[string]bool{}, 0
	for _, sp := range exp.GetSpans() {
		names[sp.Name] = true
		all := fmt.Sprintf("%s %v %v %v %v", sp.Name, sp.Attributes, sp.Events, sp.Links, sp.Status)
		for _, secret := range []string{"tok-SECRET", "query-SECRET", "bound-SECRET"} {
			if strings.Contains(all, secret) {
				t.Errorf("%q is in a span: %s", secret, all)
			}
		}
		for _, kv := range sp.Attributes {
			if kv.Key == "db.query.text" || kv.Key == "db.statement" {
				queries++
			}
		}
	}
	if !names["GET /c/{token}"] || !names["GET /o/{org}/api/v1/companies"] {
		t.Errorf("the requests' spans aren't named by their routes: %v", names)
	}
	if queries == 0 {
		t.Error("no query was traced")
	}
}
