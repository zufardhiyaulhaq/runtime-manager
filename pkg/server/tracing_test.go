package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd/argocdfake"
	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/server"
)

// allowedSpanKeys is the contract: no other attribute may leave the process.
var allowedSpanKeys = map[string]bool{
	"http.request.method": true, "http.response.status_code": true, "http.route": true,
	"rm.argocd_instance": true, "rm.cluster": true, "rm.instance": true, "rm.operation_id": true,
}

// TestSpansCarryNoSecrets sends requests full of secrets through the real
// server and checks every exported span: names, attributes, events, status.
func TestSpansCarryNoSecrets(t *testing.T) {
	clearOTelEnv(t)
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	exp := tracetest.NewInMemoryExporter()
	tp := rmotel.NewProvider(exp)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	// Registered before the server starts, so it runs after the server stops.
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
		_ = tp.Shutdown(context.Background())
	})

	argo := argocdfake.New("argo-token")
	defer argo.Close()
	schemaStore := dbEnv(t)
	t.Setenv("TEST_SECRET_TOKEN", "s3cret")
	apiL, _ := net.Listen("tcp", "127.0.0.1:0")
	r := startConfig(t, apiL, schemaStore, "reconcile:\n  interval: 200ms\nauth:\n  static_tokens:\n  - {name: admin, token_env: TEST_SECRET_TOKEN, groups: [admins]}\n  roles:\n    admin: [admins]\n",
		server.WithAuthStrategy(testStrategy{"test-strategy"}))

	send := func(method, path string, body any, hdr map[string]string) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, r.url+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer s3cret")
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	// Onboarding calls ArgoCD, so client spans are made too.
	if c := send("POST", "/v1/argocd-instances", map[string]any{"name": "a1", "url": argo.URL()}, nil); c != 201 {
		t.Fatalf("create instance = %d", c)
	}
	if c := send("PUT", "/v1/argocd-instances/a1/credentials", map[string]any{"token": "argo-token"}, nil); c != 204 {
		t.Fatalf("credentials = %d", c)
	}
	if c := send("POST", "/v1/clusters", map[string]any{"name": "c1", "argocd_instance": "a1", "argocd_endpoint": map[string]any{"server": "https://10.0.0.10:6443"}, "auth": map[string]any{"strategy": "test-strategy"}}, nil); c != 201 {
		t.Fatalf("onboard = %d", c)
	}
	send("PUT", "/v1/clusters/c1/instances/x?token=abc", map[string]any{"addon": "x", "values": map[string]any{"kubeconfig": "apiVersion: v1"}},
		// A valid traceparent, so the propagator reads the tracestate too.
		map[string]string{"If-Match": `"7"`, "User-Agent": "ua-s3cret", "X-Forwarded-For": "203.0.113.9",
			"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", "tracestate": "k=s3cret"})
	send("POST", "/v1/clusters/c1/instances/x:preview?token=abc", map[string]any{"addon": "x"}, nil)
	send("GET", "/v1/no-such-route/abc?token=abc", nil, nil)

	// Wait for a reconcile pass, which also calls ArgoCD.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !hasSpan(exp.GetSpans(), "reconcile.pass") {
		time.Sleep(50 * time.Millisecond)
	}
	// Stop the server: every request span has ended once Run returns.
	stop(t, r)
	spans := exp.GetSpans()
	if !hasRemoteParent(spans, "0af7651916cd43dd8448eb211c80319c") {
		t.Error("no span continues the caller's trace; the tracestate check proves nothing")
	}

	byName := map[string]tracetest.SpanStub{}
	var client *tracetest.SpanStub
	for i, s := range spans {
		byName[s.Name] = s
		if s.SpanKind == trace.SpanKindClient && client == nil {
			client = &spans[i]
		}
	}
	for _, want := range []string{"PUT /v1/clusters/{c}/instances/{n}", "POST /v1/clusters/{c}/instances/{n}:preview", "HTTP GET", "reconcile.pass"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("no span %q in %v", want, spanNames(spans))
		}
	}
	if client == nil {
		t.Fatalf("no client span in %v", spanNames(spans))
	}
	put := byName["PUT /v1/clusters/{c}/instances/{n}"]
	t.Logf("server span %q attributes: %v", put.Name, put.Attributes)
	t.Logf("client span %q attributes: %v", client.Name, client.Attributes)

	secrets := []string{"s3cret", "abc", `"7"`, "kubeconfig", "argo-token", "from-test-strategy", "203.0.113.9", "/v1/clusters/c1"}
	for _, s := range spans {
		texts := []string{s.Name, s.Status.Description, s.SpanContext.TraceState().String(), s.Parent.TraceState().String()}
		for _, l := range s.Links {
			texts = append(texts, l.SpanContext.TraceState().String())
			for _, a := range l.Attributes {
				texts = append(texts, a.Value.Emit())
			}
		}
		for _, a := range s.Attributes {
			if !allowedSpanKeys[string(a.Key)] {
				t.Errorf("span %q: attribute %s is not allowed", s.Name, a.Key)
			}
			texts = append(texts, a.Value.Emit())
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

// TestOpsListenerNotTraced: /healthz, /readyz and /metrics make no span,
// while an API request on the same server does.
func TestOpsListenerNotTraced(t *testing.T) {
	clearOTelEnv(t)
	prevTP := otel.GetTracerProvider()
	exp := tracetest.NewInMemoryExporter()
	tp := rmotel.NewProvider(exp)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); _ = tp.Shutdown(context.Background()) })
	r := start(t)
	for _, p := range []string{"/healthz", "/readyz", "/metrics"} {
		resp, err := http.Get(r.ops + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	resp := r.call(t, "GET", "/v1/me", nil)
	resp.Body.Close()
	// Stop the server: every request span has ended once Run returns.
	stop(t, r)
	var server []string
	for _, s := range exp.GetSpans() {
		if s.SpanKind == trace.SpanKindServer {
			server = append(server, s.Name)
		}
	}
	if len(server) != 1 || server[0] != "GET /v1/me" {
		t.Errorf("server spans = %q, want only [GET /v1/me]", server)
	}
}

// clearOTelEnv makes sure a developer's OTEL_* env cannot make Run replace
// the test provider or export to a real collector.
func clearOTelEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_SDK_DISABLED", "OTEL_TRACES_EXPORTER",
		"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"} {
		t.Setenv(k, "")
	}
}

// stop ends Run and waits for it. The cleanup of startConfig still works.
func stop(t *testing.T, r *running) {
	t.Helper()
	r.cancel()
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
		r.done <- nil // for the cleanup
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return within 30s")
	}
}

// hasRemoteParent reports whether a span has a remote parent in trace id.
func hasRemoteParent(spans tracetest.SpanStubs, traceID string) bool {
	for _, s := range spans {
		if s.Parent.IsRemote() && s.Parent.TraceID().String() == traceID {
			return true
		}
	}
	return false
}

func hasSpan(spans tracetest.SpanStubs, name string) bool {
	for _, s := range spans {
		if s.Name == name {
			return true
		}
	}
	return false
}

func spanNames(spans tracetest.SpanStubs) []string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Name)
	}
	return out
}
