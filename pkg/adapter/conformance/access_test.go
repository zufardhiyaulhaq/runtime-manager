package conformance

import (
	"context"
	"errors"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type fakeAccess struct {
	name string
	fn   func(ctx context.Context, name string) ([]byte, error)
}

func (p fakeAccess) Name() string { return p.name }
func (p fakeAccess) AdminKubeconfig(ctx context.Context, c adapter.ClusterInfo) ([]byte, error) {
	return p.fn(ctx, c.Name)
}

// mapAccess is a correct provider over a map.
func mapAccess(m map[string][]byte) fakeAccess {
	return fakeAccess{name: "map", fn: func(ctx context.Context, name string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		v, ok := m[name]
		if !ok {
			return nil, errors.New("no such cluster")
		}
		return v, nil
	}}
}

func TestAccessChecksPassOnGoodProvider(t *testing.T) {
	p := mapAccess(map[string][]byte{"a": []byte("kc")})
	for name, err := range map[string]error{
		"name": checkAccessName(p), "known": checkAccessKnown(p, "a", []byte("kc")),
		"unknown": checkAccessUnknown(p, "z"), "cancelled": checkAccessCancelled(p, "a"),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAccessChecksCatchBrokenProviders(t *testing.T) {
	good := mapAccess(map[string][]byte{"a": []byte("kc")})
	cases := []struct {
		name  string
		check func() error
	}{
		{"empty name", func() error { return checkAccessName(fakeAccess{fn: good.fn}) }},
		{"wrong bytes", func() error {
			return checkAccessKnown(mapAccess(map[string][]byte{"a": []byte("other")}), "a", []byte("kc"))
		}},
		{"known gives error", func() error { return checkAccessKnown(mapAccess(nil), "a", []byte("kc")) }},
		{"unknown gives bytes", func() error {
			return checkAccessUnknown(fakeAccess{name: "x", fn: func(context.Context, string) ([]byte, error) { return []byte("kc"), nil }}, "z")
		}},
		{"unknown gives no error", func() error {
			return checkAccessUnknown(fakeAccess{name: "x", fn: func(context.Context, string) ([]byte, error) { return nil, nil }}, "z")
		}},
		{"ignores cancelled context", func() error {
			return checkAccessCancelled(fakeAccess{name: "x", fn: func(context.Context, string) ([]byte, error) { return []byte("kc"), nil }}, "a")
		}},
	}
	for _, c := range cases {
		if err := c.check(); err == nil {
			t.Errorf("%s: check returned no error", c.name)
		}
	}
}

func TestClusterAccessProviderSuiteRunsOnGoodProvider(t *testing.T) {
	ClusterAccessProvider(t, func(_ *testing.T, k map[string][]byte) adapter.ClusterAccessProvider { return mapAccess(k) })
}
