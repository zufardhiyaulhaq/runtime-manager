// Package rmotel turns on OpenTelemetry traces when the standard OTEL_* env
// vars ask for them, and gives the HTTP handler, the HTTP client transport and
// the tracer that the rest of the service uses.
//
// Traces are off unless OTEL_EXPORTER_OTLP_ENDPOINT or
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set. Off means no exporter, no
// network call, and the global no-op provider.
//
// No secret leaves the process in a span. Every span passes an allowlist
// before the exporter sees it: only the attribute keys in allowed stay, and
// events, status text and trace state are dropped. The package is named
// rmotel so it does not clash with go.opentelemetry.io/otel.
package rmotel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const name = "runtime-manager"

// Attribute keys of our own spans.
const (
	ArgoCDInstance = attribute.Key("rm.argocd_instance")
	Cluster        = attribute.Key("rm.cluster")
	Instance       = attribute.Key("rm.instance")
	OperationID    = attribute.Key("rm.operation_id")
)

// allowed are the only attribute keys a span may export. otelhttp adds more
// (url.full, url.path, url.query, user_agent.original, client.address,
// server.address, ...); they can hold a token or a header, so they are
// dropped.
var allowed = map[attribute.Key]bool{
	"http.request.method":       true,
	"http.response.status_code": true,
	"http.route":                true,
	ArgoCDInstance:              true,
	Cluster:                     true,
	Instance:                    true,
	OperationID:                 true,
}

// Setup reads the OTEL_* env vars. With no endpoint set (or with
// OTEL_SDK_DISABLED=true or OTEL_TRACES_EXPORTER=none) it does nothing and
// returns a shutdown that does nothing. Otherwise it sets the global tracer
// provider, with an OTLP exporter (OTEL_EXPORTER_OTLP_PROTOCOL: http/protobuf
// by default, or grpc), and the W3C TraceContext propagator only. Baggage is
// not propagated: a caller's baggage header must never be forwarded to
// ArgoCD, an adapter or the OIDC provider. The sampler comes from
// OTEL_TRACES_SAMPLER (default parentbased_always_on). The caller must call
// shutdown on exit; it sends the spans still in the buffer.
func Setup(ctx context.Context, version string) (shutdown func(context.Context) error, err error) {
	noop := func(context.Context) error { return nil }
	on, err := enabled()
	if err != nil || !on {
		return noop, err
	}
	exp, err := newExporter(ctx)
	if err != nil {
		return noop, err
	}
	attrs := []attribute.KeyValue{attribute.String("service.name", name)}
	if version != "" {
		attrs = append(attrs, attribute.String("service.version", version))
	}
	// Later options win: OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES
	// override the defaults.
	res, err := resource.New(ctx, resource.WithTelemetrySDK(), resource.WithAttributes(attrs...), resource.WithFromEnv())
	if err != nil && !errors.Is(err, resource.ErrPartialResource) {
		return noop, fmt.Errorf("otel: resource: %w", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(allowlist{exp}))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return tp.Shutdown, nil
}

// enabled reports whether the env vars turn traces on.
func enabled() (bool, error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" {
		return false, nil
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_SDK_DISABLED")), "true") {
		return false, nil
	}
	switch e := strings.TrimSpace(os.Getenv("OTEL_TRACES_EXPORTER")); e {
	case "none":
		return false, nil
	case "", "otlp":
		return true, nil
	default:
		return false, fmt.Errorf("otel: OTEL_TRACES_EXPORTER %q is not supported; use otlp or none", e)
	}
}

// newExporter makes the OTLP exporter. The exporter reads the endpoint,
// headers, TLS and timeout env vars itself.
func newExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	proto := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if proto == "" {
		proto = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	switch strings.TrimSpace(proto) {
	case "", "http/protobuf":
		return otlptracehttp.New(ctx)
	case "grpc":
		return otlptracegrpc.New(ctx)
	default:
		return nil, fmt.Errorf("otel: OTLP protocol %q is not supported; use http/protobuf or grpc", proto)
	}
}

// NewProvider returns a provider that sends each ended span through the
// allowlist to exp at once. Tests use it with an in-memory exporter, so they
// see what a real export sees.
func NewProvider(exp sdktrace.SpanExporter) *sdktrace.TracerProvider {
	return sdktrace.NewTracerProvider(sdktrace.WithSyncer(allowlist{exp}))
}

// Tracer is the tracer for our own spans. It reads the global provider on
// each call, so it follows Setup.
func Tracer() trace.Tracer { return otel.Tracer(name) }

// Handler makes a server span for each request to h. The span is first named
// "HTTP <METHOD>"; Route renames it to the matched route pattern. It is never
// named after the raw path.
func Handler(h http.Handler) http.Handler {
	return otelhttp.NewHandler(h, "http.server", otelhttp.WithSpanNameFormatter(serverSpanName), otelhttp.WithRouteTracking())
}

// Route records the pattern that mux matched as the span name and
// http.route. Wrap the ServeMux with it directly, inside any middleware that
// copies the request.
func Route(mux http.Handler) http.Handler { return otelhttp.RouteMiddleware(mux) }

// Transport makes a client span for each call and sends the trace context.
// It wraps base (nil means http.DefaultTransport) and keeps it, so a
// transport with its own dialer keeps its checks.
func Transport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base, otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
		return "HTTP " + method(r.Method)
	}))
}

// serverSpanName uses a pattern only when it has a method, that is a route
// of the API. A prefix pattern such as "/" or "/v1/" says nothing, so the
// span keeps "HTTP <METHOD>".
func serverSpanName(_ string, r *http.Request) string {
	if m, _, ok := strings.Cut(r.Pattern, " "); ok && m != "" {
		return r.Pattern
	}
	return "HTTP " + method(r.Method)
}

// method keeps the known methods; a client can send any token as a method.
func method(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return m
	}
	return "_OTHER"
}

// allowlist cleans every span before the exporter sees it.
type allowlist struct{ sdktrace.SpanExporter }

func (a allowlist) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	out := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		out[i] = clean{s}
	}
	return a.SpanExporter.ExportSpans(ctx, out)
}

// clean is a span with only the allowed attributes. Events (an error event
// holds the error text, which can hold a URL), the status text and the trace
// state (a header a caller sends) are dropped.
type clean struct{ sdktrace.ReadOnlySpan }

func (s clean) Attributes() []attribute.KeyValue { return keep(s.ReadOnlySpan.Attributes()) }
func (s clean) Events() []sdktrace.Event         { return nil }
func (s clean) Status() sdktrace.Status          { return sdktrace.Status{Code: s.ReadOnlySpan.Status().Code} }
func (s clean) SpanContext() trace.SpanContext {
	return s.ReadOnlySpan.SpanContext().WithTraceState(trace.TraceState{})
}
func (s clean) Parent() trace.SpanContext {
	return s.ReadOnlySpan.Parent().WithTraceState(trace.TraceState{})
}
func (s clean) Links() []sdktrace.Link {
	links := s.ReadOnlySpan.Links()
	out := make([]sdktrace.Link, len(links))
	for i, l := range links {
		out[i] = sdktrace.Link{SpanContext: l.SpanContext.WithTraceState(trace.TraceState{}), Attributes: keep(l.Attributes)}
	}
	return out
}

func keep(attrs []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		if allowed[a.Key] {
			out = append(out, a)
		}
	}
	return out
}
