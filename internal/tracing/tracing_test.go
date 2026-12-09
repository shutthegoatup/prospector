package tracing

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recorder is a provider whose spans go through Redacting, as Start's do.
func recorder() (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	exp := tracetest.NewInMemoryExporter()
	return newProvider(sdktrace.WithSyncer(Redacting(exp))), exp
}

// everything is all a span would tell whoever reads the traces.
func everything(s tracetest.SpanStub) string {
	return fmt.Sprintf("%s %v %v %v %v", s.Name, s.Attributes, s.Events, s.Links, s.Status)
}

func TestAServerSpanIsNamedByItsRouteAndHoldsNoTokenQueryOrAddress(t *testing.T) {
	t.Parallel()
	tp, exp := recorder()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /c/{token}", func(http.ResponseWriter, *http.Request) {})
	srv := httptest.NewServer(Handler(mux, tp))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/c/tok-SECRET-123?x=query-SECRET", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if err := tp.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}

	spans := exp.GetSpans()
	if len(spans) != 1 || spans[0].Name != "GET /c/{token}" {
		t.Fatalf("spans: %+v", spans)
	}
	if spans[0].Parent.IsValid() {
		t.Error("a caller's trace context became the span's parent, not a link")
	}
	for _, secret := range []string{"tok-SECRET", "query-SECRET", "203.0.113.9"} {
		if all := everything(spans[0]); strings.Contains(all, secret) {
			t.Errorf("%q is in the span: %s", secret, all)
		}
	}
}

// Serial: it sets the global propagator, as Start does, which would otherwise send the
// trace context along.
func TestAnOutboundCallSendsNoTraceContextAndRecordsNoPathOrQuery(t *testing.T) {
	was := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() { otel.SetTextMapPropagator(was) })
	tp, exp := recorder()
	var got http.Header
	vendor := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer vendor.Close()
	client := &http.Client{Transport: outbound(http.DefaultTransport, tp)}

	ctx, parent := tp.Tracer("test").Start(context.Background(), "parent")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, vendor.URL+"/hooks/path-SECRET?api_key=key-SECRET", nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	// A call that fails quotes its URL in the error the span records.
	vendor.Close()
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, vendor.URL+"/hooks/path-SECRET?api_key=key-SECRET", nil)
	if _, err := client.Do(req); err == nil || !strings.Contains(err.Error(), "key-SECRET") {
		t.Fatalf("the failed call's error doesn't quote its URL, so this test shows nothing: %v", err)
	}
	parent.End()

	for _, h := range []string{"Traceparent", "Tracestate", "Baggage"} {
		if got.Get(h) != "" {
			t.Errorf("the vendor was sent %s: %q", h, got.Get(h))
		}
	}
	spans := exp.GetSpans()
	if len(spans) != 3 {
		t.Fatalf("spans: %+v", spans)
	}
	for _, s := range spans {
		for _, secret := range []string{"path-SECRET", "key-SECRET"} {
			if all := everything(s); strings.Contains(all, secret) {
				t.Errorf("%q is in a span: %s", secret, all)
			}
		}
		for _, kv := range s.Attributes {
			if kv.Key == "url.full" && kv.Value.AsString() != vendor.URL {
				t.Errorf("url.full is %q, not the vendor's address alone", kv.Value.AsString())
			}
		}
	}
}

// Serial: it sets the environment.
func TestTracingIsOnOnlyWhenTheEnvironmentAsks(t *testing.T) {
	for _, c := range []struct {
		env map[string]string
		on  bool
	}{
		{map[string]string{}, false},
		{map[string]string{"OTEL_TRACES_EXPORTER": "none", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector.example:4318"}, false},
		{map[string]string{"OTEL_TRACES_EXPORTER": "console"}, true},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector.example:4318"}, true},
		{map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://collector.example:4318/v1/traces"}, true},
		{map[string]string{"OTEL_SDK_DISABLED": "true", "OTEL_TRACES_EXPORTER": "console"}, false},
	} {
		for _, k := range []string{"OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_SDK_DISABLED"} {
			t.Setenv(k, c.env[k])
		}
		if Enabled() != c.on {
			t.Errorf("%v: on is %v", c.env, Enabled())
		}
		if (Provider() != nil) != c.on || (Outbound(http.DefaultTransport) != http.DefaultTransport) != c.on {
			t.Errorf("%v: the provider or the outbound wrapper disagree with Enabled", c.env)
		}
	}
	// Off, the handler and transport are what they were.
	t.Setenv("OTEL_TRACES_EXPORTER", "")
	h := http.NotFoundHandler()
	if fmt.Sprint(Handler(h, nil)) != fmt.Sprint(h) {
		t.Error("a nil provider wrapped the handler")
	}
}

// Serial: it sets the environment.
func TestTheShareOfTracesKeptIsTheSamplersOwn(t *testing.T) {
	for _, c := range []struct {
		sampler, arg string
		ratio        float64
	}{
		{"", "", 1},
		{"parentbased_always_on", "", 1},
		{"parentbased_traceidratio", "0.1", 0.1},
		{"traceidratio", "0.25", 0.25},
		// As the SDK reads them: an argument it can't take keeps every trace.
		{"parentbased_traceidratio", "a tenth", 1},
		{"parentbased_traceidratio", "2", 1},
		{"always_on", "0.1", 1},
		{" ParentBased_TraceIDRatio ", " 0.5 ", 0.5},
	} {
		t.Setenv("OTEL_TRACES_SAMPLER", c.sampler)
		t.Setenv("OTEL_TRACES_SAMPLER_ARG", c.arg)
		if got := sampleRatio(); got != c.ratio {
			t.Errorf("%s %q: %v, want %v", c.sampler, c.arg, got, c.ratio)
		}
	}
	// Tempo reads the ratio only as a float.
	res, err := describe(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := res.Set().Value(sampleRatioKey); !ok || v.Type() != attribute.FLOAT64 || v.AsFloat64() != 0.5 {
		t.Errorf("the resource's %s is %v", sampleRatioKey, v)
	}
}

// Serial: it sets the global provider, as Start does.
func TestAWorkersRoundGathersWhatItDoes(t *testing.T) {
	was := otel.GetTracerProvider()
	tp, exp := recorder()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(was) })

	round, span := Round(t.Context(), "campaign mail")
	_, query := tp.Tracer("test").Start(round, "select campaigns")
	query.End()
	span.End()

	spans := exp.GetSpans()
	if len(spans) != 2 || spans[1].Name != "campaign mail" || spans[0].Parent.SpanID() != spans[1].SpanContext.SpanID() {
		t.Fatalf("the round's query isn't its child: %+v", spans)
	}
}

func TestACallMadeForARequestIsAChildOfItsSpan(t *testing.T) {
	t.Parallel()
	tp, exp := recorder()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer other.Close()
	client := &http.Client{Transport: outbound(http.DefaultTransport, tp)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /work", func(_ http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, other.URL, nil)
		if res, err := client.Do(req); err == nil {
			res.Body.Close()
		}
	})
	srv := httptest.NewServer(Handler(mux, tp))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/work")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	byKind := map[string]tracetest.SpanStub{}
	for _, s := range exp.GetSpans() {
		byKind[s.SpanKind.String()] = s
	}
	server, call := byKind["server"], byKind["client"]
	if !call.SpanContext.IsValid() || call.Parent.SpanID() != server.SpanContext.SpanID() || call.SpanContext.TraceID() != server.SpanContext.TraceID() {
		t.Fatalf("the call isn't the request's child: server %v, call parent %v", server.SpanContext, call.Parent)
	}
}
