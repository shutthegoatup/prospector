package tracing

import (
	"context"
	"regexp"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// dropped are attributes that can hold a token in a path, a key in a query string, or
// whose address a request came from. A server span keeps its route, in its name.
var dropped = map[attribute.Key]bool{
	"url.path": true, "url.query": true, "url.original": true, "http.target": true, "http.url": true,
	"client.address": true, "client.port": true, "network.peer.address": true, "network.peer.port": true,
	"http.client_ip": true, "net.peer.ip": true, "net.sock.peer.addr": true,
}

// pastTheHost is everything in a URL after its scheme and host: a path can carry a
// token (a webhook's, a signer's link) and a query string a key.
var pastTheHost = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s"'?#]+)[^\s"']*`)

func clean(s string) string { return pastTheHost.ReplaceAllString(s, "$1") }

func cleanAttrs(in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(in))
	for _, kv := range in {
		switch {
		case dropped[kv.Key]:
		case kv.Value.Type() == attribute.STRING:
			out = append(out, kv.Key.String(clean(kv.Value.AsString())))
		case kv.Value.Type() == attribute.STRINGSLICE:
			vs := kv.Value.AsStringSlice()
			for i := range vs {
				vs[i] = clean(vs[i])
			}
			out = append(out, kv.Key.StringSlice(vs))
		default:
			out = append(out, kv)
		}
	}
	return out
}

// Redacting cleans every span before exp sends it, whatever recorded it: the rules
// hold for spans this code didn't make, such as a library's errors quoting a URL.
func Redacting(exp sdktrace.SpanExporter) sdktrace.SpanExporter { return redacting{exp} }

type redacting struct{ sdktrace.SpanExporter }

func (r redacting) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	out := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		out[i] = cleaned{s}
	}
	return r.SpanExporter.ExportSpans(ctx, out)
}

type cleaned struct{ sdktrace.ReadOnlySpan }

func (c cleaned) Name() string { return clean(c.ReadOnlySpan.Name()) }

func (c cleaned) Attributes() []attribute.KeyValue { return cleanAttrs(c.ReadOnlySpan.Attributes()) }

// query is whether the span is a database query's, whose error Postgres words with the
// value it couldn't take (`invalid input syntax for type bigint: "…"`). Such a span
// keeps the error's type and SQLSTATE, not its message.
func (c cleaned) query() bool {
	for _, kv := range c.ReadOnlySpan.Attributes() {
		if kv.Key == "db.system.name" || kv.Key == "db.system" {
			return true
		}
	}
	return false
}

func (c cleaned) Events() []sdktrace.Event {
	in := c.ReadOnlySpan.Events()
	query := c.query()
	out := make([]sdktrace.Event, len(in))
	for i, e := range in {
		e.Attributes = cleanAttrs(e.Attributes)
		if query {
			e.Attributes = slices.DeleteFunc(e.Attributes, func(kv attribute.KeyValue) bool {
				return kv.Key == "exception.message" || kv.Key == "exception.stacktrace"
			})
		}
		out[i] = e
	}
	return out
}

func (c cleaned) Links() []sdktrace.Link {
	in := c.ReadOnlySpan.Links()
	out := make([]sdktrace.Link, len(in))
	for i, l := range in {
		l.Attributes = cleanAttrs(l.Attributes)
		out[i] = l
	}
	return out
}

func (c cleaned) Status() sdktrace.Status {
	st := c.ReadOnlySpan.Status()
	st.Description = clean(st.Description)
	if c.query() {
		st.Description = ""
	}
	return st
}
