package server

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

type fakeSink string

func (s fakeSink) Name() string                            { return string(s) }
func (fakeSink) Send(context.Context, adapter.Event) error { return nil }

func TestBuildSinks(t *testing.T) {
	cfg := config.Events{Sinks: []config.EventSink{
		{Name: "hook", Type: "webhook", URL: "https://hooks.example.com", Secret: []byte("s"), Types: []string{"operation."}},
		{Name: "bus", Type: "private-bus"},
	}}
	var o options
	WithEventSink(fakeSink("private-bus"))(&o)
	WithEventSink(fakeSink("unused"))(&o)
	sinks, err := buildSinks(cfg, o.sinks)
	if err != nil {
		t.Fatal(err)
	}
	if len(sinks) != 2 {
		t.Fatalf("sinks = %v, want hook and bus only", sinks)
	}
	if _, ok := sinks["hook"].Sink.(*webhook.Sink); !ok {
		t.Errorf("hook = %T, want *webhook.Sink", sinks["hook"])
	}
	if sinks["bus"].Sink != fakeSink("private-bus") {
		t.Errorf("bus = %v, want the added sink", sinks["bus"])
	}
	if h, b := sinks["hook"], sinks["bus"]; h.Type != "webhook" || h.URL != "https://hooks.example.com" || len(h.Types) != 1 || b.Type != "private-bus" || len(b.Types) != 0 {
		t.Errorf("sinks = %+v", sinks)
	}

	none, err := buildSinks(config.Events{}, nil)
	if err != nil || len(none) != 0 {
		t.Errorf("no config = %v %v", none, err)
	}

	for name, c := range map[string]struct {
		cfg   config.Events
		added []adapter.EventSink
		want  string
	}{
		"unknown type":  {config.Events{Sinks: []config.EventSink{{Name: "bus", Type: "carrier-pigeon"}}}, nil, "carrier-pigeon"},
		"two added":     {config.Events{}, []adapter.EventSink{fakeSink("x"), fakeSink("x")}, "x"},
		"added webhook": {config.Events{}, []adapter.EventSink{fakeSink("webhook")}, "webhook"},
		"bad url":       {config.Events{Sinks: []config.EventSink{{Name: "hook", Type: "webhook", URL: "ftp://x", Secret: []byte("s")}}}, nil, "hook"},
	} {
		if _, err := buildSinks(c.cfg, c.added); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
