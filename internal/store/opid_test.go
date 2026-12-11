package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

var malformedOpIDs = []string{"", "x", "not-a-uuid", "' OR 1=1 --", "00000000-0000-4000-8000-00000000000", "00000000-0000-4000-8000-0000000000000", strings.Repeat("a", 4096)}

// TestMalformedOperationIDIsNotFound checks that an id that is not a UUID is
// ErrNotFound (or "not updated") for every operation lookup by id, and that
// the store never sends it to the database: the schema is gone, so any query
// would fail.
func TestMalformedOperationIDIsNotFound(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	if err := s.DropSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range malformedOpIDs {
		if store.ValidOperationID(id) {
			t.Errorf("ValidOperationID(%q) = true", id)
		}
		if _, err := s.GetOperation(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("GetOperation(%q): %v, want ErrNotFound", id, err)
		}
		if ok, err := s.FinishWaitingOperation(ctx, id, store.OpCancelled, "m"); ok || err != nil {
			t.Errorf("FinishWaitingOperation(%q) = %v, %v", id, ok, err)
		}
		if ok, err := s.SetOperationGateRef(ctx, id, "ref"); ok || err != nil {
			t.Errorf("SetOperationGateRef(%q) = %v, %v", id, ok, err)
		}
		if err := s.FinishOperation(ctx, id, store.OpFailed, "m"); err != nil {
			t.Errorf("FinishOperation(%q): %v", id, err)
		}
		if err := s.SetOperationMessage(ctx, id, "m"); err != nil {
			t.Errorf("SetOperationMessage(%q): %v", id, err)
		}
	}
}

// TestMalformedOperationIDInTx checks the transaction forms.
func TestMalformedOperationIDInTx(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	op := waitingOp(t, s, store.OpWaitingApproval)
	for _, id := range malformedOpIDs {
		err := s.InTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.GetOperationForUpdate(id); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetOperationForUpdate(%q): %v, want ErrNotFound", id, err)
			}
			if ok, err := tx.StartWaitingOperation(id, 2); ok || err != nil {
				t.Errorf("StartWaitingOperation(%q) = %v, %v", id, ok, err)
			}
			if ok, err := tx.FinishWaitingOperation(id, store.OpCancelled, "m"); ok || err != nil {
				t.Errorf("FinishWaitingOperation(%q) = %v, %v", id, ok, err)
			}
			if err := tx.FinishOperation(id, store.OpFailed, "m"); err != nil {
				t.Errorf("tx.FinishOperation(%q): %v", id, err)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%q: %v", id, err)
		}
	}
	// A well-formed id still works, in upper case too.
	got, err := s.GetOperation(ctx, strings.ToUpper(op.ID))
	if err != nil || got.ID != op.ID {
		t.Fatalf("GetOperation(upper) = %v, %v", got.ID, err)
	}
	// SupersedeOthers with keep = "" ends every unfinished operation.
	mustTx(t, s, func(tx *store.Tx) error { return tx.SupersedeOthers(op.Cluster, op.Instance, "") })
	if got, _ := s.GetOperation(ctx, op.ID); got.State != store.OpSuperseded {
		t.Errorf("state after SupersedeOthers(keep='') = %s", got.State)
	}
}
