package adaptercheck

import (
	"testing"
	"time"
)

// SetPollInterval makes the polls of --wait faster during t.
func SetPollInterval(t *testing.T, d time.Duration) {
	old := pollInterval
	pollInterval = d
	t.Cleanup(func() { pollInterval = old })
}
