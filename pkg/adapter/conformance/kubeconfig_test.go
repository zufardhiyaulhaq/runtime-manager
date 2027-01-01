package conformance

import (
	"context"
	"errors"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type sourceFunc func(ctx context.Context, name string) ([]byte, error)

func (f sourceFunc) Kubeconfig(ctx context.Context, name string) ([]byte, error) { return f(ctx, name) }

// mapSource is a correct source over a map.
func mapSource(m map[string][]byte) sourceFunc {
	return func(ctx context.Context, name string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		v, ok := m[name]
		if !ok {
			return nil, adapter.ErrNotFound
		}
		return v, nil
	}
}

func TestKubeconfigSourceSuiteRunsOnGoodSource(t *testing.T) {
	KubeconfigSource(t, func(_ *testing.T, k map[string][]byte) adapter.KubeconfigSource { return mapSource(k) })
}

func TestKubeconfigChecksCatchBrokenSources(t *testing.T) {
	always := func(b []byte, err error) sourceFunc {
		return func(context.Context, string) ([]byte, error) { return b, err }
	}
	for name, err := range map[string]error{
		"wrong bytes":               checkKubeconfigKnown(always([]byte("other"), nil), "a", []byte("kc")),
		"known gives error":         checkKubeconfigKnown(mapSource(nil), "a", []byte("kc")),
		"none gives bytes":          checkKubeconfigNone(always([]byte("kc"), adapter.ErrNotFound), "z"),
		"none gives no error":       checkKubeconfigNone(always(nil, nil), "z"),
		"none gives another error":  checkKubeconfigNone(always(nil, errors.New("down")), "z"),
		"ignores cancelled context": checkKubeconfigCancelled(always([]byte("kc"), nil), "a"),
	} {
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
