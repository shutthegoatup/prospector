// Package tracing sends traces over OpenTelemetry when the environment asks for them,
// and keeps tokens, query strings and people's addresses out of what it sends.
package tracing

import (
	"context"
	"net/http"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
	gormtracing "gorm.io/plugin/opentelemetry/tracing"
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
	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES, read last, win over these.
	res, err := resource.New(ctx, resource.WithAttributes(attribute.String("service.name", "prospector"),
		attribute.String("service.version", version)), resource.WithTelemetrySDK(), resource.WithFromEnv())
	if err != nil {
		return nil, err
	}
	tp := newProvider(sdktrace.WithBatcher(Redacting(exp)), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return tp.Shutdown, nil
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
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && !strings.HasPrefix(r.URL.Path, "/assets/")
		}))
}

// Round starts the span of one go of a background worker's loop, so what it queries
// and calls is traced together under it. The caller ends the span.
func Round(ctx context.Context, name string) (context.Context, trace.Span) {
	return otel.Tracer("github.com/shutthegoatup/prospector").Start(ctx, name)
}

// Gorm traces each query as a child of the span in its ctx, with its text and none of
// the values bound to it, which may be someone's address or a secret. A nil tp is the
// global provider.
func Gorm(tp trace.TracerProvider) gorm.Plugin {
	opts := []gormtracing.Option{gormtracing.WithoutQueryVariables(), gormtracing.WithoutMetrics()}
	if tp != nil {
		opts = append(opts, gormtracing.WithTracerProvider(tp))
	}
	return gormtracing.NewPlugin(opts...)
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
