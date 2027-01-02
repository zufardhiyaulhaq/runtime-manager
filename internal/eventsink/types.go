package eventsink

import (
	"fmt"
	"slices"
	"strings"
)

// Types are the event types that a sink can get. adapter.check is not one: only a test
// sends it.
var Types = []string{
	"breaker.reset", "breaker.tripped",
	"catalog.sync_failed", "catalog.synced",
	"cluster.adopted", "cluster.inventory_missing", "cluster.offboarded", "cluster.onboarded", "cluster.released",
	"instance.health_changed",
	"operation.failed", "operation.running", "operation.succeeded", "operation.superseded",
	"orphan.found",
}

// CheckTypes checks the types of a sink: each entry is an event type or the start of
// one. Without the check, a wrong entry quietly sends nothing.
func CheckTypes(types []string) error {
	for _, p := range types {
		if p == "" {
			return fmt.Errorf("types has an empty entry; use an empty list for every event")
		}
		if !slices.ContainsFunc(Types, func(t string) bool { return strings.HasPrefix(t, p) }) {
			return fmt.Errorf("types has %q, which matches no event type; the types are %s", p, strings.Join(Types, ", "))
		}
	}
	return nil
}
