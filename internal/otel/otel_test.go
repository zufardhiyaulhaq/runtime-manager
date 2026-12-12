package rmotel_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	accesshttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/access/http"
	approvalhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/oidc"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
	inventoryhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

// clearEnv makes sure no OTEL_* var from the outside turns traces on.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_SDK_DISABLED",
		"OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_SERVICE_NAME", "OTEL_RESOURCE_ATTRIBUTES"} {
		t.Setenv(k, "")
	}
}

// keepGlobals puts the global provider and propagator back after the test.
func keepGlobals(t *testing.T) {
	t.Helper()
	tp, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		if otel.GetTracerProvider() != tp {
			otel.SetTracerProvider(tp)
		}
		if otel.GetTextMapPropagator() != prop {
			otel.SetTextMapPropagator(prop)
		}
	})
}

// collector is a fake OTLP/HTTP receiver. It counts the calls and keeps the
// decoded trace requests.
type collector struct {
	mu    sync.Mutex
	calls int
	reqs  []*collectortrace.ExportTraceServiceRequest
	srv   *httptest.Server
}

func newCollector(t *testing.T) *collector {
	c := &collector{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.calls++
		if r.URL.Path == "/v1/traces" {
			req := &collectortrace.ExportTraceServiceRequest{}
			if err := proto.Unmarshal(b, req); err == nil {
				c.reqs = append(c.reqs, req)
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestSetupOffWithoutEnv(t *testing.T) {
	coll := newCollector(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"no env", nil},
		{"sdk disabled", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": coll.srv.URL, "OTEL_SDK_DISABLED": "true"}},
		{"exporter none", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": coll.srv.URL, "OTEL_TRACES_EXPORTER": "none"}},
		{"only protocol", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc", "OTEL_SERVICE_NAME": "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			keepGlobals(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			tp, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
			shutdown, err := rmotel.Setup(context.Background(), "v0.0.0-test")
			if err != nil {
				t.Fatal(err)
			}
			if otel.GetTracerProvider() != tp {
				t.Error("Setup changed the global tracer provider")
			}
			if otel.GetTextMapPropagator() != prop {
				t.Error("Setup changed the global propagator")
			}
			_, span := rmotel.Tracer().Start(context.Background(), "x")
			if span.IsRecording() || span.SpanContext().IsValid() {
				t.Error("a span records with traces off")
			}
			span.End()
			if err := shutdown(context.Background()); err != nil {
				t.Errorf("shutdown: %v", err)
			}
			if n := coll.count(); n != 0 {
				t.Errorf("collector got %d calls with traces off", n)
			}
		})
	}
}

func TestSetupRejectsBadEnv(t *testing.T) {
	for _, tc := range []struct{ k, v string }{
		{"OTEL_EXPORTER_OTLP_PROTOCOL", "http/json"},
		{"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "bogus"},
		{"OTEL_TRACES_EXPORTER", "zipkin"},
	} {
		t.Run(tc.v, func(t *testing.T) {
			clearEnv(t)
			keepGlobals(t)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
			t.Setenv(tc.k, tc.v)
			if _, err := rmotel.Setup(context.Background(), "v1"); err == nil {
				t.Errorf("%s=%s: no error", tc.k, tc.v)
			}
		})
	}
}

func TestSetupGRPC(t *testing.T) {
	clearEnv(t)
	keepGlobals(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	shutdown, err := rmotel.Setup(context.Background(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // nothing listens; do not wait for the export
	_ = shutdown(ctx)
}

func TestSetupOn(t *testing.T) {
	clearEnv(t)
	keepGlobals(t)
	coll := newCollector(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", coll.srv.URL)
	shutdown, err := rmotel.Setup(context.Background(), "v9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(rmotel.Handler(rmotel.Route(mux)))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/items/42")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	var names []string
	res := map[string]string{}
	coll.mu.Lock()
	for _, req := range coll.reqs {
		for _, rs := range req.ResourceSpans {
			for _, a := range rs.Resource.Attributes {
				res[a.Key] = a.Value.GetStringValue()
			}
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					names = append(names, s.Name)
				}
			}
		}
	}
	coll.mu.Unlock()
	if len(names) != 1 || names[0] != "GET /items/{id}" {
		t.Errorf("exported spans = %q, want [GET /items/{id}]", names)
	}
	if res["service.name"] != "runtime-manager" || res["service.version"] != "v9.9.9" {
		t.Errorf("resource = %v", res)
	}
	if f := otel.GetTextMapPropagator().Fields(); !contains(f, "traceparent") || contains(f, "baggage") {
		t.Errorf("propagator fields = %v, want traceparent and no baggage", f)
	}
}

func TestSetupServiceNameFromEnv(t *testing.T) {
	clearEnv(t)
	keepGlobals(t)
	coll := newCollector(t)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", coll.srv.URL+"/v1/traces")
	t.Setenv("OTEL_SERVICE_NAME", "rm-blue")
	shutdown, err := rmotel.Setup(context.Background(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	_, span := rmotel.Tracer().Start(context.Background(), "x")
	span.End()
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	coll.mu.Lock()
	defer coll.mu.Unlock()
	if len(coll.reqs) == 0 {
		t.Fatal("nothing exported")
	}
	for _, a := range coll.reqs[0].ResourceSpans[0].Resource.Attributes {
		if a.Key == "service.name" && a.Value.GetStringValue() != "rm-blue" {
			t.Errorf("service.name = %q, want rm-blue", a.Value.GetStringValue())
		}
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// testProvider installs a provider with the allowlist around an in-memory
// exporter, and the W3C propagator.
func testProvider(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	keepGlobals(t)
	exp := tracetest.NewInMemoryExporter()
	tp := rmotel.NewProvider(exp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return exp
}

// allowedKeys is the contract: no other attribute may leave the process.
var allowedKeys = map[string]bool{
	"http.request.method": true, "http.response.status_code": true, "http.route": true,
	"rm.argocd_instance": true, "rm.cluster": true, "rm.instance": true, "rm.operation_id": true,
}

// checkClean fails when a span name, attribute or event holds a secret, or
// an attribute key is not on the allowlist.
func checkClean(t *testing.T, spans tracetest.SpanStubs, secrets ...string) {
	t.Helper()
	for _, s := range spans {
		texts := []string{s.Name, s.Status.Description, s.SpanContext.TraceState().String()}
		for _, a := range s.Attributes {
			if !allowedKeys[string(a.Key)] {
				t.Errorf("span %q: attribute %s is not allowed", s.Name, a.Key)
			}
			texts = append(texts, string(a.Key), a.Value.Emit())
		}
		for _, e := range s.Events {
			texts = append(texts, e.Name)
			for _, a := range e.Attributes {
				texts = append(texts, a.Value.Emit())
			}
		}
		for _, txt := range texts {
			for _, sec := range secrets {
				if strings.Contains(txt, sec) {
					t.Errorf("span %q holds %q in %q", s.Name, sec, txt)
				}
			}
		}
	}
}

func TestClientSpanCarriesNoSecrets(t *testing.T) {
	exp := testProvider(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	client := &http.Client{Transport: rmotel.Transport(nil)}
	ctx, parent := rmotel.Tracer().Start(context.Background(), "parent")
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/applications/x?token=abc&upsert=true", strings.NewReader(`{"kubeconfig":"x"}`))
	req.Header.Set("Authorization", "Bearer s3cret")
	req.Header.Set("User-Agent", "agent-s3cret")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	parent.End()
	// A failed call too: its error text holds the URL.
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:1/x?token=abc", nil)
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
	}
	spans := exp.GetSpans()
	var client0 *tracetest.SpanStub
	for i := range spans {
		if spans[i].SpanKind == trace.SpanKindClient {
			client0 = &spans[i]
			break
		}
	}
	if client0 == nil {
		t.Fatalf("no client span in %d spans", len(spans))
	}
	if client0.Name != "HTTP POST" {
		t.Errorf("client span name = %q, want HTTP POST", client0.Name)
	}
	t.Logf("client span %q attributes: %v", client0.Name, client0.Attributes)
	checkClean(t, spans, "s3cret", "abc", "kubeconfig", "upsert", "127.0.0.1", "applications")
}

func TestServerSpanName(t *testing.T) {
	exp := testProvider(t)
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/things/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	// The outer mux has a prefix pattern; it must not name the span.
	outer := http.NewServeMux()
	outer.Handle("/v1/", rmotel.Route(mux))
	outer.Handle("/", http.NotFoundHandler())
	srv := httptest.NewServer(rmotel.Handler(outer))
	defer srv.Close()
	for _, c := range []struct{ method, path string }{
		{"PUT", "/v1/things/abc?token=abc"},
		{"GET", "/v1/nothing/abc?token=abc"},
		{"GET", "/some/ui/abc"},
		{"S3CRET", "/v1/things/abc"},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		req.Header.Set("Authorization", "Bearer s3cret")
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	var names []string
	for _, s := range exp.GetSpans() {
		names = append(names, s.Name)
	}
	want := []string{"PUT /v1/things/{id}", "HTTP GET", "HTTP GET", "HTTP _OTHER"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("span names = %q, want %q", names, want)
	}
	checkClean(t, exp.GetSpans(), "s3cret", "abc", "S3CRET", "203.0.113.9", "127.0.0.1", "Go-http-client")
}

// TestOutboundTraceparent checks that the default client of every http
// adapter sends the trace context.
func TestOutboundTraceparent(t *testing.T) {
	testProvider(t)
	var mu sync.Mutex
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		got[name] = r.Header.Get("traceparent")
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	// Each adapter calls a path that starts with its own name.
	from := func(name string) string { return srv.URL + "/" + name }
	calls := map[string]func(ctx context.Context) error{
		"access": func(ctx context.Context) error {
			p, err := accesshttp.New(accesshttp.Options{Name: "a", URL: from("access")})
			if err != nil {
				return err
			}
			_, err = p.AdminKubeconfig(ctx, adapter.ClusterInfo{Name: "c1"})
			return err
		},
		"approval": func(ctx context.Context) error {
			_, err := approvalhttp.New(approvalhttp.Options{Name: "g", URL: from("approval")}).Request(ctx, adapter.ApprovalRequest{OperationID: "op1"})
			return err
		},
		"inventory": func(ctx context.Context) error {
			i, err := inventoryhttp.New(inventoryhttp.Options{Name: "i", URL: from("inventory")})
			if err != nil {
				return err
			}
			_, err = i.List(ctx)
			return err
		},
		"webhook": func(ctx context.Context) error {
			s, err := webhook.New(webhook.Options{Name: "w", URL: from("webhook"), Secret: []byte("k")})
			if err != nil {
				return err
			}
			return s.Send(ctx, adapter.Event{ID: "e1", Type: "t"})
		},
		"oidc": func(ctx context.Context) error {
			p := oidc.NewProvider(oidc.ProviderOptions{Issuer: srv.URL})
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, from("oidc"), nil)
			resp, err := p.HTTPClient().Do(req)
			if err == nil {
				resp.Body.Close()
			}
			return err
		},
	}
	for name, call := range calls {
		ctx, span := rmotel.Tracer().Start(context.Background(), "test")
		_ = call(ctx) // the 404 answer is an error for most; only the header matters
		span.End()
		mu.Lock()
		tp, ok := got[name]
		mu.Unlock()
		if !ok {
			t.Errorf("%s: no call reached the server", name)
			continue
		}
		if want := span.SpanContext().TraceID().String(); !strings.Contains(tp, want) {
			t.Errorf("%s: traceparent = %q, want trace id %s", name, tp, want)
		}
	}
}

// TestNoBaggageForwarded: with traces on, a caller's baggage header never
// reaches an outbound call, while the trace context does.
func TestNoBaggageForwarded(t *testing.T) {
	clearEnv(t)
	keepGlobals(t)
	coll := newCollector(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", coll.srv.URL)
	shutdown, err := rmotel.Setup(context.Background(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	var mu sync.Mutex
	var gotTP, gotBaggage string
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotTP, gotBaggage = r.Header.Get("traceparent"), r.Header.Get("baggage")
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer gate.Close()
	// Built after Setup, as server.Run builds them.
	g := approvalhttp.New(approvalhttp.Options{Name: "g", URL: gate.URL})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/callback", func(w http.ResponseWriter, r *http.Request) {
		_, _ = g.Status(r.Context(), "ref")
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(rmotel.Handler(rmotel.Route(mux)))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/auth/callback", nil)
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	req.Header.Set("baggage", "k=s3cret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(gotTP, "0af7651916cd43dd8448eb211c80319c") {
		t.Errorf("outbound traceparent = %q, want the caller's trace id", gotTP)
	}
	if gotBaggage != "" {
		t.Errorf("outbound baggage = %q, want none", gotBaggage)
	}
}
