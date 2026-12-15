package clusterops

import (
	"strings"
	"testing"
	"time"
)

func TestOrphanLaterNamesTheTimeout(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                "for reconcile.operation_timeout. Then",
		15 * time.Minute: "for reconcile.operation_timeout (15m). Then",
		time.Hour:        "(1h)", 90 * time.Second: "(1m30s)", 10 * time.Second: "(10s)",
	} {
		if got := (&Service{OperationTimeout: d}).orphanLater("c1", ModeUninstall); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
	if got := (&Service{}).orphanLater("c1", ModeOrphan); got != "" {
		t.Errorf("orphan runs: %q", got)
	}
}
