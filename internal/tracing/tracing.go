// Package tracing sends traces over OpenTelemetry when the environment asks for them,
// and keeps tokens, query strings and people's addresses out of what it sends.
package tracing

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Enabled is whether the standard OTEL_ variables ask for traces: an exporter other
// than none, or an OTLP endpoint. Off, nothing is instrumented at all.
func Enabled() bool {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return false
	}
	if e := os.Getenv("OTEL_TRACES_EXPORTER"); e != "" {
		return e != "none"
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// Start sets the global tracer provider going when Enabled, exporting as the OTEL_
// variables say. Shutdown flushes what is still queued.
func Start(ctx context.Context, version string) (shutdown func(context.Context) error, err error) {
	if !Enabled() {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := autoexport.NewSpanExporter(ctx)
	if err != nil {
		return nil, err
	}
	res, err := describe(ctx, version)
	if err != nil {
		return nil, err
	}
	tp := newProvider(sdktrace.WithBatcher(Redacting(exp)), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return tp.Shutdown, nil
}

// describe is what each span says of the process that sent it. OTEL_SERVICE_NAME and
// OTEL_RESOURCE_ATTRIBUTES, read last, win over these.
func describe(ctx context.Context, version string) (*resource.Resource, error) {
	return resource.New(ctx, resource.WithAttributes(attribute.String("service.name", "prospector"),
		attribute.String("service.version", version), attribute.Float64(sampleRatioKey, sampleRatio())),
		resource.WithTelemetrySDK(), resource.WithFromEnv())
}

// sampleRatioKey names the share of traces kept, as Tempo's span metrics read it
// (span_multiplier_key), so the requests they count are all of them, not that share.
const sampleRatioKey = "X-SampleRatio"

// sampleRatio is the share of traces OTEL_TRACES_SAMPLER keeps: its argument for a ratio
// sampler, as the SDK reads it, else all of them. Every request is a root of its own, as
// Handler doesn't take a caller's trace as its parent.
func sampleRatio() float64 {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER"))) {
	case "traceidratio", "parentbased_traceidratio":
		if r, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER_ARG")), 64); err == nil && r > 0 && r <= 1 {
			return r
		}
	}
	return 1
}

// newProvider reads OTEL_TRACES_SAMPLER and its argument, as the SDK does by default.
func newProvider(opts ...sdktrace.TracerProviderOption) *sdktrace.TracerProvider {
	return sdktrace.NewTracerProvider(opts...)
}

// Provider is the global tracer provider when tracing is on, else nil.
func Provider() trace.TracerProvider {
	if !Enabled() {
		return nil
	}
	return otel.GetTracerProvider()
}

// Handler traces each request to h through tp, named by the route it matched; nil tp
// leaves h as it is. A caller's trace context is a link, not a parent: anyone can send one.
func Handler(h http.Handler, tp trace.TracerProvider) http.Handler {
	if tp == nil {
		return h
	}
	return otelhttp.NewHandler(h, "prospector", otelhttp.WithTracerProvider(tp), otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return true }),
		otelhttp.WithRouteTracking(),
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && !strings.HasPrefix(r.URL.Path, "/assets/")
		}))
}

// Routed names a request's span by the route mux matches. It goes directly around the
// mux, since the handlers between it and Handler hand on copies of the request.
func Routed(mux http.Handler) http.Handler { return otelhttp.RouteMiddleware(mux) }

// Round starts the span of one go of a background worker's loop, so what it queries
// and calls is traced together under it. The caller ends the span.
func Round(ctx context.Context, name string) (context.Context, trace.Span) {
	return otel.Tracer("github.com/shutthegoatup/prospector").Start(ctx, name)
}

// Call starts the span of a call that arrives on a session rather than as an HTTP
// request of its own, as an agent's MCP tool call does: its ctx is the session's, under
// whatever request opened it, so the call is a trace of its own. A nil tp is the global
// provider.
func Call(ctx context.Context, tp trace.TracerProvider, name string) (context.Context, trace.Span) {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	return tp.Tracer("github.com/shutthegoatup/prospector").Start(ctx, name, trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindServer))
}

// Postgres traces each query as a child of the span in its ctx, with its text and none
// of the values bound to it (otelpgx leaves them out unless asked), which may be
// someone's address or a secret. A query with no span in its ctx isn't traced.
func Postgres(tp trace.TracerProvider) pgx.QueryTracer {
	return otelpgx.NewTracer(otelpgx.WithTracerProvider(tp), otelpgx.WithMeterProvider(noop.NewMeterProvider()),
		otelpgx.WithDisableConnectionDetailsInAttributes())
}

// Outbound traces the calls rt makes, when tracing is on. It sends no trace context:
// the other end is somebody else's.
func Outbound(rt http.RoundTripper) http.RoundTripper {
	if !Enabled() {
		return rt
	}
	return outbound(rt, otel.GetTracerProvider())
}

func outbound(rt http.RoundTripper, tp trace.TracerProvider) http.RoundTripper {
	return otelhttp.NewTransport(rt, otelhttp.WithTracerProvider(tp), otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator()))
}
