package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// ClusterAccessProvider checks an adapter.ClusterAccessProvider. newProvider
// returns a provider that can give the admin kubeconfig for each cluster name
// in kubeconfigs (the map value is the exact bytes it must return). The suite
// calls AdminKubeconfig with a ClusterInfo that has only the Name set, so the
// provider built by newProvider must find the cluster by its name.
func ClusterAccessProvider(t *testing.T, newProvider func(t *testing.T, kubeconfigs map[string][]byte) adapter.ClusterAccessProvider) {
	t.Helper()
	kubeconfigs := map[string][]byte{
		"conformance-a": []byte("kubeconfig-a"),
		"conformance-b": []byte("kubeconfig-b"),
	}
	t.Run("name", func(t *testing.T) { report(t, checkAccessName(newProvider(t, kubeconfigs))) })
	t.Run("known cluster", func(t *testing.T) {
		p := newProvider(t, kubeconfigs)
		for name, want := range kubeconfigs {
			report(t, checkAccessKnown(p, name, want))
		}
	})
	t.Run("unknown cluster", func(t *testing.T) { report(t, checkAccessUnknown(newProvider(t, kubeconfigs), "conformance-missing")) })
	t.Run("cancelled context", func(t *testing.T) { report(t, checkAccessCancelled(newProvider(t, kubeconfigs), "conformance-a")) })
}

func checkAccessName(p adapter.ClusterAccessProvider) error {
	if p.Name() == "" {
		return errors.New("Name() is empty")
	}
	return nil
}

func checkAccessKnown(p adapter.ClusterAccessProvider, name string, want []byte) error {
	got, err := p.AdminKubeconfig(context.Background(), adapter.ClusterInfo{Name: name})
	if err != nil {
		return fmt.Errorf("known cluster %q gave an error: %w", name, err)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("known cluster %q gave other bytes than it was set up with", name)
	}
	return nil
}

func checkAccessUnknown(p adapter.ClusterAccessProvider, name string) error {
	got, err := p.AdminKubeconfig(context.Background(), adapter.ClusterInfo{Name: name})
	if err == nil {
		return fmt.Errorf("unknown cluster %q gave no error", name)
	}
	if len(got) != 0 {
		return fmt.Errorf("unknown cluster %q gave bytes together with an error", name)
	}
	return nil
}

func checkAccessCancelled(p adapter.ClusterAccessProvider, name string) error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.AdminKubeconfig(ctx, adapter.ClusterInfo{Name: name}); err == nil {
		return errors.New("a cancelled context gave no error")
	}
	return nil
}
