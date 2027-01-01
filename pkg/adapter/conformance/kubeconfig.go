package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// KubeconfigSource checks an adapter.KubeconfigSource. newSource returns a source
// that has the admin kubeconfig for each cluster name in kubeconfigs (the map value
// is the exact bytes it must return), and for no other cluster.
func KubeconfigSource(t *testing.T, newSource func(t *testing.T, kubeconfigs map[string][]byte) adapter.KubeconfigSource) {
	t.Helper()
	kubeconfigs := map[string][]byte{
		"conformance-a": []byte("kubeconfig-a"),
		"conformance-b": []byte("kubeconfig-b"),
	}
	t.Run("known cluster", func(t *testing.T) {
		s := newSource(t, kubeconfigs)
		for name, want := range kubeconfigs {
			report(t, checkKubeconfigKnown(s, name, want))
		}
	})
	t.Run("no kubeconfig", func(t *testing.T) { report(t, checkKubeconfigNone(newSource(t, kubeconfigs), "conformance-missing")) })
	t.Run("cancelled context", func(t *testing.T) { report(t, checkKubeconfigCancelled(newSource(t, kubeconfigs), "conformance-a")) })
}

func checkKubeconfigKnown(s adapter.KubeconfigSource, name string, want []byte) error {
	got, err := s.Kubeconfig(context.Background(), name)
	if err != nil {
		return fmt.Errorf("known cluster %q gave an error: %w", name, err)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("known cluster %q gave other bytes than it was set up with", name)
	}
	return nil
}

func checkKubeconfigNone(s adapter.KubeconfigSource, name string) error {
	got, err := s.Kubeconfig(context.Background(), name)
	if !errors.Is(err, adapter.ErrNotFound) {
		return fmt.Errorf("a cluster with no kubeconfig gave %v, want an error for which errors.Is(err, adapter.ErrNotFound) is true", err)
	}
	if len(got) != 0 {
		return errors.New("a cluster with no kubeconfig gave bytes together with an error")
	}
	return nil
}

func checkKubeconfigCancelled(s adapter.KubeconfigSource, name string) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Kubeconfig(ctx, name); err == nil {
		return errors.New("a cancelled context gave no error")
	}
	return nil
}
