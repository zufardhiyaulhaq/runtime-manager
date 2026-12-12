package reconcile_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	rmotel "github.com/zufardhiyaulhaq/runtime-manager/internal/otel"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
)

func TestReconcileSpans(t *testing.T) {
	e := newEnv(t, config.Reconcile{})
	e.addon("a", "cascade")
	op := e.put("a", map[string]any{"replicas": 2})

	prev := otel.GetTracerProvider()
	exp := tracetest.NewInMemoryExporter()
	tp := rmotel.NewProvider(exp)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev); _ = tp.Shutdown(context.Background()) })

	if err := reconcile.New(e.deps).Pass(bg, "a1"); err != nil {
		t.Fatal(err)
	}
	var pass, inst *tracetest.SpanStub
	spans := exp.GetSpans()
	for i := range spans {
		switch spans[i].Name {
		case "reconcile.pass":
			pass = &spans[i]
		case "reconcile.instance":
			inst = &spans[i]
		}
	}
	if pass == nil || inst == nil {
		t.Fatalf("spans = %v, want reconcile.pass and reconcile.instance", names(spans))
	}
	if got := attrs(pass); len(got) != 1 || got["rm.argocd_instance"] != "a1" {
		t.Errorf("reconcile.pass attributes = %v", got)
	}
	want := map[string]string{"rm.cluster": "c1", "rm.instance": "a", "rm.operation_id": op.ID}
	if got := attrs(inst); len(got) != len(want) || got["rm.cluster"] != "c1" || got["rm.instance"] != "a" || got["rm.operation_id"] != op.ID {
		t.Errorf("reconcile.instance attributes = %v, want %v", got, want)
	}
	if inst.Parent.SpanID() != pass.SpanContext.SpanID() {
		t.Error("reconcile.instance is not a child of reconcile.pass")
	}
}

func names(spans tracetest.SpanStubs) []string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Name)
	}
	return out
}

func attrs(s *tracetest.SpanStub) map[string]string {
	out := map[string]string{}
	for _, a := range s.Attributes {
		out[string(a.Key)] = a.Value.Emit()
	}
	return out
}
