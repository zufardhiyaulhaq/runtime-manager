package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Event is one row of the outbox. SQL triggers write most events in the same
// transaction as the change; (*Tx).Event writes the rest. Data holds ids,
// names, states, messages, generations and an API path, never values or
// operation params.
type Event struct {
	ID          string          `db:"id"`
	Seq         int64           `db:"seq"`
	Type        string          `db:"type"`
	SubjectKind string          `db:"subject_kind"`
	SubjectKey  string          `db:"subject_key"`
	At          time.Time       `db:"at"`
	Data        json.RawMessage `db:"data"`
}

// Delivery states.
const (
	DeliveryPending   = "PENDING"
	DeliveryDelivered = "DELIVERED"
	DeliveryDead      = "DEAD"
)

// SinkFilter names a sink and the event types it wants. A type matches when
// it starts with one of Types; an empty Types matches every event.
type SinkFilter struct {
	Name  string
	Types []string
	// stored is true for a webhook of the table event_sinks.
	stored bool
}

func (f SinkFilter) wants(typ string) bool {
	if len(f.Types) == 0 {
		return true
	}
	for _, p := range f.Types {
		if strings.HasPrefix(typ, p) {
			return true
		}
	}
	return false
}

// Delivery is one event that one sink still has to receive.
type Delivery struct {
	EventID  string
	Sink     string
	Attempts int
	Event    Event
}

// Event writes an event in the transaction. data is marshalled to a JSON
// object; nil gives {}. The caller must not put values, params or secrets in
// data.
func (t *Tx) Event(typ, subjectKind, subjectKey string, data any) error {
	body := []byte(`{}`)
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		body = b
	}
	return t.Exec(`INSERT INTO events (type, subject_kind, subject_key, data) VALUES ($1, $2, $3, $4::jsonb)`,
		typ, subjectKind, subjectKey, string(body))
}

// fanOutBatch is the most events one FanOut transaction handles.
const fanOutBatch = 500

// FanOut gives every event that was not fanned out yet one delivery row per
// sink that wants it, and marks the event fanned out, in one transaction per
// batch. The sinks are the ones of config and the webhooks of the table
// event_sinks; config wins when both have a name. Each transaction reads the table
// and holds its rows, so a webhook that is deleted gets no row after that, and
// when the table cannot be read no event is marked. It uses the fanned_out flag, not a
// seq cursor, so an event whose transaction commits late is still picked up by a later
// call. A sink that is added later gets only events fanned out after that. It returns
// how many events it fanned out.
func (s *Store) FanOut(ctx context.Context, config []SinkFilter) (int, error) {
	total := 0
	for {
		n, err := s.fanOutOnce(ctx, config)
		total += n
		if err != nil || n < fanOutBatch {
			return total, err
		}
	}
}

func (s *Store) fanOutOnce(ctx context.Context, config []SinkFilter) (n int, err error) {
	err = s.InTx(ctx, func(tx *Tx) error {
		sinks, err := tx.sinkFilters(config)
		if err != nil {
			return err
		}
		rows, err := tx.tx.Query(tx.ctx, `SELECT id::text, type FROM events WHERE NOT fanned_out
			ORDER BY seq LIMIT $1 FOR UPDATE SKIP LOCKED`, fanOutBatch)
		if err != nil {
			return err
		}
		var ids, dIDs, dSinks []string
		var dStored []bool
		for rows.Next() {
			var id, typ string
			if err := rows.Scan(&id, &typ); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			for _, f := range sinks {
				if f.wants(typ) {
					dIDs = append(dIDs, id)
					dSinks = append(dSinks, f.Name)
					dStored = append(dStored, f.stored)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if len(dIDs) > 0 {
			if err := tx.Exec(`INSERT INTO event_deliveries (event_id, sink, stored)
				SELECT * FROM unnest($1::uuid[], $2::text[], $3::boolean[]) ON CONFLICT DO NOTHING`, dIDs, dSinks, dStored); err != nil {
				return err
			}
		}
		n = len(ids)
		return tx.Exec(`UPDATE events SET fanned_out = true WHERE id = ANY($1::uuid[])`, ids)
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// sinkFilters adds the webhooks of the table event_sinks to config and holds their
// rows until the transaction ends.
func (t *Tx) sinkFilters(config []SinkFilter) ([]SinkFilter, error) {
	out := slices.Clone(config)
	rows, err := t.tx.Query(t.ctx, `SELECT name, types FROM event_sinks ORDER BY name FOR SHARE`)
	if err != nil {
		return nil, err
	}
	f := SinkFilter{stored: true}
	_, err = pgx.ForEachRow(rows, []any{&f.Name, &f.Types}, func() error {
		if !slices.ContainsFunc(config, func(c SinkFilter) bool { return c.Name == f.Name }) {
			out = append(out, f)
		}
		f.Types = nil // the next row must not write into this list
		return nil
	})
	return out, err
}

// DueDeliveries lists PENDING deliveries whose next_at is not after now,
// with their events: up to limit per sink, the oldest next_at first. The
// limit is per sink so a sink with many old due rows (one that is down)
// never fills the batch and holds back the other sinks.
func (s *Store) DueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	rows, err := s.pool.Query(ctx, `SELECT sink, attempts, id, seq, type, subject_kind, subject_key, at, data FROM (
			SELECT d.sink, d.attempts, d.next_at, e.id::text AS id, e.seq, e.type, e.subject_kind, e.subject_key, e.at, e.data,
				row_number() OVER (PARTITION BY d.sink ORDER BY d.next_at, e.seq) AS n
			FROM event_deliveries d JOIN events e ON e.id = d.event_id
			WHERE d.state = 'PENDING' AND d.next_at <= $1) due
		WHERE n <= $2
		ORDER BY next_at, seq, sink`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		e := &d.Event
		if err := rows.Scan(&d.Sink, &d.Attempts, &e.ID, &e.Seq, &e.Type, &e.SubjectKind, &e.SubjectKey, &e.At, &e.Data); err != nil {
			return nil, err
		}
		d.EventID = e.ID
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkDelivered records that the sink received the event.
func (s *Store) MarkDelivered(ctx context.Context, eventID, sink string) error {
	_, err := s.pool.Exec(ctx, `UPDATE event_deliveries SET state = 'DELIVERED', attempts = attempts + 1, last_error = ''
		WHERE event_id = $1::uuid AND sink = $2 AND state = 'PENDING'`, eventID, sink)
	return err
}

// MarkFailed records a failed send: one more attempt, the error and the time
// of the next try. dead ends the delivery as DEAD; it is never tried again.
// msg must name the method, the redacted URL and the status, never a body.
func (s *Store) MarkFailed(ctx context.Context, eventID, sink, msg string, next time.Time, dead bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE event_deliveries SET attempts = attempts + 1, last_error = $3, next_at = $4,
			state = CASE WHEN $5 THEN 'DEAD' ELSE 'PENDING' END
		WHERE event_id = $1::uuid AND sink = $2 AND state = 'PENDING'`, eventID, sink, msg, next, dead)
	return err
}

// DropUnknownDeliveries deletes every delivery of a sink that gets no events any more: a
// sink that was removed from config, and a webhook of the table event_sinks that is
// hidden now or is gone. So a sink never gets the events of another one with its name.
func (s *Store) DropUnknownDeliveries(ctx context.Context, config []string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM event_deliveries d WHERE d.stored = (d.sink = ANY($1::text[]))
		OR (d.stored AND NOT EXISTS (SELECT 1 FROM event_sinks s WHERE s.name = d.sink))`, noNil(config))
	return err
}

// PurgeEvents deletes events older than before that were fanned out and
// have no PENDING delivery, with their deliveries. It returns how many
// events it deleted.
func (s *Store) PurgeEvents(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM events e WHERE e.at < $1 AND e.fanned_out
		AND NOT EXISTS (SELECT 1 FROM event_deliveries d WHERE d.event_id = e.id AND d.state = 'PENDING')`, before)
	return int(tag.RowsAffected()), err
}

// DeliveryCounts counts PENDING deliveries per sink, for metrics.
func (s *Store) DeliveryCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT sink, count(*) FROM event_deliveries WHERE state = 'PENDING' GROUP BY sink`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var sink string
		var n int
		if err := rows.Scan(&sink, &n); err != nil {
			return nil, err
		}
		out[sink] = n
	}
	return out, rows.Err()
}
