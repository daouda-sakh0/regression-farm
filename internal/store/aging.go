package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// AgeStarved raises, by one tier step and only once, every unfinished nightly regression
// that was submitted more than age ago and still has pending jobs. Already-created
// Kubernetes Jobs keep their priority; jobs dispatched from now on use the raised tier.
func (s *Store) AgeStarved(ctx context.Context, age time.Duration) ([]string, error) {
	rows, err := s.pool.Query(ctx, `UPDATE regressions r SET boost=boost+1
		WHERE r.tier='nightly' AND r.boost=0 AND r.finished_at IS NULL AND r.submitted_at < now() - make_interval(secs => $1)
		  AND EXISTS (SELECT 1 FROM jobs j WHERE j.regression_id=r.id AND j.status='pending')
		RETURNING r.id::text`, age.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
