package eventsink_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/eventsink"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

type named string

func (n named) Name() string                            { return string(n) }
func (named) Send(context.Context, adapter.Event) error { return nil }

func TestCheckTypes(t *testing.T) {
	for _, ok := range [][]string{nil, {}, {"operation."}, {"operation.failed", "cluster."}, {"orphan.found"}} {
		if err := eventsink.CheckTypes(ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "operation.waiting_approval", "operation.failed.", "adapter.check", "Operation."} {
		if err := eventsink.CheckTypes([]string{"cluster.", bad}); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}

// A secret that cannot be read stops only its own webhook, and the config hides a
// webhook with its name.
func TestSinks(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t)
	creds, err := db.New(st.Pool(), bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := creds.Put(ctx, "db://good", []byte("0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	for name, ref := range map[string]string{"good": "db://good", "lost": "db://lost", "both": "db://good"} {
		if err := st.InTx(ctx, func(tx *store.Tx) error {
			_, err := tx.CreateEventSink(store.EventSink{Name: name, URL: "https://h.example.com", SecretRef: ref})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	s := &eventsink.Service{Store: st, Creds: creds, Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Config: map[string]eventsink.Configured{"both": {Sink: named("both"), Types: []string{"cluster."}}, "bus": {Sink: named("bus")}}}
	got, err := s.Sinks(ctx)
	if err != nil || len(got) != 4 {
		t.Fatalf("sinks = %v, %v", got, err)
	}
	if _, ok := got["good"].(*webhook.Sink); !ok || got["both"] != named("both") || got["bus"] != named("bus") {
		t.Errorf("sinks = %v", got)
	}
	err = got["lost"].Send(ctx, adapter.Event{})
	if err == nil || !strings.Contains(err.Error(), "cannot read the stored secret") || strings.Contains(err.Error(), "db://") {
		t.Errorf("send to the one with no secret = %v", err)
	}
	if f := s.Filters(); len(f) != 2 || f[0].Name != "both" || f[0].Types[0] != "cluster." || f[1].Name != "bus" {
		t.Errorf("filters = %v", f)
	}
	s.WarnHidden(ctx)
	if !strings.Contains(logs.String(), "sink=both") || strings.Contains(logs.String(), "sink=good") {
		t.Errorf("logs = %s", logs.String())
	}
	st.Close()
	if _, err := s.Sinks(ctx); err == nil {
		t.Error("no error when the database is gone")
	}
}
