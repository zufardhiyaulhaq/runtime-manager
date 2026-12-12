package store

import "context"

// OperationCounts are the Operation numbers of the overview page.
type OperationCounts struct {
	Running         int64 `json:"running"`
	WaitingApproval int64 `json:"waiting_approval"`
	Failed24h       int64 `json:"failed_24h"`
}

// Summary is what the overview page shows: counts only.
type Summary struct {
	Clusters   map[string]int64 `json:"clusters"`
	Instances  map[string]int64 `json:"instances"`
	Operations OperationCounts  `json:"operations"`
}

// Summary counts clusters by state, instances by health and Operations by
// state. Every instance counts, on any cluster and in any state, like the
// instance list. An empty health counts as "unknown". "Last 24 h" uses the
// database clock and the time the Operation finished.
func (s *Store) Summary(ctx context.Context) (Summary, error) {
	out := Summary{Clusters: map[string]int64{}, Instances: map[string]int64{}}
	if err := s.countBy(ctx, `SELECT state, count(*) FROM clusters GROUP BY state`, out.Clusters); err != nil {
		return Summary{}, err
	}
	if err := s.countBy(ctx, `SELECT COALESCE(NULLIF(health, ''), 'unknown'), count(*) FROM instances GROUP BY 1`, out.Instances); err != nil {
		return Summary{}, err
	}
	err := s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE state = 'RUNNING'),
		count(*) FILTER (WHERE state = 'WAITING_APPROVAL'),
		count(*) FILTER (WHERE state = 'FAILED' AND finished_at > now() - interval '24 hours')
		FROM operations`).Scan(&out.Operations.Running, &out.Operations.WaitingApproval, &out.Operations.Failed24h)
	if err != nil {
		return Summary{}, err
	}
	return out, nil
}

// countBy runs a query of (key, count) rows into m.
func (s *Store) countBy(ctx context.Context, sql string, m map[string]int64) error {
	rows, err := s.pool.Query(ctx, sql)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return err
		}
		m[k] = n
	}
	return rows.Err()
}
