package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Operation states.
const (
	OpRunning         = "RUNNING"
	OpWaitingApproval = "WAITING_APPROVAL"
	OpSucceeded       = "SUCCEEDED"
	OpFailed          = "FAILED"
	OpSuperseded      = "SUPERSEDED"
	OpCancelled       = "CANCELLED"
)

// Operation is a long-running task.
type Operation struct {
	ID               string          `db:"id" json:"id"`
	Kind             string          `db:"kind" json:"kind"`
	Cluster          string          `db:"cluster" json:"cluster"`
	Instance         string          `db:"instance" json:"instance"`
	TargetGeneration int64           `db:"target_generation" json:"target_generation"`
	State            string          `db:"state" json:"state"`
	ApprovalRef      string          `db:"approval_ref" json:"approval_ref"`
	Message          string          `db:"message" json:"message"`
	Actor            string          `db:"actor" json:"actor"`
	Params           json.RawMessage `db:"params" json:"params"`
	CreatedAt        time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt        time.Time       `db:"updated_at" json:"updated_at"`
	FinishedAt       *time.Time      `db:"finished_at" json:"finished_at"`
	StartedAt        *time.Time      `db:"started_at" json:"started_at"`
	Gate             string          `db:"gate" json:"gate"`
	GateRef          string          `db:"gate_ref" json:"gate_ref"`
}

const opCols = `id::text AS id, kind, cluster, instance, target_generation, state, approval_ref, message, actor, params, created_at, updated_at, finished_at, started_at, gate, gate_ref`

// OperationFilter narrows ListOperations.
type OperationFilter struct {
	Cluster string
	State   string
}

// CreateOperation inserts an operation.
func (t *Tx) CreateOperation(o Operation) (Operation, error) {
	if o.State == "" {
		o.State = OpRunning
	}
	if len(o.Params) == 0 {
		o.Params = json.RawMessage(`{}`)
	}
	rows, err := t.tx.Query(t.ctx, `INSERT INTO operations (kind, cluster, instance, target_generation, state, approval_ref, actor, params, gate, gate_ref, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, CASE WHEN $5 = 'RUNNING' THEN now() END) RETURNING `+opCols,
		o.Kind, o.Cluster, o.Instance, o.TargetGeneration, o.State, o.ApprovalRef, o.Actor, string(o.Params), o.Gate, o.GateRef)
	return one[Operation](rows, err)
}

// SupersedeRunning ends the unfinished operations of an instance.
func (t *Tx) SupersedeRunning(cluster, instance string) error {
	return t.SupersedeOthers(cluster, instance, "")
}

// SupersedeWaiting ends the operations of an instance that wait for
// approval. A new request that waits uses it: a running operation goes on
// until the new change is approved.
func (t *Tx) SupersedeWaiting(cluster, instance string) error {
	return t.Exec(`UPDATE operations SET state = 'SUPERSEDED', message = 'a newer change replaced it', finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance = $2 AND state = 'WAITING_APPROVAL'`, cluster, instance)
}

// SupersedeWaitingIDs is SupersedeWaiting with its own message, and it
// returns the ids of the operations it ended.
func (t *Tx) SupersedeWaitingIDs(cluster, instance, msg string) ([]string, error) {
	rows, err := t.tx.Query(t.ctx, `UPDATE operations SET state = 'SUPERSEDED', message = $3, finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance = $2 AND state = 'WAITING_APPROVAL' RETURNING id::text`, cluster, instance, msg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SupersedeWaitingClusterOperations ends the operations of a kind that
// belong to the cluster itself (not to an instance) and wait for approval. A
// new request of the same kind uses it. namespace, when set, limits it to
// the operations for that namespace (params.request.namespace). A running
// operation is never touched.
func (t *Tx) SupersedeWaitingClusterOperations(cluster, kind, namespace string) error {
	return t.Exec(`UPDATE operations SET state = 'SUPERSEDED', message = 'a newer change replaced it', finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance = '' AND kind = $2 AND state = 'WAITING_APPROVAL'
		AND ($3 = '' OR params->'request'->>'namespace' = $3)`, cluster, kind, namespace)
}

// SupersedeOthers ends the unfinished operations of an instance, except the
// operation keep. An approved change uses it: its own Operation is the one
// that goes on.
func (t *Tx) SupersedeOthers(cluster, instance, keep string) error {
	return t.Exec(`UPDATE operations SET state = 'SUPERSEDED', message = 'a newer change replaced it', finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance = $2 AND state IN ('RUNNING', 'WAITING_APPROVAL') AND id IS DISTINCT FROM NULLIF($3, '')::uuid`, cluster, instance, keep)
}

// ValidOperationID reports whether id is a UUID in the 8-4-4-4-12 hex form.
// Every lookup by id checks it first, so a malformed id never reaches the
// database: it is ErrNotFound (or "not updated") at once.
func ValidOperationID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// GetOperation reads one operation; a malformed id is ErrNotFound.
func (s *Store) GetOperation(ctx context.Context, id string) (Operation, error) {
	if !ValidOperationID(id) {
		return Operation{}, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT `+opCols+` FROM operations WHERE id = $1::uuid`, id)
	return one[Operation](rows, err)
}

// RunningOperation returns the unfinished operation of an instance, if any.
func (s *Store) RunningOperation(ctx context.Context, cluster, instance string) (*Operation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+opCols+` FROM operations WHERE cluster = $1 AND instance = $2 AND state = 'RUNNING' ORDER BY created_at DESC LIMIT 1`, cluster, instance)
	o, err := one[Operation](rows, err)
	if err == ErrNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// ListOperations lists operations, newest first.
func (s *Store) ListOperations(ctx context.Context, f OperationFilter, p Page) ([]Operation, string, error) {
	after, err := p.after()
	if err != nil {
		return nil, "", err
	}
	// The cursor is "<created_at RFC3339Nano>|<id>".
	q := `SELECT ` + opCols + ` FROM operations WHERE ($1 = '' OR cluster = $1) AND ($2 = '' OR state = $2)`
	args := []any{f.Cluster, f.State}
	if after != "" {
		ts, id, _ := cut(after)
		t, perr := time.Parse(time.RFC3339Nano, ts)
		if perr != nil {
			return nil, "", perr
		}
		q += ` AND (created_at, id::text) < ($3, $4)`
		args = append(args, t, id)
	}
	q += ` ORDER BY created_at DESC, id::text DESC LIMIT ` + itoa(p.limit()+1)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[Operation])
	if err != nil {
		return nil, "", err
	}
	items, next := trim(items, p.limit(), func(o Operation) string { return o.CreatedAt.Format(time.RFC3339Nano) + "|" + o.ID })
	return items, next, nil
}

// FinishOperation sets a final state and message.
func (s *Store) FinishOperation(ctx context.Context, id, state, msg string) error {
	if !ValidOperationID(id) {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE operations SET state = $2, message = $3, finished_at = now(), updated_at = now() WHERE id = $1::uuid AND state = 'RUNNING'`, id, state, msg)
	return err
}

// FinishOperation sets a final state and message inside the transaction.
func (t *Tx) FinishOperation(id, state, msg string) error {
	if !ValidOperationID(id) {
		return nil
	}
	return t.Exec(`UPDATE operations SET state = $2, message = $3, finished_at = now(), updated_at = now() WHERE id = $1::uuid AND state = 'RUNNING'`, id, state, msg)
}

// SetOperationMessage updates a running operation's message.
func (s *Store) SetOperationMessage(ctx context.Context, id, msg string) error {
	if !ValidOperationID(id) {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE operations SET message = $2, updated_at = now() WHERE id = $1::uuid AND state = 'RUNNING' AND message <> $2`, id, msg)
	return err
}

// ProgressOperation records that a pass worked on a running operation at now: it
// sets the message and adds the time since the last such call to the active time,
// at most maxStep and 0 on the first call. So an outage, in which no pass works on
// the operation, adds at most maxStep, whatever its length. With reset the active
// time starts again at 0. It returns the active time, or 0 when the operation does
// not run any more.
//
// The 2 columns are not in Operation: they are not part of the API.
func (s *Store) ProgressOperation(ctx context.Context, id, msg string, now time.Time, maxStep time.Duration, reset bool) (time.Duration, error) {
	if !ValidOperationID(id) {
		return 0, nil
	}
	var ms int64
	err := s.pool.QueryRow(ctx, `UPDATE operations SET message = $2, last_attempt_at = $3,
		active_ms = CASE WHEN $5 THEN 0 ELSE active_ms + LEAST($4, GREATEST(0, COALESCE(round(extract(epoch FROM $3 - last_attempt_at) * 1000), 0)))::bigint END,
		updated_at = CASE WHEN message <> $2 THEN now() ELSE updated_at END
		WHERE id = $1::uuid AND state = 'RUNNING' RETURNING active_ms`, id, msg, now, maxStep.Milliseconds(), reset).Scan(&ms)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return time.Duration(ms) * time.Millisecond, err
}

// PurgeOperations deletes finished operations older than before.
func (s *Store) PurgeOperations(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM operations WHERE finished_at IS NOT NULL AND finished_at < $1`, before)
	return tag.RowsAffected(), err
}

// CountOperations counts operations by state, for metrics.
func (s *Store) CountOperations(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT state, count(*) FROM operations GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// RunningClusterOperation returns the unfinished operation of a kind that
// belongs to the cluster itself (not to an instance), if any. It runs the
// Tx version in its own transaction, so the query lives in one place.
func (s *Store) RunningClusterOperation(ctx context.Context, cluster, kind string) (op *Operation, err error) {
	err = s.InTx(ctx, func(tx *Tx) error {
		op, err = tx.RunningClusterOperation(cluster, kind)
		return err
	})
	return op, err
}

// RunningClusterOperation is the same read inside the transaction.
func (t *Tx) RunningClusterOperation(cluster, kind string) (*Operation, error) {
	rows, err := t.tx.Query(t.ctx, `SELECT `+opCols+` FROM operations WHERE cluster = $1 AND instance = '' AND kind = $2 AND state = 'RUNNING'
		ORDER BY created_at DESC LIMIT 1`, cluster, kind)
	o, err := one[Operation](rows, err)
	if err == ErrNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// FinishClusterOperations ends every running operation of a kind that belongs
// to the cluster itself.
func (t *Tx) FinishClusterOperations(cluster, kind, state, msg string) error {
	return t.Exec(`UPDATE operations SET state = $3, message = $4, finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance = '' AND kind = $2 AND state = 'RUNNING'`, cluster, kind, state, msg)
}

// FinishWaitingClusterOperations ends every operation of a kind that belongs
// to the cluster itself and still waits for approval.
func (t *Tx) FinishWaitingClusterOperations(cluster, kind, state, msg string) error {
	return t.Exec(`UPDATE operations SET state = $3, message = $4, finished_at = now(), updated_at = now()
		WHERE cluster = $1 AND instance = '' AND kind = $2 AND state = 'WAITING_APPROVAL'`, cluster, kind, state, msg)
}

// GetOperationForUpdate reads and locks an operation row.
func (t *Tx) GetOperationForUpdate(id string) (Operation, error) {
	if !ValidOperationID(id) {
		return Operation{}, ErrNotFound
	}
	rows, err := t.tx.Query(t.ctx, `SELECT `+opCols+` FROM operations WHERE id = $1::uuid FOR UPDATE`, id)
	return one[Operation](rows, err)
}

// StartWaitingOperation moves an operation from WAITING_APPROVAL to RUNNING
// and sets its target generation and start time. It returns false when the
// operation was not waiting, so only one decision wins.
func (t *Tx) StartWaitingOperation(id string, targetGen int64) (bool, error) {
	if !ValidOperationID(id) {
		return false, nil
	}
	tag, err := t.tx.Exec(t.ctx, `UPDATE operations SET state = 'RUNNING', target_generation = $2, started_at = now(), updated_at = now()
		WHERE id = $1::uuid AND state = 'WAITING_APPROVAL'`, id, targetGen)
	return tag.RowsAffected() == 1, err
}

// FinishWaitingOperation ends an operation that is still WAITING_APPROVAL.
// It returns false when the operation was not waiting.
func (t *Tx) FinishWaitingOperation(id, state, msg string) (bool, error) {
	if !ValidOperationID(id) {
		return false, nil
	}
	tag, err := t.tx.Exec(t.ctx, `UPDATE operations SET state = $2, message = $3, finished_at = now(), updated_at = now()
		WHERE id = $1::uuid AND state = 'WAITING_APPROVAL'`, id, state, msg)
	return tag.RowsAffected() == 1, err
}

// FinishWaitingOperation ends an operation that is still WAITING_APPROVAL.
// It returns false when the operation was not waiting.
func (s *Store) FinishWaitingOperation(ctx context.Context, id, state, msg string) (bool, error) {
	if !ValidOperationID(id) {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE operations SET state = $2, message = $3, finished_at = now(), updated_at = now()
		WHERE id = $1::uuid AND state = 'WAITING_APPROVAL'`, id, state, msg)
	return tag.RowsAffected() == 1, err
}

// WaitingOperations lists the operations waiting for approval, oldest first.
func (s *Store) WaitingOperations(ctx context.Context) ([]Operation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+opCols+` FROM operations WHERE state = 'WAITING_APPROVAL' ORDER BY created_at, id::text`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Operation])
}

// SetOperationGateRef stores the approval system's reference for a waiting
// operation. It never replaces a ref that is already set. It returns false
// when the operation already has a ref or is not waiting.
func (s *Store) SetOperationGateRef(ctx context.Context, id, ref string) (bool, error) {
	if !ValidOperationID(id) {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE operations SET gate_ref = $2, updated_at = now()
		WHERE id = $1::uuid AND gate_ref = '' AND state = 'WAITING_APPROVAL'`, id, ref)
	return tag.RowsAffected() == 1, err
}
