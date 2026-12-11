package server

import (
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

// buildSinks makes one sink per events.sinks entry, keyed by the entry name,
// and the type filter of each. Type webhook is the built-in sink; any other
// type must be the Name of an added sink. An added sink no entry names gets
// nothing.
func buildSinks(cfg config.Events, added []adapter.EventSink) (map[string]adapter.EventSink, []store.SinkFilter, error) {
	byType, err := byName("event sink", nil, added, adapter.EventSink.Name)
	if err != nil {
		return nil, nil, err
	}
	if _, ok := byType["webhook"]; ok {
		return nil, nil, fmt.Errorf("server: an added event sink may not be named webhook; that is the built-in type")
	}
	sinks := map[string]adapter.EventSink{}
	var filters []store.SinkFilter
	for _, c := range cfg.Sinks {
		var s adapter.EventSink
		if c.Type == "webhook" {
			w, err := webhook.New(webhook.Options{Name: c.Name, URL: c.URL, Secret: c.Secret})
			if err != nil {
				return nil, nil, fmt.Errorf("server: %w", err)
			}
			s = w
		} else if a, ok := byType[c.Type]; ok {
			s = a
		} else {
			return nil, nil, fmt.Errorf("server: event sink %q has unknown type %q (the built-in type is webhook; add others with WithEventSink)", c.Name, c.Type)
		}
		sinks[c.Name] = s
		filters = append(filters, store.SinkFilter{Name: c.Name, Types: c.Types})
	}
	return sinks, filters, nil
}
