package store

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditEntry is one audit row. Before and After never hold credentials.
type AuditEntry struct {
	ID         int64           `db:"id" json:"id"`
	At         time.Time       `db:"at" json:"at"`
	Actor      string          `db:"actor" json:"actor"`
	Action     string          `db:"action" json:"action"`
	ObjectKind string          `db:"object_kind" json:"object_kind"`
	ObjectKey  string          `db:"object_key" json:"object_key"`
	Before     any             `db:"-" json:"before,omitempty"`
	After      any             `db:"-" json:"after,omitempty"`
	BeforeRaw  json.RawMessage `db:"before" json:"-"`
	AfterRaw   json.RawMessage `db:"after" json:"-"`
}

// AuditFilter narrows ListAudit. Object is "<kind>/<key>".
type AuditFilter struct {
	Object string
	Actor  string
}

// Audit writes an audit row in the transaction.
func (t *Tx) Audit(e AuditEntry) error {
	before, err := marshalOrNil(e.Before)
	if err != nil {
		return err
	}
	after, err := marshalOrNil(e.After)
	if err != nil {
		return err
	}
	return t.Exec(`INSERT INTO audit_log (actor, action, object_kind, object_key, before, after) VALUES ($1, $2, $3, $4, $5, $6)`,
		e.Actor, e.Action, e.ObjectKind, e.ObjectKey, before, after)
}

func marshalOrNil(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// ListAudit lists audit rows, newest first.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter, p Page) ([]AuditEntry, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	var before int64 = 1<<63 - 1
	if after != "" {
		if before, err = strconv.ParseInt(after, 10, 64); err != nil {
			return nil, "", err
		}
	}
	kind, key, _ := strings.Cut(f.Object, "/")
	rows, err := s.pool.Query(ctx, `SELECT id, at, actor, action, object_kind, object_key, before, after FROM audit_log
		WHERE id < $1 AND ($2 = '' OR object_kind = $2) AND ($3 = '' OR object_key = $3) AND ($4 = '' OR actor = $4)
		ORDER BY id DESC LIMIT $5`, before, kind, key, f.Actor, p.limit()+1)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[AuditEntry])
	if err != nil {
		return nil, "", err
	}
	for i := range items {
		if len(items[i].BeforeRaw) > 0 {
			items[i].Before = items[i].BeforeRaw
		}
		if len(items[i].AfterRaw) > 0 {
			items[i].After = items[i].AfterRaw
		}
	}
	items, next := trim(items, p.limit(), func(e AuditEntry) string { return strconv.FormatInt(e.ID, 10) })
	return items, next, nil
}
