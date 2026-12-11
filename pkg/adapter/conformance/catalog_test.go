package conformance

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// memCatalog is a correct catalog source and its own Publisher. The fields
// below break it, for the checks.
type memCatalog struct {
	mu    sync.Mutex
	rev   int
	files map[string]string
	first map[string]string
	// broken behaviour
	noName, ignoreCtx, ignoreSince, filesWhenUnchanged, stale, wrongRev, prefixPaths bool
}

func (m *memCatalog) Name() string {
	if m.noName {
		return ""
	}
	return "mem"
}

func (m *memCatalog) Publish(files map[string]string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rev++
	m.files = map[string]string{}
	for k, v := range files {
		m.files[k] = v
	}
	if m.first == nil {
		m.first = m.files
	}
	return "r" + strconv.Itoa(m.rev)
}

func toFiles(files map[string]string, prefix string) []adapter.CatalogFile {
	out := []adapter.CatalogFile{}
	for k, v := range files {
		out = append(out, adapter.CatalogFile{Path: prefix + k, Data: []byte(v)})
	}
	return out
}

func (m *memCatalog) Fetch(ctx context.Context, since string) (adapter.CatalogSnapshot, bool, error) {
	if err := ctx.Err(); err != nil && !m.ignoreCtx {
		return adapter.CatalogSnapshot{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rev == 0 {
		return adapter.CatalogSnapshot{}, false, errors.New("nothing published")
	}
	rev := "r" + strconv.Itoa(m.rev)
	if m.wrongRev {
		rev += "x"
	}
	if since == rev && !m.ignoreSince {
		snap := adapter.CatalogSnapshot{Revision: rev}
		if m.filesWhenUnchanged {
			snap.Files = toFiles(m.files, "")
		}
		return snap, false, nil
	}
	files, prefix := m.files, ""
	if m.stale {
		files = m.first
	}
	if m.prefixPaths {
		prefix = "root/"
	}
	return adapter.CatalogSnapshot{Revision: rev, Files: toFiles(files, prefix)}, true, nil
}

func TestCatalogSourceSuiteOnCorrectAdapter(t *testing.T) {
	CatalogSource(t, func(t *testing.T) (adapter.CatalogSource, Publisher) {
		m := &memCatalog{}
		return m, m
	})
}

func TestCatalogChecksFailOnBrokenAdapters(t *testing.T) {
	mk := func(f func(*memCatalog)) *memCatalog {
		m := &memCatalog{}
		f(m)
		return m
	}
	if m := mk(func(m *memCatalog) { m.noName = true }); checkCatalogName(m) == nil {
		t.Error("empty name passed")
	}
	if m := mk(func(m *memCatalog) { m.wrongRev = true }); checkCatalogFirstFetch(m, m) == nil {
		t.Error("a revision that is not the published one passed")
	}
	if m := mk(func(m *memCatalog) { m.prefixPaths = true }); checkCatalogFirstFetch(m, m) == nil {
		t.Error("paths that are not relative to the root passed")
	}
	if m := mk(func(m *memCatalog) { m.ignoreSince = true }); checkCatalogUnchanged(m, m) == nil {
		t.Error("a source that ignores since passed")
	}
	if m := mk(func(m *memCatalog) { m.filesWhenUnchanged = true }); checkCatalogUnchanged(m, m) == nil {
		t.Error("files on an unchanged fetch passed")
	}
	if m := mk(func(m *memCatalog) { m.stale = true }); checkCatalogNewPublish(m, m) == nil {
		t.Error("a source that keeps old files passed")
	}
	if m := mk(func(m *memCatalog) { m.ignoreCtx = true }); checkCatalogCancelled(m, m) == nil {
		t.Error("a source that ignores its context passed")
	}
}

func TestSameCatalogFiles(t *testing.T) {
	want := map[string]string{"a": "1", "b/c": "2"}
	if err := sameCatalogFiles([]adapter.CatalogFile{{Path: "b/c", Data: []byte("2")}, {Path: "a", Data: []byte("1")}}, want); err != nil {
		t.Errorf("same files in another order: %v", err)
	}
	for name, got := range map[string][]adapter.CatalogFile{
		"missing":   {{Path: "a", Data: []byte("1")}},
		"extra":     {{Path: "a", Data: []byte("1")}, {Path: "b/c", Data: []byte("2")}, {Path: "d", Data: nil}},
		"other":     {{Path: "a", Data: []byte("1")}, {Path: "b/c", Data: []byte("3")}},
		"repeated":  {{Path: "a", Data: []byte("1")}, {Path: "a", Data: []byte("1")}, {Path: "b/c", Data: []byte("2")}},
		"backslash": {{Path: "a", Data: []byte("1")}, {Path: `b\c`, Data: []byte("2")}},
	} {
		if sameCatalogFiles(got, want) == nil {
			t.Errorf("%s: passed", name)
		}
	}
}
