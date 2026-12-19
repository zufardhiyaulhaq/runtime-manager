package catalog_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// recorder is a slog.Handler that keeps every record.
type recorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec)
	return nil
}
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

// text is the message and the attribute values of a record.
func text(rec slog.Record) string {
	parts := []string{rec.Message}
	rec.Attrs(func(a slog.Attr) bool {
		parts = append(parts, a.Value.String())
		return true
	})
	return strings.Join(parts, " ")
}

func TestWarnUnusedNamespacesAddon(t *testing.T) {
	st := storetest.New(t)
	none := &recorder{}
	catalog.WarnUnusedNamespacesAddon(bg, st, slog.New(none))
	if len(none.records) != 0 {
		t.Errorf("no addon: records = %v", none.records)
	}

	storetest.Exec(t, st, `INSERT INTO addons (name, target_namespace) VALUES ('system-namespaces', 'default')`)
	rec := &recorder{}
	catalog.WarnUnusedNamespacesAddon(bg, st, slog.New(rec))
	if len(rec.records) != 1 {
		t.Fatalf("records = %v, want 1", rec.records)
	}
	got := rec.records[0]
	if got.Level != slog.LevelWarn || !strings.Contains(text(got), "system-namespaces") || !strings.Contains(text(got), "namespaces.chart") {
		t.Errorf("record = %s %q", got.Level, text(got))
	}
}
