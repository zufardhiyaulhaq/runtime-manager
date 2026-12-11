package api_test

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/api"
)

// TestConcurrentChangeIs409: when Postgres ends a transaction as a deadlock
// victim (40P01) or for a serialization failure (40001), another change won.
// The client gets 409 and may retry; it is not a server error.
func TestConcurrentChangeIs409(t *testing.T) {
	h := &harness{t: t}
	for _, code := range []string{"40P01", "40001"} {
		err := fmt.Errorf("commit: %w", &pgconn.PgError{Code: code, Message: "deadlock detected"})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/v1/clusters/c1/instances/a", nil)
		api.StoreErrForTest(rec, req, err)
		if rec.Code != 409 {
			t.Errorf("%s: %d %s", code, rec.Code, rec.Body)
			continue
		}
		b := resp{rec}.json(t)
		if b["detail"] != "a concurrent change won; retry the request" {
			t.Errorf("%s: detail = %v", code, b["detail"])
		}
		h.checkSpec("PUT", "/v1/clusters/c1/instances/a", rec)
	}
	// Any other database error is still a 500.
	rec := httptest.NewRecorder()
	api.StoreErrForTest(rec, httptest.NewRequest("PUT", "/v1/clusters/c1/instances/a", nil), &pgconn.PgError{Code: "23502"})
	if rec.Code != 500 {
		t.Errorf("not-null violation: %d", rec.Code)
	}
}
