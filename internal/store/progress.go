package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"regression-farm/internal/aggregate"
)

// RegressionEvents returns a regression's job count and its lifecycle events, for the aggregator.
func (s *Store) RegressionEvents(ctx context.Context, regID string) (total int, evs []aggregate.Ev, err error) {
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE regression_id=$1::uuid`, regID).Scan(&total); err != nil {
		return
	}
	rows, err := s.pool.Query(ctx, `SELECT e.job_id::text, e.attempt, e.type, COALESCE(e.detail->>'outcome','')
		FROM job_events e JOIN jobs j ON j.id=e.job_id WHERE j.regression_id=$1::uuid`, regID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var e aggregate.Ev
		if err = rows.Scan(&e.Job, &e.Attempt, &e.Type, &e.Outcome); err != nil {
			return
		}
		evs = append(evs, e)
	}
	return total, evs, rows.Err()
}

// TouchedRegressions lists regressions with an event at or after since, plus every regression
// that has no progress row yet (new submissions show up before their first event).
func (s *Store) TouchedRegressions(ctx context.Context, since time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT j.regression_id::text FROM job_events e JOIN jobs j ON j.id=e.job_id WHERE e.at >= $1
		UNION SELECT r.id::text FROM regressions r WHERE NOT EXISTS (SELECT 1 FROM regression_progress p WHERE p.regression_id=r.id)`, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// UpsertProgress writes a regression's aggregated counts.
func (s *Store) UpsertProgress(ctx context.Context, regID string, total int, c aggregate.Counts) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO regression_progress(regression_id,total,queued,running,passed,failed_design,flaky,infra_exhausted,pass_rate,done,updated_at)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,$7,$8,$9,$10,now())
		ON CONFLICT (regression_id) DO UPDATE SET total=EXCLUDED.total, queued=EXCLUDED.queued, running=EXCLUDED.running,
		passed=EXCLUDED.passed, failed_design=EXCLUDED.failed_design, flaky=EXCLUDED.flaky, infra_exhausted=EXCLUDED.infra_exhausted,
		pass_rate=EXCLUDED.pass_rate, done=EXCLUDED.done, updated_at=EXCLUDED.updated_at`,
		regID, total, c.Queued, c.Running, c.Passed, c.FailedDesign, c.Flaky, c.InfraExhausted, c.PassRate(), c.Done(total))
	return err
}

// StoredProgress reads the aggregator's progress row; ok is false if there is none yet.
func (s *Store) StoredProgress(ctx context.Context, regID string) (p Progress, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT p.total,p.queued,p.running,p.passed,p.failed_design,p.flaky,p.infra_exhausted,p.pass_rate::float8,p.done,
		r.submitted_at, r.finished_at FROM regression_progress p JOIN regressions r ON r.id=p.regression_id WHERE p.regression_id=$1::uuid`, regID).
		Scan(&p.Total, &p.Queued, &p.Running, &p.Passed, &p.FailedDesign, &p.Flaky, &p.InfraExhausted, &p.PassRate, &p.Done, &p.SubmittedAt, &p.FinishedAt)
	if err == pgx.ErrNoRows {
		return p, false, nil
	}
	return p, err == nil, err
}

// BackfillOutcomes writes outcome events that jobs finished before outcome events existed
// never got: a terminal job's outcome at its current attempt, and a "retry" outcome for the
// previous attempt of a re-queued job that has no events yet. Idempotent; returns rows written.
func (s *Store) BackfillOutcomes(ctx context.Context) (int, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO job_events(job_id,attempt,type,cause,detail)
		SELECT j.id, j.attempt, 'outcome', j.last_cause, jsonb_build_object('outcome', j.status) FROM jobs j
		WHERE j.status IN ('passed','failed_design','flaky','infra_exhausted')
		UNION ALL
		SELECT j.id, j.attempt-1, 'outcome', j.last_cause, '{"outcome":"retry"}'::jsonb FROM jobs j
		WHERE j.status IN ('pending','dispatched') AND j.attempt > 1
		  AND NOT EXISTS (SELECT 1 FROM job_events e WHERE e.job_id=j.id AND e.attempt=j.attempt)
		ON CONFLICT (job_id,attempt,type) DO NOTHING`)
	return int(tag.RowsAffected()), err
}
