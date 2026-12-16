package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Gauges is a point-in-time view of the farm for the metrics sampler.
type Gauges struct {
	LeasesActive, Running, OpenRegressions, PoolTotal, InUse int
	Pending                                                  map[string]int     // pending+dispatched jobs by tier
	OldestPending                                            map[string]float64 // seconds since submission of the oldest regression with pending jobs, by tier
}

func (s *Store) Gauges(ctx context.Context) (Gauges, error) {
	g := Gauges{Pending: map[string]int{}, OldestPending: map[string]float64{}}
	err := s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM license_leases WHERE released_at IS NULL),
		(SELECT count(*) FROM jobs WHERE status='running'),
		(SELECT count(*) FROM regressions WHERE finished_at IS NULL),
		COALESCE((SELECT total FROM license_snapshots ORDER BY at DESC LIMIT 1),0),
		COALESCE((SELECT in_use FROM license_snapshots ORDER BY at DESC LIMIT 1),0)`).
		Scan(&g.LeasesActive, &g.Running, &g.OpenRegressions, &g.PoolTotal, &g.InUse)
	if err != nil {
		return g, err
	}
	rows, err := s.pool.Query(ctx, `SELECT r.tier, count(*), extract(epoch FROM now() - min(r.submitted_at))::float8
		FROM jobs j JOIN regressions r ON r.id=j.regression_id WHERE j.status IN ('pending','dispatched') GROUP BY r.tier`)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	for rows.Next() {
		var tier string
		var n int
		var age float64
		if err := rows.Scan(&tier, &n, &age); err != nil {
			return g, err
		}
		g.Pending[tier], g.OldestPending[tier] = n, age
	}
	return g, rows.Err()
}

// OldestEventSince returns the timestamp of the oldest event recorded after t.
func (s *Store) OldestEventSince(ctx context.Context, t time.Time) (at time.Time, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT min(at) FROM job_events WHERE at > $1 HAVING count(*) > 0`, t).Scan(&at)
	if err == pgx.ErrNoRows {
		return at, false, nil
	}
	return at, err == nil, err
}
