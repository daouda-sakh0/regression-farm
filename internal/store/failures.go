package store

import "context"

// Failure is a non-passing job, with the facts of its last failing attempt.
type Failure struct {
	Test     string `json:"test"`
	Seed     int64  `json:"seed"`
	Status   string `json:"-"`
	Attempts int    `json:"attempts"`
	Cause    string `json:"cause"`
	ExitCode *int   `json:"exit_code"`
	LogTail  string `json:"log_tail"`
}

// Failures lists a regression's failed_design, infra_exhausted and flaky jobs. Each carries
// its latest non-passing finished event (for a flaky job, the failure that was rerun).
func (s *Store) Failures(ctx context.Context, regID string) ([]Failure, error) {
	rows, err := s.pool.Query(ctx, `SELECT j.test_name, j.seed, j.status, j.attempt, COALESCE(e.cause,''), e.exit_code, COALESCE(e.detail->>'log_tail','')
		FROM jobs j LEFT JOIN LATERAL (
			SELECT cause, exit_code, detail FROM job_events
			WHERE job_id=j.id AND type='finished' AND cause IS DISTINCT FROM 'pass' ORDER BY attempt DESC LIMIT 1) e ON true
		WHERE j.regression_id=$1::uuid AND j.status IN ('failed_design','infra_exhausted','flaky')
		ORDER BY j.test_name`, regID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Failure
	for rows.Next() {
		var f Failure
		if err := rows.Scan(&f.Test, &f.Seed, &f.Status, &f.Attempts, &f.Cause, &f.ExitCode, &f.LogTail); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
