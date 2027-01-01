package server

import (
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/eventsink"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

// buildSinks makes one sink per events.sinks entry, keyed by the entry name. Type webhook is the built-in sink; any other
// type must be the Name of an added sink. An added sink no entry names gets
// nothing.
func buildSinks(cfg config.Events, added []adapter.EventSink) (map[string]eventsink.Configured, error) {
	byType, err := byName("event sink", nil, added, adapter.EventSink.Name)
	if err != nil {
		return nil, err
	}
	if _, ok := byType["webhook"]; ok {
		return nil, fmt.Errorf("server: an added event sink may not be named webhook; that is the built-in type")
	}
	sinks := map[string]eventsink.Configured{}
	for _, c := range cfg.Sinks {
		var s adapter.EventSink
		if c.Type == "webhook" {
			w, err := webhook.New(webhook.Options{Name: c.Name, URL: c.URL, Secret: c.Secret})
			if err != nil {
				return nil, fmt.Errorf("server: %w", err)
			}
			s = w
		} else if a, ok := byType[c.Type]; ok {
			s = a
		} else {
			return nil, fmt.Errorf("server: event sink %q has unknown type %q (the built-in type is webhook; add others with WithEventSink)", c.Name, c.Type)
		}
		sinks[c.Name] = eventsink.Configured{Sink: s, Type: c.Type, URL: c.URL, Types: c.Types}
	}
	return sinks, nil
}
