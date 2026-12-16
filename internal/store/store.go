// Package store is the Postgres-backed system of record. Status changes are
// conditional updates so racing loops cannot both win.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"regression-farm/migrations"
)

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Terminal job statuses.
var Terminal = []string{"passed", "failed_design", "flaky", "infra_exhausted"}

var tierRank = map[string]int{"tapeout": 0, "critical": 1, "development": 2, "nightly": 3}

func ValidTier(t string) bool { _, ok := tierRank[t]; return ok }

type TestSpec struct {
	Name string `json:"name"`
	Seed int64  `json:"seed"`
}

type NewRegression struct {
	Owner, Team, Tier, Type, IdemKey string
	Tests                            []TestSpec
}

type Job struct {
	ID, RegressionID, Team, Tier, TestName string
	Seed                                   int64
	Attempt                                int
}

type Event struct {
	JobID    string
	Attempt  int
	Type     string
	Cause    string
	ExitCode *int
	Detail   map[string]any
}

type Progress struct {
	Total, Queued, Running, Passed, FailedDesign, Flaky, InfraExhausted int
	PassRate                                                            float64
	Done                                                                bool
	SubmittedAt                                                         time.Time
	FinishedAt                                                          *time.Time
}

func (p Progress) Terminal() int { return p.Passed + p.FailedDesign + p.Flaky + p.InfraExhausted }

// Migrate applies all migrations in order. They are recorded in schema_migrations.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY)`); err != nil {
		return err
	}
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		var done bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, n).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sql, _ := migrations.FS.ReadFile(n)
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", n, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations VALUES ($1)`, n); err != nil {
			tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// CreateRegression expands a regression into jobs. A repeated IdemKey returns the existing id.
func (s *Store) CreateRegression(ctx context.Context, r NewRegression) (id string, created bool, err error) {
	if r.IdemKey != "" {
		if err = s.pool.QueryRow(ctx, `SELECT id::text FROM regressions WHERE idempotency_key=$1`, r.IdemKey).Scan(&id); err == nil {
			return id, false, nil
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(ctx)
	var key *string
	if r.IdemKey != "" {
		key = &r.IdemKey
	}
	err = tx.QueryRow(ctx, `INSERT INTO regressions(owner,team,tier,type,idempotency_key) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (idempotency_key) DO NOTHING RETURNING id::text`, r.Owner, r.Team, r.Tier, r.Type, key).Scan(&id)
	if err == pgx.ErrNoRows { // lost an idempotency race
		tx.Rollback(ctx)
		err = s.pool.QueryRow(ctx, `SELECT id::text FROM regressions WHERE idempotency_key=$1`, r.IdemKey).Scan(&id)
		return id, false, err
	}
	if err != nil {
		return "", false, err
	}
	batch := &pgx.Batch{}
	for _, t := range r.Tests {
		batch.Queue(`INSERT INTO jobs(regression_id,test_name,seed) VALUES ($1,$2,$3)`, id, t.Name, t.Seed)
	}
	br := tx.SendBatch(ctx, batch)
	for range r.Tests {
		if _, err = br.Exec(); err != nil {
			br.Close()
			return "", false, err
		}
	}
	br.Close()
	return id, true, tx.Commit(ctx)
}

// ClaimDispatch moves up to limit pending jobs (of team, or all teams if "") to dispatched,
// highest tier first, then oldest regression first.
func (s *Store) ClaimDispatch(ctx context.Context, team string, limit int) ([]Job, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Effective tier = tier raised by the regression's starvation boost (see AgeStarved).
	rows, err := tx.Query(ctx, `SELECT j.id::text, j.regression_id::text, r.team,
		(ARRAY['tapeout','critical','development','nightly'])[GREATEST(0, CASE r.tier WHEN 'tapeout' THEN 0 WHEN 'critical' THEN 1 WHEN 'development' THEN 2 ELSE 3 END - r.boost) + 1],
		j.test_name, j.seed, j.attempt
		FROM jobs j JOIN regressions r ON r.id=j.regression_id
		WHERE j.status='pending' AND (j.retry_at IS NULL OR j.retry_at <= now()) AND ($1='' OR r.team=$1)
		ORDER BY GREATEST(0, CASE r.tier WHEN 'tapeout' THEN 0 WHEN 'critical' THEN 1 WHEN 'development' THEN 2 ELSE 3 END - r.boost),
		         r.submitted_at, j.test_name
		LIMIT $2 FOR UPDATE OF j SKIP LOCKED`, team, limit)
	if err != nil {
		return nil, err
	}
	var jobs []Job
	var ids []string
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.RegressionID, &j.Team, &j.Tier, &j.TestName, &j.Seed, &j.Attempt); err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, j)
		ids = append(ids, j.ID)
	}
	rows.Close()
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE jobs SET status='dispatched', dispatched_at=now(), updated_at=now() WHERE id = ANY($1::uuid[]) AND status='pending'`, ids); err != nil {
			return nil, err
		}
	}
	return jobs, tx.Commit(ctx)
}

// InFlight counts a team's dispatched or running jobs.
func (s *Store) InFlight(ctx context.Context, team string) (n int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM jobs j JOIN regressions r ON r.id=j.regression_id
		WHERE r.team=$1 AND j.status IN ('dispatched','running')`, team).Scan(&n)
	return
}

// Transition is a conditional status update: it succeeds only if the job is currently in `from`.
func (s *Store) Transition(ctx context.Context, jobID, from, to, cause string) (bool, error) {
	var c *string
	if cause != "" {
		c = &cause
	}
	tag, err := s.pool.Exec(ctx, `UPDATE jobs SET status=$3, last_cause=COALESCE($4,last_cause), updated_at=now()
		WHERE id=$1::uuid AND status=$2`, jobID, from, to, c)
	return tag.RowsAffected() == 1, err
}

// RecordEvent inserts a lifecycle event; it reports false if (job, attempt, type) already exists.
func (s *Store) RecordEvent(ctx context.Context, e Event) (bool, error) {
	d, _ := json.Marshal(e.Detail)
	if e.Detail == nil {
		d = []byte("{}")
	}
	var cause *string
	if e.Cause != "" {
		cause = &e.Cause
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO job_events(job_id,attempt,type,cause,exit_code,detail) VALUES ($1::uuid,$2,$3,$4,$5,$6)
		ON CONFLICT (job_id,attempt,type) DO NOTHING`, e.JobID, e.Attempt, e.Type, cause, e.ExitCode, d)
	return tag.RowsAffected() == 1, err
}

func (s *Store) AcquireLease(ctx context.Context, jobID string, attempt int, token string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO license_leases(job_id,attempt,token) VALUES ($1::uuid,$2,$3)`, jobID, attempt, token)
	return err
}

func (s *Store) ReleaseLease(ctx context.Context, jobID string, attempt int) error {
	_, err := s.pool.Exec(ctx, `UPDATE license_leases SET released_at=now() WHERE job_id=$1::uuid AND attempt=$2 AND released_at IS NULL`, jobID, attempt)
	return err
}

// JobAttempt returns a job's current attempt and status.
func (s *Store) JobAttempt(ctx context.Context, jobID string) (attempt int, status string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT attempt,status FROM jobs WHERE id=$1::uuid`, jobID).Scan(&attempt, &status)
	return
}

// RegressionOf returns a job's regression id.
func (s *Store) RegressionOf(ctx context.Context, jobID string) (id string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT regression_id::text FROM jobs WHERE id=$1::uuid`, jobID).Scan(&id)
	return
}

func (s *Store) Progress(ctx context.Context, regID string) (Progress, error) {
	var p Progress
	err := s.pool.QueryRow(ctx, `SELECT
		count(*),
		count(*) FILTER (WHERE j.status IN ('pending','dispatched')),
		count(*) FILTER (WHERE j.status='running'),
		count(*) FILTER (WHERE j.status='passed'),
		count(*) FILTER (WHERE j.status='failed_design'),
		count(*) FILTER (WHERE j.status='flaky'),
		count(*) FILTER (WHERE j.status='infra_exhausted'),
		min(r.submitted_at), min(r.finished_at)
		FROM jobs j JOIN regressions r ON r.id=j.regression_id WHERE r.id=$1::uuid`, regID).
		Scan(&p.Total, &p.Queued, &p.Running, &p.Passed, &p.FailedDesign, &p.Flaky, &p.InfraExhausted, &p.SubmittedAt, &p.FinishedAt)
	if err != nil {
		return p, err
	}
	p.Done = p.Total > 0 && p.Terminal() == p.Total
	if d := p.Passed + p.FailedDesign + p.Flaky; d > 0 {
		p.PassRate = float64(p.Passed) / float64(d)
	}
	return p, nil
}

// Finished describes a regression FinishRegressionIfDone has just stamped.
type Finished struct {
	Tier, Type string
	Turnaround time.Duration
}

// FinishRegressionIfDone stamps finished_at once every job is terminal. It returns the
// regression's details only to the call that stamped it, so turnaround is observed once.
func (s *Store) FinishRegressionIfDone(ctx context.Context, regID string) (*Finished, error) {
	var f Finished
	var secs float64
	err := s.pool.QueryRow(ctx, `UPDATE regressions SET finished_at=now() WHERE id=$1::uuid AND finished_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM jobs WHERE regression_id=$1::uuid AND status <> ALL($2))
		RETURNING tier, type, extract(epoch FROM finished_at - submitted_at)::float8`, regID, Terminal).Scan(&f.Tier, &f.Type, &secs)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.Turnaround = time.Duration(secs * float64(time.Second))
	return &f, nil
}

// JobTiming returns a job's regression tier and team and when its current attempt was dispatched.
func (s *Store) JobTiming(ctx context.Context, jobID string) (tier, team string, dispatchedAt *time.Time, err error) {
	err = s.pool.QueryRow(ctx, `SELECT r.tier, r.team, j.dispatched_at FROM jobs j JOIN regressions r ON r.id=j.regression_id
		WHERE j.id=$1::uuid`, jobID).Scan(&tier, &team, &dispatchedAt)
	return
}

// EventAt returns when (job, attempt, type) was recorded.
func (s *Store) EventAt(ctx context.Context, jobID string, attempt int, typ string) (at time.Time, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT at FROM job_events WHERE job_id=$1::uuid AND attempt=$2 AND type=$3`, jobID, attempt, typ).Scan(&at)
	if err == pgx.ErrNoRows {
		return at, false, nil
	}
	return at, err == nil, err
}

// Violations checks the invariants that are visible in the database.
func (s *Store) Violations(ctx context.Context) ([]string, error) {
	var out []string
	q := func(msg, sql string) error {
		rows, err := s.pool.Query(ctx, sql)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, fmt.Sprintf("%s: %s", msg, id))
		}
		return rows.Err()
	}
	checks := []struct{ msg, sql string }{
		{"invariant 1: token held by multiple active leases", `SELECT token FROM license_leases WHERE released_at IS NULL GROUP BY token HAVING count(*)>1`},
		{"invariant 1: job holds multiple active leases", `SELECT job_id::text FROM license_leases WHERE released_at IS NULL GROUP BY job_id HAVING count(*)>1`},
		{"invariant 4: failed_design job has infra cause", `SELECT id::text FROM jobs WHERE status='failed_design' AND last_cause LIKE 'infra:%'`},
		{"invariant 5: done (finished_at) but non-terminal jobs remain, regression", `SELECT r.id::text FROM regressions r WHERE r.finished_at IS NOT NULL AND EXISTS (SELECT 1 FROM jobs j WHERE j.regression_id=r.id AND j.status <> ALL('{passed,failed_design,flaky,infra_exhausted}'))`},
		{"invariant 5: all jobs terminal but regression not finished, regression", `SELECT r.id::text FROM regressions r WHERE r.finished_at IS NULL AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.regression_id=r.id AND j.status <> ALL('{passed,failed_design,flaky,infra_exhausted}'))
			AND (SELECT max(updated_at) FROM jobs j WHERE j.regression_id=r.id) < now() - interval '5 seconds'`},
		{"invariant 5: progress done but non-terminal jobs remain, regression", `SELECT p.regression_id::text FROM regression_progress p WHERE p.done AND EXISTS (SELECT 1 FROM jobs j WHERE j.regression_id=p.regression_id AND j.status <> ALL('{passed,failed_design,flaky,infra_exhausted}'))`},
		{"invariant 5: all jobs terminal but progress not done, regression", `SELECT r.id::text FROM regressions r WHERE NOT EXISTS (SELECT 1 FROM regression_progress p WHERE p.regression_id=r.id AND p.done)
			AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.regression_id=r.id AND j.status <> ALL('{passed,failed_design,flaky,infra_exhausted}'))
			AND (SELECT max(updated_at) FROM jobs j WHERE j.regression_id=r.id) < now() - interval '5 seconds'`},
		{"invariant 6: progress counts do not add up, regression", `SELECT p.regression_id::text FROM regression_progress p
			WHERE p.queued+p.running+p.passed+p.failed_design+p.flaky+p.infra_exhausted <> (SELECT count(*) FROM jobs j WHERE j.regression_id=p.regression_id)`},
		{"invariant 6: unknown job status", `SELECT id::text FROM jobs WHERE status <> ALL('{pending,dispatched,running,passed,failed_design,flaky,infra_exhausted}')`},
	}
	for _, c := range checks {
		if err := q(c.msg, c.sql); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) TeamExists(ctx context.Context, team string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_shares WHERE team=$1)`, team).Scan(&ok)
	return ok, err
}

// Progress lookup helper for 404s.
func (s *Store) RegressionExists(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM regressions WHERE id=$1::uuid)`, id).Scan(&ok)
	return ok, err
}

// DispatchedOlderThan lists jobs stuck in 'dispatched' for longer than d.
func (s *Store) DispatchedOlderThan(ctx context.Context, d time.Duration) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `SELECT j.id::text, j.regression_id::text, r.team, r.tier, j.test_name, j.seed, j.attempt
		FROM jobs j JOIN regressions r ON r.id=j.regression_id
		WHERE j.status='dispatched' AND j.updated_at < now() - make_interval(secs => $1)`, d.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.RegressionID, &j.Team, &j.Tier, &j.TestName, &j.Seed, &j.Attempt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// JobState returns a job's current attempt, status and the cause recorded for its previous attempt.
func (s *Store) JobState(ctx context.Context, jobID string) (attempt int, status, lastCause string, err error) {
	var lc *string
	err = s.pool.QueryRow(ctx, `SELECT attempt,status,last_cause FROM jobs WHERE id=$1::uuid`, jobID).Scan(&attempt, &status, &lc)
	if lc != nil {
		lastCause = *lc
	}
	return
}

// ScheduleRetry re-queues a running/dispatched attempt as attempt+1, claimable after backoff,
// and records the attempt's "retry" outcome event in the same transaction.
func (s *Store) ScheduleRetry(ctx context.Context, jobID string, attempt int, cause string, backoff time.Duration) (bool, error) {
	return s.withOutcome(ctx, jobID, attempt, "retry", cause, `UPDATE jobs SET status='pending', attempt=attempt+1, last_cause=$3,
		retry_at=now() + make_interval(secs => $4), updated_at=now()
		WHERE id=$1::uuid AND attempt=$2 AND status IN ('dispatched','running')`, jobID, attempt, cause, backoff.Seconds())
}

// FinishAttempt moves a running/dispatched attempt to a terminal status and records the
// attempt's outcome event in the same transaction. It reports false if the attempt was
// no longer current or no longer in flight.
func (s *Store) FinishAttempt(ctx context.Context, jobID string, attempt int, to, cause string) (bool, error) {
	var c *string
	if cause != "" {
		c = &cause
	}
	return s.withOutcome(ctx, jobID, attempt, to, cause, `UPDATE jobs SET status=$3, last_cause=COALESCE($4,last_cause), updated_at=now()
		WHERE id=$1::uuid AND attempt=$2 AND status IN ('dispatched','running')`, jobID, attempt, to, c)
}

// withOutcome runs a conditional job update and, only if it changed the row, records an
// "outcome" event for (job, attempt), so the event log and jobs table cannot disagree.
func (s *Store) withOutcome(ctx context.Context, jobID string, attempt int, outcome, cause, update string, args ...any) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, update, args...)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	var c *string
	if cause != "" {
		c = &cause
	}
	d, _ := json.Marshal(map[string]string{"outcome": outcome})
	if _, err := tx.Exec(ctx, `INSERT INTO job_events(job_id,attempt,type,cause,detail) VALUES ($1::uuid,$2,'outcome',$3,$4)
		ON CONFLICT (job_id,attempt,type) DO NOTHING`, jobID, attempt, c, d); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// RetryStats returns, over the window, how many finished attempts failed for infra reasons (retries
// or exhaustions) and how many attempts finished in total.
func (s *Store) RetryStats(ctx context.Context, window time.Duration) (retries, attempts int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE cause LIKE 'infra:%'), count(*) FROM job_events
		WHERE type='finished' AND at > now() - make_interval(secs => $1)`, window.Seconds()).Scan(&retries, &attempts)
	return
}

type Notification struct {
	ID                         int64
	Owner, RegressionID, JobID string
	Cause                      string
	At                         time.Time
	Sent                       bool
}

func (s *Store) AddNotification(ctx context.Context, owner, regID, jobID, cause string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO notifications(owner,regression_id,job_id,cause) VALUES ($1,$2::uuid,$3::uuid,$4)`, owner, regID, jobID, cause)
	return err
}

func (s *Store) notifications(ctx context.Context, where string, args ...any) ([]Notification, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, owner, regression_id::text, job_id::text, cause, at, sent FROM notifications `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Owner, &n.RegressionID, &n.JobID, &n.Cause, &n.At, &n.Sent); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) Notifications(ctx context.Context, owner string) ([]Notification, error) {
	return s.notifications(ctx, "WHERE owner=$1", owner)
}

func (s *Store) UnsentNotifications(ctx context.Context) ([]Notification, error) {
	return s.notifications(ctx, "WHERE NOT sent")
}

func (s *Store) MarkNotificationSent(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE notifications SET sent=true WHERE id=$1`, id)
	return err
}

// OwnerOf returns the owner of a regression.
func (s *Store) OwnerOf(ctx context.Context, regID string) (owner string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT owner FROM regressions WHERE id=$1::uuid`, regID).Scan(&owner)
	return
}
