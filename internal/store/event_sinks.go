package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// EventSink is a webhook that was added through the API. Types are prefixes of event
// types, and none means every event. SecretRef points into a CredentialStore. RV names
// one state of one row and never comes back.
type EventSink struct {
	Name      string    `db:"name" json:"name"`
	URL       string    `db:"url" json:"url"`
	Types     []string  `db:"types" json:"types"`
	SecretRef string    `db:"secret_ref" json:"-"`
	RV        int64     `db:"rv" json:"-"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

const eventSinkCols = `name, url, types, secret_ref, rv, created_at, updated_at`

// GetEventSink reads one webhook.
func (s *Store) GetEventSink(ctx context.Context, name string) (EventSink, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+eventSinkCols+` FROM event_sinks WHERE name = $1`, name)
	return one[EventSink](rows, err)
}

// ListEventSinks lists every webhook by name.
func (s *Store) ListEventSinks(ctx context.Context) ([]EventSink, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+eventSinkCols+` FROM event_sinks ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[EventSink])
}

// CreateEventSink inserts a webhook.
func (t *Tx) CreateEventSink(e EventSink) (EventSink, error) {
	rows, err := t.tx.Query(t.ctx, `INSERT INTO event_sinks (name, url, types, secret_ref)
		VALUES ($1, $2, $3, $4) RETURNING `+eventSinkCols, e.Name, e.URL, noNil(e.Types), e.SecretRef)
	return one[EventSink](rows, err)
}

const lockEventSink = `SELECT rv FROM event_sinks WHERE name = $1 FOR UPDATE`

// UpdateEventSink writes every field but the name when the rv of the row equals
// ifMatch.
func (t *Tx) UpdateEventSink(e EventSink, ifMatch int64) (EventSink, error) {
	if err := t.lockRV(lockEventSink, ifMatch, e.Name); err != nil {
		return EventSink{}, err
	}
	rows, err := t.tx.Query(t.ctx, `UPDATE event_sinks SET url = $2, types = $3, secret_ref = $4,
		rv = nextval('event_sinks_rv'), updated_at = now() WHERE name = $1 RETURNING `+eventSinkCols,
		e.Name, e.URL, noNil(e.Types), e.SecretRef)
	return one[EventSink](rows, err)
}

// DeleteEventSink deletes a webhook when its rv equals ifMatch. It waits for a FanOut
// that gives events to it. The caller deletes its deliveries in the same transaction
// (DeleteDeliveries), so none is left.
func (t *Tx) DeleteEventSink(name string, ifMatch int64) error {
	if err := t.lockRV(lockEventSink, ifMatch, name); err != nil {
		return err
	}
	return t.Exec(`DELETE FROM event_sinks WHERE name = $1`, name)
}

// DeleteDeliveries deletes every delivery of a sink, sent or not.
func (t *Tx) DeleteDeliveries(sink string) error {
	return t.Exec(`DELETE FROM event_deliveries WHERE sink = $1`, sink)
}

// SinkStat is what the deliveries of a sink say about it. They are deleted after 7
// days, so it looks back at most that long.
type SinkStat struct {
	// Pending events wait for their first or their next send. Dead ones were given up.
	Pending int
	Dead    int
	// Failing is true when an event waits after a failed send.
	Failing bool
	// LastError is the error of an event that waits, or else of a dead one. It is ""
	// when no send failed.
	LastError string
	// LastDelivered is the time of the newest event that was sent.
	LastDelivered *time.Time
}

// SinkStats returns the stat of each sink that has a delivery.
func (s *Store) SinkStats(ctx context.Context) (map[string]SinkStat, error) {
	rows, err := s.pool.Query(ctx, `SELECT d.sink,
			count(*) FILTER (WHERE d.state = 'PENDING'),
			count(*) FILTER (WHERE d.state = 'DEAD'),
			count(*) FILTER (WHERE d.state = 'PENDING' AND d.last_error <> '') > 0,
			coalesce((array_agg(d.last_error ORDER BY d.state = 'PENDING' DESC, d.next_at DESC, e.seq DESC)
				FILTER (WHERE d.state <> 'DELIVERED' AND d.last_error <> ''))[1], ''),
			max(e.at) FILTER (WHERE d.state = 'DELIVERED')
		FROM event_deliveries d JOIN events e ON e.id = d.event_id GROUP BY d.sink`)
	if err != nil {
		return nil, err
	}
	out := map[string]SinkStat{}
	var name string
	var st SinkStat
	_, err = pgx.ForEachRow(rows, []any{&name, &st.Pending, &st.Dead, &st.Failing, &st.LastError, &st.LastDelivered}, func() error {
		out[name] = st
		st.LastDelivered = nil
		return nil
	})
	return out, err
}

// noNil makes an empty list of nil, because a text[] column takes no NULL here.
func noNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}
