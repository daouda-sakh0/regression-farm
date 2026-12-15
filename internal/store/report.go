package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"regression-farm/internal/report"
)

// TeamReportData gathers the raw rows for a team's report over regressions submitted since.
func (s *Store) TeamReportData(ctx context.Context, team string, since time.Time) (report.Data, error) {
	var d report.Data
	rows, err := s.pool.Query(ctx, `SELECT tier, extract(epoch FROM finished_at - submitted_at)::float8 FROM regressions
		WHERE team=$1 AND submitted_at >= $2 AND finished_at IS NOT NULL`, team, since)
	if err != nil {
		return d, err
	}
	d.Turnarounds, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (report.Turnaround, error) {
		var t report.Turnaround
		return t, r.Scan(&t.Tier, &t.Seconds)
	})
	if err != nil {
		return d, err
	}
	err = s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM regressions WHERE team=$1 AND submitted_at >= $2),
		count(j.id),
		count(*) FILTER (WHERE j.status='passed'),
		count(*) FILTER (WHERE j.status='failed_design'),
		count(*) FILTER (WHERE j.status='flaky'),
		count(*) FILTER (WHERE j.status='infra_exhausted')
		FROM regressions r JOIN jobs j ON j.regression_id=r.id WHERE r.team=$1 AND r.submitted_at >= $2`, team, since).
		Scan(&d.Submitted, &d.Jobs.Total, &d.Jobs.Passed, &d.Jobs.FailedDesign, &d.Jobs.Flaky, &d.Jobs.InfraExhausted)
	if err != nil {
		return d, err
	}
	err = s.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE e.cause LIKE 'infra:%')
		FROM regressions r JOIN jobs j ON j.regression_id=r.id JOIN job_events e ON e.job_id=j.id
		WHERE r.team=$1 AND r.submitted_at >= $2 AND e.type='finished'`, team, since).Scan(&d.Attempts, &d.InfraAttempts)
	return d, err
}
