package eventsink_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/events"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/eventsink"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
)

type rec struct {
	mu   sync.Mutex
	got  []string
	fail bool
}

func (*rec) Name() string { return "bus" }
func (r *rec) Send(_ context.Context, e adapter.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		return errors.New("down")
	}
	r.got = append(r.got, e.Type)
	return nil
}

func setup(t *testing.T) (*store.Store, *db.Store, func(typ string), *[]string, *int) {
	ctx := t.Context()
	st := storetest.New(t)
	creds, err := db.New(st.Pool(), bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	_ = creds.Put(ctx, "db://good", []byte("0123456789abcdef"))
	var got []string
	code := 204
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Event-Type"))
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	if err := st.InTx(ctx, func(tx *store.Tx) error {
		_, err := tx.CreateEventSink(store.EventSink{Name: "bus", URL: srv.URL, SecretRef: "db://good", Types: []string{"breaker."}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	add := func(typ string) {
		if err := st.InTx(ctx, func(tx *store.Tx) error { return tx.Event(typ, "x", "y", nil) }); err != nil {
			t.Fatal(err)
		}
	}
	return st, creds, add, &got, &code
}

func run(t *testing.T, st *store.Store, creds *db.Store, cfg map[string]eventsink.Configured, at time.Duration) *eventsink.Service {
	s := &eventsink.Service{Store: st, Creds: creds, Config: cfg, Log: slog.Default()}
	d := &events.Deliverer{Store: st, Sinks: s, Filters: s.Filters(), Now: func() time.Time { return time.Now().Add(at) }}
	if err := d.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

// wantClean checks that no sink shows what was sent to the other one with its name.
func wantClean(t *testing.T, s *eventsink.Service) {
	t.Helper()
	all, err := s.Statuses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range all {
		if st.Pending != 0 || st.Dead != 0 || st.LastError != "" || st.LastDelivered != nil {
			t.Errorf("status = %+v", st)
		}
	}
}

// The config sink "bus" (every event) hides the stored "bus" (breaker. only). It is down,
// then it is removed from the config and the server restarts.
func TestConfigSinkRemovedKeepsItsEvents(t *testing.T) {
	st, creds, add, got, _ := setup(t)
	add("operation.failed")
	add("catalog.synced")
	run(t, st, creds, map[string]eventsink.Configured{"bus": {Sink: &rec{fail: true}}}, time.Second)
	if len(*got) != 0 {
		t.Fatal("hidden one got events")
	}
	s := run(t, st, creds, nil, time.Minute)
	if len(*got) != 0 {
		t.Errorf("the webhook of the API got %v of the config sink", *got)
	}
	wantClean(t, s)
}

// The other way: stored has waiting events, then the config gets a sink with its name.
func TestConfigSinkAddedGetsNoOldEvents(t *testing.T) {
	st, creds, add, _, code := setup(t)
	*code = 500
	add("breaker.tripped")
	run(t, st, creds, nil, time.Second)
	r := &rec{}
	s := run(t, st, creds, map[string]eventsink.Configured{"bus": {Sink: r, Types: []string{"catalog."}}}, time.Minute)
	if len(r.got) != 0 {
		t.Errorf("the config sink got %v of the webhook of the API", r.got)
	}
	wantClean(t, s)
}

// swapped gives no secret for the old ref, and edits the webhook at that moment.
type swapped struct {
	adapter.CredentialStore
	edit func()
}

func (c swapped) Get(ctx context.Context, ref string) ([]byte, error) {
	if ref == "db://good" {
		c.edit()
		return nil, errors.New("gone")
	}
	return c.CredentialStore.Get(ctx, ref)
}

// An edit that replaces the secret between the 2 reads of a pass is no failed send.
func TestSecretReplacedDuringPass(t *testing.T) {
	st, creds, add, got, _ := setup(t)
	if err := creds.Put(t.Context(), "db://new", []byte("fedcba9876543210")); err != nil {
		t.Fatal(err)
	}
	add("breaker.tripped")
	s := &eventsink.Service{Store: st, Creds: swapped{creds, func() {
		storetest.Exec(t, st, `UPDATE event_sinks SET secret_ref = 'db://new'`)
	}}}
	d := &events.Deliverer{Store: st, Sinks: s, Now: func() time.Time { return time.Now().Add(time.Second) }}
	if err := d.Pass(t.Context()); err != nil || len(*got) != 1 {
		t.Errorf("Pass = %v, the webhook got %v", err, *got)
	}
}
